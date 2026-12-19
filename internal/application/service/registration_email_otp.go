package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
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
	RegistrationOTPSettingKey = "auth.registration_otp"
	registrationOTPExpiry     = 10 * time.Minute
)

var ErrRegistrationOTPUnavailable = errors.New("registration email OTP is unavailable")

// RegistrationOTPEnabled keeps compatibility with callers that supply the
// original settings interface, while the production resolver surfaces storage
// and decoding failures for this gate.
func RegistrationOTPEnabled(ctx context.Context, settings interfaces.SystemSettingService) (bool, error) {
	if settings == nil {
		return false, nil
	}
	if strict, ok := settings.(interface {
		GetBoolStrict(context.Context, string) (bool, error)
	}); ok {
		return strict.GetBoolStrict(ctx, RegistrationOTPSettingKey)
	}
	return settings.GetBool(ctx, RegistrationOTPSettingKey, "", false), nil
}

type registrationOTPService struct {
	repo     interfaces.RegistrationEmailOTPRepository
	users    interfaces.UserService
	mailSvc  interfaces.MailService
	settings interfaces.SystemSettingService
	config   *config.Config

	now func() time.Time
}

// NewRegistrationEmailOTPService constructs the registration-code service.
// Address limits live in the same database transaction as challenge issuance.
func NewRegistrationEmailOTPService(
	repo interfaces.RegistrationEmailOTPRepository,
	users interfaces.UserService,
	mailSvc interfaces.MailService,
	settings interfaces.SystemSettingService,
	cfg *config.Config,
) interfaces.RegistrationEmailOTPService {
	svc := &registrationOTPService{
		repo: repo, users: users, mailSvc: mailSvc, settings: settings, config: cfg,
		now: time.Now,
	}
	return svc
}

func (s *registrationOTPService) SendCode(ctx context.Context, email, locale string) error {
	if s.repo == nil || s.users == nil || s.settings == nil || s.mailSvc == nil {
		logger.Warn(ctx, "[registration-otp] skipped: service dependency unavailable")
		return ErrRegistrationOTPUnavailable
	}
	enabled, err := RegistrationOTPEnabled(ctx, s.settings)
	if err != nil {
		logger.Warn(ctx, "[registration-otp] skipped: setting lookup failed")
		return ErrRegistrationOTPUnavailable
	}
	if !enabled {
		logger.Infof(ctx, "[registration-otp] skipped: setting is disabled")
		return nil
	}
	if !s.mailConfigured(ctx) {
		logger.Infof(ctx, "[registration-otp] skipped: outbound mail is disabled or unconfigured")
		return nil
	}
	if mode := s.registrationMode(ctx); mode != config.AuthRegistrationModeSelfServe &&
		mode != config.AuthRegistrationModeInviteRegister {
		logger.Infof(ctx, "[registration-otp] skipped: registration is disabled")
		return nil
	}
	if !registrationEmailDomainAllowed(email, s.settings.GetStringList(
		ctx, "auth.allowed_email_domains", "AUTH_ALLOWED_EMAIL_DOMAINS", nil,
	)) {
		logger.Infof(ctx, "[registration-otp] skipped: address is outside the registration allowlist")
		return nil
	}
	user, err := s.users.GetUserByEmail(ctx, email)
	if err != nil && !errors.Is(err, repository.ErrUserNotFound) {
		logger.Warn(ctx, "[registration-otp] skipped: address lookup failed")
		return nil
	}
	if err == nil && user != nil {
		logger.Infof(ctx, "[registration-otp] skipped: address already has an account")
		return nil
	}

	addressHash := secutils.HashRegistrationOTPAddress(email)
	code, salt, err := newRegistrationOTPCode()
	if err != nil {
		logger.Warn(ctx, "[registration-otp] skipped: code generation failed")
		return err
	}
	previous, err := s.repo.GetByAddressHash(ctx, addressHash)
	if err != nil && !errors.Is(err, repository.ErrRegistrationEmailOTPNotFound) {
		logger.Warn(ctx, "[registration-otp] skipped: challenge lookup failed")
		return ErrRegistrationOTPUnavailable
	}
	for previous != nil && secutils.CompareRegistrationOTP(previous.CodeSalt, code, previous.CodeHash) {
		code, salt, err = newRegistrationOTPCode()
		if err != nil {
			return ErrRegistrationOTPUnavailable
		}
	}

	now := s.now()
	row := &types.RegistrationEmailOTP{
		ID: uuid.NewString(), AddressHash: addressHash, CodeSalt: salt,
		CodeHash:  secutils.HashRegistrationOTPCode(salt, code),
		ExpiresAt: now.Add(registrationOTPExpiry), CreatedAt: now,
	}
	allowed, err := s.repo.IssueForAddress(ctx, row)
	if err != nil {
		logger.Warn(ctx, "[registration-otp] skipped: challenge could not be stored")
		return err
	}
	if !allowed {
		logger.Info(ctx, "[registration-otp] skipped: per-address send cap")
		return nil
	}
	if err := s.repo.DeleteExpired(ctx, now); err != nil {
		logger.Warn(ctx, "[registration-otp] expired challenge cleanup failed")
	}

	if strings.TrimSpace(locale) == "" {
		locale = s.settings.GetString(ctx, "mail.locale", "WEKNORA_MAIL_LOCALE", "zh")
	}
	message := interfaces.MailMessage{
		To: email, Template: mailer.TemplateRegistrationOTP, Locale: locale,
		Vars: map[string]string{"Code": code, "ExpiresMinutes": "10"}, SealVars: true,
	}
	if err := s.mailSvc.EnqueueAsync(ctx, message); err != nil {
		_ = s.repo.RetireIfActive(ctx, row.ID, now)
		logger.Warn(ctx, "[registration-otp] skipped: mail could not be queued")
		return err
	}
	logger.Info(ctx, "[registration-otp] code issued")
	return nil
}

func (s *registrationOTPService) PrepareRegistration(
	ctx context.Context, email, code string,
) (string, error) {
	if s.repo == nil {
		return "", ErrRegistrationOTPUnavailable
	}
	addressHash := secutils.HashRegistrationOTPAddress(email)
	row, err := s.repo.GetByAddressHash(ctx, addressHash)
	if errors.Is(err, repository.ErrRegistrationEmailOTPNotFound) {
		return "", ErrInvalidRegistrationOTP
	}
	if err != nil {
		return "", fmt.Errorf("load registration email OTP: %w", err)
	}
	now := s.now()
	if row.ConsumedAt != nil || !now.Before(row.ExpiresAt) || row.AttemptCount >= types.RegistrationEmailOTPMaxAttempts {
		return "", ErrInvalidRegistrationOTP
	}
	candidate := code
	if len(candidate) > 6 {
		candidate = ""
	}
	if !secutils.CompareRegistrationOTP(row.CodeSalt, candidate, row.CodeHash) {
		if err := s.repo.RecordFailedAttempt(ctx, row.ID, now); err != nil {
			return "", fmt.Errorf("record registration email OTP attempt: %w", err)
		}
		return "", ErrInvalidRegistrationOTP
	}
	return row.ID, nil
}

func (s *registrationOTPService) PurgeExpired(ctx context.Context, before time.Time) error {
	if s.repo == nil {
		return ErrRegistrationOTPUnavailable
	}
	return s.repo.DeleteExpired(ctx, before)
}

func (s *registrationOTPService) mailConfigured(ctx context.Context) bool {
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

func (s *registrationOTPService) registrationMode(ctx context.Context) string {
	mode := config.AuthRegistrationModeSelfServe
	if s.config != nil && s.config.Auth != nil && strings.TrimSpace(s.config.Auth.RegistrationMode) != "" {
		mode = strings.TrimSpace(s.config.Auth.RegistrationMode)
	}
	return s.settings.GetString(ctx, "auth.registration_mode", "", mode)
}

func newRegistrationOTPCode() (string, string, error) {
	number, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", "", err
	}
	return fmt.Sprintf("%06d", number.Int64()), hex.EncodeToString(salt), nil
}

func registrationEmailDomainAllowed(email string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return false
	}
	domain := strings.ToLower(strings.TrimSpace(email[at+1:]))
	for _, entry := range allowed {
		entry = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(entry)), "@")
		if entry != "" && domain == entry {
			return true
		}
	}
	return false
}
