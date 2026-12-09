package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/runtime"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// docReaderWithoutMetadata is a connected docreader whose transport cannot
// report a build identity: the HTTP transport has no GetVersionInfo.
type docReaderWithoutMetadata struct{ *docparser.HTTPDocumentReader }

func (docReaderWithoutMetadata) IsConnected() bool { return true }

// countingDocReader answers GetVersionInfo and records how often it was
// probed, so a missing cache is visible as a failed assertion.
type countingDocReader struct {
	*docparser.HTTPDocumentReader
	probes atomic.Int64
}

func (r *countingDocReader) IsConnected() bool { return true }

func (r *countingDocReader) GetVersionInfo(context.Context) (string, string, error) {
	r.probes.Add(1)
	return "0.9.1-r37", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", nil
}

// failingDocReader is connected but the identity probe always fails without a
// gRPC status: the docreader is not answering.
type failingDocReader struct {
	*docparser.HTTPDocumentReader
	probes atomic.Int64
}

func (*failingDocReader) IsConnected() bool { return true }

func (r *failingDocReader) GetVersionInfo(context.Context) (string, string, error) {
	r.probes.Add(1)
	return "", "", errors.New("probe timed out")
}

// oldDocReader answers the identity probe with Unimplemented, like docreader
// builds that predate GetInfo: alive, but without a build identity.
type oldDocReader struct {
	*docparser.HTTPDocumentReader
	probes atomic.Int64
}

func (*oldDocReader) IsConnected() bool { return true }

func (r *oldDocReader) GetVersionInfo(context.Context) (string, string, error) {
	r.probes.Add(1)
	return "", "", status.Error(codes.Unimplemented, "unknown method GetInfo")
}

// reconnectableDocReader is a full DocumentReader fake whose identity changes
// when Reconnect succeeds, so cache invalidation is observable end to end.
type reconnectableDocReader struct {
	interfaces.DocumentReader
	addr       atomic.Value // string
	probes     atomic.Int64
	reconnects atomic.Int64
}

func newReconnectableDocReader(version string) *reconnectableDocReader {
	r := &reconnectableDocReader{}
	r.addr.Store(version)
	return r
}

func (*reconnectableDocReader) IsConnected() bool { return true }

func (r *reconnectableDocReader) GetVersionInfo(context.Context) (string, string, error) {
	r.probes.Add(1)
	version := r.addr.Load().(string)
	return version, "commit-of-" + version, nil
}

func (r *reconnectableDocReader) Reconnect(addr string) error {
	r.reconnects.Add(1)
	// Simulate switching to a replacement server with a new identity.
	r.addr.Store("0.9.1-r38")
	return nil
}

func (r *reconnectableDocReader) ListEngines(context.Context, map[string]string) ([]types.ParserEngineInfo, error) {
	return nil, nil
}

// disconnectedDocReader is not connected; the identity probe must not run.
type disconnectedDocReader struct {
	*docparser.HTTPDocumentReader
	probes atomic.Int64
}

func (*disconnectedDocReader) IsConnected() bool { return false }

func (r *disconnectedDocReader) GetVersionInfo(context.Context) (string, string, error) {
	r.probes.Add(1)
	return "should-not-be-called", "", nil
}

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

// serveAnonymousComponents mounts the anonymous handler on the path the router
// registers it on (router.go: /health/components).
func serveAnonymousComponents(t *testing.T, method func(*gin.Context)) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/health/components", method)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health/components", nil)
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
	// Uptime is only reported when the process actually knows it; the desktop
	// entrypoint never marks the server started.
	if runtime.ServerStartedAt().IsZero() {
		assert.Nil(t, payload.Data.Runtime.UptimeSeconds)
		assert.NotContains(t, rec.Body.String(), "uptime_seconds")
	}
}

func TestConnectedDocReaderWithoutMetadataStaysReachable(t *testing.T) {
	handler := &SystemHandler{documentReader: docReaderWithoutMetadata{}}

	rec := serveComponents(t, handler.GetSystemComponents)
	require.Equal(t, http.StatusOK, rec.Code)

	var payload struct {
		Data SystemComponentsResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	// A connected HTTP docreader is reachable; it simply has no embedded
	// identity. Reporting it unreachable made acceptance scripts blame a
	// healthy deployment.
	assert.True(t, payload.Data.DocReader.Reachable)
	assert.Empty(t, payload.Data.DocReader.Version)
}

func TestDocReaderVersionProbeIsCached(t *testing.T) {
	reader := &countingDocReader{}
	handler := &SystemHandler{documentReader: reader}

	for range 2 {
		rec := serveComponents(t, handler.GetSystemComponents)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), "0.9.1-r37")
	}
	assert.Equal(t, int64(1), reader.probes.Load(),
		"the docreader identity probe must be cached; anonymous checks must not fan out per request")
}

func TestDocReaderProbeFailureKeepsLastKnownIdentityButReportsUnreachable(t *testing.T) {
	handler := &SystemHandler{documentReader: &failingDocReader{}}
	// A previous probe succeeded; the TTL has expired, and the next probe
	// fails. The known identity must survive the failure, but the row must
	// stop claiming the docreader is reachable.
	handler.docReaderVersion = docReaderVersionSnapshot{
		version: "0.9.1-r37", commitID: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
		reachable: true, at: time.Now().Add(-time.Minute),
	}

	rec := serveComponents(t, handler.GetSystemComponents)
	require.Equal(t, http.StatusOK, rec.Code)

	var payload struct {
		Data SystemComponentsResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.False(t, payload.Data.DocReader.Reachable,
		"a docreader that stops answering must not report reachable; deploy gates rely on it")
	assert.Equal(t, "0.9.1-r37", payload.Data.DocReader.Version,
		"the last known identity stays visible for diagnostics")
	assert.Equal(t, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", payload.Data.DocReader.CommitID)
}

func TestDocReaderProbeFailureIsCachedAndReportsUnreachable(t *testing.T) {
	reader := &failingDocReader{}
	handler := &SystemHandler{documentReader: reader}

	for range 2 {
		rec := serveComponents(t, handler.GetSystemComponents)
		require.Equal(t, http.StatusOK, rec.Code)

		var payload struct {
			Data SystemComponentsResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		assert.False(t, payload.Data.DocReader.Reachable,
			"a probe that gets no answer means unreachable")
		assert.Empty(t, payload.Data.DocReader.Version)
	}
	assert.Equal(t, int64(1), reader.probes.Load(),
		"a failed probe must be cached; otherwise every request pays the probe timeout")
}

func TestOldDocReaderWithoutGetInfoStaysReachable(t *testing.T) {
	reader := &oldDocReader{}
	handler := &SystemHandler{documentReader: reader}

	for range 2 {
		rec := serveComponents(t, handler.GetSystemComponents)
		require.Equal(t, http.StatusOK, rec.Code)

		var payload struct {
			Data SystemComponentsResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		// Unimplemented proves the server answered; it just predates GetInfo.
		assert.True(t, payload.Data.DocReader.Reachable)
		assert.Empty(t, payload.Data.DocReader.Version)
	}
	assert.Equal(t, int64(1), reader.probes.Load(), "the Unimplemented answer is cached too")
}

func TestDisconnectedDocReaderIsNotProbed(t *testing.T) {
	reader := &disconnectedDocReader{}
	handler := &SystemHandler{documentReader: reader}

	rec := serveComponents(t, handler.GetSystemComponents)
	require.Equal(t, http.StatusOK, rec.Code)

	var payload struct {
		Data SystemComponentsResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.False(t, payload.Data.DocReader.Reachable)
	assert.Equal(t, int64(0), reader.probes.Load(),
		"an unreachable docreader must not receive identity probes")
}

// serveReconnect drives the real ReconnectDocReader handler so the test
// exercises the wiring between a successful reconnect and the identity cache.
func serveReconnect(t *testing.T, handler *SystemHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.SystemAdminContextKey, true)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	})
	engine.POST("/system/docreader/reconnect", handler.ReconnectDocReader)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/system/docreader/reconnect", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(rec, req)
	return rec
}

func TestReconnectDocReaderInvalidatesDocReaderVersionCache(t *testing.T) {
	// Reconnect validates the address for SSRF; whitelist the test host.
	secutils.SetSSRFWhitelistFromRaw("docreader.test")
	t.Cleanup(func() { secutils.SetSSRFWhitelistFromRaw("") })

	reader := newReconnectableDocReader("0.9.1-r37")
	handler := &SystemHandler{documentReader: reader}

	// First request caches the current identity.
	rec := serveComponents(t, handler.GetSystemComponents)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "0.9.1-r37")
	require.Equal(t, int64(1), reader.probes.Load())

	// An operator reconnects to a replacement docreader; the handler must
	// drop the cached identity so the next request probes the new server
	// instead of serving the old answer for up to the TTL.
	reconnectRec := serveReconnect(t, handler, `{"addr":"docreader.test:50051"}`)
	require.Equal(t, http.StatusOK, reconnectRec.Code, reconnectRec.Body.String())
	assert.Contains(t, reconnectRec.Body.String(), `"code":0`)
	require.Equal(t, int64(1), reader.reconnects.Load())

	rec = serveComponents(t, handler.GetSystemComponents)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "0.9.1-r38",
		"a reconnect must drop the cached identity so the next request re-probes")
	assert.Equal(t, int64(2), reader.probes.Load())
}

func TestTypedNilDocReaderDoesNotPanic(t *testing.T) {
	handler := &SystemHandler{documentReader: (*docparser.GRPCDocumentReader)(nil)}

	rec := serveComponents(t, handler.GetSystemComponents)
	require.Equal(t, http.StatusOK, rec.Code)

	var payload struct {
		Data SystemComponentsResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.False(t, payload.Data.DocReader.Reachable)

	// Reconnect must refuse a typed-nil reader with an error response, not
	// panic on the nil receiver.
	secutils.SetSSRFWhitelistFromRaw("docreader.test")
	t.Cleanup(func() { secutils.SetSSRFWhitelistFromRaw("") })
	reconnectRec := serveReconnect(t, handler, `{"addr":"docreader.test:50051"}`)
	assert.Equal(t, http.StatusInternalServerError, reconnectRec.Code, reconnectRec.Body.String())
}

func TestAnonymousComponentsIsOffByDefault(t *testing.T) {
	withBuildIdentity(t, "0.9.1-r37", "weknora-plus-v0.9.1-r37", "secretcommitsha")
	t.Setenv("SYSTEM_COMPONENTS_ANONYMOUS", "")
	handler := &SystemHandler{}

	rec := serveAnonymousComponents(t, handler.GetAnonymousComponents)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	// A closed switch must answer like a route that does not exist.
	assert.JSONEq(t, `{"error":"not found"}`, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "0.9.1-r37")
	assert.NotContains(t, rec.Body.String(), "secretcommitsha")
}

func TestAnonymousComponentsOmitsCommitWhenEnabled(t *testing.T) {
	withBuildIdentity(t, "0.9.1-r37", "weknora-plus-v0.9.1-r37", "secretcommitsha")
	t.Setenv("SYSTEM_COMPONENTS_ANONYMOUS", "true")
	handler := &SystemHandler{}

	rec := serveAnonymousComponents(t, handler.GetAnonymousComponents)
	require.Equal(t, http.StatusOK, rec.Code)
	// The answer must never be cached by an intermediary: the gate can be
	// closed at any time, and a stored 200 would keep leaking versions.
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	body := rec.Body.String()
	assert.Contains(t, body, "weknora-plus-v0.9.1-r37")
	// Version and schema state only: no commit hashes, no build time, no
	// tenant data. migration_failed must stay present so an anonymous check
	// cannot read a failed migration as clean.
	assert.Contains(t, body, "migration_failed")
	assert.NotContains(t, body, "secretcommitsha")
	assert.NotContains(t, body, "commit_id")
	assert.NotContains(t, body, "build_time")
	assert.NotContains(t, body, "uptime_seconds")
}
