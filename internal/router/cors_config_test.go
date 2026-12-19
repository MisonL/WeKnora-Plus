package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// A wildcard origin combined with credentials is rejected by browsers, and the
// cookie session is host-only + SameSite=Lax and same-origin by construction.
// The CORS policy must therefore never emit Access-Control-Allow-Credentials.
func TestCORSWildcardNeverCarriesCredentials(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(cors.New(corsConfig()))
	r.GET("/ping", func(c *gin.Context) { c.String(http.StatusOK, "pong") })

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set("Origin", "https://other.example")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
}

func TestCORSConfigStaysHeaderBased(t *testing.T) {
	cfg := corsConfig()
	require.False(t, cfg.AllowCredentials, "wildcard origins must not allow credentials")
	require.Contains(t, cfg.AllowHeaders, "Authorization")
	require.Contains(t, cfg.AllowHeaders, "X-API-Key")
	require.Contains(t, cfg.AllowHeaders, "X-Embed-Session")
	require.Contains(t, cfg.ExposeHeaders, "Retry-After")
}
