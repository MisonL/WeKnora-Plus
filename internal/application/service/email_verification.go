// Package service — email_verification.go implements email ownership
// verification for password accounts (todo 新-2).
//
// The flow is opt-in and fail-safe: the gate activates only when
// auth.require_email_verification is on AND the mail channel reports
// enabled; otherwise every method is a no-op and registration/login keep
// their historical behaviour. Tokens follow the password-reset pattern:
// 32 random bytes, only the SHA-256 hex is stored, one live token per user,
// single use, fixed TTL. Account state lives in users.email_verified_at
// (NULL = never verified), backfilled for pre-existing accounts by the
// migration so turning the gate on locks nobody out.
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

const (
	// emailVerificationTTL is how long a mailed verification link stays
	// usable. Longer than a reset link: sign-up often happens at a work
	// machine while the mailbox is read elsewhere.
	emailVerificationTTL = 24 * time.Hour
	// emailVerificationEmailWindow/EmailCap bound how many verification
	// mails one address can trigger per window; the public resend
	// endpoint must not become an inbox-bombing tool.
	emailVerificationEmailWindow = time.Hour
	emailVerificationEmailCap    = 3
	// emailVerificationWindowCap bounds the in-memory limiter map so a
	// flood of distinct addresses cannot grow it without limit.
	emailVerificationWindowCap = 4096
	// emailVerificationMaxEmailLen caps the address before any work
	// happens (RFC 5321 forward-path limit).
	emailVerificationMaxEmailLen = 254
	// emailVerificationRetireTimeout bounds the best-effort compensation
	// write that retires a token whose mail could not be enqueued.
	emailVerificationRetireTimeout = 5 * time.Second
)

const (
	// EmailVerificationRequiredKey is the system setting that turns the
	// gate on.
	EmailVerificationRequiredKey = "auth.require_email_verification"
	// EmailVerificationRequiredEnvName is the environment fallback.
	EmailVerificationRequiredEnvName = "AUTH_REQUIRE_EMAIL_VERIFICATION"
)

// ErrInvalidVerificationToken covers unknown, expired, already-consumed and
// superseded tokens alike: the caller gets one indistinguishable answer.
var ErrInvalidVerificationToken = errors.New("email verification token is invalid or expired")

// emailVerificationService implements interfaces.EmailVerificationService.
type emailVerificationService struct {
	repo     interfaces.EmailVerificationRepository
	users    interfaces.UserService
	mailSvc  interfaces.MailService
	settings interfaces.SystemSettingService
	// redis carries the per-address send counter when the deployment has a
	// shared cache; without it the counter is process-local and multi-replica
	// deployments multiply the effective cap by the replica count.
	redis *redis.Client

	mu      sync.Mutex
	windows map[string]*verificationEmailWindow
	now     func() time.Time
}

// verificationEmailWindow counts verification sends for one address inside
// the current fixed window.
type verificationEmailWindow struct {
	start time.Time
	count int
}

// NewEmailVerificationService constructs the verification service. The
// optional redis client shares the per-address send counter across replicas;
// Lite and tests omit it and keep the process-local limiter.
func NewEmailVerificationService(
	repo interfaces.EmailVerificationRepository,
	users interfaces.UserService,
	mailSvc interfaces.MailService,
	settings interfaces.SystemSettingService,
	redisClients ...*redis.Client,
) interfaces.EmailVerificationService {
	svc := &emailVerificationService{
		repo:     repo,
		users:    users,
		mailSvc:  mailSvc,
		settings: settings,
		windows:  make(map[string]*verificationEmailWindow),
		now:      time.Now,
	}
	if len(redisClients) > 0 {
		svc.redis = redisClients[0]
	}
	return svc
}

// Required reports whether the verification gate is active. Mail-enabled is
// part of the rule by design: requiring verification while the mail channel
// is off would strand every new registration with no way to verify.
func (s *emailVerificationService) Required(ctx context.Context) bool {
	if s.mailSvc == nil || s.settings == nil {
		return false
	}
	if !s.settings.GetBool(ctx, EmailVerificationRequiredKey, EmailVerificationRequiredEnvName, false) {
		return false
	}
	return s.settings.GetBool(ctx, "mail.enabled", "WEKNORA_MAIL_ENABLED", false)
}

// SendForUser emails a fresh verification link. No-op when the gate is
// inactive or the account is already verified. Unlike the reset flow this
// is not enumeration-sensitive (the caller already holds the account), so
// delivery problems are surfaced to the caller for logging.
func (s *emailVerificationService) SendForUser(
	ctx context.Context, user *types.User, frontendBaseURL string,
) error {
	if user == nil || user.EmailVerifiedAt != nil {
		return nil
	}
	if !s.Required(ctx) {
		return nil
	}
	base := strings.TrimRight(strings.TrimSpace(frontendBaseURL), "/")
	parsedBase, err := url.Parse(base)
	if err != nil || parsedBase.Host == "" ||
		(parsedBase.Scheme != "http" && parsedBase.Scheme != "https") {
		// A host-relative or unsupported-scheme link is useless in a mail
		// client; never guess the origin from the request Host header.
		logger.Warnf(ctx,
			"[email-verification] FRONTEND_BASE_URL is not an absolute http(s) URL; "+
				"cannot email verification links")
		return nil
	}
	email := strings.ToLower(strings.TrimSpace(user.Email))
	if !s.allowEmailRequest(ctx, email) {
		logger.Warnf(ctx, "[email-verification] request capped for email hash %s", emailHashPrefix(email))
		return nil
	}

	now := s.now()
	plain, tokenHash, err := newResetToken()
	if err != nil {
		logger.Errorf(ctx, "[email-verification] token generation failed: %v", err)
		return err
	}
	row := &types.EmailVerificationToken{
		ID:        uuid.New().String(),
		UserID:    user.ID,
		TokenHash: tokenHash,
		ExpiresAt: now.Add(emailVerificationTTL),
		CreatedAt: now,
	}
	if err := s.repo.ReplaceForUser(ctx, row); err != nil {
		logger.Errorf(ctx, "[email-verification] failed to persist token for user %s: %v", user.ID, err)
		return err
	}
	_ = s.repo.DeleteExpired(ctx, now) // opportunistic prune, best-effort

	vars := map[string]string{
		"VerifyURL":    base + "/verify-email?token=" + plain,
		"ExpiresHours": strconv.Itoa(int(emailVerificationTTL / time.Hour)),
	}
	if err := s.mailSvc.EnqueueAsync(ctx, interfaces.MailMessage{
		To: user.Email, Template: mailer.TemplateEmailVerification, Locale: s.mailLocale(ctx), Vars: vars,
		// The link is a bearer credential; keep it encrypted while the
		// task sits in Redis.
		SealVars: true,
	}); err != nil {
		logger.Warnf(ctx, "[email-verification] enqueue failed for user %s: %v", user.ID, err)
		// No mail reached the queue: retire the fresh row so no live
		// verification capability exists without a matching delivery.
		retireCtx, cancel := context.WithTimeout(ctx, emailVerificationRetireTimeout)
		if _, cerr := s.repo.ConsumeIfActive(retireCtx, row.ID, now); cerr != nil {
			logger.Errorf(ctx, "[email-verification] failed to retire undelivered token for user %s: %v",
				user.ID, cerr)
		}
		cancel()
		return err
	}
	logger.Infof(ctx, "[email-verification] link issued for user %s (email hash %s)",
		user.ID, emailHashPrefix(email))
	return nil
}

// mailLocale reads the operator-configured outbound-mail language. The
// mailer catalog renders anything that is not zh-prefixed as English.
func (s *emailVerificationService) mailLocale(ctx context.Context) string {
	return s.settings.GetString(ctx, "mail.locale", "WEKNORA_MAIL_LOCALE", "zh")
}

// Verify consumes a plaintext token and marks the owning account verified.
func (s *emailVerificationService) Verify(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return ErrInvalidVerificationToken
	}
	row, err := s.repo.GetByHash(ctx, hashResetToken(token))
	if err != nil {
		if errors.Is(err, repository.ErrEmailVerificationTokenNotFound) {
			return ErrInvalidVerificationToken
		}
		return err
	}
	now := s.now()
	if row.ConsumedAt != nil || !now.Before(row.ExpiresAt) {
		return ErrInvalidVerificationToken
	}
	// Consume and verify in one transaction: a crash between the two writes
	// would spend the link while leaving the account unverified.
	consumed, err := s.repo.ConsumeAndMarkVerified(ctx, row.ID, row.UserID, now)
	if err != nil {
		return err
	}
	if !consumed {
		// Lost the single-use race against a concurrent submit.
		return ErrInvalidVerificationToken
	}
	logger.Infof(ctx, "[email-verification] email verified for user %s", row.UserID)
	return nil
}

// ResendForEmail re-issues a verification link. Every exit is silent:
// unknown addresses, verified accounts, a disabled channel and internal
// failures all produce the same nil result.
func (s *emailVerificationService) ResendForEmail(
	ctx context.Context, email, frontendBaseURL string,
) error {
	email = strings.TrimSpace(email)
	if email == "" || len(email) > emailVerificationMaxEmailLen {
		return nil
	}
	if !s.Required(ctx) {
		return nil
	}
	// Same identity rule login uses: exact address as typed.
	user, err := s.users.GetUserByEmail(ctx, email)
	if err != nil || user == nil {
		logger.Infof(ctx, "[email-verification] resend for unknown email hash %s",
			emailHashPrefix(strings.ToLower(email)))
		return nil
	}
	if user.EmailVerifiedAt != nil {
		return nil
	}
	if err := s.SendForUser(ctx, user, frontendBaseURL); err != nil {
		logger.Warnf(ctx, "[email-verification] resend failed for user %s: %v", user.ID, err)
	}
	return nil
}

// emailVerificationSendScript is the fixed-window counter for one address.
// INCR and the first EXPIRE run in one Lua script: doing them as separate
// commands let a discarded EXPIRE leave a TTL-less key behind, after which
// the count only grows and the address can never receive another link.
var emailVerificationSendScript = redis.NewScript(`
local key    = KEYS[1]
local window = tonumber(ARGV[1])
local count  = redis.call('INCR', key)
if count == 1 or redis.call('TTL', key) < 0 then
    redis.call('EXPIRE', key, window)
end
return count
`)

// allowEmailRequest enforces the per-address fixed-window cap. With a shared
// Redis cache the counter is global across replicas; without one it falls
// back to a process-local window (Lite, tests). When Redis is configured but
// unavailable the request is denied: a per-replica fallback would multiply
// the cap by the replica count during exactly the incident when probing is
// cheapest to notice.
func (s *emailVerificationService) allowEmailRequest(ctx context.Context, email string) bool {
	if s.redis != nil {
		// The full digest is the key: an 8-hex display prefix would let a
		// constructed collision consume another address's budget.
		sum := sha256.Sum256([]byte(strings.ToLower(email)))
		key := "email-verification:send:" + hex.EncodeToString(sum[:])
		redisCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		count, err := emailVerificationSendScript.Run(
			redisCtx, s.redis, []string{key}, int(emailVerificationEmailWindow/time.Second)).Int64()
		if err == nil {
			return count <= emailVerificationEmailCap
		}
		logger.Errorf(ctx, "[email-verification] shared send counter unavailable (%v); denying the resend", err)
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if len(s.windows) >= emailVerificationWindowCap {
		for e, w := range s.windows {
			if now.Sub(w.start) >= emailVerificationEmailWindow {
				delete(s.windows, e)
			}
		}
		if _, known := s.windows[email]; !known && len(s.windows) >= emailVerificationWindowCap {
			return false
		}
	}
	window, ok := s.windows[email]
	if !ok || now.Sub(window.start) >= emailVerificationEmailWindow {
		window = &verificationEmailWindow{start: now}
		s.windows[email] = window
	}
	if window.count >= emailVerificationEmailCap {
		return false
	}
	window.count++
	return true
}
