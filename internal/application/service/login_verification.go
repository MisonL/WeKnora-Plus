package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

const (
	// LoginDeviceVerificationSettingKey turns the new-device secondary
	// verification on for the password login path.
	LoginDeviceVerificationSettingKey = "auth.new_device_verification"
	loginVerificationExpiry           = 10 * time.Minute
	loginVerificationTemplate         = mailer.TemplateVerificationCode
	// loginVerificationWindow bounds the two account-wide budgets: how many
	// codes one account may request and how many comparisons it may spend.
	// The per-challenge cap alone is not enough — re-signing in retires the
	// challenge and would otherwise hand out a fresh allowance.
	loginVerificationWindow        = time.Hour
	loginVerificationIssueBudget   = 10
	loginVerificationAttemptBudget = 20
)

var (
	// ErrLoginVerificationUnavailable is returned when the gate is enabled but
	// the challenge cannot be produced (mail missing, storage error). The
	// login handler fails the sign-in rather than silently skipping the check.
	ErrLoginVerificationUnavailable = errors.New("new-device login verification is unavailable")
	// ErrInvalidLoginVerification covers every rejected code so callers cannot
	// tell expired from wrong from replayed.
	ErrInvalidLoginVerification = errors.New("login verification code is invalid or expired")
	// ErrLoginVerificationThrottled marks a request refused by the account
	// budgets. It is a 429 rather than a 503: the service works, the caller
	// has simply spent its allowance for the window.
	ErrLoginVerificationThrottled = errors.New("too many new-device verification requests")
)

type loginVerificationService struct {
	repo     interfaces.LoginVerificationRepository
	mailSvc  interfaces.MailService
	settings interfaces.SystemSettingService
	now      func() time.Time
}

func NewLoginVerificationService(
	repo interfaces.LoginVerificationRepository,
	mailSvc interfaces.MailService,
	settings interfaces.SystemSettingService,
) interfaces.LoginVerificationService {
	return &loginVerificationService{repo: repo, mailSvc: mailSvc, settings: settings, now: time.Now}
}

// LoginDeviceVerificationEnabled reads the gate strictly so a broken settings
// row fails closed instead of silently disabling the check.
func LoginDeviceVerificationEnabled(
	ctx context.Context, settings interfaces.SystemSettingService,
) (bool, error) {
	if settings == nil {
		// Fail closed: a missing settings service means the gate cannot be
		// evaluated, and skipping it silently would disable the factor.
		return false, ErrLoginVerificationUnavailable
	}
	if strict, ok := settings.(interface {
		GetBoolStrict(context.Context, string) (bool, error)
	}); ok {
		return strict.GetBoolStrict(ctx, LoginDeviceVerificationSettingKey)
	}
	return settings.GetBool(ctx, LoginDeviceVerificationSettingKey, "AUTH_NEW_DEVICE_VERIFICATION", false), nil
}

func (s *loginVerificationService) PrepareChallenge(
	ctx context.Context, userID, email, deviceHash string,
) (string, bool, error) {
	if s.repo == nil || s.mailSvc == nil {
		return "", false, ErrLoginVerificationUnavailable
	}
	enabled, err := LoginDeviceVerificationEnabled(ctx, s.settings)
	if err != nil {
		logger.Warnf(ctx, "[login-verification] setting lookup failed: %v", err)
		return "", false, ErrLoginVerificationUnavailable
	}
	if !enabled {
		return "", false, nil
	}
	if userID == "" || deviceHash == "" {
		return "", false, ErrLoginVerificationUnavailable
	}
	trusted, err := s.repo.IsTrustedDevice(ctx, userID, deviceHash)
	if err != nil {
		return "", false, fmt.Errorf("check trusted device: %w", err)
	}
	if trusted {
		// A trusted device never needs a code, so mail availability and the
		// issue budget must not block it.
		if err := s.repo.TouchTrustedDevice(ctx, userID, deviceHash, s.now()); err != nil {
			logger.Warn(ctx, "[login-verification] touch trusted device failed")
		}
		return "", false, nil
	}
	if !s.mailConfigured(ctx) {
		logger.Error(ctx, "[login-verification] gate is enabled but outbound mail is unavailable")
		return "", false, ErrLoginVerificationUnavailable
	}
	now := s.now()
	// Opportunistic cleanup keeps the table from growing with every sign-in.
	// Rows stay for one extra window after expiring: the account-wide budgets
	// are computed from these rows, so deleting at expiry would let a caller
	// reset the allowance by waiting ten minutes. Failure here is not fatal.
	if err := s.repo.DeleteExpiredChallenges(ctx, now.Add(-loginVerificationWindow)); err != nil {
		logger.Warn(ctx, "[login-verification] could not purge expired challenges")
	}
	windowStart := now.Add(-loginVerificationWindow)
	if spent, err := s.repo.SumAttemptCountSince(ctx, userID, windowStart); err != nil {
		return "", false, fmt.Errorf("read login verification budget: %w", err)
	} else if spent >= loginVerificationAttemptBudget {
		logger.Warn(ctx, "[login-verification] account exhausted its code attempts for the window")
		return "", false, ErrLoginVerificationThrottled
	}
	if issued, err := s.repo.CountChallengesSince(ctx, userID, windowStart); err != nil {
		return "", false, fmt.Errorf("read login verification issue budget: %w", err)
	} else if issued >= loginVerificationIssueBudget {
		logger.Warn(ctx, "[login-verification] account requested too many codes for the window")
		return "", false, ErrLoginVerificationThrottled
	}
	code, salt, err := newRegistrationOTPCode()
	if err != nil {
		return "", false, ErrLoginVerificationUnavailable
	}
	row := &types.LoginVerificationChallenge{
		ID: uuid.NewString(), UserID: userID, DeviceHash: deviceHash,
		CodeSalt: salt, CodeHash: secutils.HashRegistrationOTPCode(salt, code),
		ExpiresAt: now.Add(loginVerificationExpiry), CreatedAt: now,
	}
	if err := s.repo.ReplaceChallenge(ctx, row); err != nil {
		return "", false, fmt.Errorf("store login verification challenge: %w", err)
	}
	locale := strings.TrimSpace(s.settings.GetString(ctx, "mail.locale", "WEKNORA_MAIL_LOCALE", "zh"))
	if locale == "" {
		locale = "zh"
	}
	message := interfaces.MailMessage{
		To: email, Template: loginVerificationTemplate, Locale: locale,
		Vars:     map[string]string{"Code": code, "ExpiresMinutes": "10"},
		SealVars: true,
	}
	if err := s.mailSvc.EnqueueAsync(ctx, message); err != nil {
		_ = s.repo.RetireChallenges(ctx, userID, deviceHash, now)
		logger.Warn(ctx, "[login-verification] could not queue the code mail")
		return "", false, ErrLoginVerificationUnavailable
	}
	logger.Info(ctx, "[login-verification] code issued")
	return row.ID, true, nil
}

func (s *loginVerificationService) VerifyChallenge(
	ctx context.Context, challengeID, code, deviceHash string,
) (string, error) {
	if s.repo == nil {
		return "", ErrLoginVerificationUnavailable
	}
	row, err := s.repo.GetChallenge(ctx, challengeID)
	if errors.Is(err, repository.ErrLoginVerificationChallengeNotFound) {
		return "", ErrInvalidLoginVerification
	}
	if err != nil {
		return "", fmt.Errorf("load login verification challenge: %w", err)
	}
	now := s.now()
	if row.ConsumedAt != nil || !now.Before(row.ExpiresAt) ||
		row.AttemptCount >= types.LoginVerificationMaxAttempts {
		return "", ErrInvalidLoginVerification
	}
	// The per-challenge cap resets when a sign-in issues a new challenge, so
	// the account-wide budget is what actually bounds guessing.
	spent, err := s.repo.SumAttemptCountSince(ctx, row.UserID, now.Add(-loginVerificationWindow))
	if err != nil {
		return "", fmt.Errorf("read login verification budget: %w", err)
	}
	if spent >= loginVerificationAttemptBudget {
		return "", ErrInvalidLoginVerification
	}
	if row.DeviceHash == "" || row.DeviceHash != deviceHash {
		_ = s.repo.RecordFailedAttempt(ctx, row.ID, now)
		return "", ErrInvalidLoginVerification
	}
	candidate := code
	if len(candidate) > 6 {
		candidate = ""
	}
	if !secutils.CompareRegistrationOTP(row.CodeSalt, candidate, row.CodeHash) {
		if err := s.repo.RecordFailedAttempt(ctx, row.ID, now); err != nil {
			return "", fmt.Errorf("record login verification attempt: %w", err)
		}
		return "", ErrInvalidLoginVerification
	}
	consumed, err := s.repo.ConsumeChallenge(ctx, row.ID, deviceHash, now)
	if err != nil {
		return "", fmt.Errorf("consume login verification challenge: %w", err)
	}
	if !consumed {
		return "", ErrInvalidLoginVerification
	}
	if err := s.repo.TrustDevice(ctx, row.UserID, deviceHash, now); err != nil {
		return "", fmt.Errorf("trust login device: %w", err)
	}
	logger.Info(ctx, "[login-verification] device trusted after code verification")
	return row.UserID, nil
}

func (s *loginVerificationService) mailConfigured(ctx context.Context) bool {
	if s.settings == nil {
		return false
	}
	if !s.settings.GetBool(ctx, "mail.enabled", "WEKNORA_MAIL_ENABLED", false) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(s.settings.GetString(
		ctx, "mail.transport", "WEKNORA_MAIL_TRANSPORT", "smtp",
	))) {
	case "smtp":
		return strings.TrimSpace(s.settings.GetString(ctx, "mail.smtp.host", "WEKNORA_SMTP_HOST", "")) != "" &&
			strings.TrimSpace(s.settings.GetString(ctx, "mail.smtp.from", "WEKNORA_SMTP_FROM", "")) != ""
	case "wecom":
		return strings.TrimSpace(s.settings.GetString(ctx, "mail.wecom.corp_id", "WEKNORA_WECOM_CORP_ID", "")) != "" &&
			strings.TrimSpace(s.settings.GetString(ctx, "mail.wecom.agent_secret", "WEKNORA_WECOM_AGENT_SECRET", "")) != ""
	default:
		return false
	}
}
