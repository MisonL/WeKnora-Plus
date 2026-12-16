package session

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type kbVisibilityKBService struct {
	interfaces.KnowledgeBaseService
	kb *types.KnowledgeBase
}

func (s *kbVisibilityKBService) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

type kbVisibilityPermissions struct {
	interfaces.KBPermissionService
	grants map[string]types.OrgMemberRole
}

func (s *kbVisibilityPermissions) PermissionForUser(
	_ context.Context, _ string, userID string,
) (types.OrgMemberRole, bool, error) {
	role, ok := s.grants[userID]
	return role, ok, nil
}

type kbVisibilityKnowledge struct {
	knowledge *types.Knowledge
}

func (s *kbVisibilityKnowledge) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	return s.knowledge, nil
}

// TestEnsureExplicitKBTargetsVisibleChecksKnowledgeIDs pins the document-target
// path: a knowledge_id that belongs to a restricted KB must be rejected even
// when no kb_id was supplied.
func TestEnsureExplicitKBTargetsVisibleChecksKnowledgeIDs(t *testing.T) {
	h := &Handler{
		knowledgebaseService: &kbVisibilityKBService{kb: &types.KnowledgeBase{
			ID: "kb-r", TenantID: 1, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		}},
		kbPermissionService: &kbVisibilityPermissions{grants: map[string]types.OrgMemberRole{}},
		knowledgeLookup: &kbVisibilityKnowledge{knowledge: &types.Knowledge{
			ID: "doc-1", TenantID: 1, KnowledgeBaseID: "kb-r",
		}},
	}
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 1, UserID: "member", Role: types.TenantRoleContributor,
	})

	if err := h.ensureExplicitKBTargetsVisible(ctx, nil, []string{"doc-1"}); err == nil {
		t.Fatal("document id from a restricted KB must be rejected without a grant")
	}

	h.kbPermissionService.(*kbVisibilityPermissions).grants["member"] = types.OrgRoleViewer
	if err := h.ensureExplicitKBTargetsVisible(ctx, nil, []string{"doc-1"}); err != nil {
		t.Fatalf("viewer grant should admit the document target: %v", err)
	}
}

// TestTagScopeKnowledgeBaseIDsFeedVisibilityCheck pins the tag-scope path:
// scoped tag targets never enter kb_ids, so their KB ids must be extracted and
// checked explicitly or a restricted KB can be reached through tag filters.
func TestTagScopeKnowledgeBaseIDsFeedVisibilityCheck(t *testing.T) {
	h := &Handler{
		knowledgebaseService: &kbVisibilityKBService{kb: &types.KnowledgeBase{
			ID: "kb-r", TenantID: 1, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		}},
		kbPermissionService: &kbVisibilityPermissions{grants: map[string]types.OrgMemberRole{}},
	}
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 1, UserID: "member", Role: types.TenantRoleContributor,
	})
	tagKBIDs := tagScopeKnowledgeBaseIDs([]types.TagScope{{KnowledgeBaseID: "kb-r", TagIDs: []string{"t1"}}})
	if len(tagKBIDs) != 1 || tagKBIDs[0] != "kb-r" {
		t.Fatalf("tagScopeKnowledgeBaseIDs = %v, want [kb-r]", tagKBIDs)
	}
	if err := h.ensureExplicitKBTargetsVisible(ctx, tagKBIDs, nil); err == nil {
		t.Fatal("tag scope on a restricted KB must be rejected without a grant")
	}
	h.kbPermissionService.(*kbVisibilityPermissions).grants["member"] = types.OrgRoleViewer
	if err := h.ensureExplicitKBTargetsVisible(ctx, tagKBIDs, nil); err != nil {
		t.Fatalf("viewer grant should admit the tag scope: %v", err)
	}
}

type kbVisibilitySession struct {
	interfaces.SessionService
	session *types.Session
}

func (s *kbVisibilitySession) GetOwnedSession(
	context.Context, string,
) (*types.Session, error) {
	return s.session, nil
}

// TestParseQARequestRejectsRestrictedTagScope pins the wiring: a tag mention
// carries its parent KB outside kb_ids, so parseQARequest must run that KB
// through the restricted-access check. Deleting the tagKBIDs gate from
// parseQARequest lets this request proceed past the access check.
func TestParseQARequestRejectsRestrictedTagScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &Handler{
		sessionService: &kbVisibilitySession{session: &types.Session{ID: "s1", TenantID: 1}},
		knowledgebaseService: &kbVisibilityKBService{kb: &types.KnowledgeBase{
			ID: "kb-r", TenantID: 1, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		}},
		kbPermissionService: &kbVisibilityPermissions{grants: map[string]types.OrgMemberRole{}},
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Params = gin.Params{{Key: "session_id", Value: "s1"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/sessions/s1/knowledge-qa",
		strings.NewReader(`{"query":"hi","mentioned_items":[{"id":"tag-1","type":"tag","kb_id":"kb-r"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 1, UserID: "member", Role: types.TenantRoleContributor,
	})
	c.Request = c.Request.WithContext(ctx)

	_, _, err := h.parseQARequest(c, "test")
	require.Error(t, err)
	var appErr *apperrors.AppError
	require.ErrorAs(t, err, &appErr, "tag scope on a restricted KB must be rejected, got %T: %v", err, err)
}

// TestSearchKnowledgeRejectsRestrictedTagScope pins the retrieval endpoint's
// own tag-scope gate. SearchKnowledge is a separate entry point from chat:
// removing its targetKBIDs check leaves the request reaching retrieval.
func TestSearchKnowledgeRejectsRestrictedTagScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &Handler{
		knowledgebaseService: &kbVisibilityKBService{kb: &types.KnowledgeBase{
			ID: "kb-r", TenantID: 1, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		}},
		kbPermissionService: &kbVisibilityPermissions{grants: map[string]types.OrgMemberRole{}},
	}
	r := gin.New()
	r.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := types.WithCaller(c.Request.Context(), types.Caller{
			TenantID: 1, UserID: "member", Role: types.TenantRoleContributor,
		})
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	r.POST("/knowledge-search", h.SearchKnowledge)

	req := httptest.NewRequest(http.MethodPost, "/knowledge-search",
		strings.NewReader(`{"query":"hi","mentioned_items":[{"id":"tag-1","type":"tag","kb_id":"kb-r"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusForbidden, w.Code, "body=%s", w.Body.String())
}

// TestApplyFollowUpMentionsDropsRestrictedTagScope pins the steer follow-up
// path: a tag mention whose parent KB is restricted without a grant is rolled
// back with the rest of that mention batch.
func TestApplyFollowUpMentionsDropsRestrictedTagScope(t *testing.T) {
	h := &Handler{
		knowledgebaseService: &kbVisibilityKBService{kb: &types.KnowledgeBase{
			ID: "kb-r", TenantID: 1, AccessMode: types.KBAccessModeRestricted, CreatorID: "creator",
		}},
		kbPermissionService: &kbVisibilityPermissions{grants: map[string]types.OrgMemberRole{}},
	}
	followUp := &qaRequestContext{}
	ctx := types.WithCaller(context.Background(), types.Caller{
		TenantID: 1, UserID: "member", Role: types.TenantRoleContributor,
	})
	h.applyFollowUpMentions(ctx, followUp, []interface{}{
		map[string]interface{}{"id": "tag-1", "type": "tag", "kb_id": "kb-r"},
	})
	require.Empty(t, followUp.knowledgeBaseIDs)
	require.Empty(t, followUp.tagScopes)
	require.Empty(t, followUp.tagIDs)
}
