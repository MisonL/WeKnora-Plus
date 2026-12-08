package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withBuildIdentity pins the ldflags-injected identity for a test and
// restores the previous values afterwards.
func withBuildIdentity(t *testing.T, version, releaseTag, commitID string) {
	t.Helper()
	prevVersion, prevTag, prevCommit := Version, ReleaseTag, CommitID
	Version, ReleaseTag, CommitID = version, releaseTag, commitID
	t.Cleanup(func() { Version, ReleaseTag, CommitID = prevVersion, prevTag, prevCommit })
}

func serveComponents(t *testing.T, method func(*gin.Context)) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/system/components", method)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/system/components", nil)
	engine.ServeHTTP(rec, req)
	return rec
}

func TestSystemComponentsReportsBuildIdentity(t *testing.T) {
	withBuildIdentity(t, "0.9.1-r37", "weknora-plus-v0.9.1-r37", "0123456789abcdef0123456789abcdef01234567")
	// No docreader is wired: the row must render unreachable without failing.
	handler := &SystemHandler{}

	rec := serveComponents(t, handler.GetSystemComponents)
	require.Equal(t, http.StatusOK, rec.Code)

	var payload struct {
		Code int                      `json:"code"`
		Data SystemComponentsResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, "0.9.1-r37", payload.Data.App.Version)
	assert.Equal(t, "weknora-plus-v0.9.1-r37", payload.Data.App.ReleaseTag)
	assert.Equal(t, "0123456789abcdef0123456789abcdef01234567", payload.Data.App.CommitID)
	assert.False(t, payload.Data.DocReader.Reachable)
	assert.Contains(t, []string{"process", "docker", "kubernetes"}, payload.Data.Runtime.Shape)
	assert.Contains(t, []string{"sqlite", "postgres"}, payload.Data.Database.Dialect)
}

func TestAnonymousComponentsIsOffByDefault(t *testing.T) {
	withBuildIdentity(t, "0.9.1-r37", "weknora-plus-v0.9.1-r37", "secretcommitsha")
	t.Setenv("SYSTEM_COMPONENTS_ANONYMOUS", "")
	handler := &SystemHandler{}

	rec := serveComponents(t, handler.GetAnonymousComponents)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.NotContains(t, rec.Body.String(), "0.9.1-r37")
}

func TestAnonymousComponentsOmitsCommitWhenEnabled(t *testing.T) {
	withBuildIdentity(t, "0.9.1-r37", "weknora-plus-v0.9.1-r37", "secretcommitsha")
	t.Setenv("SYSTEM_COMPONENTS_ANONYMOUS", "true")
	handler := &SystemHandler{}

	rec := serveComponents(t, handler.GetAnonymousComponents)
	require.Equal(t, http.StatusOK, rec.Code)

	body := rec.Body.String()
	assert.Contains(t, body, "weknora-plus-v0.9.1-r37")
	// Version strings only: no commit hashes, no build time, no tenant data.
	assert.NotContains(t, body, "secretcommitsha")
	assert.NotContains(t, body, "commit_id")
	assert.NotContains(t, body, "build_time")
}
