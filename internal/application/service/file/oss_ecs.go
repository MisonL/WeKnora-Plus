package file

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	credproviders "github.com/aliyun/credentials-go/credentials/providers"
)

const (
	defaultECSIMDSEndpoint = "http://100.100.100.200"
	ecsIMDSTokenPath       = "/latest/api/token"
	ecsIMDSMetadataPath    = "/latest/meta-data/ram/security-credentials/"
	ecsIMDSTokenTTLSeconds = "21600"
	ecsIMDSTokenRefreshGap = 5 * time.Minute
	ecsIMDSConnectTimeout  = 750 * time.Millisecond
	ecsIMDSRequestTimeout  = 3 * time.Second
	ecsIMDSTokenBodyLimit  = 4096
	ecsIMDSRoleBodyLimit   = 32 * 1024
	ecsIMDSCredBodyLimit   = 64 * 1024
)

var ecsRoleNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

type ecsIMDSCredentialSource struct {
	baseURL     *url.URL
	client      *http.Client
	roleName    string
	allowIMDSv1 bool

	mu             sync.Mutex
	token          string
	tokenExpiresAt time.Time
}

type ecsIMDSCredentials struct {
	AccessKeyID     string `json:"AccessKeyId"`
	AccessKeySecret string `json:"AccessKeySecret"`
	SecurityToken   string `json:"SecurityToken"`
	Expiration      string `json:"Expiration"`
}

// newECSIMDSCredentialSourceFromEnv reads endpoint controls only from process
// environment. Workspace storage config has no fields that can select an IMDS
// endpoint or enable IMDSv1.
func newECSIMDSCredentialSourceFromEnv() (*ecsIMDSCredentialSource, error) {
	endpoint := strings.TrimSpace(os.Getenv("OSS_IMDS_ENDPOINT"))
	if endpoint == "" {
		endpoint = defaultECSIMDSEndpoint
	}
	return newECSIMDSCredentialSource(
		endpoint,
		strings.TrimSpace(os.Getenv("OSS_ECS_ROLE_NAME")),
		strings.EqualFold(strings.TrimSpace(os.Getenv("OSS_IMDS_ALLOW_V1")), "true"),
	)
}

func newECSIMDSCredentialSource(endpoint, roleName string, allowIMDSv1 bool) (*ecsIMDSCredentialSource, error) {
	baseURL, err := validateECSIMDSEndpoint(endpoint)
	if err != nil {
		return nil, err
	}
	if roleName != "" && !ecsRoleNamePattern.MatchString(roleName) {
		return nil, errors.New("OSS_ECS_ROLE_NAME contains invalid characters")
	}

	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   ecsIMDSConnectTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: ecsIMDSRequestTimeout,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   2,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   ecsIMDSRequestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &ecsIMDSCredentialSource{
		baseURL:     baseURL,
		client:      client,
		roleName:    roleName,
		allowIMDSv1: allowIMDSv1,
	}, nil
}

func validateECSIMDSEndpoint(endpoint string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("OSS_IMDS_ENDPOINT must be an http URL with no path, query, or credentials")
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && host != "100.100.100.200" {
			return nil, errors.New("OSS_IMDS_ENDPOINT host must be loopback, link-local, or the ECS metadata address")
		}
	} else if host != "localhost" {
		return nil, errors.New("OSS_IMDS_ENDPOINT host must be loopback, link-local, or the ECS metadata address")
	}
	parsed.Path = ""
	return parsed, nil
}

func (s *ecsIMDSCredentialSource) GetCredentials() (stsCredentialResult, error) {
	token, tokenErr := s.metadataToken()
	if tokenErr != nil {
		if !s.allowIMDSv1 {
			return stsCredentialResult{}, tokenErr
		}
		token = ""
	}

	roleName := s.roleName
	if roleName == "" {
		var err error
		roleName, err = s.discoverRoleName(token)
		if err != nil {
			return stsCredentialResult{}, err
		}
	}

	body, err := s.getMetadata(ecsCredentialPath(roleName), token, ecsIMDSCredBodyLimit)
	if err != nil {
		return stsCredentialResult{}, err
	}
	var response ecsIMDSCredentials
	if err := json.Unmarshal(body, &response); err != nil {
		return stsCredentialResult{}, errors.New("ECS metadata credentials response is malformed")
	}
	if strings.TrimSpace(response.AccessKeyID) == "" || strings.TrimSpace(response.AccessKeySecret) == "" ||
		strings.TrimSpace(response.SecurityToken) == "" || strings.TrimSpace(response.Expiration) == "" {
		return stsCredentialResult{}, errors.New("ECS metadata credentials response is incomplete")
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(response.Expiration))
	if err != nil {
		return stsCredentialResult{}, errors.New("ECS metadata credentials expiration is malformed")
	}
	if !expiresAt.After(time.Now()) {
		return stsCredentialResult{}, errors.New("ECS metadata credentials are expired")
	}

	return stsCredentialResult{
		credentials: &credproviders.Credentials{
			AccessKeyId:     response.AccessKeyID,
			AccessKeySecret: response.AccessKeySecret,
			SecurityToken:   response.SecurityToken,
		},
		expiresAt: expiresAt,
	}, nil
}

func (s *ecsIMDSCredentialSource) metadataToken() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && time.Now().Add(ecsIMDSTokenRefreshGap).Before(s.tokenExpiresAt) {
		return s.token, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), ecsIMDSRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, s.endpointURL(ecsIMDSTokenPath), nil)
	if err != nil {
		return "", errors.New("ECS metadata token request could not be created")
	}
	request.Header.Set("X-aliyun-ecs-metadata-token-ttl-seconds", ecsIMDSTokenTTLSeconds)
	response, err := s.client.Do(request)
	if err != nil {
		return "", errors.New("ECS metadata v2 token request failed")
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("ECS metadata v2 token request failed with status %d", response.StatusCode)
	}
	body, err := readECSIMDSBody(response.Body, ecsIMDSTokenBodyLimit)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(body))
	if token == "" {
		return "", errors.New("ECS metadata v2 token response is empty")
	}
	s.token = token
	s.tokenExpiresAt = time.Now().Add(6 * time.Hour)
	return s.token, nil
}

func (s *ecsIMDSCredentialSource) discoverRoleName(token string) (string, error) {
	body, err := s.getMetadata(ecsIMDSMetadataPath, token, ecsIMDSRoleBodyLimit)
	if err != nil {
		return "", err
	}
	lines := strings.Fields(string(body))
	if len(lines) != 1 {
		return "", errors.New("ECS metadata must report exactly one RAM role when OSS_ECS_ROLE_NAME is unset")
	}
	if !ecsRoleNamePattern.MatchString(lines[0]) {
		return "", errors.New("ECS metadata returned an invalid RAM role name")
	}
	return lines[0], nil
}

func ecsCredentialPath(roleName string) string {
	return ecsIMDSMetadataPath + url.PathEscape(roleName)
}

func (s *ecsIMDSCredentialSource) getMetadata(path, token string, bodyLimit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ecsIMDSRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpointURL(path), nil)
	if err != nil {
		return nil, errors.New("ECS metadata request could not be created")
	}
	if token != "" {
		request.Header.Set("X-aliyun-ecs-metadata-token", token)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, errors.New("ECS metadata request failed")
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("ECS metadata request failed with status %d", response.StatusCode)
	}
	return readECSIMDSBody(response.Body, bodyLimit)
}

func readECSIMDSBody(body io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, errors.New("ECS metadata response could not be read")
	}
	if int64(len(data)) > limit {
		return nil, errors.New("ECS metadata response is too large")
	}
	return data, nil
}

func (s *ecsIMDSCredentialSource) endpointURL(path string) string {
	endpoint := *s.baseURL
	endpoint.Path = path
	return endpoint.String()
}

// ecsCredentialsGoProvider adapts the metadata source to the credentials-go
// interface used as the base provider for RAMRoleARNCredentialsProvider.
type ecsCredentialsGoProvider struct {
	source stsCredentialSource
}

func (p ecsCredentialsGoProvider) GetCredentials() (*credproviders.Credentials, error) {
	result, err := p.source.GetCredentials()
	return result.credentials, err
}

func (ecsCredentialsGoProvider) GetProviderName() string { return "ecs_imds" }
