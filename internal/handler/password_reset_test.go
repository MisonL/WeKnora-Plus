package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// fakeResetSvc records calls and returns configured errors.
type fakeResetSvc struct {
	interfaces.PasswordResetService
	reqEmail   string
	reqBase    string
	requestErr error
	resetErr   error
	resets     int
}

func (f *fakeResetSvc) RequestReset(_ context.Context, email, base string) error {
	f.reqEmail = email
	f.reqBase = base
	return f.requestErr
}

func (f *fakeResetSvc) ResetPassword(_ context.Context, _, _ string) error {
	f.resets++
	return f.resetErr
}

func newResetPwRouter(svc interfaces.PasswordResetService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	h := NewPasswordResetHandler(svc, nil)
	r.POST("/auth/forgot-password", h.ForgotPassword)
	r.POST("/auth/reset-password", h.ResetPassword)
	return r
}

func postResetJSON(r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.7:1234"
	r.ServeHTTP(rec, req)
	return rec
}

// Known and unknown addresses — and an internal failure — must all look
// identical to the caller; anything else enables account enumeration.
func TestForgotPasswordResponseIsIndistinguishable(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	body := `{"email":"someone@example.com"}`

	okSvc := &fakeResetSvc{}
	okRec := postResetJSON(newResetPwRouter(okSvc), "/auth/forgot-password", body)
	if okRec.Code != http.StatusOK {
		t.Fatalf("known-address status: %d body=%s", okRec.Code, okRec.Body.String())
	}
	if okSvc.reqEmail != "someone@example.com" || okSvc.reqBase != "https://nora.example.com" {
		t.Fatalf("service not called with the request data: %+v", okSvc)
	}

	failSvc := &fakeResetSvc{requestErr: errors.New("redis exploded")}
	failRec := postResetJSON(newResetPwRouter(failSvc), "/auth/forgot-password", body)
	if failRec.Code != okRec.Code || failRec.Body.String() != okRec.Body.String() {
		t.Fatalf("an internal failure must look identical: %d %q vs %d %q",
			failRec.Code, failRec.Body.String(), okRec.Code, okRec.Body.String())
	}
}

func TestForgotPasswordRejectsMissingEmail(t *testing.T) {
	rec := postResetJSON(newResetPwRouter(&fakeResetSvc{}), "/auth/forgot-password", `{"email":""}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestResetPasswordSuccess(t *testing.T) {
	svc := &fakeResetSvc{}
	rec := postResetJSON(newResetPwRouter(svc), "/auth/reset-password",
		`{"token":"tok","new_password":"NewSecure9"}`)
	if rec.Code != http.StatusOK || svc.resets != 1 {
		t.Fatalf("status=%d resets=%d body=%s", rec.Code, svc.resets, rec.Body.String())
	}
}

func TestResetPasswordMapsInvalidToken(t *testing.T) {
	svc := &fakeResetSvc{resetErr: service.ErrInvalidResetToken}
	rec := postResetJSON(newResetPwRouter(svc), "/auth/reset-password",
		`{"token":"tok","new_password":"NewSecure9"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Success bool `json:"success"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if payload.Success || payload.Error.Message == "" {
		t.Fatalf("expected an error envelope, got %s", rec.Body.String())
	}
}

func TestResetPasswordMapsPolicyViolation(t *testing.T) {
	// A real policy error from the shared validator.
	svc := &fakeResetSvc{resetErr: service.ValidatePasswordPolicy("short", false)}
	if svc.resetErr == nil {
		t.Fatal("expected the validator to reject a short password")
	}
	rec := postResetJSON(newResetPwRouter(svc), "/auth/reset-password",
		`{"token":"tok","new_password":"short"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte(`"internal"`)) {
		t.Fatalf("policy violations must not be reported as internal errors: %s", rec.Body.String())
	}
}
