package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type deviceGateStub struct {
	challengeID string
	required    bool
	prepareErr  error
	verifyUID   string
	verifyErr   error

	prepareCalls []string
	verifyCalls  []string
}

func (g *deviceGateStub) PrepareChallenge(
	_ context.Context, userID, _ string, deviceHash string,
) (string, bool, error) {
	g.prepareCalls = append(g.prepareCalls, userID+":"+deviceHash)
	return g.challengeID, g.required, g.prepareErr
}

func (g *deviceGateStub) VerifyChallenge(
	_ context.Context, challengeID, code, deviceHash string,
) (string, error) {
	g.verifyCalls = append(g.verifyCalls, challengeID+":"+code+":"+deviceHash)
	return g.verifyUID, g.verifyErr
}

type deviceLoginUserService struct {
	interfaces.UserService

	loginResp      *types.LoginResponse
	verifiedResp   *types.LoginResponse
	verifiedCalls  []string
	verifiedTakeup []bool
	revokedTokens  []string
}

func (s *deviceLoginUserService) Login(
	_ context.Context, _ *types.LoginRequest,
) (*types.LoginResponse, error) {
	return s.loginResp, nil
}

func (s *deviceLoginUserService) LoginVerified(
	ctx context.Context, userID string,
) (*types.LoginResponse, error) {
	s.verifiedCalls = append(s.verifiedCalls, userID)
	s.verifiedTakeup = append(s.verifiedTakeup, types.SessionTakeoverFromContext(ctx))
	return s.verifiedResp, nil
}

func (s *deviceLoginUserService) RevokeToken(_ context.Context, token string) error {
	s.revokedTokens = append(s.revokedTokens, token)
	return nil
}

func newDeviceLoginRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/login", h.Login)
	r.POST("/auth/login/verify", h.VerifyLoginDevice)
	return r
}

func deviceLoginResponse() *types.LoginResponse {
	return &types.LoginResponse{
		Success: true,
		User: &types.User{
			ID:       "user-1",
			Email:    "a@example.com",
			IsActive: true,
			TenantID: 7,
			Username: "tester",
		},
		Token:        "access-token",
		RefreshToken: "refresh-token",
	}
}

func postDeviceJSON(r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestLoginRequiresDeviceVerificationWithoutSession(t *testing.T) {
	gate := &deviceGateStub{challengeID: "challenge-1", required: true}
	users := &deviceLoginUserService{loginResp: deviceLoginResponse()}
	h := &AuthHandler{userService: users, loginVerification: gate}
	r := newDeviceLoginRouter(h)

	rec := postDeviceJSON(r, "/auth/login", `{"email":"a@example.com","password":"secret"}`)

	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, true, body["device_verification_required"])
	assert.Equal(t, "challenge-1", body["challenge_id"])
	assert.NotContains(t, body, "token", "no session token may leak before verification")

	cookies := rec.Result().Cookies()
	var deviceCookie *http.Cookie
	for _, c := range cookies {
		assert.NotEqual(t, sessioncookie.AccessCookieName, c.Name, "the login must not set a session cookie")
		if c.Name == loginDeviceCookieName {
			deviceCookie = c
		}
	}
	require.NotNil(t, deviceCookie, "the login response hands the device its cookie")
	assert.Len(t, deviceCookie.Value, 64)
	assert.True(t, deviceCookie.HttpOnly)
	assert.ElementsMatch(t, []string{"access-token", "refresh-token"}, users.revokedTokens,
		"the pair minted before the gate must not survive as an unreachable session")
	require.Len(t, gate.prepareCalls, 1)
	assert.True(t, strings.HasSuffix(gate.prepareCalls[0], loginDeviceHash(deviceCookie.Value)),
		"the challenge is bound to the served cookie")
}

func TestLoginFailsClosedWhenDeviceCheckUnavailable(t *testing.T) {
	gate := &deviceGateStub{prepareErr: service.ErrLoginVerificationUnavailable}
	users := &deviceLoginUserService{loginResp: deviceLoginResponse()}
	h := &AuthHandler{userService: users, loginVerification: gate}
	r := newDeviceLoginRouter(h)

	rec := postDeviceJSON(r, "/auth/login", `{"email":"a@example.com","password":"secret"}`)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	for _, c := range rec.Result().Cookies() {
		assert.NotEqual(t, sessioncookie.AccessCookieName, c.Name)
	}
	assert.ElementsMatch(t, []string{"access-token", "refresh-token"}, users.revokedTokens,
		"a fail-closed sign-in revokes the pair it minted")
	assert.Empty(t, users.verifiedCalls, "the takeover re-mint must not run when the gate stops the sign-in")
}

func TestLoginAnswersThrottlingWith429(t *testing.T) {
	gate := &deviceGateStub{prepareErr: service.ErrLoginVerificationThrottled}
	users := &deviceLoginUserService{loginResp: deviceLoginResponse()}
	h := &AuthHandler{userService: users, loginVerification: gate}
	// The production middleware is what turns RetryAfterSeconds into the
	// header; the lightweight test capture helper does not.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.POST("/auth/login", h.Login)

	rec := postDeviceJSON(r, "/auth/login", `{"email":"a@example.com","password":"secret"}`)

	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Equal(t, "3600", rec.Header().Get("Retry-After"), "the header covers the whole rolling window")
	assert.ElementsMatch(t, []string{"access-token", "refresh-token"}, users.revokedTokens)
}

func TestLoginSkipsDevicePathWhenGateAllows(t *testing.T) {
	gate := &deviceGateStub{}
	users := &deviceLoginUserService{loginResp: deviceLoginResponse()}
	h := &AuthHandler{userService: users, loginVerification: gate}
	r := newDeviceLoginRouter(h)

	rec := postDeviceJSON(r, "/auth/login", `{"email":"a@example.com","password":"secret"}`)

	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.NotContains(t, body, "device_verification_required")
	for _, c := range rec.Result().Cookies() {
		assert.NotEqual(t, loginDeviceCookieName, c.Name,
			"a device cookie is only served when the check applies")
	}
}

func TestLoginAppliesTakeoverOnlyAfterTheGates(t *testing.T) {
	gate := &deviceGateStub{}
	users := &deviceLoginUserService{
		loginResp:    deviceLoginResponse(),
		verifiedResp: deviceLoginResponse(),
	}
	h := &AuthHandler{userService: users, loginVerification: gate}
	r := newDeviceLoginRouter(h)

	req := httptest.NewRequest(http.MethodPost, "/auth/login",
		bytes.NewBufferString(`{"email":"a@example.com","password":"secret"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-WeKnora-Session-Takeover", "takeover")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"user-1"}, users.verifiedCalls)
	assert.Equal(t, []bool{true}, users.verifiedTakeup, "the re-mint carries the takeover mark")
	assert.ElementsMatch(t, []string{"access-token", "refresh-token"}, users.revokedTokens,
		"the pre-takeover pair is discarded")
}

func TestVerifyLoginDeviceMintsSession(t *testing.T) {
	gate := &deviceGateStub{verifyUID: "user-1"}
	users := &deviceLoginUserService{verifiedResp: deviceLoginResponse()}
	h := &AuthHandler{userService: users, loginVerification: gate}
	r := newDeviceLoginRouter(h)

	req := httptest.NewRequest(http.MethodPost, "/auth/login/verify",
		bytes.NewBufferString(`{"challenge_id":"challenge-1","code":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: loginDeviceCookieName, Value: strings.Repeat("ab", 32)})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []string{"user-1"}, users.verifiedCalls)
	require.Len(t, gate.verifyCalls, 1)
	assert.True(t, strings.HasPrefix(gate.verifyCalls[0], "challenge-1:123456:"))
	assert.True(t, strings.HasSuffix(gate.verifyCalls[0], loginDeviceHash(strings.Repeat("ab", 32))))
	var sessionSet bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessioncookie.AccessCookieName && c.Value != "" {
			sessionSet = true
		}
	}
	assert.True(t, sessionSet, "the verified login sets the session cookie")
}

func TestVerifyLoginDeviceRejectsBadCode(t *testing.T) {
	gate := &deviceGateStub{verifyErr: service.ErrInvalidLoginVerification}
	users := &deviceLoginUserService{}
	h := &AuthHandler{userService: users, loginVerification: gate}
	r := newDeviceLoginRouter(h)

	req := httptest.NewRequest(http.MethodPost, "/auth/login/verify",
		bytes.NewBufferString(`{"challenge_id":"challenge-1","code":"000000"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: loginDeviceCookieName, Value: strings.Repeat("ab", 32)})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Empty(t, users.verifiedCalls, "a rejected code never mints a session")
}

func TestVerifyLoginDeviceRequiresDeviceCookie(t *testing.T) {
	gate := &deviceGateStub{verifyUID: "user-1"}
	users := &deviceLoginUserService{verifiedResp: deviceLoginResponse()}
	h := &AuthHandler{userService: users, loginVerification: gate}
	r := newDeviceLoginRouter(h)

	rec := postDeviceJSON(r, "/auth/login/verify", `{"challenge_id":"challenge-1","code":"123456"}`)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Empty(t, users.verifiedCalls)
}
