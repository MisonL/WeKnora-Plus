package file

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestECSIMDSGetFileURLAfterRecovery(t *testing.T) {
	for _, tc := range []struct {
		name           string
		startupFailure bool
		refreshDelay   time.Duration
	}{
		{name: "empty cache after startup outage", startupFailure: true},
		{name: "expired cache"},
		{name: "slow refresh after expired cache", refreshDelay: 1100 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SSRF_WHITELIST", "127.0.0.1")
			utils.ResetSSRFWhitelistForTest()
			t.Cleanup(utils.ResetSSRFWhitelistForTest)
			previousInterval := ossProbeRetryInterval
			ossProbeRetryInterval = 0
			t.Cleanup(func() { ossProbeRetryInterval = previousInterval })

			expiresAt := time.Now().Add(10 * time.Minute).Truncate(time.Second).
				In(time.FixedZone("test-offset", 5*3600+30*60))
			var unavailable, recovering atomic.Bool
			unavailable.Store(tc.startupFailure)
			var credentialCalls atomic.Int32
			metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if unavailable.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if r.URL.Path == ecsIMDSTokenPath {
					_, _ = w.Write([]byte(testIMDSToken))
					return
				}
				credentialCalls.Add(1)
				if recovering.Load() && tc.refreshDelay > 0 {
					time.Sleep(tc.refreshDelay)
				}
				writeECSCredentials(t, w, expiresAt)
			}))
			defer metadata.Close()
			t.Setenv("OSS_IMDS_ENDPOINT", metadata.URL)
			t.Setenv("OSS_ECS_ROLE_NAME", "role-a")
			t.Setenv("OSS_IMDS_ALLOW_V1", "false")

			ossServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				_, _ = w.Write([]byte("<ListBucketResult><Name>bucket</Name></ListBucketResult>"))
			}))
			defer ossServer.Close()
			config := OSSAuthConfig{
				Endpoint: ossServer.URL, Region: "cn-hangzhou", BucketName: "bucket",
				AuthType: ossAuthTypeECSRAMRole, TolerateProbeFailure: tc.startupFailure,
			}
			var service *ossFileService
			if tc.startupFailure {
				built, err := NewOssFileServiceWithAuthConfig(config)
				require.NoError(t, err)
				service = built.(*ossFileService)
				_, known := service.stsProvider.Remaining()
				require.False(t, known, "a failed startup probe leaves the credential cache empty")
			} else {
				built, _, err := NewFileServiceFromStorageConfig("oss", &types.StorageEngineConfig{
					DefaultProvider: "oss",
					OSS: &types.OSSEngineConfig{
						Endpoint: config.Endpoint, Region: config.Region, BucketName: config.BucketName,
						AuthType: types.OSSAuthTypeECSRAMRole,
					},
				}, t.TempDir(), types.StorageBackendSourceEnv)
				require.NoError(t, err)
				service = built.(*ossFileService)
				service.stsProvider.mu.Lock()
				expired := time.Now().Add(-time.Minute)
				service.stsProvider.expiresAt = expired
				service.stsProvider.cached.Expires = &expired
				service.stsProvider.mu.Unlock()
			}
			// Make the next request eligible to retry after the simulated outage.
			service.stsProvider.mu.Lock()
			service.stsProvider.retryAfter = time.Time{}
			service.stsProvider.mu.Unlock()
			unavailable.Store(false)
			recovering.Store(true)
			callsBefore := credentialCalls.Load()

			link, err := service.GetFileURL(context.Background(), "oss://bucket/document.txt")
			require.NoError(t, err)
			assert.Equal(t, callsBefore+1, credentialCalls.Load())
			assertECSURLExpiration(t, link, expiresAt.Add(-presignSessionMargin), "instance-token")
			service.stsProvider.mu.Lock()
			cached := service.stsProvider.cached
			service.stsProvider.mu.Unlock()
			require.NotNil(t, cached.Expires)
			assert.True(t, expiresAt.Equal(*cached.Expires), "provider expiration must equal the metadata expiration")
		})
	}
}

func assertECSURLExpiration(t *testing.T, link string, expected time.Time, expectedToken string) {
	t.Helper()
	parsed, err := url.Parse(link)
	require.NoError(t, err)
	query := parsed.Query()
	signedAt, err := time.Parse("20060102T150405Z", query.Get("x-oss-date"))
	require.NoError(t, err)
	seconds, err := strconv.Atoi(query.Get("x-oss-expires"))
	require.NoError(t, err)
	assert.Positive(t, seconds, "the signed URL must expire after signing")
	assert.WithinDuration(t, expected, signedAt.Add(time.Duration(seconds)*time.Second), 2*time.Second)
	assert.Equal(t, expectedToken, query.Get("x-oss-security-token"))
}

func TestOSSPresignCredentialSnapshotSurvivesConcurrentRefresh(t *testing.T) {
	expiresAt := time.Now().Add(10 * time.Minute)
	pinned := credentials.Credentials{
		AccessKeyID: "old-instance-ak", AccessKeySecret: "old-instance-secret",
		SecurityToken: "old-instance-token", Expires: &expiresAt,
	}
	provider := &ossStsProvider{cached: pinned, expiresAt: expiresAt}
	ctx := context.WithValue(context.Background(), ossPresignCredentialsKey{provider: provider}, pinned)
	provider.cached = credentials.Credentials{
		AccessKeyID: "renewed-instance-ak", AccessKeySecret: "renewed-instance-secret",
		SecurityToken: "renewed-instance-token", Expires: &expiresAt,
	}
	got, err := provider.GetCredentials(ctx)
	require.NoError(t, err)
	assert.Equal(t, pinned, got, "signing must retain the credential whose expiration selected the URL deadline")
}

type publishingPresignCredentialProvider struct {
	provider    *ossStsProvider
	replacement credentials.Credentials
}

func (p publishingPresignCredentialProvider) GetCredentials(ctx context.Context) (credentials.Credentials, error) {
	p.provider.mu.Lock()
	p.provider.cached = p.replacement
	p.provider.expiresAt = *p.replacement.Expires
	p.provider.mu.Unlock()
	return p.provider.GetCredentials(ctx)
}

func TestGetFileURLPinsCredentialAcrossProviderPublication(t *testing.T) {
	oldExpiration := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	newExpiration := time.Now().Add(5 * time.Minute).Truncate(time.Second)
	oldCredentials := credentials.Credentials{
		AccessKeyID: "review-old-ak", AccessKeySecret: "review-old-secret",
		SecurityToken: "review-old-token", Expires: &oldExpiration,
	}
	newCredentials := credentials.Credentials{
		AccessKeyID: "review-new-ak", AccessKeySecret: "review-new-secret",
		SecurityToken: "review-new-token", Expires: &newExpiration,
	}
	provider := &ossStsProvider{cached: oldCredentials, expiresAt: oldExpiration}
	client := oss.NewClient(oss.LoadDefaultConfig().
		WithRegion("cn-hangzhou").
		WithEndpoint("http://127.0.0.1").
		WithCredentialsProvider(publishingPresignCredentialProvider{
			provider: provider, replacement: newCredentials,
		}))
	service := &ossFileService{
		client: client, bucketName: "bucket", stsProvider: provider,
		presignTTL: 50 * time.Minute,
	}

	link, err := service.GetFileURL(context.Background(), "oss://bucket/file.txt")
	require.NoError(t, err)
	assertECSURLExpiration(t, link, oldExpiration.Add(-presignSessionMargin), "review-old-token")
}
