// CAS JWT exchange: verify a signed external ticket and complete the login
// through the OIDC account-binding policy.
package handler

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type casExchangeUserStub struct {
	interfaces.UserService
	gotInfo *types.OIDCUserInfo
	gotMode types.TenantProvisioningMode
	resp    *types.OIDCCallbackResponse
	err     error
}

func (s *casExchangeUserStub) LoginWithOIDCUserInfo(
	_ context.Context, info *types.OIDCUserInfo, mode types.TenantProvisioningMode,
) (*types.OIDCCallbackResponse, error) {
	s.gotInfo = info
	s.gotMode = mode
	return s.resp, s.err
}

func newCASExchangeRouter(h *AuthHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(errorCapture())
	r.POST("/auth/cas/exchange", h.ExchangeCASJWT)
	return r
}

func casHandler(us interfaces.UserService) *AuthHandler {
	return &AuthHandler{
		userService:      us,
		configInfo:       &config.Config{Auth: &config.AuthConfig{}},
		systemSettingSvc: &domainListSettings{},
	}
}

func withCASEnv(t *testing.T, secret string) {
	t.Helper()
	t.Setenv(EnvCASJWTSecret, secret)
	t.Setenv(EnvCASJWTPublicKey, "")
	t.Setenv(EnvCASJWTIssuer, "https://cas.example.com")
	t.Setenv(EnvCASJWTAudience, "weknora")
	t.Setenv(EnvCASJWTLeewaySeconds, "")
}

func casClaims() jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"sub":   "u-1001",
		"email": "alice@example.com",
		"name":  "Alice",
		"iss":   "https://cas.example.com",
		"aud":   "weknora",
		"iat":   now.Unix(),
		"exp":   now.Add(5 * time.Minute).Unix(),
	}
}

func signHS256(t *testing.T, secret string, claims jwt.MapClaims) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signed
}

func TestExchangeCASJWTHS256LogsInWithBoundIdentity(t *testing.T) {
	withCASEnv(t, "shared-secret")
	us := &casExchangeUserStub{resp: &types.OIDCCallbackResponse{
		Success: true, Token: "access", RefreshToken: "refresh",
		User: &types.User{ID: "u1", Email: "alice@example.com"},
	}}
	h := casHandler(us)

	body, _ := json.Marshal(map[string]string{"jwt": signHS256(t, "shared-secret", casClaims())})
	w := postVerificationJSON(t, newCASExchangeRouter(h), "/auth/cas/exchange", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("valid ticket must log in, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"token":"access"`) {
		t.Fatalf("response must carry the session token: %s", w.Body.String())
	}
	if us.gotInfo == nil {
		t.Fatal("the verified identity must reach the user service")
	}
	if us.gotInfo.Subject != "u-1001" || us.gotInfo.Email != "alice@example.com" {
		t.Fatalf("identity=%+v", us.gotInfo)
	}
	if us.gotInfo.Issuer != "cas-jwt:https://cas.example.com" {
		t.Fatalf("issuer=%q, want the cas-jwt namespace", us.gotInfo.Issuer)
	}
	if !us.gotInfo.EmailVerified {
		t.Fatal("a verified ticket proves mailbox ownership")
	}
	if us.gotMode != types.TenantProvisioningCreatePersonal {
		t.Fatalf("provisioning mode=%q", us.gotMode)
	}
}

func TestExchangeCASJWTRejectsBadTickets(t *testing.T) {
	expired := casClaims()
	expired["exp"] = time.Now().Add(-10 * time.Minute).Unix()
	noEmail := casClaims()
	delete(noEmail, "email")
	wrongAudience := casClaims()
	wrongAudience["aud"] = "someone-else"
	wrongIssuer := casClaims()
	wrongIssuer["iss"] = "https://evil.example.com"

	cases := map[string]string{
		"expired":        signHS256(t, "shared-secret", expired),
		"wrong signer":   signHS256(t, "another-secret", casClaims()),
		"missing email":  signHS256(t, "shared-secret", noEmail),
		"wrong audience": signHS256(t, "shared-secret", wrongAudience),
		"wrong issuer":   signHS256(t, "shared-secret", wrongIssuer),
		"not a jwt":      "not.a.jwt",
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			withCASEnv(t, "shared-secret")
			h := casHandler(&casExchangeUserStub{})
			body, _ := json.Marshal(map[string]string{"jwt": token})
			w := postVerificationJSON(t, newCASExchangeRouter(h), "/auth/cas/exchange", string(body))
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("ticket %q must be rejected with 401, got %d body=%s", name, w.Code, w.Body.String())
			}
		})
	}
}

func TestExchangeCASJWTDisabledWithoutCredentials(t *testing.T) {
	t.Setenv(EnvCASJWTSecret, "")
	t.Setenv(EnvCASJWTPublicKey, "")

	w := postVerificationJSON(t, newCASExchangeRouter(casHandler(&casExchangeUserStub{})),
		"/auth/cas/exchange", `{"jwt":"x"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("disabled exchange must 403, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestExchangeCASJWTRejectsMalformedConfiguration(t *testing.T) {
	t.Setenv(EnvCASJWTSecret, "")
	t.Setenv(EnvCASJWTPublicKey, "not a pem block")

	w := postVerificationJSON(t, newCASExchangeRouter(casHandler(&casExchangeUserStub{})),
		"/auth/cas/exchange", `{"jwt":"x"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("misconfigured key must surface 500, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestExchangeCASJWTVerifiesRS256(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})

	t.Setenv(EnvCASJWTSecret, "")
	t.Setenv(EnvCASJWTPublicKey, string(pemBytes))
	t.Setenv(EnvCASJWTIssuer, "https://cas.example.com")
	t.Setenv(EnvCASJWTLeewaySeconds, "")

	token, err := jwt.NewWithClaims(jwt.SigningMethodRS256, casClaims()).SignedString(key)
	if err != nil {
		t.Fatalf("sign rs256: %v", err)
	}
	us := &casExchangeUserStub{resp: &types.OIDCCallbackResponse{Success: true, Token: "access"}}
	body, _ := json.Marshal(map[string]string{"jwt": token})
	w := postVerificationJSON(t, newCASExchangeRouter(casHandler(us)), "/auth/cas/exchange", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("RS256 ticket must log in, got %d body=%s", w.Code, w.Body.String())
	}

	// HS256 must stay refused when only a public key is configured.
	hs := signHS256(t, "shared-secret", casClaims())
	body, _ = json.Marshal(map[string]string{"jwt": hs})
	w = postVerificationJSON(t, newCASExchangeRouter(casHandler(us)), "/auth/cas/exchange", string(body))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("HS256 with no shared secret must be refused, got %d", w.Code)
	}
}

func TestExchangeCASJWTUnexpectedServiceFailureIsInternalError(t *testing.T) {
	withCASEnv(t, "shared-secret")
	us := &casExchangeUserStub{err: context.DeadlineExceeded}
	h := casHandler(us)
	body, _ := json.Marshal(map[string]string{"jwt": signHS256(t, "shared-secret", casClaims())})
	if w := postVerificationJSON(t, newCASExchangeRouter(h), "/auth/cas/exchange", string(body)); w.Code != http.StatusInternalServerError {
		t.Fatalf("unexpected service failure must 500, got %d", w.Code)
	}
}

// A ticket is a bearer credential: once exchanged it must not work again,
// even inside its validity window.
func TestExchangeCASJWTRejectsReplayedTicket(t *testing.T) {
	withCASEnv(t, "shared-secret")
	us := &casExchangeUserStub{resp: &types.OIDCCallbackResponse{
		Success: true, Token: "access", RefreshToken: "refresh",
		User: &types.User{ID: "u1", Email: "alice@example.com"},
	}}
	h := casHandler(us).WithCASReplay(nil)
	router := newCASExchangeRouter(h)
	body, _ := json.Marshal(map[string]string{"jwt": signHS256(t, "shared-secret", casClaims())})

	if w := postVerificationJSON(t, router, "/auth/cas/exchange", string(body)); w.Code != http.StatusOK {
		t.Fatalf("first exchange must succeed, got %d body=%s", w.Code, w.Body.String())
	}
	if w := postVerificationJSON(t, router, "/auth/cas/exchange", string(body)); w.Code != http.StatusUnauthorized {
		t.Fatalf("a replayed ticket must be rejected with 401, got %d body=%s", w.Code, w.Body.String())
	}
}

// The replay key prefers the JWS signature segment: re-encoding the header or
// payload cannot keep the same signature, so an accepted ticket maps to one
// key regardless of how its first two segments were spelled.
func TestCASTicketReplayKeyUsesSignatureSegment(t *testing.T) {
	a := casTicketReplayKey("aaa.bbb.ccc")
	b := casTicketReplayKey("xxx.yyy.ccc")
	diff := casTicketReplayKey("aaa.bbb.ddd")
	if a != b {
		t.Fatal("tickets sharing a signature must share the replay key")
	}
	if a == diff {
		t.Fatal("different signatures must map to different replay keys")
	}
}

// When a shared replay store is configured but unreachable the exchange must
// fail closed: accepting the ticket would allow a replay.
func TestCASReplayGuardFailsClosedWhenStoreUnavailable(t *testing.T) {
	client := redis.NewClient(&redis.Options{
		Addr:        "127.0.0.1:1",
		DialTimeout: 200 * time.Millisecond,
		MaxRetries:  0,
	})
	t.Cleanup(func() { _ = client.Close() })
	guard := newCASReplayGuard(client)
	if guard.consume(context.Background(), "a.b.c", time.Minute) {
		t.Fatal("an unreachable replay store must reject the exchange")
	}
}

// jwt/v5's base64 decoder ignores embedded CR/LF, so the same ticket could be
// re-spelled and hash to a different replay key. The compact-JWS shape check
// rejects such variants before verification.
func TestExchangeCASJWTRejectsEmbeddedNewlineVariant(t *testing.T) {
	withCASEnv(t, "shared-secret")
	us := &casExchangeUserStub{resp: &types.OIDCCallbackResponse{
		Success: true, Token: "access", RefreshToken: "refresh",
		User: &types.User{ID: "u1", Email: "alice@example.com"},
	}}
	router := newCASExchangeRouter(casHandler(us).WithCASReplay(nil))
	ticket := signHS256(t, "shared-secret", casClaims())

	body, _ := json.Marshal(map[string]string{"jwt": ticket})
	if w := postVerificationJSON(t, router, "/auth/cas/exchange", string(body)); w.Code != http.StatusOK {
		t.Fatalf("first exchange must succeed, got %d body=%s", w.Code, w.Body.String())
	}

	parts := strings.Split(ticket, ".")
	variant := parts[0] + "." + parts[1] + ".\n" + parts[2]
	body, _ = json.Marshal(map[string]string{"jwt": variant})
	if w := postVerificationJSON(t, router, "/auth/cas/exchange", string(body)); w.Code != http.StatusUnauthorized {
		t.Fatalf("an embedded-newline variant must be rejected, got %d body=%s", w.Code, w.Body.String())
	}
}
