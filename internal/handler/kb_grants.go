package handler

import (
	"context"
	stderrors "errors"
	"net/http"
	"strings"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// KBGrantHandler exposes per-KB member access management. Every route is
// Admin+ and KB-write gated; the service additionally refuses grants to users
// outside the workspace.
type KBGrantHandler struct {
	permissions interfaces.KBPermissionService
	kbService   interfaces.KnowledgeBaseService
	userService interfaces.UserService
}

// NewKBGrantHandler creates the per-KB grant handler.
func NewKBGrantHandler(
	permissions interfaces.KBPermissionService,
	kbService interfaces.KnowledgeBaseService,
	userService interfaces.UserService,
) *KBGrantHandler {
	return &KBGrantHandler{permissions: permissions, kbService: kbService, userService: userService}
}

type kbGrantView struct {
	UserID     string              `json:"user_id"`
	Username   string              `json:"username,omitempty"`
	Email      string              `json:"email,omitempty"`
	Permission types.OrgMemberRole `json:"permission"`
	CreatedAt  string              `json:"created_at,omitempty"`
}

type kbGrantListView struct {
	AccessMode  string        `json:"access_mode"`
	CreatorID   string        `json:"creator_id,omitempty"`
	KnowledgeID string        `json:"knowledge_base_id"`
	Grants      []kbGrantView `json:"grants"`
}

type kbGrantUpsertRequest struct {
	Permission types.OrgMemberRole `json:"permission"`
}

type kbAccessModeRequest struct {
	AccessMode string `json:"access_mode"`
}

// GetAccess godoc
// @Summary      查看知识库访问权限
// @Description  返回知识库的访问模式与成员授权列表（仅空间管理员与知识库创建者）
// @Tags         知识库
// @Produce      json
// @Param        id   path      string  true  "知识库 ID"
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /knowledge-bases/{id}/access [get]
func (h *KBGrantHandler) GetAccess(c *gin.Context) {
	ctx := c.Request.Context()
	kb, err := h.loadKB(ctx, c.Param("id"))
	if err != nil {
		_ = c.Error(err)
		return
	}
	grants, err := h.permissions.ListGrants(ctx, kb.TenantID, kb.ID)
	if err != nil {
		_ = c.Error(apperrors.NewInternalServerError("Failed to list knowledge base grants").WithDetails(err.Error()))
		return
	}
	views := make([]kbGrantView, 0, len(grants))
	ids := make([]string, 0, len(grants))
	for _, grant := range grants {
		if grant == nil {
			continue
		}
		ids = append(ids, grant.UserID)
	}
	var users map[string]*types.User
	if h.userService != nil && len(ids) > 0 {
		var usersErr error
		users, usersErr = h.userService.GetUsersByIDs(ctx, ids)
		if usersErr != nil {
			// Names are display sugar; the grant list itself is still useful.
			logger.Warnf(ctx, "[kb-grants] user name lookup failed: %v", usersErr)
		}
	}
	for _, grant := range grants {
		if grant == nil {
			continue
		}
		view := kbGrantView{
			UserID:     grant.UserID,
			Permission: grant.Permission,
			CreatedAt:  grant.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
		}
		if user := users[grant.UserID]; user != nil {
			view.Username = user.Username
			view.Email = user.Email
		}
		views = append(views, view)
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": kbGrantListView{
		AccessMode:  types.NormalizeKBAccessMode(kb.AccessMode),
		CreatorID:   kb.CreatorID,
		KnowledgeID: kb.ID,
		Grants:      views,
	}})
}

// UpsertGrant godoc
// @Summary      新增或修改知识库成员权限
// @Description  给成员授予 viewer 或 editor 权限（仅空间管理员）
// @Tags         知识库
// @Accept       json
// @Produce      json
// @Param        id        path      string               true   "知识库 ID"
// @Param        user_id   path      string               true   "成员 ID"
// @Param        request   body      handler.kbGrantUpsertRequest true "权限"
// @Success      200       {object}  map[string]interface{}
// @Security     Bearer
// @Router       /knowledge-bases/{id}/grants/{user_id} [put]
func (h *KBGrantHandler) UpsertGrant(c *gin.Context) {
	ctx := c.Request.Context()
	kb, err := h.loadKB(ctx, c.Param("id"))
	if err != nil {
		_ = c.Error(err)
		return
	}
	var req kbGrantUpsertRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewBadRequestError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	actor, _ := types.UserIDFromContext(ctx)
	grant, err := h.permissions.SetGrant(ctx, kb.TenantID, kb.ID, c.Param("user_id"), req.Permission, actor)
	if err != nil {
		switch {
		case stderrors.Is(err, service.ErrKBGrantInvalidUser),
			stderrors.Is(err, service.ErrKBGrantInvalidPermission):
			_ = c.Error(apperrors.NewBadRequestError(err.Error()))
		default:
			_ = c.Error(apperrors.NewInternalServerError("Failed to save knowledge base grant").
				WithDetails(err.Error()))
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": kbGrantView{
		UserID:     grant.UserID,
		Permission: grant.Permission,
	}})
}

// DeleteGrant godoc
// @Summary      移除知识库成员权限
// @Tags         知识库
// @Produce      json
// @Param        id       path      string  true  "知识库 ID"
// @Param        user_id  path      string  true  "成员 ID"
// @Success      200      {object}  map[string]interface{}
// @Security     Bearer
// @Router       /knowledge-bases/{id}/grants/{user_id} [delete]
func (h *KBGrantHandler) DeleteGrant(c *gin.Context) {
	ctx := c.Request.Context()
	kb, err := h.loadKB(ctx, c.Param("id"))
	if err != nil {
		_ = c.Error(err)
		return
	}
	if err := h.permissions.RemoveGrant(ctx, kb.TenantID, kb.ID, c.Param("user_id")); err != nil {
		if stderrors.Is(err, repository.ErrKBGrantNotFound) {
			_ = c.Error(apperrors.NewNotFoundError("Grant not found"))
			return
		}
		_ = c.Error(apperrors.NewInternalServerError("Failed to remove knowledge base grant").WithDetails(err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// SetAccessMode godoc
// @Summary      切换知识库访问模式
// @Description  workspace（空间内全部可见，默认）或 restricted（仅管理员、创建者与授权成员可见）
// @Tags         知识库
// @Accept       json
// @Produce      json
// @Param        id       path      string                true  "知识库 ID"
// @Param        request  body      handler.kbAccessModeRequest true "访问模式"
// @Success      200      {object}  map[string]interface{}
// @Security     Bearer
// @Router       /knowledge-bases/{id}/access-mode [patch]
func (h *KBGrantHandler) SetAccessMode(c *gin.Context) {
	ctx := c.Request.Context()
	kb, err := h.loadKB(ctx, c.Param("id"))
	if err != nil {
		_ = c.Error(err)
		return
	}
	var req kbAccessModeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewBadRequestError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	raw := strings.ToLower(strings.TrimSpace(req.AccessMode))
	if raw != types.KBAccessModeWorkspace && raw != types.KBAccessModeRestricted {
		_ = c.Error(apperrors.NewBadRequestError("access_mode must be workspace or restricted"))
		return
	}
	mode := types.NormalizeKBAccessMode(raw)
	actor, _ := types.UserIDFromContext(ctx)
	updated, err := h.permissions.SetAccessMode(ctx, kb, mode, actor)
	if err != nil {
		_ = c.Error(apperrors.NewInternalServerError("Failed to update access mode").WithDetails(err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"access_mode": updated.AccessMode}})
}

// loadKB resolves the path id inside the caller's workspace. The route guard
// already checked access, so a miss here is a 404 rather than a 403.
// The comparison uses the original caller tenant, not the request's execution
// tenant: KBAccess rewrites the latter to the KB's owning workspace, which
// would otherwise let an admin of a workspace the KB is shared with manage the
// owner's grants and access mode.
func (h *KBGrantHandler) loadKB(ctx context.Context, id string) (*types.KnowledgeBase, error) {
	if id == "" {
		return nil, apperrors.NewBadRequestError("Knowledge base ID cannot be empty")
	}
	callerTenantID := types.CallerFromContext(ctx).TenantID
	kb, err := h.kbService.GetKnowledgeBaseByID(ctx, id)
	if err != nil {
		if stderrors.Is(err, repository.ErrKnowledgeBaseNotFound) {
			return nil, apperrors.NewNotFoundError("knowledge base not found")
		}
		return nil, apperrors.NewInternalServerError(err.Error())
	}
	if kb.TenantID != callerTenantID {
		return nil, apperrors.NewNotFoundError("knowledge base not found")
	}
	return kb, nil
}
