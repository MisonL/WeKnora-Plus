package session

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type boundKeySessionStub struct {
	interfaces.SessionService
	session *types.Session
}

func (s *boundKeySessionStub) GetOwnedSession(context.Context, string) (*types.Session, error) {
	return s.session, nil
}

// A key pinned to one agent must not be able to start a run with another
// agent, even when its capabilities would otherwise allow chatting with any.
func TestAgentChatRejectsAnAPIBoundKeyNamingAnotherAgent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &Handler{sessionService: &boundKeySessionStub{session: &types.Session{ID: "session-1"}}}
	router := gin.New()
	router.Use(middleware.ErrorHandler())
	router.POST("/agent-chat/:session_id", h.AgentQA)

	body, err := json.Marshal(CreateKnowledgeQARequest{Query: "hello", AgentID: "agent-b"})
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/agent-chat/session-1", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(types.WithTenantAPIKeyScope(request.Context(), types.TenantAPIKeyScope{
		ScopeType:  types.APIKeyScopeTenant,
		FullAccess: true,
		AgentID:    "agent-a",
	}))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	assert.Contains(t, response.Body.String(), "does not allow this agent")
}
