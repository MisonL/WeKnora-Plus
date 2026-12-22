package router

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/handler"
)

// RegisterChannelSessionRoutes serves the admin-only console surface over IM
// channel sessions. JWT callers need Admin+; the read endpoints additionally
// accept a full-access API key so external integrations can review channel
// conversations, while remarks and export audits stay human-admin only.
func RegisterChannelSessionRoutes(r *gin.RouterGroup, h *handler.ChannelSessionHandler, g *rbacGuards) {
	admin := r.Group("/channel-sessions", g.Admin())
	g.apiKeyRoute(admin, http.MethodGet, "", apiKeyFullAccess(), h.ListChannelSessions)
	g.apiKeyRoute(admin, http.MethodGet, "/identities", apiKeyFullAccess(), h.ResolveIdentities)
	g.apiKeyRoute(admin, http.MethodGet, "/:session_id", apiKeyFullAccess(), h.GetChannelSession)
	admin.PUT("/labels", h.SetLabel)
	admin.DELETE("/labels/:session_id", h.ClearLabel)
	admin.POST("/exports", h.RecordExport)
}
