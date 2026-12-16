package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redactSettingSvc is a settings service stub returning fixed rows so the
// handler-level redaction can be asserted without a database.
type redactSettingSvc struct {
	interfaces.SystemSettingService
	row  *types.SystemSetting
	rows []*types.SystemSetting
}

func (f *redactSettingSvc) Get(context.Context, string) (*types.SystemSetting, error) {
	return f.row, nil
}

func (f *redactSettingSvc) List(context.Context) ([]*types.SystemSetting, error) {
	return f.rows, nil
}

func (f *redactSettingSvc) Update(context.Context, string, any) (*types.SystemSetting, error) {
	return f.row, nil
}

func secretSettingRow() *types.SystemSetting {
	return &types.SystemSetting{
		Key:       "mail.smtp.password",
		Value:     types.JSON(`"enc:v1:super-secret-ciphertext"`),
		ValueType: "string",
		Category:  "mail",
		IsSecret:  true,
	}
}

func plainSettingRow() *types.SystemSetting {
	return &types.SystemSetting{
		Key:       "mail.smtp.host",
		Value:     types.JSON(`"smtp.example.com"`),
		ValueType: "string",
		Category:  "mail",
	}
}

func TestSettingsHandlersRedactSecretValues(t *testing.T) {
	gin.SetMode(gin.TestMode)

	secret := secretSettingRow()
	plain := plainSettingRow()
	svc := &redactSettingSvc{row: secret, rows: []*types.SystemSetting{secret, plain}}
	handler := &SystemHandler{systemSettingSvc: svc}

	engine := gin.New()
	engine.GET("/settings", handler.ListSystemSettings)
	engine.GET("/settings/:key", handler.GetSystemSetting)
	engine.PUT("/settings/:key", handler.UpdateSystemSetting)

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "list", method: http.MethodGet, path: "/settings"},
		{name: "get", method: http.MethodGet, path: "/settings/mail.smtp.password"},
		{name: "update", method: http.MethodPut, path: "/settings/mail.smtp.password", body: `{"value":"new-pass"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			engine.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			body := rec.Body.String()
			assert.NotContains(t, body, "enc:v1:", "the API must never echo secret values")
			assert.NotContains(t, body, "super-secret-ciphertext")
			assert.Contains(t, body, `"is_secret":true`)
		})
	}

	// Listing keeps non-secret values readable.
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/settings", nil))
	assert.Contains(t, rec.Body.String(), "smtp.example.com")

	// Redaction must copy, never mutate, rows shared with the settings cache.
	assert.JSONEq(t, `"enc:v1:super-secret-ciphertext"`, string(secret.Value))
	assert.Equal(t, "mail.smtp.password", secret.Key)
}
