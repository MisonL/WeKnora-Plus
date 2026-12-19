package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

type registrationOTPSettings struct {
	verificationSettingsStub
	domains []string
}

func (s *registrationOTPSettings) GetStringList(_ context.Context, key, _ string, def []string) []string {
	if key == "auth.allowed_email_domains" {
		return s.domains
	}
	return def
}

func activeRegistrationOTPSettings() *registrationOTPSettings {
	return &registrationOTPSettings{verificationSettingsStub: verificationSettingsStub{
		bools:   map[string]bool{RegistrationOTPSettingKey: true, "mail.enabled": true},
		strings: map[string]string{"mail.smtp.host": "smtp.example.com", "mail.smtp.from": "accounts@example.com"},
	}}
}

func registrationOTPDatabase(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared&_busy_timeout=5000"),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.RegistrationEmailOTP{}, &types.User{}))
	return db
}

func registrationOTPFixture(t *testing.T) (*registrationOTPService, *gorm.DB, *verificationMailStub, *registrationOTPSettings) {
	t.Helper()
	db := registrationOTPDatabase(t)
	mail := &verificationMailStub{}
	settings := activeRegistrationOTPSettings()
	svc := NewRegistrationEmailOTPService(repository.NewRegistrationEmailOTPRepository(db),
		&verificationUserSvcStub{err: repository.ErrUserNotFound}, mail, settings, &config.Config{}).(*registrationOTPService)
	return svc, db, mail, settings
}

func TestRegistrationOTPSaltedStorageLogsAndSupersession(t *testing.T) {
	svc, db, mail, _ := registrationOTPFixture(t)
	var output bytes.Buffer
	log := logrus.New()
	log.SetOutput(&output)
	ctx := context.WithValue(context.Background(), types.LoggerContextKey, logrus.NewEntry(log))
	now := time.Now()
	svc.now = func() time.Time { return now }
	email := "applicant@example.com"
	require.NoError(t, svc.SendCode(ctx, email, "ja-JP"))
	require.Len(t, mail.messages, 1)
	message := mail.messages[0]
	code := message.Vars["Code"]
	require.Regexp(t, `^[0-9]{6}$`, code)
	require.True(t, message.SealVars, "OTP queue variables must use the sealed mail envelope")
	require.Equal(t, "ja-JP", message.Locale)
	row, err := svc.repo.GetByAddressHash(ctx, secutils.HashRegistrationOTPAddress(email))
	require.NoError(t, err)
	require.Len(t, row.CodeSalt, 32)
	require.Len(t, row.CodeHash, 64)
	require.NotEqual(t, code, row.CodeHash)
	require.True(t, secutils.CompareRegistrationOTP(row.CodeSalt, code, row.CodeHash))
	require.WithinDuration(t, now.Add(10*time.Minute), row.ExpiresAt, time.Millisecond)
	persisted, err := db.DB()
	require.NoError(t, err)
	var hash, salt, address string
	require.NoError(t, persisted.QueryRow("SELECT code_hash, code_salt, address_hash FROM registration_email_otps").Scan(&hash, &salt, &address))
	require.NotEqual(t, code, hash)
	require.NotEqual(t, email, address)
	require.NotContains(t, output.String(), code)
	require.NotContains(t, output.String(), email)
	id, err := svc.PrepareRegistration(ctx, email, code)
	require.NoError(t, err)
	require.Equal(t, row.ID, id)

	now = now.Add(time.Minute)
	require.NoError(t, svc.SendCode(ctx, email, "en-US"))
	require.Len(t, mail.messages, 2)
	second, err := svc.repo.GetByAddressHash(ctx, address)
	require.NoError(t, err)
	require.NotEqual(t, row.ID, second.ID)
	require.NotEqual(t, row.CodeSalt, second.CodeSalt)
	require.NotEqual(t, row.CodeHash, second.CodeHash)
	// The saved challenge ID is fenced out even if a client prepared it
	// immediately before the resend.
	var oldRows int64
	require.NoError(t, db.Model(&types.RegistrationEmailOTP{}).Where("id = ?", id).Count(&oldRows).Error)
	require.Zero(t, oldRows)
	require.NotEqual(t, code, mail.messages[1].Vars["Code"])
	_, err = svc.PrepareRegistration(ctx, email, code)
	require.ErrorIs(t, err, ErrInvalidRegistrationOTP)
	_, err = svc.PrepareRegistration(ctx, email, mail.messages[1].Vars["Code"])
	require.NoError(t, err)
}

func TestRegistrationOTPAttemptBudgetExpiryConsumptionAndPurge(t *testing.T) {
	svc, db, mail, _ := registrationOTPFixture(t)
	ctx := context.Background()
	now := time.Now()
	svc.now = func() time.Time { return now }
	email := "attempts@example.com"
	require.NoError(t, svc.SendCode(ctx, email, "en-US"))
	code := mail.messages[0].Vars["Code"]
	for i, candidate := range []string{"", "1", "abcdef", "1234567", "wrong"} {
		_, err := svc.PrepareRegistration(ctx, email, candidate)
		require.ErrorIs(t, err, ErrInvalidRegistrationOTP)
		row, err := svc.repo.GetByAddressHash(ctx, secutils.HashRegistrationOTPAddress(email))
		require.NoError(t, err)
		require.Equal(t, i+1, row.AttemptCount)
	}
	_, err := svc.PrepareRegistration(ctx, email, code)
	require.ErrorIs(t, err, ErrInvalidRegistrationOTP)
	row, err := svc.repo.GetByAddressHash(ctx, secutils.HashRegistrationOTPAddress(email))
	require.NoError(t, err)
	require.NotNil(t, row.ConsumedAt)
	now = now.Add(time.Minute)
	require.NoError(t, svc.SendCode(ctx, email, "en-US"))
	now = now.Add(10 * time.Minute)
	_, err = svc.PrepareRegistration(ctx, email, mail.messages[1].Vars["Code"])
	require.ErrorIs(t, err, ErrInvalidRegistrationOTP)
	require.NoError(t, svc.PurgeExpired(ctx, now.Add(time.Hour)))
	var count int64
	require.NoError(t, db.Model(&types.RegistrationEmailOTP{}).Count(&count).Error)
	require.Zero(t, count)
}

func TestRegistrationOTPSendCooldownAndRollingHour(t *testing.T) {
	svc, _, mail, _ := registrationOTPFixture(t)
	now := time.Now()
	svc.now = func() time.Time { return now }
	ctx := context.Background()
	email := "capped@example.com"
	require.NoError(t, svc.SendCode(ctx, email, ""))
	require.NoError(t, svc.SendCode(ctx, strings.ToUpper(email), ""))
	require.Len(t, mail.messages, 1)
	now = now.Add(59 * time.Second)
	require.NoError(t, svc.SendCode(ctx, email, ""))
	require.Len(t, mail.messages, 1)
	now = now.Add(time.Second)
	for i := 1; i < 5; i++ {
		require.NoError(t, svc.SendCode(ctx, email, ""))
		require.Len(t, mail.messages, i+1)
		now = now.Add(time.Minute)
	}
	require.NoError(t, svc.SendCode(ctx, email, ""))
	require.Len(t, mail.messages, 5)
	now = now.Add(55 * time.Minute)
	require.NoError(t, svc.SendCode(ctx, email, ""))
	require.Len(t, mail.messages, 6, "the oldest send leaves the rolling window at one hour")
}

func TestRegistrationOTPAddressCapsSurviveServiceRecreation(t *testing.T) {
	svc, _, mail, _ := registrationOTPFixture(t)
	other := NewRegistrationEmailOTPService(svc.repo, svc.users, mail, svc.settings, svc.config).(*registrationOTPService)
	now := time.Now()
	svc.now = func() time.Time { return now }
	other.now = svc.now
	for i := 0; i < 5; i++ {
		require.NoError(t, svc.SendCode(context.Background(), "shared@example.com", ""))
		require.NoError(t, other.SendCode(context.Background(), "SHARED@example.com", ""))
		require.Len(t, mail.messages, i+1)
		now = now.Add(time.Minute)
	}
	require.NoError(t, other.SendCode(context.Background(), "shared@example.com", ""))
	require.Len(t, mail.messages, 5)
}

func TestRegistrationOTPSendSkipReasonsAndMailFailure(t *testing.T) {
	cases := []struct {
		name, reason string
		change       func(*registrationOTPService, *registrationOTPSettings, *verificationMailStub)
	}{
		{"setting disabled", "setting is disabled", func(_ *registrationOTPService, s *registrationOTPSettings, _ *verificationMailStub) {
			s.bools[RegistrationOTPSettingKey] = false
		}},
		{"mail disabled", "outbound mail", func(_ *registrationOTPService, s *registrationOTPSettings, _ *verificationMailStub) {
			s.bools["mail.enabled"] = false
		}},
		{"mail missing", "outbound mail", func(_ *registrationOTPService, s *registrationOTPSettings, _ *verificationMailStub) {
			delete(s.strings, "mail.smtp.host")
		}},
		{"existing account", "already has an account", func(s *registrationOTPService, _ *registrationOTPSettings, _ *verificationMailStub) {
			s.users = &verificationUserSvcStub{user: &types.User{ID: "existing"}}
		}},
		{"domain rejected", "outside the registration allowlist", func(_ *registrationOTPService, s *registrationOTPSettings, _ *verificationMailStub) {
			s.domains = []string{"allowed.example.com"}
		}},
		{"registration disabled", "registration is disabled", func(_ *registrationOTPService, s *registrationOTPSettings, _ *verificationMailStub) {
			s.strings["auth.registration_mode"] = config.AuthRegistrationModeInviteOnly
		}},
		{"lookup failure", "address lookup failed", func(s *registrationOTPService, _ *registrationOTPSettings, _ *verificationMailStub) {
			s.users = &verificationUserSvcStub{err: errors.New("private detail")}
		}},
		{"mail failure", "mail could not be queued", func(_ *registrationOTPService, _ *registrationOTPSettings, m *verificationMailStub) {
			m.err = errors.New("private detail")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, mail, settings := registrationOTPFixture(t)
			tc.change(svc, settings, mail)
			var output bytes.Buffer
			log := logrus.New()
			log.SetOutput(&output)
			ctx := context.WithValue(context.Background(), types.LoggerContextKey, logrus.NewEntry(log))
			err := svc.SendCode(ctx, "skipped@example.com", "en-US")
			require.Contains(t, output.String(), tc.reason)
			require.NotContains(t, output.String(), "private detail")
			if tc.name == "mail failure" {
				require.Error(t, err)
				require.Len(t, mail.messages, 1)
				code := mail.messages[0].Vars["Code"]
				require.NotContains(t, output.String(), code)
				_, err = svc.PrepareRegistration(ctx, "skipped@example.com", code)
				require.ErrorIs(t, err, ErrInvalidRegistrationOTP)
			} else {
				require.NoError(t, err)
				require.Empty(t, mail.messages)
			}
		})
	}
}

func TestRegistrationOTPStorageFailureRejectsProof(t *testing.T) {
	svc, db, _, _ := registrationOTPFixture(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	_, err = svc.PrepareRegistration(context.Background(), "storage@example.com", "123456")
	require.Error(t, err)
	require.False(t, errors.Is(err, ErrInvalidRegistrationOTP), "storage errors must be distinguishable internally")
	require.Error(t, svc.SendCode(context.Background(), "storage@example.com", "en-US"))
}

func TestRegistrationOTPRegisterMarksVerifiedAndUnrelatedProvisioning(t *testing.T) {
	svc, db, mail, settings := registrationOTPFixture(t)
	users := NewUserService(&config.Config{}, repository.NewUserRepository(db), nil, nil, nil, settings)
	ctx := context.Background()
	require.NoError(t, svc.SendCode(ctx, "verified@example.com", "en-US"))
	id, err := svc.PrepareRegistration(ctx, "verified@example.com", mail.messages[0].Vars["Code"])
	require.NoError(t, err)
	user, err := users.Register(ctx, &types.RegisterRequest{Username: "verified", Email: "verified@example.com", Password: "password123",
		TenantProvisioning: types.TenantProvisioningTenantless, RegistrationOTPRequired: true, RegistrationOTPChallengeID: id})
	require.NoError(t, err)
	require.NotNil(t, user.EmailVerifiedAt)
	row, err := svc.repo.GetByAddressHash(ctx, secutils.HashRegistrationOTPAddress(user.Email))
	require.NoError(t, err)
	require.NotNil(t, row.ConsumedAt)
	var userCount int64
	require.NoError(t, db.Model(&types.User{}).Where("email = ?", user.Email).Count(&userCount).Error)
	require.EqualValues(t, 1, userCount)
	for i, verified := range []bool{false, true} {
		user, err = users.Register(ctx, &types.RegisterRequest{Username: fmt.Sprintf("internal%d", i), Email: fmt.Sprintf("internal%d@example.com", i),
			Password: "password123", TenantProvisioning: types.TenantProvisioningTenantless, EmailAlreadyVerified: verified})
		require.NoError(t, err)
		require.Equal(t, verified, user.EmailVerifiedAt != nil, "internal provisioning follows its existing verification context")
	}

	password := "AdminPass9"
	adminUser, generatedPassword, err := users.AdminCreateUser(ctx, &types.AdminCreateUserRequest{
		Username: "admin-created", Email: "admin-created@example.com", Password: &password,
	}, types.TenantProvisioningTenantless)
	require.NoError(t, err)
	require.Empty(t, generatedPassword)
	require.NotNil(t, adminUser.EmailVerifiedAt, "admin-created accounts stay verified without an OTP")
	var challengeCount int64
	require.NoError(t, db.Model(&types.RegistrationEmailOTP{}).Count(&challengeCount).Error)
	require.EqualValues(t, 1, challengeCount, "admin account creation must not create or consume a registration OTP")
}

type registrationOTPResetSettings struct {
	interfaces.SystemSettingService
}

func (*registrationOTPResetSettings) GetBool(_ context.Context, key, _ string, def bool) bool {
	if key == "mail.enabled" || key == RegistrationOTPSettingKey {
		return true
	}
	return def
}

func (*registrationOTPResetSettings) GetString(_ context.Context, _ string, _ string, def string) string {
	return def
}

func TestRegistrationOTPSettingDoesNotGatePasswordReset(t *testing.T) {
	ctx := context.Background()
	settings := &registrationOTPResetSettings{}
	repo := newFakeResetRepo()
	users := &fakeResetUserSvc{
		user: &types.User{ID: "reset-user", Email: "reset@example.com"}, lookupOk: true,
	}
	mail := &fakeResetMailSvc{}
	resetService := NewPasswordResetService(repo, users, mail, settings, nil)
	require.NoError(t, resetService.RequestReset(ctx, "reset@example.com", "https://example.com"))
	require.Len(t, mail.msgs, 1)
	token := strings.TrimPrefix(mail.msgs[0].Vars["ResetURL"], "https://example.com/reset-password?token=")
	require.NotEmpty(t, token)
	require.NoError(t, resetService.ResetPassword(ctx, token, "NewSecure9"))
	require.Equal(t, []string{"reset-user"}, users.resets)
}
