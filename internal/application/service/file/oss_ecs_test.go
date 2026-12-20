package file

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	credproviders "github.com/aliyun/credentials-go/credentials/providers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testIMDSToken = "metadata-token-test-value"

func TestECSIMDSV2FetchesAndReusesToken(t *testing.T) {
	var tokenCalls atomic.Int32
	var credentialCalls atomic.Int32
	expiresAt := time.Now().Add(90 * time.Second).Truncate(time.Second).
		In(time.FixedZone("test-offset", 5*60*60+30*60))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case ecsIMDSTokenPath:
			tokenCalls.Add(1)
			if r.Method != http.MethodPut || r.Header.Get("X-aliyun-ecs-metadata-token-ttl-seconds") != ecsIMDSTokenTTLSeconds {
				t.Errorf("unexpected token request method or TTL")
			}
			_, _ = w.Write([]byte(testIMDSToken))
		case ecsIMDSMetadataPath + "role-a":
			credentialCalls.Add(1)
			if r.Header.Get("X-aliyun-ecs-metadata-token") != testIMDSToken {
				t.Errorf("metadata request did not carry the v2 token")
			}
			writeECSCredentials(t, w, expiresAt)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	source := newTestECSIMDSSource(t, server.URL, "role-a", false)
	first, err := source.GetCredentials()
	require.NoError(t, err)
	second, err := source.GetCredentials()
	require.NoError(t, err)
	assert.Equal(t, first.credentials, second.credentials)
	assert.EqualValues(t, 1, tokenCalls.Load())
	assert.EqualValues(t, 2, credentialCalls.Load())
	assert.True(t, expiresAt.Equal(first.expiresAt), "the parsed instant must match the IMDS Expiration")
	assert.Equal(t, expiresAt.Format(time.RFC3339Nano), first.expiresAt.Format(time.RFC3339Nano),
		"IMDS Expiration keeps its non-UTC offset")

	source.mu.Lock()
	source.tokenExpiresAt = time.Now().Add(4 * time.Minute)
	source.mu.Unlock()
	_, err = source.GetCredentials()
	require.NoError(t, err)
	assert.EqualValues(t, 2, tokenCalls.Load(), "the token refreshes near its configured TTL")
}

func TestECSIMDSV1RequiresExplicitEnablement(t *testing.T) {
	var credentialCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ecsIMDSTokenPath {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		credentialCalls.Add(1)
		if r.Header.Get("X-aliyun-ecs-metadata-token") != "" {
			t.Errorf("IMDSv1 request unexpectedly had a token")
		}
		writeECSCredentials(t, w, time.Now().Add(time.Hour))
	}))
	defer server.Close()

	source := newTestECSIMDSSource(t, server.URL, "role-a", false)
	_, err := source.GetCredentials()
	require.ErrorContains(t, err, "ECS metadata v2 token request failed")
	assert.Zero(t, credentialCalls.Load(), "v1 metadata must not be attempted by default")

	source = newTestECSIMDSSource(t, server.URL, "role-a", true)
	_, err = source.GetCredentials()
	require.NoError(t, err)
	assert.EqualValues(t, 1, credentialCalls.Load())
}

func TestECSIMDSResolvesConfiguredAndDiscoveredRoleNames(t *testing.T) {
	var requestedRole atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case ecsIMDSTokenPath:
			_, _ = w.Write([]byte(testIMDSToken))
		case ecsIMDSMetadataPath:
			_, _ = w.Write([]byte("discovered-role\n"))
		default:
			requestedRole.Store(strings.TrimPrefix(r.URL.Path, ecsIMDSMetadataPath))
			writeECSCredentials(t, w, time.Now().Add(time.Hour))
		}
	}))
	defer server.Close()

	configured := newTestECSIMDSSource(t, server.URL, "configured-role", false)
	_, err := configured.GetCredentials()
	require.NoError(t, err)
	assert.Equal(t, "configured-role", requestedRole.Load())

	discovered := newTestECSIMDSSource(t, server.URL, "", false)
	_, err = discovered.GetCredentials()
	require.NoError(t, err)
	assert.Equal(t, "discovered-role", requestedRole.Load())
}

func TestECSIMDSRejectsAmbiguousOrEmptyRoleDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "ambiguous", body: "role-a\nrole-b\n"},
		{name: "empty", body: "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == ecsIMDSTokenPath {
					_, _ = w.Write([]byte(testIMDSToken))
					return
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			source := newTestECSIMDSSource(t, server.URL, "", false)
			_, err := source.GetCredentials()
			require.ErrorContains(t, err, "exactly one RAM role")
		})
	}
}

func TestECSIMDSRejectsMalformedAndOversizedResponses(t *testing.T) {
	t.Run("malformed credentials", func(t *testing.T) {
		server := newECSMetadataServer(t, []byte("{"), time.Hour)
		defer server.Close()
		source := newTestECSIMDSSource(t, server.URL, "role-a", false)
		_, err := source.GetCredentials()
		require.ErrorContains(t, err, "credentials response is malformed")
	})

	t.Run("malformed expiration", func(t *testing.T) {
		response := ecsIMDSCredentials{
			AccessKeyID: "instance-ak", AccessKeySecret: "instance-secret",
			SecurityToken: "instance-token", Expiration: "tomorrow",
		}
		body, err := json.Marshal(response)
		require.NoError(t, err)
		server := newECSMetadataServer(t, body, time.Hour)
		defer server.Close()
		source := newTestECSIMDSSource(t, server.URL, "role-a", false)
		_, err = source.GetCredentials()
		require.ErrorContains(t, err, "credentials expiration is malformed")
	})

	t.Run("expired credentials", func(t *testing.T) {
		response := ecsIMDSCredentials{
			AccessKeyID: "instance-ak", AccessKeySecret: "instance-secret",
			SecurityToken: "instance-token", Expiration: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		}
		body, err := json.Marshal(response)
		require.NoError(t, err)
		server := newECSMetadataServer(t, body, time.Hour)
		defer server.Close()
		source := newTestECSIMDSSource(t, server.URL, "role-a", false)
		_, err = source.GetCredentials()
		require.ErrorContains(t, err, "ECS metadata credentials are expired")
	})

	t.Run("oversized credentials", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == ecsIMDSTokenPath {
				_, _ = w.Write([]byte(testIMDSToken))
				return
			}
			_, _ = w.Write([]byte(strings.Repeat("x", ecsIMDSCredBodyLimit+1)))
		}))
		defer server.Close()
		source := newTestECSIMDSSource(t, server.URL, "role-a", false)
		_, err := source.GetCredentials()
		require.ErrorContains(t, err, "response is too large")
	})
}

func TestECSIMDSRejectsMetadataRedirectsAndUnsafeEndpointOverrides(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ecsIMDSTokenPath {
			_, _ = w.Write([]byte(testIMDSToken))
			return
		}
		w.Header().Set("Location", "http://example.com/metadata")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	source := newTestECSIMDSSource(t, server.URL, "role-a", false)
	_, err := source.GetCredentials()
	require.ErrorContains(t, err, "status 302")

	for _, endpoint := range []string{
		"https://127.0.0.1",
		"http://example.com",
		"http://192.0.2.1",
	} {
		_, err := newECSIMDSCredentialSource(endpoint, "role-a", false)
		require.Error(t, err, "endpoint %q must be rejected", endpoint)
	}
}

func TestECSIMDSExpirationDrivesRefreshAndPresignClamp(t *testing.T) {
	zone := time.FixedZone("test-offset", 5*60*60+30*60)
	expirations := []time.Time{
		time.Now().Add(90 * time.Second).Truncate(time.Second).In(zone),
		time.Now().Add(time.Hour).Truncate(time.Second).In(zone),
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ecsIMDSTokenPath {
			_, _ = w.Write([]byte(testIMDSToken))
			return
		}
		index := int(calls.Add(1) - 1)
		if index >= len(expirations) {
			t.Error("unexpected extra IMDS credential request")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeECSCredentials(t, w, expirations[index])
	}))
	defer server.Close()
	source := newTestECSIMDSSource(t, server.URL, "role-a", false)
	provider := &ossStsProvider{src: source, credentialMode: "ecs_instance_role"}

	first, err := provider.GetCredentials(context.Background())
	require.NoError(t, err)
	require.NotNil(t, first.Expires)
	assert.True(t, expirations[0].Equal(*first.Expires), "provider expiration must equal the first metadata expiration")
	remaining, known := provider.Remaining()
	require.True(t, known)
	clamped := clampPresignToSession(50*time.Minute, remaining, true)
	assert.Less(t, clamped, 50*time.Minute)
	assert.LessOrEqual(t, clamped, remaining)

	second, err := provider.GetCredentials(context.Background())
	require.NoError(t, err)
	assert.Equal(t, first, second, "the in-margin request immediately uses its valid cached credentials")
	waitForSTSRefresh(t, provider)
	second, err = provider.GetCredentials(context.Background())
	require.NoError(t, err)
	require.NotNil(t, second.Expires)
	assert.True(t, expirations[1].Equal(*second.Expires), "refresh must preserve the new metadata expiration")
	assert.EqualValues(t, 2, calls.Load(), "credentials should refresh inside the two-minute expiry margin")
}

func TestECSIMDSFailureKeepsValidCredentialsThenFailsClosed(t *testing.T) {
	source := &expiringECSCredentialSource{
		expirations: []time.Time{time.Now().Add(time.Hour)},
		failAfter:   1,
		err:         errors.New("metadata token=" + testIMDSToken + " secret=metadata-secret"),
	}
	provider := &ossStsProvider{src: source, credentialMode: "ecs_instance_role"}
	first, err := provider.GetCredentials(context.Background())
	require.NoError(t, err)

	provider.mu.Lock()
	provider.expiresAt = time.Now().Add(time.Minute)
	provider.mu.Unlock()
	served, err := provider.GetCredentials(context.Background())
	require.NoError(t, err)
	assert.Equal(t, first.AccessKeyID, served.AccessKeyID)
	waitForSTSRefresh(t, provider)
	assert.EqualValues(t, 2, source.calls.Load())
	_, err = provider.GetCredentials(context.Background())
	require.NoError(t, err)
	assert.EqualValues(t, 2, source.calls.Load(), "the failed refresh must back off")

	provider.mu.Lock()
	provider.expiresAt = time.Now().Add(-time.Second)
	provider.retryAfter = time.Time{}
	provider.mu.Unlock()
	_, err = provider.GetCredentials(context.Background())
	require.ErrorContains(t, err, "ECS instance-role credentials are temporarily unavailable")
	assert.NotContains(t, err.Error(), testIMDSToken)
	assert.NotContains(t, err.Error(), "metadata-secret")
	assert.EqualValues(t, 3, source.calls.Load())
}

func TestECSIMDSFactoryAcceptsNoStaticKeys(t *testing.T) {
	oldWhitelist, hadWhitelist := os.LookupEnv("SSRF_WHITELIST")
	t.Cleanup(func() {
		if hadWhitelist {
			_ = os.Setenv("SSRF_WHITELIST", oldWhitelist)
		} else {
			_ = os.Unsetenv("SSRF_WHITELIST")
		}
		utils.ResetSSRFWhitelistForTest()
	})
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	utils.ResetSSRFWhitelistForTest()

	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ecsIMDSTokenPath {
			_, _ = w.Write([]byte(testIMDSToken))
			return
		}
		if r.URL.Path == ecsIMDSMetadataPath {
			_, _ = w.Write([]byte("role-a\n"))
			return
		}
		writeECSCredentials(t, w, time.Now().Add(time.Hour))
	}))
	defer metadata.Close()
	t.Setenv("OSS_IMDS_ENDPOINT", metadata.URL)
	t.Setenv("OSS_ECS_ROLE_NAME", "")

	var bucketCreateCalls atomic.Int32
	ossServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			bucketCreateCalls.Add(1)
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte("<ListBucketResult><Name>bucket</Name></ListBucketResult>"))
	}))
	defer ossServer.Close()

	config := &types.StorageEngineConfig{
		DefaultProvider: "oss",
		OSS: &types.OSSEngineConfig{
			Endpoint:   ossServer.URL,
			Region:     "cn-hangzhou",
			BucketName: "bucket",
			AuthType:   types.OSSAuthTypeECSRAMRole,
		},
	}
	service, provider, err := NewFileServiceFromStorageConfig("oss", config, t.TempDir(), types.StorageBackendSourceEnv)
	require.NoError(t, err)
	assert.NotNil(t, service)
	assert.Equal(t, "oss", provider)
	assert.Zero(t, bucketCreateCalls.Load(), "role-scoped credentials must not create the bucket")
}

func TestECSAssumeRoleBaseProviderUsesInstanceCredentials(t *testing.T) {
	instanceCredentials := &credproviders.Credentials{
		AccessKeyId: "instance-ak", AccessKeySecret: "instance-secret", SecurityToken: "instance-token",
	}
	base := ecsCredentialsGoProvider{source: &fakeECSCredentialSource{result: stsCredentialResult{credentials: instanceCredentials}}}
	got, err := base.GetCredentials()
	require.NoError(t, err)
	assert.Equal(t, instanceCredentials, got)

	_, err = buildRAMRoleARNSource(OSSAuthConfig{
		AuthType: ossAuthTypeECSRAMRole, RoleARN: "acs:ram::1234567890123456:role/example",
	}, base)
	require.NoError(t, err, "the AssumeRole provider must be configurable with instance credentials as its base")
}

func TestNewOSSStsProviderBuildsAssumeRoleWithECSCredentialsBase(t *testing.T) {
	t.Setenv("OSS_IMDS_ENDPOINT", "http://127.0.0.1:8080")
	provider, err := newOSSStsProvider(OSSAuthConfig{
		AuthType: ossAuthTypeECSRAMRole,
		RoleARN:  "acs:ram::1234567890123456:role/example",
	})
	require.NoError(t, err)
	assert.Equal(t, "ecs_instance_role_assume_role", provider.credentialMode)
	_, ok := provider.src.(credentialsGoSource)
	assert.True(t, ok, "the ECS AssumeRole path must use credentials-go with an instance-role base provider")
}

func TestECSIMDSDiagnosticsExposeOnlyCredentialMode(t *testing.T) {
	t.Setenv("OSS_AUTH_TYPE", types.OSSAuthTypeECSRAMRole)
	t.Setenv("OSS_ENDPOINT", "oss-cn-hangzhou.aliyuncs.com")
	t.Setenv("OSS_REGION", "cn-hangzhou")
	t.Setenv("OSS_BUCKET_NAME", "bucket")
	t.Setenv("OSS_ACCESS_KEY", "")
	t.Setenv("OSS_SECRET_KEY", "")
	t.Setenv("OSS_ROLE_ARN", "")
	recordSTSSuccess(time.Millisecond, "ecs_instance_role")
	status := STSDiagnostics()
	assert.Equal(t, "ecs_instance_role", status.CredentialMode)
	assert.Equal(t, "ecs_instance_role", status.Metrics.CredentialMode)
	assert.True(t, status.Configured)
	encoded, err := json.Marshal(status)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "instance-token")
	assert.NotContains(t, string(encoded), "instance-secret")
}

func TestECSCredentialRefreshLogsRedactCredentialValues(t *testing.T) {
	var output bytes.Buffer
	logger.SetOutput(&output)
	t.Cleanup(func() { logger.SetOutput(os.Stdout) })

	source := failingECSCredentialSource{err: errors.New("OSS_ACCESS_KEY=ak-secret OSS_SECRET_KEY=sk-secret SecurityToken=token-secret")}
	provider := &ossStsProvider{src: source, credentialMode: "ecs_instance_role"}
	_, err := provider.GetCredentials(context.Background())
	require.Error(t, err)
	for _, secret := range []string{"ak-secret", "sk-secret", "token-secret"} {
		assert.NotContains(t, output.String(), secret)
		assert.NotContains(t, err.Error(), secret)
	}
}

func newTestECSIMDSSource(t *testing.T, endpoint, roleName string, allowV1 bool) *ecsIMDSCredentialSource {
	t.Helper()
	source, err := newECSIMDSCredentialSource(endpoint, roleName, allowV1)
	require.NoError(t, err)
	return source
}

func newECSMetadataServer(t *testing.T, body []byte, expiry time.Duration) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ecsIMDSTokenPath {
			_, _ = w.Write([]byte(testIMDSToken))
			return
		}
		if body != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
			return
		}
		writeECSCredentials(t, w, time.Now().Add(expiry))
	}))
}

func writeECSCredentials(t *testing.T, w http.ResponseWriter, expiresAt time.Time) {
	t.Helper()
	response := ecsIMDSCredentials{
		AccessKeyID:     "instance-ak",
		AccessKeySecret: "instance-secret",
		SecurityToken:   "instance-token",
		Expiration:      expiresAt.Format(time.RFC3339Nano),
	}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		t.Errorf("encode fake ECS credentials: %v", err)
	}
}

type expiringECSCredentialSource struct {
	calls       atomic.Int32
	expirations []time.Time
	failAfter   int32
	err         error
}

func (s *expiringECSCredentialSource) GetCredentials() (stsCredentialResult, error) {
	call := s.calls.Add(1)
	if s.failAfter > 0 && call > s.failAfter {
		return stsCredentialResult{}, s.err
	}
	index := int(call - 1)
	if index >= len(s.expirations) {
		index = len(s.expirations) - 1
	}
	return stsCredentialResult{
		credentials: &credproviders.Credentials{
			AccessKeyId:     fmt.Sprintf("STS.%d", call),
			AccessKeySecret: "secret",
			SecurityToken:   "token",
		},
		expiresAt: s.expirations[index],
	}, nil
}

type fakeECSCredentialSource struct {
	result stsCredentialResult
}

type failingECSCredentialSource struct {
	err error
}

func (s failingECSCredentialSource) GetCredentials() (stsCredentialResult, error) {
	return stsCredentialResult{}, s.err
}

func (s *fakeECSCredentialSource) GetCredentials() (stsCredentialResult, error) {
	return s.result, nil
}

// The IMDSv1 opt-in is read in newECSIMDSCredentialSourceFromEnv, not by the
// per-source constructor the other tests exercise: pin that the environment
// default keeps v1 disabled unless OSS_IMDS_ALLOW_V1 is exactly "true".
func TestECSIMDSEnvFactoryRequiresExplicitV1Enablement(t *testing.T) {
	var credentialCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ecsIMDSTokenPath {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		credentialCalls.Add(1)
		writeECSCredentials(t, w, time.Now().Add(time.Hour))
	}))
	defer server.Close()

	t.Setenv("OSS_IMDS_ENDPOINT", server.URL)
	t.Setenv("OSS_ECS_ROLE_NAME", "role-a")

	for _, value := range []string{"", "false", "1", "yes"} {
		t.Setenv("OSS_IMDS_ALLOW_V1", value)
		source, err := newECSIMDSCredentialSourceFromEnv()
		require.NoError(t, err)
		_, err = source.GetCredentials()
		require.ErrorContains(t, err, "ECS metadata v2 token request failed")
		assert.Zero(t, credentialCalls.Load(),
			"OSS_IMDS_ALLOW_V1=%q must not enable the v1 fallback", value)
	}

	t.Setenv("OSS_IMDS_ALLOW_V1", "true")
	source, err := newECSIMDSCredentialSourceFromEnv()
	require.NoError(t, err)
	_, err = source.GetCredentials()
	require.NoError(t, err)
	assert.EqualValues(t, 1, credentialCalls.Load(), "an explicit true enables the v1 fallback")
}
