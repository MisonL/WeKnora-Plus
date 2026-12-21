// Handler surface for email verification (todo 新-2): the two public
// endpoints, the login gate, and the send-on-registration hooks.
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

type fakeEmailVerificationService struct {
	required  bool
	sent      []*types.User
	sendBases []string
	sendErr   error
	verifyErr error
	resendCh  chan string
	resendErr error
}

func (f *fakeEmailVerificationService) Required(context.Context) bool { return f.required }

func (f *fakeEmailVerificationService) SendForUser(
	_ context.Context, user *types.User, baseURL string,
) error {
	f.sent = append(f.sent, user)
	f.sendBases = append(f.sendBases, baseURL)
	return f.sendErr
}

func (f *fakeEmailVerificationService) Verify(_ context.Context, _ string) error {
	return f.verifyErr
}

func (f *fakeEmailVerificationService) ResendForEmail(
	_ context.Context, email, _ string,
) error {
	if f.resendCh != nil {
		f.resendCh <- email
	}
	return f.resendErr
}

func postVerificationJSON(t *testing.T, r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func newVerificationTestRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/verify-email", h.VerifyEmail)
	r.POST("/auth/resend-verification", h.ResendVerification)
	return r
}

func TestVerifyEmailEndpoint(t *testing.T) {
	svc := &fakeEmailVerificationService{}
	h := &AuthHandler{verificationSvc: svc}
	r := newVerificationTestRouter(h)

	if w := postVerificationJSON(t, r, "/auth/verify-email", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing token must 400, got %d body=%s", w.Code, w.Body.String())
	}

	svc.verifyErr = service.ErrInvalidVerificationToken
	if w := postVerificationJSON(t, r, "/auth/verify-email", `{"token":"bad"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid token must 400, got %d body=%s", w.Code, w.Body.String())
	}

	svc.verifyErr = nil
	if w := postVerificationJSON(t, r, "/auth/verify-email", `{"token":"good"}`); w.Code != http.StatusOK {
		t.Fatalf("valid token must 200, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestVerifyEmailEndpointWithoutService(t *testing.T) {
	h := &AuthHandler{}
	w := postVerificationJSON(t, newVerificationTestRouter(h), "/auth/verify-email", `{"token":"x"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing service must 503, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestResendVerificationAlwaysAnswersAccepted(t *testing.T) {
	svc := &fakeEmailVerificationService{
		resendErr: context.DeadlineExceeded,
		resendCh:  make(chan string, 1),
	}
	h := &AuthHandler{verificationSvc: svc}
	r := newVerificationTestRouter(h)

	if w := postVerificationJSON(t, r, "/auth/resend-verification", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing email must 400, got %d", w.Code)
	}
	w := postVerificationJSON(t, r, "/auth/resend-verification", `{"email":"a@example.com"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("resend must answer 200 even on internal failure, got %d body=%s", w.Code, w.Body.String())
	}
	// The service call happens on a detached goroutine after the response.
	select {
	case got := <-svc.resendCh:
		if got != "a@example.com" {
			t.Fatalf("resend email=%q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resend service was never invoked")
	}
}

type loginUserSvcStub struct {
	interfaces.UserService
	resp *types.LoginResponse
	err  error
}

func (s *loginUserSvcStub) Login(context.Context, *types.LoginRequest) (*types.LoginResponse, error) {
	return s.resp, s.err
}

// The email gate revokes the pair it discards; the stub records nothing.
func (s *loginUserSvcStub) RevokeToken(context.Context, string) error { return nil }

func newLoginTestRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/login", h.Login)
	return r
}

func unverifiedLoginResponse() *types.LoginResponse {
	return &types.LoginResponse{
		Success: true,
		Message: "Login successful",
		User:    &types.User{ID: "u1", Email: "alice@example.com", IsActive: true},
		Token:   "access-token",
	}
}

func TestLoginBlocksUnverifiedUserWhenRequired(t *testing.T) {
	svc := &fakeEmailVerificationService{required: true}
	h := &AuthHandler{
		userService:     &loginUserSvcStub{resp: unverifiedLoginResponse()},
		verificationSvc: svc,
	}
	w := postVerificationJSON(t, newLoginTestRouter(h), "/auth/login",
		`{"email":"alice@example.com","password":"supersecret1"}`)

	if w.Code != http.StatusForbidden {
		t.Fatalf("unverified login must 403, got %d body=%s", w.Code, w.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["code"] != "email_not_verified" {
		t.Fatalf("body code=%v, want email_not_verified; body=%s", body["code"], w.Body.String())
	}
	if _, ok := body["token"]; ok {
		t.Fatalf("a blocked login must not leak a token: %s", w.Body.String())
	}
}

func TestLoginAllowsVerifiedOrUnrequiredUser(t *testing.T) {
	verifiedAt := time.Now()

	t.Run("requirement off", func(t *testing.T) {
		h := &AuthHandler{
			userService:     &loginUserSvcStub{resp: unverifiedLoginResponse()},
			verificationSvc: &fakeEmailVerificationService{required: false},
		}
		if w := postVerificationJSON(t, newLoginTestRouter(h), "/auth/login",
			`{"email":"alice@example.com","password":"supersecret1"}`); w.Code != http.StatusOK {
			t.Fatalf("login without the requirement must pass, got %d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("already verified", func(t *testing.T) {
		resp := unverifiedLoginResponse()
		resp.User.EmailVerifiedAt = &verifiedAt
		h := &AuthHandler{
			userService:     &loginUserSvcStub{resp: resp},
			verificationSvc: &fakeEmailVerificationService{required: true},
		}
		if w := postVerificationJSON(t, newLoginTestRouter(h), "/auth/login",
			`{"email":"alice@example.com","password":"supersecret1"}`); w.Code != http.StatusOK {
			t.Fatalf("verified login must pass, got %d body=%s", w.Code, w.Body.String())
		}
	})
}

func TestRegisterSendsVerificationAndFlagsResponse(t *testing.T) {
	svc := &fakeEmailVerificationService{required: true}
	us := &stubRegisterUserService{
		register: func(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
			return &types.User{ID: "u1", Email: req.Email}, nil
		},
	}
	h := NewAuthHandler(&config.Config{
		FrontendBaseURL: "https://app.example",
		Auth:            &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
	}, us, nil, &domainListSettings{}, nil).WithEmailVerification(svc)

	w := doRegister(t, newRegisterTestRouter(h), validRegisterBody())
	if w.Code != http.StatusCreated {
		t.Fatalf("register must pass, got %d body=%s", w.Code, w.Body.String())
	}
	if len(svc.sent) != 1 || svc.sent[0].ID != "u1" {
		t.Fatalf("registration must trigger one verification send, got %d", len(svc.sent))
	}
	if svc.sendBases[0] != "https://app.example" {
		t.Fatalf("send base=%q", svc.sendBases[0])
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["email_verification_required"] != true {
		t.Fatalf("response must flag pending verification, got %s", w.Body.String())
	}
}

func TestRegisterSendFailureDoesNotFailRegistration(t *testing.T) {
	svc := &fakeEmailVerificationService{
		required: true,
		sendErr:  context.DeadlineExceeded,
	}
	us := &stubRegisterUserService{
		register: func(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
			return &types.User{ID: "u1", Email: req.Email}, nil
		},
	}
	h := NewAuthHandler(&config.Config{
		FrontendBaseURL: "https://app.example",
		Auth:            &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
	}, us, nil, &domainListSettings{}, nil).WithEmailVerification(svc)

	w := doRegister(t, newRegisterTestRouter(h), validRegisterBody())
	if w.Code != http.StatusCreated {
		t.Fatalf("an undeliverable verification mail must not fail the registration, got %d body=%s",
			w.Code, w.Body.String())
	}
}

func TestRegisterByInviteDefersSessionWhenVerificationRequired(t *testing.T) {
	svc := &fakeEmailVerificationService{required: true}
	users := &invitedRegistrationUserService{}
	h := &AuthHandler{
		configInfo: &config.Config{
			// A correctly configured deployment: the link can be built, so
			// the flow proceeds to the deferred-session answer.
			FrontendBaseURL: "https://app.example",
			Auth:            &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
		},
		userService:     users,
		tenantService:   &invitedRegistrationTenantService{},
		invitationSvc:   &invitedRegistrationInvitationService{},
		verificationSvc: svc,
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/register-by-invite", h.RegisterByInvite)

	body := []byte(`{"token":"invite-token","email":"alice@example.com","username":"alice","password":"supersecret1"}`)
	req := httptest.NewRequest(http.MethodPost, "/auth/register-by-invite", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if users.tokenGenerations != 0 {
		t.Fatalf("no session may be issued before the email is verified")
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if resp["email_verification_required"] != true {
		t.Fatalf("response must flag pending verification: %s", w.Body.String())
	}
	if _, ok := resp["token"]; ok {
		t.Fatalf("response must not carry a token: %s", w.Body.String())
	}
	if len(svc.sent) != 1 {
		t.Fatalf("invite registration must trigger one verification send, got %d", len(svc.sent))
	}
}

// With the gate on and no absolute frontend base URL the mailed link cannot
// be built; registration must refuse instead of creating an account that can
// never be verified.
func TestRegisterRefusesWhenVerificationLinkCannotBeBuilt(t *testing.T) {
	svc := &fakeEmailVerificationService{required: true}
	registerCalled := false
	us := &stubRegisterUserService{
		register: func(_ context.Context, req *types.RegisterRequest) (*types.User, error) {
			registerCalled = true
			return &types.User{ID: "u1", Email: req.Email}, nil
		},
	}
	h := NewAuthHandler(&config.Config{
		FrontendBaseURL: "not-absolute",
		Auth:            &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
	}, us, nil, &domainListSettings{}, nil).WithEmailVerification(svc)

	w := doRegister(t, newRegisterTestRouter(h), validRegisterBody())
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("registration must fail with 503, got %d body=%s", w.Code, w.Body.String())
	}
	if registerCalled {
		t.Fatal("no account may be created when the verification link cannot be built")
	}
}
