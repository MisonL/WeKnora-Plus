package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

const (
	// passwordResetTTL is how long an emailed reset link stays usable.
	passwordResetTTL = 30 * time.Minute
	// passwordResetEmailWindow and passwordResetEmailCap bound how many
	// reset mails one address can trigger per window; the public endpoint
	// must not become an inbox-bombing tool.
	passwordResetEmailWindow = time.Hour
	passwordResetEmailCap    = 3
	// passwordResetWindowCap bounds the in-memory limiter map so a flood
	// of distinct addresses cannot grow it without limit.
	passwordResetWindowCap = 4096
	// passwordResetTokenBytes is the entropy of the emailed token.
	passwordResetTokenBytes = 32
	// passwordResetMaxEmailLen caps the address before any work happens:
	// RFC 5321 caps a forward path at 254 bytes, and unbounded input would
	// let a caller stuff arbitrary strings into the limiter map.
	passwordResetMaxEmailLen = 254
	// passwordResetRetireTimeout bounds the best-effort compensation write
	// that retires a token whose mail could not be enqueued.
	passwordResetRetireTimeout = 5 * time.Second
)

// ErrInvalidResetToken covers unknown, expired, already-consumed and
// superseded tokens alike: the caller gets one indistinguishable answer.
var ErrInvalidResetToken = errors.New("password reset token is invalid or expired")

// passwordResetService implements interfaces.PasswordResetService.
type passwordResetService struct {
	repo     interfaces.PasswordResetRepository
	users    interfaces.UserService
	mailSvc  interfaces.MailService
	settings interfaces.SystemSettingService
	config   *config.Config

	mu      sync.Mutex
	windows map[string]*resetEmailWindow
	now     func() time.Time
}

// resetEmailWindow counts reset requests for one address inside the
// current fixed window.
type resetEmailWindow struct {
	start time.Time
	count int
}

// NewPasswordResetService constructs the self-service reset service.
func NewPasswordResetService(
	repo interfaces.PasswordResetRepository,
	users interfaces.UserService,
	mailSvc interfaces.MailService,
	settings interfaces.SystemSettingService,
	cfg *config.Config,
) interfaces.PasswordResetService {
	return &passwordResetService{
		repo:     repo,
		users:    users,
		mailSvc:  mailSvc,
		settings: settings,
		config:   cfg,
		windows:  make(map[string]*resetEmailWindow),
		now:      time.Now,
	}
}

// RequestReset emails a reset link when the address belongs to an account.
// Every exit is silent: unknown addresses, a disabled mail channel, an
// unusable base URL, and enqueue failures all produce the same nil result,
// which is what makes the endpoint safe against account enumeration.
func (s *passwordResetService) RequestReset(ctx context.Context, email, frontendBaseURL string) error {
	email = strings.TrimSpace(email)
	if email == "" || len(email) > passwordResetMaxEmailLen {
		return nil
	}
	// A disabled mail channel makes the whole flow a no-op; check before
	// anything is written so the table does not collect dead tokens.
	if s.mailSvc == nil || s.settings == nil ||
		!s.settings.GetBool(ctx, "mail.enabled", "WEKNORA_MAIL_ENABLED", false) {
		return nil
	}
	base := strings.TrimRight(strings.TrimSpace(frontendBaseURL), "/")
	parsedBase, err := url.Parse(base)
	if err != nil || parsedBase.Host == "" ||
		(parsedBase.Scheme != "http" && parsedBase.Scheme != "https") {
		// A host-relative or non-web link is useless in a mail client;
		// never guess the origin from the request Host header. The same
		// http(s)-only rule is enforced at the handler before any work runs.
		logger.Warnf(ctx, "[password-reset] FRONTEND_BASE_URL is not an absolute http(s) URL; cannot email reset links")
		return nil
	}
	// Look the account up with the SAME identity rule login uses: the
	// stored address matched exactly as typed (registration preserves
	// case). Lowercasing first would report "unknown address" for a
	// perfectly loginable mixed-case account.
	user, err := s.users.GetUserByEmail(ctx, email)
	if err != nil || user == nil {
		// Unknown address: identical, silent no-op.
		logger.Infof(ctx, "[password-reset] request for unknown email hash %s",
			emailHashPrefix(strings.ToLower(email)))
		return nil
	}
	// The per-address budget applies to REGISTERED addresses only. Running
	// it before the lookup let a flood of random strings occupy every map
	// slot and silently cut off real users; the anonymous volume is
	// already bounded by the shared per-IP bucket on the route.
	if !s.allowEmailRequest(strings.ToLower(email)) {
		logger.Warnf(ctx, "[password-reset] request capped for email hash %s",
			emailHashPrefix(strings.ToLower(email)))
		return nil
	}

	now := s.now()
	plain, tokenHash, err := newResetToken()
	if err != nil {
		logger.Errorf(ctx, "[password-reset] token generation failed: %v", err)
		return nil
	}
	row := &types.PasswordResetToken{
		ID:        uuid.New().String(),
		UserID:    user.ID,
		TokenHash: tokenHash,
		ExpiresAt: now.Add(passwordResetTTL),
		CreatedAt: now,
	}
	// Retire older links and insert the new one atomically: two concurrent
	// requests must not each retire the predecessor and both insert.
	if err := s.repo.ReplaceForUser(ctx, row); err != nil {
		logger.Errorf(ctx, "[password-reset] failed to persist token for user %s: %v", user.ID, err)
		return nil
	}
	_ = s.repo.DeleteExpired(ctx, now) // opportunistic prune, best-effort

	vars := map[string]string{
		"ResetURL":       base + "/reset-password?token=" + plain,
		"ExpiresMinutes": strconv.Itoa(int(passwordResetTTL / time.Minute)),
	}
	if err := s.mailSvc.EnqueueAsync(ctx, interfaces.MailMessage{
		To: user.Email, Template: mailer.TemplatePasswordReset, Locale: s.mailLocale(ctx), Vars: vars,
		// The link is a bearer credential; keep it encrypted while the
		// task sits in Redis.
		SealVars: true,
		// An operator test trigger asks for a visibly marked subject.
		Test: types.MailTestFromContext(ctx),
	}); err != nil {
		logger.Warnf(ctx, "[password-reset] enqueue failed for user %s: %v", user.ID, err)
		// No mail reached the queue: retire the fresh row so no live
		// reset capability exists without a matching delivery. The user
		// simply requests again. The compensation gets a short bound of
		// its own: WithoutCancel would let an anonymous request's
		// background work outlive the caller's budget when a lock or
		// connection is unavailable.
		retireCtx, cancel := context.WithTimeout(ctx, passwordResetRetireTimeout)
		if _, cerr := s.repo.ConsumeIfActive(retireCtx, row.ID, now); cerr != nil {
			logger.Errorf(ctx, "[password-reset] failed to retire undelivered token for user %s: %v",
				user.ID, cerr)
		}
		cancel()
	}
	logger.Infof(ctx, "[password-reset] reset link issued for user %s (email hash %s)",
		user.ID, emailHashPrefix(strings.ToLower(email)))
	return nil
}

// ResetPassword consumes a plaintext token and sets the new password. The
// flow reuses the admin reset semantics: policy check, bcrypt hash update,
// and revocation of every existing session.
func (s *passwordResetService) ResetPassword(ctx context.Context, token, newPassword string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return ErrInvalidResetToken
	}
	row, err := s.repo.GetByHash(ctx, hashResetToken(token))
	if err != nil {
		if errors.Is(err, repository.ErrPasswordResetTokenNotFound) {
			return ErrInvalidResetToken
		}
		return err
	}
	now := s.now()
	if row.ConsumedAt != nil || !now.Before(row.ExpiresAt) {
		return ErrInvalidResetToken
	}
	// Validate the policy before consuming the link: a weak password must
	// not burn a still-valid token.
	if err := ValidatePasswordPolicy(
		newPassword, ResolveComplexPasswordEnabled(ctx, s.config, s.settings),
	); err != nil {
		return err
	}
	consumed, err := s.repo.ConsumeIfActive(ctx, row.ID, s.now())
	if err != nil {
		return err
	}
	if !consumed {
		// Lost the single-use race against a concurrent submit.
		return ErrInvalidResetToken
	}
	if err := s.users.AdminResetPassword(ctx, row.UserID, newPassword); err != nil {
		return err
	}
	logger.Infof(ctx, "[password-reset] password reset completed for user %s", row.UserID)
	return nil
}

// allowEmailRequest enforces the per-address fixed-window cap.
func (s *passwordResetService) allowEmailRequest(email string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if len(s.windows) >= passwordResetWindowCap {
		for e, w := range s.windows {
			if now.Sub(w.start) >= passwordResetEmailWindow {
				delete(s.windows, e)
			}
		}
		if _, known := s.windows[email]; !known && len(s.windows) >= passwordResetWindowCap {
			return false
		}
	}
	window, ok := s.windows[email]
	if !ok || now.Sub(window.start) >= passwordResetEmailWindow {
		window = &resetEmailWindow{start: now}
		s.windows[email] = window
	}
	if window.count >= passwordResetEmailCap {
		return false
	}
	window.count++
	return true
}

// mailLocale reads the operator-configured outbound-mail language. The
// mailer catalog renders anything that is not zh-prefixed as English.
func (s *passwordResetService) mailLocale(ctx context.Context) string {
	return s.settings.GetString(ctx, "mail.locale", "WEKNORA_MAIL_LOCALE", "zh")
}

// newResetToken returns the URL-safe plaintext token and its stored hash.
func newResetToken() (plain, hash string, err error) {
	buf := make([]byte, passwordResetTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	plain = base64.RawURLEncoding.EncodeToString(buf)
	return plain, hashResetToken(plain), nil
}

// hashResetToken derives the stored SHA-256 hex from the plaintext token.
func hashResetToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// emailHashPrefix identifies an address in logs without writing it down.
// The normalization and hash live in secutils.RedactEmail so every log line
// about the same mailbox produces the same reference.
func emailHashPrefix(email string) string {
	return secutils.RedactEmail(email)
}
