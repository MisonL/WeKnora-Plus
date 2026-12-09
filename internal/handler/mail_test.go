package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeMailService struct {
	interfaces.MailService
	sendErr  error
	lastTo   string
	status   interfaces.MailStatus
	handleFn func(context.Context, string) error
}

func (f *fakeMailService) SendTest(_ context.Context, to string) error {
	f.lastTo = to
	return f.sendErr
}

func (f *fakeMailService) Status() interfaces.MailStatus { return f.status }

func TestSendTestMailClassifiesErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	fake := &fakeMailService{}
	handler := &SystemHandler{mailSvc: fake}
	engine := gin.New()
	engine.POST("/mail/test", handler.SendTestMail)

	// Success path.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mail/test", strings.NewReader(`{"to":"ops@example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"code":0`)
	assert.Equal(t, "ops@example.com", fake.lastTo)

	// Classified failure: category surfaces, raw error rides along.
	fake.sendErr = &mailer.SendError{Category: mailer.CategoryAuth, Err: errors.New("535 rejected")}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mail/test", strings.NewReader(`{"to":"ops@example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var payload struct {
		Code     int    `json:"code"`
		Category string `json:"category"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, 1, payload.Code)
	assert.Equal(t, mailer.CategoryAuth, payload.Category)

	// Invalid bodies are rejected before any send.
	for _, body := range []string{`{}`, `{"to":"a@b.c\r\nBcc: x@y.z"}`, `not-json`} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/mail/test", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code, body)
	}
}

func TestSendTestMailWithoutServiceReports500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &SystemHandler{}
	engine := gin.New()
	engine.POST("/mail/test", handler.SendTestMail)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mail/test", strings.NewReader(`{"to":"ops@example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestGetMailStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeMailService{status: interfaces.MailStatus{Enabled: true, Configured: true, SentTotal: 3}}
	handler := &SystemHandler{mailSvc: fake}
	engine := gin.New()
	engine.GET("/mail/status", handler.GetMailStatus)

	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mail/status", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `"sent_total":3`)
	assert.Contains(t, rec.Body.String(), `"enabled":true`)
}
