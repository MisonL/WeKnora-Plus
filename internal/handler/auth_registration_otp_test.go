package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type registrationOTPHandlerSettings struct {
	domainListSettings
	enabled bool
	err     error
}

func (s *registrationOTPHandlerSettings) GetBoolStrict(context.Context, string) (bool, error) {
	return s.enabled, s.err
}

func (s *registrationOTPHandlerSettings) GetBool(_ context.Context, key, _ string, def bool) bool {
	if key == service.RegistrationOTPSettingKey {
		return s.enabled
	}
	return def
}

type registrationOTPHandlerService struct {
	validCode    string
	challenge    string
	used         bool
	prepareCalls int
	prepareErr   error
	sent         chan string
}

func (s *registrationOTPHandlerService) PrepareRegistration(
	_ context.Context, _ string, candidate string,
) (string, error) {
	s.prepareCalls++
	if s.prepareErr != nil {
		return "", s.prepareErr
	}
	if s.used || candidate != s.validCode || s.validCode == "" {
		return "", service.ErrInvalidRegistrationOTP
	}
	s.used = true
	return s.challenge, nil
}

func (s *registrationOTPHandlerService) SendCode(_ context.Context, email, _ string) error {
	if s.sent != nil {
		s.sent <- email
	}
	return s.prepareErr
}

func (s *registrationOTPHandlerService) PurgeExpired(context.Context, time.Time) error { return nil }

type registrationOTPHandlerUserService struct {
	interfaces.UserService
	registered  []*types.RegisterRequest
	registerErr error
}

func (s *registrationOTPHandlerUserService) GetUserByEmail(context.Context, string) (*types.User, error) {
	return nil, nil
}

func (s *registrationOTPHandlerUserService) Register(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
	copy := *req
	s.registered = append(s.registered, &copy)
	if s.registerErr != nil {
		return nil, s.registerErr
	}
	user := &types.User{ID: "registered-user", Email: req.Email, Username: req.Username, IsActive: true}
	if req.RegistrationOTPRequired {
		verifiedAt := time.Now()
		user.EmailVerifiedAt = &verifiedAt
	}
	return user, nil
}

func (s *registrationOTPHandlerUserService) SetUserTenantID(context.Context, string, uint64) error {
	return nil
}

func (s *registrationOTPHandlerUserService) DeleteUser(context.Context, string) error { return nil }

func (s *registrationOTPHandlerUserService) GenerateTokens(context.Context, *types.User) (string, string, error) {
	return "access", "refresh", nil
}

func registrationOTPTestRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(errorCapture())
	router.POST("/auth/register", h.Register)
	router.POST("/auth/register-by-invite", h.RegisterByInvite)
	router.POST("/auth/registration-code", h.RegistrationCode)
	return router
}

func TestRegistrationOTPEnabledAndDisabledOnBothRegistrationPaths(t *testing.T) {
	for _, path := range []string{"/auth/register", "/auth/register-by-invite"} {
		t.Run(path, func(t *testing.T) {
			for _, enabled := range []bool{false, true} {
				t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
					users := &registrationOTPHandlerUserService{}
					otp := &registrationOTPHandlerService{validCode: "123456", challenge: "challenge-id"}
					settings := &registrationOTPHandlerSettings{enabled: enabled}
					verification := &fakeEmailVerificationService{required: true}
					mode := config.AuthRegistrationModeSelfServe
					if path == "/auth/register-by-invite" {
						mode = config.AuthRegistrationModeInviteRegister
					}
					h := NewAuthHandler(&config.Config{FrontendBaseURL: "https://app.example.com",
						Auth: &config.AuthConfig{RegistrationMode: mode}}, users, &invitedRegistrationTenantService{},
						settings, &invitedRegistrationInvitationService{}).
						WithEmailVerification(verification).WithRegistrationEmailOTP(otp)
					router := registrationOTPTestRouter(h)
					otpField := `,"otp":"123456"`
					if !enabled {
						otpField = ""
					}
					body := `{"username":"applicant","email":"applicant@example.com","password":"password123"` + otpField + `}`
					if path == "/auth/register-by-invite" {
						body = `{"token":"invite-token","username":"applicant","email":"applicant@example.com","password":"password123"` + otpField + `}`
					}
					response := postVerificationJSON(t, router, path, body)
					require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
					require.Len(t, users.registered, 1)
					if enabled {
						require.True(t, users.registered[0].RegistrationOTPRequired)
						require.Equal(t, "challenge-id", users.registered[0].RegistrationOTPChallengeID)
						require.True(t, users.registered[0].EmailAlreadyVerified)
						require.Equal(t, 1, otp.prepareCalls)
						require.Empty(t, verification.sent, "OTP-proven addresses skip click-through verification")
						replay := postVerificationJSON(t, router, path, body)
						require.Equal(t, http.StatusBadRequest, replay.Code, replay.Body.String())
						require.Contains(t, replay.Body.String(), registrationOTPInvalidMessage)
						require.Len(t, users.registered, 1, "a consumed code cannot create a second account")
					} else {
						require.Zero(t, otp.prepareCalls, "the omitted OTP field is ignored while the setting is disabled")
						require.False(t, users.registered[0].RegistrationOTPRequired)
						require.Empty(t, users.registered[0].RegistrationOTPChallengeID)
						require.False(t, users.registered[0].EmailAlreadyVerified)
						wrongCodeBody := `{"username":"applicant","email":"applicant@example.com","password":"password123","otp":"654321"}`
						if path == "/auth/register-by-invite" {
							wrongCodeBody = `{"token":"invite-token","username":"applicant","email":"applicant@example.com","password":"password123","otp":"654321"}`
						}
						response = postVerificationJSON(t, router, path, wrongCodeBody)
						require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
						require.Len(t, users.registered, 2)
						require.False(t, users.registered[1].RegistrationOTPRequired)
						require.Len(t, verification.sent, 2)
					}
				})
			}
		})
	}
}

func TestRegistrationOTPInvalidCodesHaveIdenticalResponsesOnBothPaths(t *testing.T) {
	candidates := []string{"", "1", "wrong", "expired", "consumed", "superseded"}
	for _, path := range []string{"/auth/register", "/auth/register-by-invite"} {
		t.Run(path, func(t *testing.T) {
			responses := make([]string, 0, len(candidates))
			for index, candidate := range candidates {
				users := &registrationOTPHandlerUserService{}
				otp := &registrationOTPHandlerService{validCode: "123456", challenge: "challenge-id"}
				settings := &registrationOTPHandlerSettings{enabled: true}
				mode := config.AuthRegistrationModeSelfServe
				if path == "/auth/register-by-invite" {
					mode = config.AuthRegistrationModeInviteRegister
				}
				h := NewAuthHandler(&config.Config{Auth: &config.AuthConfig{RegistrationMode: mode}}, users,
					&invitedRegistrationTenantService{}, settings, &invitedRegistrationInvitationService{}).
					WithRegistrationEmailOTP(otp)
				router := registrationOTPTestRouter(h)
				extra := `"otp":"` + candidate + `",`
				if candidate == "" {
					extra = ""
				}
				body := `{"username":"applicant","email":"applicant@example.com","password":"password123",` + extra + `"request_id":"` + string(rune('a'+index)) + `"}`
				if path == "/auth/register-by-invite" {
					body = `{"token":"invite-token","username":"applicant","email":"applicant@example.com","password":"password123",` + extra + `"request_id":"` + string(rune('a'+index)) + `"}`
				}
				response := postVerificationJSON(t, router, path, body)
				require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), registrationOTPInvalidMessage)
				require.Empty(t, users.registered)
				responses = append(responses, response.Body.String())
			}
			for _, response := range responses[1:] {
				require.Equal(t, responses[0], response)
			}
		})
	}
}

func TestRegistrationOTPStorageFailureIsGenericAndRegistrationCodeIsEnumerationSafe(t *testing.T) {
	users := &registrationOTPHandlerUserService{}
	settings := &registrationOTPHandlerSettings{enabled: true}
	otp := &registrationOTPHandlerService{prepareErr: errors.New("private storage detail"), sent: make(chan string, 4)}
	h := NewAuthHandler(&config.Config{Auth: &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe}},
		users, nil, settings, nil).WithRegistrationEmailOTP(otp)
	router := registrationOTPTestRouter(h)
	failed := postVerificationJSON(t, router, "/auth/register",
		`{"username":"applicant","email":"applicant@example.com","password":"password123","otp":"123456"}`)
	require.Equal(t, http.StatusInternalServerError, failed.Code)
	require.NotContains(t, failed.Body.String(), "private storage detail")
	require.Contains(t, failed.Body.String(), "Registration verification is unavailable")

	otp.prepareErr = nil
	otp.used = false
	otp.validCode = "123456"
	users.registerErr = errors.New("private user storage detail")
	failed = postVerificationJSON(t, router, "/auth/register",
		`{"username":"applicant","email":"applicant@example.com","password":"password123","otp":"123456"}`)
	require.Equal(t, http.StatusInternalServerError, failed.Code)
	require.NotContains(t, failed.Body.String(), "private user storage detail")
	require.Contains(t, failed.Body.String(), "Registration verification is unavailable")
	users.registerErr = nil

	invalid := postVerificationJSON(t, router, "/auth/registration-code", `{"email":"bad\r\n@example.com"}`)
	require.Equal(t, http.StatusBadRequest, invalid.Code)
	for _, email := range []string{"applicant@example.com", "existing@example.com", "outside@example.net", ""} {
		if email == "" {
			continue
		}
		response := postVerificationJSON(t, router, "/auth/registration-code", `{"email":"`+email+`"}`)
		require.Equal(t, http.StatusOK, response.Code)
		require.Contains(t, response.Body.String(), "If the address is eligible")
		select {
		case <-otp.sent:
		case <-time.After(2 * time.Second):
			t.Fatal("valid address request was not processed asynchronously")
		}
	}
}

func TestRegistrationCodeValidationAndBodyRemainStableAcrossServiceResults(t *testing.T) {
	settings := &registrationOTPHandlerSettings{enabled: true}
	serviceErrors := []error{nil, errors.New("existing address"), errors.New("outside allowlist"), errors.New("registration disabled"), errors.New("mail failure")}
	otp := &registrationOTPHandlerService{sent: make(chan string, len(serviceErrors))}
	h := NewAuthHandler(&config.Config{Auth: &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe}},
		&registrationOTPHandlerUserService{}, nil, settings, nil).WithRegistrationEmailOTP(otp)
	router := registrationOTPTestRouter(h)
	var firstBody string
	for index := range serviceErrors {
		otp.prepareErr = serviceErrors[index]
		response := postVerificationJSON(t, router, "/auth/registration-code", `{"email":"person`+string(rune('a'+index))+`@example.com"}`)
		require.Equal(t, http.StatusOK, response.Code)
		if index == 0 {
			firstBody = response.Body.String()
		} else {
			require.Equal(t, firstBody, response.Body.String())
		}
		select {
		case <-otp.sent:
		case <-time.After(2 * time.Second):
			t.Fatal("valid address request was not processed")
		}
	}
	for _, body := range []string{`{}`, `{"email":""}`, `{"email":"<bad>"}`, `{"email":"person\r\n@example.com"}`} {
		response := postVerificationJSON(t, router, "/auth/registration-code", body)
		require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
		require.NotContains(t, strings.ToLower(response.Body.String()), "exists")
	}
}
