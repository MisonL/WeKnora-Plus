// Package mailer implements the WeCom (企业微信) mail transport: delivery
// through the app-mailbox compose API of 企业微信邮件. The sender identity
// is the mailbox WeCom assigns to the calling application (visible in the
// client under the application's name), so unlike SMTP there is no From to
// configure — only the corp id and the secret of a self-built app that the
// admin has added to 「协作 → 邮件 → 可调用接口的应用」.
package mailer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// CategoryRateLimited marks sends refused because the upstream API
	// throttled us, so callers can tell "try later" apart from "broken".
	CategoryRateLimited = "rate_limited"

	wecomDefaultBaseURL = "https://qyapi.weixin.qq.com"
	wecomTokenPath      = "/cgi-bin/gettoken"
	wecomSendPath       = "/cgi-bin/exmail/app/compose_send"
	// wecomMaxBodyBytes is the documented cap for body plus attachments;
	// our templates are tiny, this only fails a pathological payload fast.
	wecomMaxBodyBytes = 50 << 20
	// wecomMaxResponseBytes bounds what a misbehaving endpoint can make
	// us buffer.
	wecomMaxResponseBytes = 1 << 20
	// wecomTokenMargin refreshes a cached token this long before expiry.
	// The documented token lifetime is two hours.
	wecomTokenMargin = 5 * time.Minute
)

// WeComConfig is one 企业微信邮件 endpoint description resolved from the
// system settings (mail.wecom.*).
type WeComConfig struct {
	CorpID      string
	AgentSecret string
	Timeout     time.Duration
}

// Validate rejects configurations that cannot possibly send. The error
// text is operator-facing: it names the field, never the values.
func (c WeComConfig) Validate() error {
	if strings.TrimSpace(c.CorpID) == "" {
		return errors.New("WeCom corp id is not configured")
	}
	if strings.ContainsAny(c.CorpID, " \t\r\n") {
		return errors.New("WeCom corp id contains whitespace")
	}
	if strings.TrimSpace(c.AgentSecret) == "" {
		return errors.New("WeCom app secret is not configured")
	}
	if strings.ContainsAny(c.AgentSecret, " \t\r\n") {
		return errors.New("WeCom app secret contains whitespace")
	}
	if c.Timeout <= 0 {
		return errors.New("WeCom timeout must be positive")
	}
	return nil
}

// WeComSender performs the gettoken + compose_send conversation. It is
// safe for concurrent use; the access token is fetched lazily and cached
// in-process until shortly before expiry.
type WeComSender struct {
	// BaseURL overrides the API origin in tests. Empty means the
	// production qyapi.weixin.qq.com origin.
	BaseURL string
	// Client overrides the HTTP client in tests. nil means the package
	// client (no redirects followed); request deadlines come from
	// Config.Timeout.
	Client *http.Client
	// now is the clock used for token-expiry bookkeeping (tests).
	now func() time.Time

	mu         sync.Mutex
	token      string
	tokenKey   string
	tokenUntil time.Time
}

// wecomHTTPClient is the client used when none is injected. Redirects are
// not followed: the API contract has none, and following one could carry
// the access_token query — or the corp secret on gettoken — to a host the
// operator did not configure.
var wecomHTTPClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (s *WeComSender) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return wecomHTTPClient
}

func (s *WeComSender) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *WeComSender) baseURL() string {
	if s.BaseURL != "" {
		return strings.TrimRight(s.BaseURL, "/")
	}
	return wecomDefaultBaseURL
}

// wecomResponse covers both gettoken and compose_send replies.
type wecomResponse struct {
	ErrCode     int    `json:"errcode"`
	ErrMsg      string `json:"errmsg"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

// Send delivers one message through compose_send. Every failure is
// wrapped in a SendError carrying a category; the error text is scrubbed
// of the app secret and the access token, which must never reach logs,
// dead-letter rows or the admin UI.
func (s *WeComSender) Send(ctx context.Context, cfg WeComConfig, msg Message) error {
	if err := cfg.Validate(); err != nil {
		return &SendError{Category: CategoryConfig, Err: err}
	}
	if err := validateAddress("recipient address", msg.To); err != nil {
		return &SendError{Category: CategoryConfig, Err: err}
	}
	if strings.ContainsAny(msg.Subject, "\r\n") {
		return &SendError{Category: CategoryConfig, Err: errors.New("subject must not contain line breaks")}
	}
	if len(msg.Body) > wecomMaxBodyBytes {
		return &SendError{Category: CategoryConfig, Err: errors.New("message body exceeds the WeCom size limit")}
	}
	if err := ctx.Err(); err != nil {
		return wecomErr(CategoryConnect, err, cfg.AgentSecret)
	}

	// One total budget for token refresh plus delivery, mirroring the SMTP
	// sender's single-deadline discipline.
	ctx, cancel := context.WithDeadline(ctx, time.Now().Add(cfg.Timeout))
	defer cancel()

	token, err := s.accessToken(ctx, cfg)
	if err != nil {
		return err
	}
	code, errmsg, err := s.compose(ctx, cfg, token, msg)
	if err != nil {
		return err
	}
	if isWeComTokenError(code) {
		// The cached token was rejected (expired or otherwise invalidated).
		// Drop it, fetch a fresh one and retry exactly once so a routine
		// token rotation does not surface as a delivery failure.
		s.invalidateToken(token)
		token, err = s.accessToken(ctx, cfg)
		if err != nil {
			return err
		}
		code, errmsg, err = s.compose(ctx, cfg, token, msg)
		if err != nil {
			return err
		}
	}
	if code != 0 {
		return &SendError{
			Category: wecomCategory(code),
			Err: errors.New(redactSecrets(
				fmt.Sprintf("WeCom compose_send errcode %d: %s", code, errmsg),
				cfg.AgentSecret, token)),
		}
	}
	return nil
}

// accessToken returns a usable access token, fetching one through gettoken
// when the cache is empty, about to expire, or was minted for a different
// (corp id, secret) pair. The mutex is held across the fetch so concurrent
// sends serialize into a single gettoken call; the trade-off is that on a
// slow upstream the waiters spend their own send deadline waiting for the
// lock instead of fetching in parallel, which is the intended price for
// never hammering gettoken.
func (s *WeComSender) accessToken(ctx context.Context, cfg WeComConfig) (string, error) {
	identity := wecomIdentity(cfg)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && s.tokenKey == identity && s.clock().Before(s.tokenUntil) {
		return s.token, nil
	}

	query := url.Values{"corpid": {cfg.CorpID}, "corpsecret": {cfg.AgentSecret}}
	resp, err := s.do(ctx, http.MethodGet, wecomTokenPath+"?"+query.Encode(), nil, cfg.AgentSecret)
	if err != nil {
		return "", err
	}
	if resp.ErrCode != 0 {
		return "", &SendError{
			Category: wecomCategory(resp.ErrCode),
			Err: errors.New(redactSecrets(
				fmt.Sprintf("WeCom gettoken errcode %d: %s", resp.ErrCode, resp.ErrMsg),
				cfg.AgentSecret)),
		}
	}
	if resp.AccessToken == "" || resp.ExpiresIn <= 0 {
		return "", &SendError{Category: CategoryProtocol, Err: errors.New("WeCom gettoken returned no usable token")}
	}
	ttl := time.Duration(resp.ExpiresIn) * time.Second
	margin := wecomTokenMargin
	if ttl <= margin {
		// Very short-lived tokens (test or transient environments) still
		// get half their lifetime of usable time.
		margin = ttl / 2
	}
	s.token = resp.AccessToken
	s.tokenKey = identity
	s.tokenUntil = s.clock().Add(ttl - margin)
	return s.token, nil
}

// wecomIdentity fingerprints the configuration a cached token was minted
// for, so switching the corp id or the app secret in the settings takes
// effect on the next send instead of up to a token-lifetime later.
func wecomIdentity(cfg WeComConfig) string {
	sum := sha256.Sum256([]byte(cfg.AgentSecret))
	return cfg.CorpID + ":" + hex.EncodeToString(sum[:16])
}

func (s *WeComSender) invalidateToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token == token {
		s.token = ""
		s.tokenKey = ""
		s.tokenUntil = time.Time{}
	}
}

// compose posts one message. The sender identity is implicit: WeCom sends
// from the application's mailbox.
func (s *WeComSender) compose(
	ctx context.Context, cfg WeComConfig, token string, msg Message,
) (code int, errmsg string, err error) {
	payload := struct {
		To struct {
			Emails []string `json:"emails"`
		} `json:"to"`
		Subject     string `json:"subject"`
		Content     string `json:"content"`
		ContentType string `json:"content_type"`
	}{}
	payload.To.Emails = []string{rawAddress(msg.To)}
	payload.Subject = msg.Subject
	payload.Content = msg.Body
	payload.ContentType = "text"
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, "", &SendError{Category: CategoryConfig, Err: errors.New("encode WeCom payload")}
	}

	query := url.Values{"access_token": {token}}
	resp, err := s.do(ctx, http.MethodPost, wecomSendPath+"?"+query.Encode(), body, cfg.AgentSecret, token)
	if err != nil {
		return 0, "", err
	}
	return resp.ErrCode, resp.ErrMsg, nil
}

// do performs one HTTP exchange and decodes the JSON envelope. The URL
// carries the corp secret or the access token, so nothing derived from
// the request (including net/http's *url.Error text) may flow into an
// error unredacted.
func (s *WeComSender) do(
	ctx context.Context, method, pathAndQuery string, body []byte, secrets ...string,
) (wecomResponse, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL()+pathAndQuery, reader)
	if err != nil {
		// The parse error can echo the URL; replace it outright.
		return wecomResponse{}, &SendError{Category: CategoryConfig, Err: errors.New("build WeCom API request")}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := s.client().Do(req)
	if err != nil {
		return wecomResponse{}, wecomErr(CategoryConnect, err, secrets...)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		// Drain a bounded amount so the connection can be reused; the body
		// itself is not surfaced (it may echo credentials).
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		// A 4xx is the upstream rejecting this request; an identical retry
		// changes nothing unless the payload or config changes. 408/429 are
		// the transient exceptions. 5xx may heal and stays retryable.
		permanent := res.StatusCode >= 400 && res.StatusCode < 500 &&
			res.StatusCode != http.StatusRequestTimeout && res.StatusCode != http.StatusTooManyRequests
		return wecomResponse{}, &SendError{
			Category:  CategoryProtocol,
			Permanent: permanent,
			Err:       fmt.Errorf("WeCom API returned HTTP %d", res.StatusCode),
		}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, wecomMaxResponseBytes+1))
	if err != nil {
		return wecomResponse{}, wecomErr(CategoryProtocol, err, secrets...)
	}
	if len(raw) > wecomMaxResponseBytes {
		return wecomResponse{}, &SendError{Category: CategoryProtocol, Err: errors.New("WeCom API response too large")}
	}
	var resp wecomResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return wecomResponse{}, &SendError{
			Category: CategoryProtocol,
			Err:      errors.New(redactSecrets("decode WeCom API response: invalid JSON", secrets...)),
		}
	}
	return resp, nil
}

// wecomErr wraps a transport-level error, reclassifying timeouts and
// redacting every secret occurrence in the message.
func wecomErr(category string, err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	if isTimeout(err) {
		category = CategoryTimeout
	}
	return &SendError{Category: category, Err: errors.New(redactSecrets(err.Error(), secrets...))}
}

// isWeComTokenError reports errcodes that mean "the access token itself
// is stale"; those alone are worth a refresh-and-retry.
func isWeComTokenError(code int) bool {
	switch code {
	case 40014, 41001, 42001:
		return true
	}
	return false
}

// wecomCategory maps a WeCom errcode onto the shared failure categories.
// The documented codes are generic WeCom-wide ones; unknown codes are
// surfaced as protocol errors carrying the errcode.
func wecomCategory(code int) string {
	switch code {
	case 40001, 40013, 40014, 41001, 42001:
		return CategoryAuth
	case 45009:
		return CategoryRateLimited
	default:
		return CategoryProtocol
	}
}

// redactSecrets replaces every non-empty secret in text with "***", in
// both its raw and URL-escaped forms (net/http puts the full query string,
// escaped, into *url.Error text).
func redactSecrets(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		text = strings.ReplaceAll(text, secret, "***")
		if escaped := url.QueryEscape(secret); escaped != secret {
			text = strings.ReplaceAll(text, escaped, "***")
		}
	}
	return text
}
