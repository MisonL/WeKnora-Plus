package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// captureLogs redirects the application logger into a buffer for the
// duration of one test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	logger.SetOutput(&buf)
	t.Cleanup(func() { logger.SetOutput(os.Stdout) })
	logger.SetLogLevel(logger.LevelInfo)
	return &buf
}

// The sign-in line used to print the account address. An address in the
// application log is personal data and an enumeration oracle, so the line
// keeps the user id and a one-way reference instead.
func TestLoginLogKeepsAccountAddressOut(t *testing.T) {
	buf := captureLogs(t)
	svc := &cookieTestUserService{loginResp: loginTestResponse()}
	h := &AuthHandler{userService: svc}

	req := httptest.NewRequest(http.MethodPost, "http://nora.example/auth/login",
		strings.NewReader(`{"email":"u1@example.com","password":"secret"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	newCookieTestRouter(h).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}

	out := buf.String()
	if strings.Contains(out, "u1@example.com") {
		t.Fatalf("login log kept the account address: %s", out)
	}
	if !strings.Contains(out, "User logged in successfully (ID: u1") {
		t.Fatalf("login log lost the user id: %s", out)
	}
	if !strings.Contains(out, "email ref: ") {
		t.Fatalf("login log lost the address reference: %s", out)
	}
}

// The registration success line must not echo the applicant's address.
func TestRegisterLogKeepsAccountAddressOut(t *testing.T) {
	buf := captureLogs(t)
	us := &stubRegisterUserService{
		register: func(context.Context, *types.RegisterRequest) (*types.User, error) {
			return &types.User{ID: "u-9", Email: "alice@example.com"}, nil
		},
	}
	h := NewAuthHandler(&config.Config{
		Auth: &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
	}, us, nil, nil, nil)

	w := doRegister(t, newRegisterTestRouter(h), validRegisterBody())
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body=%s)", w.Code, w.Body.String())
	}

	out := buf.String()
	if strings.Contains(out, "alice@example.com") {
		t.Fatalf("registration log kept the account address: %s", out)
	}
	if !strings.Contains(out, "User registered successfully (ID: u-9") {
		t.Fatalf("registration log lost the user id: %s", out)
	}
}

// The failure path logs the service error; it must not echo the address the
// applicant submitted either.
func TestRegisterFailureLogKeepsAccountAddressOut(t *testing.T) {
	buf := captureLogs(t)
	us := &stubRegisterUserService{
		register: func(context.Context, *types.RegisterRequest) (*types.User, error) {
			return nil, service.ErrUserEmailExists
		},
	}
	h := NewAuthHandler(&config.Config{
		Auth: &config.AuthConfig{RegistrationMode: config.AuthRegistrationModeSelfServe},
	}, us, nil, nil, nil)

	w := doRegister(t, newRegisterTestRouter(h), validRegisterBody())
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body=%s)", w.Code, w.Body.String())
	}
	if out := buf.String(); strings.Contains(out, "alice@example.com") {
		t.Fatalf("registration failure log kept the account address: %s", out)
	}
}
