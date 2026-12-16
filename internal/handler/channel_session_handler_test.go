package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

type stubIdentityResolver struct {
	got       []string
	reply     map[string]service.ChannelIdentity
	label     *service.ChannelIdentity
	labelErr  error
	labelArgs []string
	cleared   bool
	clearErr  error
	exists    bool
}

func (s *stubIdentityResolver) SessionExists(context.Context, string) (bool, error) {
	return s.exists, nil
}

func (s *stubIdentityResolver) ResolveSessionIdentities(
	_ context.Context, sessionIDs []string,
) map[string]service.ChannelIdentity {
	s.got = append([]string(nil), sessionIDs...)
	return s.reply
}

func (s *stubIdentityResolver) SetLabel(
	_ context.Context, sessionID, displayName, updatedBy string,
) (*service.ChannelIdentity, error) {
	s.labelArgs = []string{sessionID, displayName, updatedBy}
	if s.labelErr != nil {
		return nil, s.labelErr
	}
	if s.label != nil {
		return s.label, nil
	}
	return &service.ChannelIdentity{DisplayName: displayName, Resolved: true, Source: "label"}, nil
}

func (s *stubIdentityResolver) ClearLabel(_ context.Context, sessionID string) (bool, error) {
	s.labelArgs = []string{sessionID}
	return s.cleared, s.clearErr
}

func identityTestServer(t *testing.T, h *ChannelSessionHandler) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.GET("/api/v1/channel-sessions/identities", h.ResolveIdentities)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

func TestResolveIdentitiesReturnsMapping(t *testing.T) {
	stub := &stubIdentityResolver{reply: map[string]service.ChannelIdentity{
		"s1": {DisplayName: "张三", Resolved: true},
		"s2": {Reason: "not_in_visible_scope"},
	}}
	server := identityTestServer(t, &ChannelSessionHandler{resolver: stub})

	resp, err := http.Get(server.URL + "/api/v1/channel-sessions/identities?ids=s1,s2,s1")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if len(stub.got) != 2 {
		t.Fatalf("deduped ids = %v, want [s1 s2]", stub.got)
	}
	var body struct {
		Success bool                               `json:"success"`
		Data    map[string]service.ChannelIdentity `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !body.Success || body.Data["s1"].DisplayName != "张三" || body.Data["s2"].Reason != "not_in_visible_scope" {
		t.Fatalf("body = %#v", body)
	}
}

func TestResolveIdentitiesRejectsBadInput(t *testing.T) {
	stub := &stubIdentityResolver{}
	server := identityTestServer(t, &ChannelSessionHandler{resolver: stub})

	for _, ids := range []string{"", "  ,  "} {
		resp, err := http.Get(server.URL + "/api/v1/channel-sessions/identities?ids=" + ids)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("ids=%q: status = %d, want 400", ids, resp.StatusCode)
		}
	}

	long := make([]string, maxIdentityLookup+1)
	for i := range long {
		long[i] = "s" + string(rune('a'+i%26)) + string(rune('0'+i/26%26))
	}
	resp, err := http.Get(server.URL + "/api/v1/channel-sessions/identities?ids=" + strings.Join(long, ","))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversized batch: status = %d, want 400", resp.StatusCode)
	}
	if stub.got != nil {
		t.Fatal("resolver must not run for invalid input")
	}
}

func labelTestServer(t *testing.T, h *ChannelSessionHandler) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.PUT("/api/v1/channel-sessions/labels", h.SetLabel)
	router.DELETE("/api/v1/channel-sessions/labels/:session_id", h.ClearLabel)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

func TestSetChannelLabelStoresForSessionSender(t *testing.T) {
	stub := &stubIdentityResolver{}
	server := labelTestServer(t, &ChannelSessionHandler{resolver: stub})

	req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/channel-sessions/labels",
		strings.NewReader(`{"session_id":"s1","display_name":"张三（运维）"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if len(stub.labelArgs) != 3 || stub.labelArgs[0] != "s1" || stub.labelArgs[1] != "张三（运维）" {
		t.Fatalf("label args = %v", stub.labelArgs)
	}
}

func TestSetChannelLabelMapsErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"session missing", service.ErrChannelSessionNotFound, http.StatusNotFound},
		{"unsupported", service.ErrChannelLabelUnsupported, http.StatusBadRequest},
		{"invalid name", service.ErrChannelLabelInvalidName, http.StatusBadRequest},
		{"unknown", errors.New("boom"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubIdentityResolver{labelErr: tc.err}
			server := labelTestServer(t, &ChannelSessionHandler{resolver: stub})
			req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/channel-sessions/labels",
				strings.NewReader(`{"session_id":"s1","display_name":"x"}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestClearChannelLabel(t *testing.T) {
	stub := &stubIdentityResolver{cleared: true}
	server := labelTestServer(t, &ChannelSessionHandler{resolver: stub})
	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/api/v1/channel-sessions/labels/s9", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body ClearChannelLabelResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Removed || len(stub.labelArgs) != 1 || stub.labelArgs[0] != "s9" {
		t.Fatalf("body=%+v args=%v", body, stub.labelArgs)
	}
}

type captureAudit struct {
	interfaces.AuditLogService
	entries []*types.AuditLog
}

func (c *captureAudit) Log(_ context.Context, entry *types.AuditLog) error {
	c.entries = append(c.entries, entry)
	return nil
}

func TestChannelLabelChangesAreAudited(t *testing.T) {
	stub := &stubIdentityResolver{cleared: true}
	audit := &captureAudit{}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler(), middleware.AuditServiceProvider(audit))
	h := &ChannelSessionHandler{resolver: stub}
	router.PUT("/api/v1/channel-sessions/labels", h.SetLabel)
	router.DELETE("/api/v1/channel-sessions/labels/:session_id", h.ClearLabel)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/channel-sessions/labels",
		strings.NewReader(`{"session_id":"s1","display_name":"张三"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("set request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set status = %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodDelete, server.URL+"/api/v1/channel-sessions/labels/s9", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("clear request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear status = %d", resp.StatusCode)
	}

	if len(audit.entries) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(audit.entries))
	}
	if audit.entries[0].Action != types.AuditActionChannelLabelSet ||
		audit.entries[0].TargetType != "channel_session" || audit.entries[0].TargetID != "s1" ||
		audit.entries[0].ScopeType != "" {
		t.Fatalf("set audit = %+v", audit.entries[0])
	}
	if audit.entries[1].Action != types.AuditActionChannelLabelCleared ||
		audit.entries[1].TargetID != "s9" {
		t.Fatalf("clear audit = %+v", audit.entries[1])
	}
}

func TestRecordExportRejectsUnknownSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	h := &ChannelSessionHandler{resolver: &stubIdentityResolver{exists: false}}
	router.POST("/api/v1/channel-sessions/exports", h.RecordExport)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	resp, err := http.Post(server.URL+"/api/v1/channel-sessions/exports",
		"application/json", strings.NewReader(`{"kind":"markdown","session_id":"missing","count":1}`))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", resp.StatusCode)
	}
}

func TestRecordExportAuditsAndValidates(t *testing.T) {
	audit := &captureAudit{}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(middleware.ErrorHandler(), middleware.AuditServiceProvider(audit))
	h := &ChannelSessionHandler{}
	router.POST("/api/v1/channel-sessions/exports", h.RecordExport)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	post := func(body string) int {
		resp, err := http.Post(server.URL+"/api/v1/channel-sessions/exports",
			"application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if status := post(`{"kind":"markdown","session_id":"s1","count":42}`); status != http.StatusOK {
		t.Fatalf("transcript export status = %d", status)
	}
	if status := post(`{"kind":"csv","count":20}`); status != http.StatusOK {
		t.Fatalf("csv export status = %d", status)
	}
	if status := post(`{"kind":"pdf","count":1}`); status != http.StatusBadRequest {
		t.Fatalf("invalid kind status = %d, want 400", status)
	}
	if status := post(`{"kind":"csv","count":-1}`); status != http.StatusBadRequest {
		t.Fatalf("negative count status = %d, want 400", status)
	}

	if len(audit.entries) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(audit.entries))
	}
	first := audit.entries[0]
	if first.Action != types.AuditActionChannelExported || first.TargetType != "channel_session" ||
		first.TargetID != "s1" {
		t.Fatalf("transcript audit = %+v", first)
	}
	second := audit.entries[1]
	if second.TargetType != "channel_export" || second.TargetID != "" {
		t.Fatalf("csv audit = %+v", second)
	}
}

type stubChannelSessionLister struct {
	interfaces.SessionService
	got    *types.SessionListQuery
	result *types.PageResult
	err    error
}

func (s *stubChannelSessionLister) ListSessions(
	_ context.Context, query *types.SessionListQuery,
) (*types.PageResult, error) {
	s.got = query
	return s.result, s.err
}

// TestGetChannelSessionServesDeepLink pins the single-session endpoint the
// console uses when a copied link points outside the current list page.
func TestGetChannelSessionServesDeepLink(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &stubChannelSessionLister{result: &types.PageResult{
		Total: 1,
		Data: []*types.SessionListItem{{
			Session:    types.Session{ID: "s1", Title: "群里的问题"},
			IMPlatform: "wecom",
		}},
	}}
	h := &ChannelSessionHandler{sessions: stub}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/channel-sessions/:session_id", h.GetChannelSession)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/channel-sessions/s1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if stub.got == nil || stub.got.SessionID != "s1" || stub.got.Source != types.ChannelWecom {
		t.Fatalf("query = %+v, want session s1 from wecom", stub.got)
	}
	if !strings.Contains(w.Body.String(), `"im_platform":"wecom"`) {
		t.Fatalf("body = %s", w.Body.String())
	}

	stub.result = &types.PageResult{Total: 0, Data: []*types.SessionListItem{}}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/channel-sessions/missing", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing status = %d, want 404", w.Code)
	}
}

// TestListChannelSessionsPassesFiltersAndCapsPageSize pins the external list
// endpoint: filters reach the session service, the source is always wecom, and
// an oversized page is rejected instead of forwarding an unbounded query.
func TestListChannelSessionsPassesFiltersAndCapsPageSize(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &stubChannelSessionLister{result: &types.PageResult{
		Total: 3, Page: 2, PageSize: 50,
		Data: []*types.SessionListItem{},
	}}
	h := &ChannelSessionHandler{sessions: stub}
	r := gin.New()
	r.Use(middleware.ErrorHandler())
	r.GET("/channel-sessions", h.ListChannelSessions)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/channel-sessions?page=2&page_size=50&agent_id=a1&keyword=hello&chat_id=c1&chat_kind=group&days=7", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if stub.got == nil {
		t.Fatal("session service was not called")
	}
	if stub.got.Source != types.ChannelWecom || stub.got.AgentID != "a1" ||
		stub.got.Keyword != "hello" || stub.got.ChatID != "c1" || stub.got.ChatKind != "group" ||
		stub.got.Page != 2 || stub.got.PageSize != 50 || stub.got.UpdatedAfter.IsZero() {
		t.Fatalf("query = %+v", stub.got)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/channel-sessions?page_size=101", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("oversized page status = %d, want 400", w.Code)
	}
}
