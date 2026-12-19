package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func TestRegistrationOTPBootstrapCredentialsOnBothPaths(t *testing.T) {
	for _, path := range []string{"/auth/register", "/auth/register-by-invite"} {
		for _, tc := range []struct {
			name          string
			email         string
			token         string
			existingAdmin bool
			want          int
		}{
			{"valid bootstrap", "admin@example.com", "bootstrap-secret", false, http.StatusCreated},
			{"wrong token", "admin@example.com", "wrong-secret", false, http.StatusBadRequest},
			{"absent token", "admin@example.com", "", false, http.StatusBadRequest},
			{"other address", "applicant@example.com", "bootstrap-secret", false, http.StatusBadRequest},
			{"existing admin", "admin@example.com", "bootstrap-secret", true, http.StatusBadRequest},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				t.Setenv(service.BootstrapSystemAdminEmailEnv, "  Admin@Example.com ")
				t.Setenv(service.BootstrapSystemAdminTokenEnv, "bootstrap-secret")
				db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: gormlogger.Discard})
				require.NoError(t, err)
				sqlDB, err := db.DB()
				require.NoError(t, err)
				sqlDB.SetMaxOpenConns(1)
				t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
				require.NoError(t, db.AutoMigrate(&types.User{}, &types.AuthToken{}))
				if tc.existingAdmin {
					require.NoError(t, db.Create(&types.User{ID: "existing-admin", Username: "existing-admin",
						Email: "existing-admin@example.com", IsActive: true, IsSystemAdmin: true}).Error)
				}
				cfg := &config.Config{Auth: &config.AuthConfig{
					RegistrationMode:  config.AuthRegistrationModeSelfServe,
					DefaultTenantMode: config.AuthDefaultTenantModeTenantless,
				}}
				settings := &registrationOTPHandlerSettings{enabled: true}
				otp := &registrationOTPHandlerService{validCode: "123456", challenge: "challenge-id"}
				// Use the production user service and repository so the bootstrap
				// decision validates the configured secret and existing admins.
				users := service.NewUserService(cfg, repository.NewUserRepository(db),
					repository.NewAuthTokenRepository(db), &invitedRegistrationTenantService{}, nil, settings)
				h := NewAuthHandler(cfg, users, &invitedRegistrationTenantService{}, settings,
					&invitedRegistrationInvitationService{}).WithRegistrationEmailOTP(otp)
				body := map[string]string{
					"username": "applicant", "email": tc.email, "password": "password123", "token": "invite-token",
				}
				if tc.token != "" {
					body["bootstrap_token"] = tc.token
				}
				encoded, err := json.Marshal(body)
				require.NoError(t, err)
				response := postVerificationJSON(t, registrationOTPTestRouter(h), path, string(encoded))
				require.Equal(t, tc.want, response.Code, response.Body.String())
				var persisted []types.User
				require.NoError(t, db.Where("email = ?", tc.email).Find(&persisted).Error)
				if tc.want == http.StatusCreated {
					require.Zero(t, otp.prepareCalls, "validated first-admin bootstrap bypasses the OTP gate")
					require.Len(t, persisted, 1)
					require.True(t, persisted[0].IsSystemAdmin)
					require.Nil(t, persisted[0].EmailVerifiedAt, "bootstrap alone does not prove mailbox ownership")
				} else {
					require.Equal(t, 1, otp.prepareCalls, "unvalidated bootstrap must use the normal OTP gate")
					require.Contains(t, response.Body.String(), registrationOTPInvalidMessage)
					require.Empty(t, persisted)
				}
			})
		}
	}
}

type registrationOTPInvitationService struct {
	invitedRegistrationInvitationService
	lookupCalls int
}

func (s *registrationOTPInvitationService) LookupByToken(ctx context.Context, token string) (*types.TenantInvitation, error) {
	s.lookupCalls++
	return s.invitedRegistrationInvitationService.LookupByToken(ctx, token)
}

func TestRegisterByInviteChecksOTPBeforeInvitationState(t *testing.T) {
	var invalidBody string
	for _, tokenState := range []string{"valid", "unknown", "revoked"} {
		for _, code := range []string{"123456", "654321", ""} {
			t.Run(tokenState+"/"+code, func(t *testing.T) {
				users := &registrationOTPHandlerUserService{}
				otp := &registrationOTPHandlerService{validCode: "123456", challenge: "challenge-id"}
				invites := &registrationOTPInvitationService{}
				if tokenState != "valid" {
					invites.lookupErr = errors.New("invitation unavailable")
				}
				h := NewAuthHandler(&config.Config{Auth: &config.AuthConfig{
					RegistrationMode: config.AuthRegistrationModeInviteRegister,
				}}, users, &invitedRegistrationTenantService{}, &registrationOTPHandlerSettings{enabled: true},
					invites).WithRegistrationEmailOTP(otp)
				body, err := json.Marshal(map[string]string{
					"token": tokenState + "-invite", "otp": code,
					"username": "applicant", "email": "applicant@example.com", "password": "password123",
				})
				require.NoError(t, err)
				response := postVerificationJSON(t, registrationOTPTestRouter(h), "/auth/register-by-invite", string(body))
				switch {
				case code != "123456":
					require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
					require.Contains(t, response.Body.String(), registrationOTPInvalidMessage)
					require.Zero(t, invites.lookupCalls, "bad OTP must not reveal invitation state")
					if invalidBody == "" {
						invalidBody = response.Body.String()
					} else {
						require.Equal(t, invalidBody, response.Body.String())
					}
					require.Empty(t, users.registered)
				case tokenState != "valid":
					require.Equal(t, http.StatusGone, response.Code, response.Body.String())
					require.Equal(t, 1, invites.lookupCalls)
					require.Empty(t, users.registered)
				default:
					require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
					require.Equal(t, 1, invites.lookupCalls)
					require.Len(t, users.registered, 1)
				}
				require.Equal(t, 1, otp.prepareCalls)
			})
		}
	}
}
