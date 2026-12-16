package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type channelScopeStub struct {
	interfaces.MessageService
	got chan *types.MessageSearchParams
}

func (s *channelScopeStub) SearchMessages(
	_ context.Context, params *types.MessageSearchParams,
) (*types.MessageSearchResult, error) {
	s.got <- params
	return &types.MessageSearchResult{}, nil
}

func searchWithContext(ctx context.Context, t *testing.T, body string) (*types.MessageSearchParams, int) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	got := make(chan *types.MessageSearchParams, 1)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	handler := &MessageHandler{MessageService: &channelScopeStub{got: got}}
	router.POST("/messages/search", func(c *gin.Context) {
		c.Request = c.Request.WithContext(ctx)
		handler.SearchMessages(c)
	})
	req := httptest.NewRequest(http.MethodPost, "/messages/search", bytes.NewBufferString(body))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	select {
	case params := <-got:
		return params, recorder.Code
	default:
		return nil, recorder.Code
	}
}

// scope=channel is the admin channel-console search: tenant-wide over IM
// transcripts. Anything below Admin, and any API key, must be refused before
// the service sees the flag.
func TestSearchMessagesChannelScopeRequiresAdmin(t *testing.T) {
	adminCtx := context.WithValue(
		context.Background(), types.TenantRoleContextKey, types.TenantRoleAdmin,
	)
	ownerCtx := context.WithValue(
		context.Background(), types.TenantRoleContextKey, types.TenantRoleOwner,
	)
	viewerCtx := context.WithValue(
		context.Background(), types.TenantRoleContextKey, types.TenantRoleViewer,
	)
	apiKeyCtx := types.WithTenantAPIKeyScope(adminCtx, types.TenantAPIKeyScope{
		KeyID: 1, ScopeType: types.APIKeyScopeTenant, FullAccess: true,
	})

	params, status := searchWithContext(adminCtx, t, `{"query":"报销","scope":"channel"}`)
	if status != http.StatusOK || params == nil || params.Scope != types.MessageSearchScopeChannel {
		t.Fatalf("admin status=%d params=%+v, want 200 with channel scope", status, params)
	}
	params, status = searchWithContext(ownerCtx, t, `{"query":"报销","scope":" CHANNEL "}`)
	if status != http.StatusOK || params == nil || params.Scope != types.MessageSearchScopeChannel {
		t.Fatalf("owner status=%d params=%+v, want 200 with channel scope", status, params)
	}
	if _, status = searchWithContext(viewerCtx, t, `{"query":"报销","scope":"channel"}`); status != http.StatusForbidden {
		t.Fatalf("viewer status=%d, want 403", status)
	}
	if _, status = searchWithContext(apiKeyCtx, t, `{"query":"报销","scope":"channel"}`); status != http.StatusForbidden {
		t.Fatalf("api key status=%d, want 403", status)
	}
	if _, status = searchWithContext(adminCtx, t,
		`{"query":"报销","scope":"everything"}`); status != http.StatusBadRequest {
		t.Fatalf("unknown scope status=%d, want 400", status)
	}
}

func TestSearchMessagesWithoutScopeKeepsOwnerSearch(t *testing.T) {
	params, status := searchWithContext(context.Background(), t, `{"query":"报销"}`)
	if status != http.StatusOK || params == nil || params.Scope != "" {
		t.Fatalf("status=%d params=%+v, want 200 without scope", status, params)
	}
}

// The admin channel search is audited with counts only: the query text may
// contain names or ids and must not land in the audit feed.
func TestChannelMessageSearchIsAuditedWithoutQueryText(t *testing.T) {
	gin.SetMode(gin.TestMode)
	audit := &captureAudit{}
	got := make(chan *types.MessageSearchParams, 1)
	router := gin.New()
	router.Use(middleware.ErrorHandler(), middleware.AuditServiceProvider(audit))
	handler := &MessageHandler{MessageService: &channelScopeStub{got: got}}
	router.POST("/messages/search", handler.SearchMessages)

	ctx := context.WithValue(context.Background(), types.TenantRoleContextKey, types.TenantRoleAdmin)
	req := httptest.NewRequest(http.MethodPost, "/messages/search",
		bytes.NewBufferString(`{"query":"张三的报销单","scope":"channel","limit":5}`))
	req = req.WithContext(ctx)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if len(audit.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(audit.entries))
	}
	entry := audit.entries[0]
	if entry.Action != types.AuditActionChannelMessagesSearched || entry.TargetType != "channel_search" {
		t.Fatalf("audit entry = %+v", entry)
	}
	if strings.Contains(string(entry.Details), "报销") {
		t.Fatalf("audit details leaked query text: %s", entry.Details)
	}
}
