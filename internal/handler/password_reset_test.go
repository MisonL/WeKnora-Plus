package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// fakeResetSvc records calls and returns configured errors. Forgot-password
// resolution runs in a detached goroutine, so every access is locked and
// tests wait for the call instead of reading straight after the response.
type fakeResetSvc struct {
	interfaces.PasswordResetService
	mu         sync.Mutex
	reqEmail   string
	reqBase    string
	reqTest    bool
	requestErr error
	resetErr   error
	resets     int
}

func (f *fakeResetSvc) RequestReset(ctx context.Context, email, base string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqEmail = email
	f.reqBase = base
	f.reqTest = types.MailTestFromContext(ctx)
	return f.requestErr
}

func (f *fakeResetSvc) ResetPassword(_ context.Context, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resets++
	return f.resetErr
}

// waitRequest blocks until RequestReset has run and returns its inputs.
func (f *fakeResetSvc) waitRequest(t *testing.T) (email, base string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		f.mu.Lock()
		email, base = f.reqEmail, f.reqBase
		f.mu.Unlock()
		if email != "" {
			return email, base
		}
		if time.Now().After(deadline) {
			t.Fatal("RequestReset was never invoked")
		}
		time.Sleep(2 * time.Millisecond)
	}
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
	email, base := okSvc.waitRequest(t)
	if email != "someone@example.com" || base != "https://nora.example.com" {
		t.Fatalf("service not called with the request data: %q %q", email, base)
	}

	failSvc := &fakeResetSvc{requestErr: errors.New("redis exploded")}
	failRec := postResetJSON(newResetPwRouter(failSvc), "/auth/forgot-password", body)
	if failRec.Code != okRec.Code || failRec.Body.String() != okRec.Body.String() {
		t.Fatalf("an internal failure must look identical: %d %q vs %d %q",
			failRec.Code, failRec.Body.String(), okRec.Code, okRec.Body.String())
	}
	failSvc.waitRequest(t) // the failure ran and was swallowed, not surfaced
}

func TestForgotPasswordRejectsMissingEmail(t *testing.T) {
	rec := postResetJSON(newResetPwRouter(&fakeResetSvc{}), "/auth/forgot-password", `{"email":""}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
}

// An over-long address is answered by the same 200 but never reaches the
// service: the cap bounds both the limiter map and per-request work.
func TestForgotPasswordOversizedEmailSkipsService(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	svc := &fakeResetSvc{}
	body := `{"email":"` + strings.Repeat("a", 300) + `@example.com"}`
	rec := postResetJSON(newResetPwRouter(svc), "/auth/forgot-password", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	// The length check runs synchronously: no goroutine was started, so an
	// immediate read is conclusive.
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if svc.reqEmail != "" {
		t.Fatalf("an oversized address must not reach the service: %q", svc.reqEmail)
	}
}

// blockingResetSvc parks inside RequestReset until the test releases it.
type blockingResetSvc struct {
	interfaces.PasswordResetService
	entered chan struct{}
	release chan struct{}
}

func (b *blockingResetSvc) RequestReset(context.Context, string, string) error {
	close(b.entered)
	<-b.release
	return nil
}

// The 200 must not wait for account resolution: the lookup and enqueue
// take longer for a real account than for an unknown one, and that gap is
// the enumeration signal.
func TestForgotPasswordRespondsBeforeServiceFinishes(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	svc := &blockingResetSvc{entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- postResetJSON(newResetPwRouter(svc), "/auth/forgot-password", `{"email":"u@example.com"}`)
	}()
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			close(svc.release)
			t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
		}
	case <-time.After(250 * time.Millisecond):
		close(svc.release)
		t.Fatal("the response must not wait for the detached service call")
	}
	select {
	case <-svc.entered:
	case <-time.After(2 * time.Second):
		close(svc.release)
		t.Fatal("RequestReset was never invoked")
	}
	close(svc.release)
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

// A deployment without an absolute FRONTEND_BASE_URL cannot build a reset
// link a mail client could open. The request must stay indistinguishable
// (200) but no token row or mail may be produced.
func TestForgotPasswordSkipsWhenBaseIsNotAbsolute(t *testing.T) {
	for _, base := range []string{"", "/relative", "ftp://portal.example.com"} {
		t.Run("base="+base, func(t *testing.T) {
			t.Setenv("FRONTEND_BASE_URL", base)
			done := make(chan struct{})
			prev := forgotPasswordWorkDone
			forgotPasswordWorkDone = func() { close(done) }
			t.Cleanup(func() { forgotPasswordWorkDone = prev })

			svc := &fakeResetSvc{}
			rec := postResetJSON(newResetPwRouter(svc), "/auth/forgot-password", `{"email":"u@example.com"}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("the detached resolution goroutine never finished")
			}
			svc.mu.Lock()
			defer svc.mu.Unlock()
			if svc.reqEmail != "" {
				t.Fatalf("a non-http(s) base must not reach the service: %q", svc.reqEmail)
			}
		})
	}
}

// A rehearsal must be able to ask for a visibly marked test mail; the
// marker travels through the detached context to the service.
func TestForgotPasswordMarksOperatorTestMail(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://nora.example.com")
	svc := &fakeResetSvc{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/forgot-password",
		bytes.NewReader([]byte(`{"email":"u@example.com"}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-WeKnora-Mail-Test", "1")
	req.RemoteAddr = "203.0.113.7:1234"
	newResetPwRouter(svc).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d body=%s", rec.Code, rec.Body.String())
	}
	svc.waitRequest(t)
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if !svc.reqTest {
		t.Fatal("the test marker must reach the service")
	}
}
