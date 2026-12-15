package handler

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
)

// ChannelSessionIdentityResolver is the slice of the identity service the
// console handler needs; kept narrow so tests can stub it.
type ChannelSessionIdentityResolver interface {
	ResolveSessionIdentities(ctx context.Context, sessionIDs []string) map[string]service.ChannelIdentity
	SetLabel(
		ctx context.Context, sessionID, displayName, updatedBy string,
	) (*service.ChannelIdentity, error)
	ClearLabel(ctx context.Context, sessionID string) (bool, error)
	SessionExists(ctx context.Context, sessionID string) (bool, error)
}

// ChannelSessionHandler serves the read-only admin surface over IM channel
// sessions (see docs/specs/2026-12-14-channel-session-console.md).
type ChannelSessionHandler struct {
	resolver ChannelSessionIdentityResolver
	sessions interfaces.SessionService
}

// NewChannelSessionHandler builds the handler.
func NewChannelSessionHandler(
	resolver *service.ChannelIdentityService, sessions interfaces.SessionService,
) *ChannelSessionHandler {
	return &ChannelSessionHandler{resolver: resolver, sessions: sessions}
}

// maxIdentityLookup bounds one batch so a single request cannot fan out into
// hundreds of contact lookups; the console pages at most 100 sessions at a
// time, so 50 covers one batch comfortably.
const maxIdentityLookup = 50

// ResolveIdentities godoc
// @Summary      批量解析渠道会话发送人身份
// @Description  把企微渠道会话的加密 open_userid 解析为成员姓名（仅管理员）。未配置通讯录应用、
// @Description  成员不在应用可见范围或解析失败时返回 reason，前端按未解析展示。
// @Tags         渠道会话
// @Produce      json
// @Param        ids  query  string  true  "会话 ID 列表（逗号分隔，最多 50 个）"
// @Success      200  {object}  handler.ChannelIdentityResponse
// @Failure      400  {object}  errors.AppError  "请求参数错误"
// @Failure      403  {object}  errors.AppError  "需要空间管理员权限"
// @Router       /channel-sessions/identities [get]
func (h *ChannelSessionHandler) ResolveIdentities(c *gin.Context) {
	raw := strings.TrimSpace(c.Query("ids"))
	if raw == "" {
		_ = c.Error(errors.NewBadRequestError("ids is required"))
		return
	}
	parts := strings.Split(raw, ",")
	ids := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		_ = c.Error(errors.NewBadRequestError("ids is required"))
		return
	}
	if len(ids) > maxIdentityLookup {
		_ = c.Error(errors.NewBadRequestError(
			"ids accepts at most 50 sessions per request"))
		return
	}

	data := h.resolver.ResolveSessionIdentities(c.Request.Context(), ids)
	c.JSON(http.StatusOK, ChannelIdentityResponse{Success: true, Data: data})
}

// ListChannelSessions godoc
// @Summary      列出企微渠道会话
// @Description  分页列出企微渠道会话，支持 Agent、关键字、群/单聊与最近 N 天筛选。JWT 需要空间管理员，API key 需要 full-access。
// @Tags         渠道会话
// @Produce      json
// @Param        page       query  int     false  "页码"
// @Param        page_size  query  int     false  "每页数量（最多 100）"
// @Param        agent_id   query  string  false  "按 Agent 过滤"
// @Param        keyword    query  string  false  "标题关键字"
// @Param        chat_id    query  string  false  "按群/单聊 ID 过滤"
// @Param        chat_kind  query  string  false  "direct 或 group"
// @Param        days       query  int     false  "最近 N 天（1-365）"
// @Success      200  {object}  handler.ChannelSessionListResponse
// @Failure      403  {object}  errors.AppError  "需要空间管理员或 full-access API key"
// @Router       /channel-sessions [get]
func (h *ChannelSessionHandler) ListChannelSessions(c *gin.Context) {
	if h.sessions == nil {
		_ = c.Error(errors.NewInternalServerError("session service unavailable"))
		return
	}
	var pagination types.Pagination
	if err := c.ShouldBindQuery(&pagination); err != nil {
		_ = c.Error(errors.NewBadRequestError(err.Error()))
		return
	}
	if pagination.PageSize < 1 {
		pagination.PageSize = 20
	}
	if pagination.PageSize > 100 {
		_ = c.Error(errors.NewBadRequestError("page_size must be at most 100"))
		return
	}
	chatKind := c.Query("chat_kind")
	if chatKind != "" && chatKind != "direct" && chatKind != "group" {
		_ = c.Error(errors.NewBadRequestError("chat_kind must be direct or group"))
		return
	}
	var updatedAfter time.Time
	if rawDays := c.Query("days"); rawDays != "" {
		days, parseErr := strconv.Atoi(rawDays)
		if parseErr != nil || days < 1 || days > 365 {
			_ = c.Error(errors.NewBadRequestError("days must be between 1 and 365"))
			return
		}
		updatedAfter = time.Now().AddDate(0, 0, -days)
	}
	result, err := h.sessions.ListSessions(c.Request.Context(), &types.SessionListQuery{
		Source:       types.ChannelWecom,
		AgentID:      strings.TrimSpace(c.Query("agent_id")),
		Keyword:      strings.TrimSpace(c.Query("keyword")),
		ChatID:       strings.TrimSpace(c.Query("chat_id")),
		ChatKind:     chatKind,
		UpdatedAfter: updatedAfter,
		Page:         pagination.Page,
		PageSize:     pagination.PageSize,
	})
	if err != nil {
		if appErr, ok := err.(*errors.AppError); ok {
			_ = c.Error(appErr)
			return
		}
		logger.ErrorWithFields(c.Request.Context(), err, nil)
		_ = c.Error(errors.NewInternalServerError("failed to list channel sessions"))
		return
	}
	items, _ := result.Data.([]*types.SessionListItem)
	c.JSON(http.StatusOK, ChannelSessionListResponse{
		Success:  true,
		Data:     items,
		Total:    result.Total,
		Page:     result.Page,
		PageSize: result.PageSize,
	})
}

// ChannelSessionListResponse is the body of ListChannelSessions.
type ChannelSessionListResponse struct {
	Success  bool                     `json:"success"`
	Data     []*types.SessionListItem `json:"data"`
	Total    int64                    `json:"total"`
	Page     int                      `json:"page"`
	PageSize int                      `json:"page_size"`
}

// GetChannelSession godoc
// @Summary      获取单个渠道会话
// @Description  按会话 ID 打开一条企微渠道会话（用于复制链接深链），返回与列表一致的行（仅管理员）。
// @Tags         渠道会话
// @Produce      json
// @Param        session_id  path  string  true  "会话 ID"
// @Success      200  {object}  handler.ChannelSessionResponse
// @Failure      403  {object}  errors.AppError  "需要空间管理员权限"
// @Failure      404  {object}  errors.AppError  "会话不存在"
// @Router       /channel-sessions/{session_id} [get]
func (h *ChannelSessionHandler) GetChannelSession(c *gin.Context) {
	sessionID := strings.TrimSpace(c.Param("session_id"))
	if sessionID == "" {
		_ = c.Error(errors.NewBadRequestError("session_id is required"))
		return
	}
	if h.sessions == nil {
		_ = c.Error(errors.NewInternalServerError("session service unavailable"))
		return
	}
	result, err := h.sessions.ListSessions(c.Request.Context(), &types.SessionListQuery{
		SessionID: sessionID,
		Source:    types.ChannelWecom,
		Page:      1,
		PageSize:  1,
	})
	if err != nil {
		if appErr, ok := err.(*errors.AppError); ok {
			_ = c.Error(appErr)
			return
		}
		logger.ErrorWithFields(c.Request.Context(), err, map[string]interface{}{
			"session_id": secutils.SanitizeForLog(sessionID),
		})
		_ = c.Error(errors.NewInternalServerError("failed to load channel session"))
		return
	}
	items, _ := result.Data.([]*types.SessionListItem)
	if result.Total == 0 || len(items) == 0 {
		_ = c.Error(errors.NewNotFoundError("session not found"))
		return
	}
	c.JSON(http.StatusOK, ChannelSessionResponse{Success: true, Data: items[0]})
}

// ChannelSessionResponse is the body of GetChannelSession.
type ChannelSessionResponse struct {
	Success bool                   `json:"success"`
	Data    *types.SessionListItem `json:"data"`
}

// ChannelIdentityResponse is the body of ResolveIdentities.
type ChannelIdentityResponse struct {
	Success bool                               `json:"success"`
	Data    map[string]service.ChannelIdentity `json:"data"`
}

// SetChannelLabelRequest is the body of PUT /channel-sessions/labels.
type SetChannelLabelRequest struct {
	// Session whose sender receives the remark (the sender is resolved from
	// the session server-side; the raw open_userid is never accepted).
	SessionID string `json:"session_id" binding:"required"`
	// Operator-assigned display name, 1-64 visible characters.
	DisplayName string `json:"display_name" binding:"required"`
}

// ChannelLabelResponse is the body of SetLabel.
type ChannelLabelResponse struct {
	Success bool                     `json:"success"`
	Data    *service.ChannelIdentity `json:"data,omitempty"`
}

// ClearChannelLabelResponse is the body of ClearLabel.
type ClearChannelLabelResponse struct {
	Success bool `json:"success"`
	Removed bool `json:"removed"`
}

// SetChannelLabel godoc
// @Summary      设置渠道会话发送人备注名
// @Description  给渠道会话的发送人设置一个仅管理员可见的备注名，优先于企微通讯录解析结果（仅管理员）。
// @Tags         渠道会话
// @Accept       json
// @Produce      json
// @Param        request  body      handler.SetChannelLabelRequest  true  "{session_id, display_name}"
// @Success      200      {object}  handler.ChannelLabelResponse  "备注已保存"
// @Failure      400      {object}  errors.AppError  "参数错误或该会话无法解析发送人"
// @Failure      403      {object}  errors.AppError  "需要空间管理员权限"
// @Failure      404      {object}  errors.AppError  "会话不存在"
// @Router       /channel-sessions/labels [put]
func (h *ChannelSessionHandler) SetLabel(c *gin.Context) {
	var request SetChannelLabelRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		_ = c.Error(errors.NewBadRequestError(err.Error()))
		return
	}
	ctx := c.Request.Context()
	operator, _ := types.UserIDFromContext(ctx)
	identity, err := h.resolver.SetLabel(ctx, request.SessionID, request.DisplayName, operator)
	if err != nil {
		writeChannelLabelError(c, err)
		return
	}
	logger.Infof(ctx, "[channel-console] label set by %s for session %s",
		operator, request.SessionID)
	auditChannelConsole(c, types.AuditActionChannelLabelSet, "channel_session", request.SessionID,
		map[string]any{"display_name": identity.DisplayName})
	c.JSON(http.StatusOK, ChannelLabelResponse{Success: true, Data: identity})
}

// ClearChannelLabel godoc
// @Summary      清除渠道会话发送人备注名
// @Description  移除某个渠道会话发送人的备注名，之后回退到企微通讯录解析（仅管理员）。
// @Tags         渠道会话
// @Produce      json
// @Param        session_id  path  string  true  "会话 ID"
// @Success      200  {object}  handler.ClearChannelLabelResponse  "已清除或本来就没有"
// @Failure      403  {object}  errors.AppError  "需要空间管理员权限"
// @Failure      404  {object}  errors.AppError  "会话不存在"
// @Router       /channel-sessions/labels/{session_id} [delete]
func (h *ChannelSessionHandler) ClearLabel(c *gin.Context) {
	sessionID := strings.TrimSpace(c.Param("session_id"))
	if sessionID == "" {
		_ = c.Error(errors.NewBadRequestError("session_id is required"))
		return
	}
	ctx := c.Request.Context()
	removed, err := h.resolver.ClearLabel(ctx, sessionID)
	if err != nil {
		writeChannelLabelError(c, err)
		return
	}
	operator, _ := types.UserIDFromContext(ctx)
	logger.Infof(ctx, "[channel-console] label cleared by %s for session %s (removed=%t)",
		operator, sessionID, removed)
	auditChannelConsole(c, types.AuditActionChannelLabelCleared, "channel_session", sessionID,
		map[string]any{"removed": removed})
	c.JSON(http.StatusOK, ClearChannelLabelResponse{Success: true, Removed: removed})
}

func writeChannelLabelError(c *gin.Context, err error) {
	switch {
	case stderrors.Is(err, service.ErrChannelSessionNotFound):
		_ = c.Error(errors.NewNotFoundError("session not found"))
	case stderrors.Is(err, service.ErrChannelLabelUnsupported),
		stderrors.Is(err, service.ErrChannelLabelInvalidName):
		_ = c.Error(errors.NewBadRequestError(err.Error()))
	default:
		logger.ErrorWithFields(c.Request.Context(), err, nil)
		_ = c.Error(errors.NewInternalServerError("failed to update channel label"))
	}
}

// auditChannelConsole records an admin console action in the tenant audit
// feed (empty scope type keeps it visible to ListTenantAuditLog). Audit is
// best-effort: failures are logged and never affect the business response.
func auditChannelConsole(
	c *gin.Context, action types.AuditAction, targetType, targetID string, details map[string]any,
) {
	svc := middleware.AuditServiceFromContext(c)
	if svc == nil {
		return
	}
	ctx := c.Request.Context()
	caller := types.CallerFromContext(ctx)
	tenantID := caller.TenantID
	if tenantID == 0 {
		tenantID, _ = types.TenantIDFromContext(ctx)
	}
	data, err := json.Marshal(details)
	if err != nil {
		return
	}
	entry := &types.AuditLog{
		TenantID: tenantID, ActorUserID: caller.UserID, ActorRole: string(caller.Role), Action: action,
		TargetType: targetType, TargetID: targetID,
		RequestPath: c.FullPath(), RequestMethod: c.Request.Method,
		Outcome: types.AuditOutcomeSuccess, Details: types.JSON(data),
	}
	if err := svc.Log(ctx, entry); err != nil {
		logger.Warnf(ctx, "[channel-console] audit write failed: %v", err)
	}
}

// ChannelExportRequest is the body of POST /channel-sessions/exports. The
// files themselves are rendered in the browser; this call only records the
// audit event so exports are traceable to an operator.
type ChannelExportRequest struct {
	// One of csv / markdown / json.
	Kind string `json:"kind" binding:"required"`
	// Session id for single-transcript exports; empty for list CSV.
	SessionID string `json:"session_id"`
	// Number of rows or messages included in the export.
	Count int `json:"count"`
}

// RecordExport godoc
// @Summary      记录渠道会话导出审计
// @Description  管理员在渠道会话台导出 CSV 或单会话 Markdown/JSON 时上报一条审计事件（记录操作人、会话与条数）。
// @Tags         渠道会话
// @Accept       json
// @Produce      json
// @Param        request  body      handler.ChannelExportRequest  true  "{kind, session_id, count}"
// @Success      200      {object}  map[string]interface{}  "已记录"
// @Failure      400      {object}  errors.AppError  "参数错误"
// @Failure      403      {object}  errors.AppError  "需要空间管理员权限"
// @Router       /channel-sessions/exports [post]
func (h *ChannelSessionHandler) RecordExport(c *gin.Context) {
	var request ChannelExportRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		_ = c.Error(errors.NewBadRequestError(err.Error()))
		return
	}
	switch request.Kind {
	case "csv", "markdown", "json":
	default:
		_ = c.Error(errors.NewBadRequestError("kind must be csv, markdown or json"))
		return
	}
	if request.Count < 0 || request.Count > 100000 {
		_ = c.Error(errors.NewBadRequestError("count is out of range"))
		return
	}
	targetType, targetID := "channel_export", ""
	if request.SessionID != "" {
		targetType, targetID = "channel_session", request.SessionID
		if h.resolver != nil {
			exists, err := h.resolver.SessionExists(c.Request.Context(), request.SessionID)
			if err != nil {
				_ = c.Error(errors.NewInternalServerError("cannot verify channel session"))
				return
			}
			if !exists {
				_ = c.Error(errors.NewNotFoundError("channel session not found"))
				return
			}
		}
	}
	auditChannelConsole(c, types.AuditActionChannelExported, targetType, targetID, map[string]any{
		"kind":  request.Kind,
		"count": request.Count,
	})
	c.JSON(http.StatusOK, gin.H{"success": true})
}
