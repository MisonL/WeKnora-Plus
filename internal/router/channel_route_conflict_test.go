package router

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestChannelSessionStaticParamSiblings pins that gin accepts the console's
// static listing endpoints next to the single-session parameter route.
func TestChannelSessionStaticParamSiblings(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/channel-sessions")
	g.GET("/identities", func(*gin.Context) {})
	require.NotPanics(t, func() {
		g.GET("/:session_id", func(*gin.Context) {})
	})
}
