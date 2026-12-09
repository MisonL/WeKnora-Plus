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
	normalized := strings.ToLower(strings.TrimSpace(email))
	if normalized == "" {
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
	if err != nil || parsedBase.Scheme == "" || parsedBase.Host == "" {
		// A host-relative link is useless in a mail client; never guess
		// the origin from the request Host header.
		logger.Warnf(ctx, "[password-reset] FRONTEND_BASE_URL is not absolute; cannot email reset links")
		return nil
	}
	// The per-address budget runs before the account lookup so known and
	// unknown addresses consume it identically.
	if !s.allowEmailRequest(normalized) {
		logger.Warnf(ctx, "[password-reset] request capped for email hash %s", emailHashPrefix(normalized))
		return nil
	}
	user, err := s.users.GetUserByEmail(ctx, normalized)
	if err != nil || user == nil {
		// Unknown address: identical, silent no-op.
		logger.Infof(ctx, "[password-reset] request for unknown email hash %s", emailHashPrefix(normalized))
		return nil
	}

	now := s.now()
	// Retire older links first: a user tapping yesterday's mail must not
	// leave two live reset capabilities pointing at the same account.
	if err := s.repo.InvalidateForUser(ctx, user.ID, now); err != nil {
		logger.Warnf(ctx, "[password-reset] failed to retire old tokens for user %s: %v", user.ID, err)
	}
	_ = s.repo.DeleteExpired(ctx, now) // opportunistic prune, best-effort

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
	if err := s.repo.Create(ctx, row); err != nil {
		logger.Errorf(ctx, "[password-reset] failed to persist token for user %s: %v", user.ID, err)
		return nil
	}
	vars := map[string]string{
		"ResetURL":       base + "/reset-password?token=" + plain,
		"ExpiresMinutes": strconv.Itoa(int(passwordResetTTL / time.Minute)),
	}
	if err := s.mailSvc.EnqueueAsync(ctx, interfaces.MailMessage{
		To: user.Email, Template: mailer.TemplatePasswordReset, Locale: "zh", Vars: vars,
	}); err != nil {
		logger.Warnf(ctx, "[password-reset] enqueue failed for user %s: %v", user.ID, err)
	}
	logger.Infof(ctx, "[password-reset] reset link issued for user %s (email hash %s)",
		user.ID, emailHashPrefix(normalized))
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
	consumed, err := s.repo.ConsumeIfActive(ctx, row.ID, now)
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
func emailHashPrefix(email string) string {
	sum := sha256.Sum256([]byte(email))
	return hex.EncodeToString(sum[:])[:8]
}
