// Package wecomcontact resolves WeCom identities that appear in IM sessions
// (encrypted open_userid values) to member names through the Contacts API of
// a self-built app.
//
// This deliberately uses the Contacts API only. It never calls the WeCom
// message-archive (msgaudit) endpoints: the sessions being annotated are the
// bot conversations WeKnora already stored, not an archive of employee chats.
package wecomcontact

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

	"github.com/Tencent/WeKnora/internal/utils"
)

const (
	defaultBaseURL         = "https://qyapi.weixin.qq.com"
	tokenPath              = "/cgi-bin/gettoken"
	openUserIDToUserIDPath = "/cgi-bin/batch/openuserid_to_userid"
	userGetPath            = "/cgi-bin/user/get"

	// The batch endpoint accepts at most 1000 open_userid entries per call.
	maxBatchSize = 1000
	// Bounded response size: a misbehaving endpoint must not make us buffer
	// without limit.
	maxResponseBytes = 1 << 20
	defaultTimeout   = 10 * time.Second
	defaultWorkers   = 8

	tokenMargin = 5 * time.Minute

	resolvedTTL   = time.Hour
	unresolvedTTL = 10 * time.Minute
	maxCacheItems = 4096
)

// Identity reasons. Callers surface these instead of guessing why a name
// is missing.
const (
	ReasonInvalidOpenUserID = "invalid_open_userid"
	ReasonNotVisibleScope   = "not_in_visible_scope"
	ReasonEmptyUserID       = "empty_userid"
	ReasonEmptyName         = "empty_name"
)

// Config is one tenant's contact-app credentials.
type Config struct {
	CorpID  string
	Secret  string
	Timeout time.Duration
}

// Validate rejects configurations that cannot work. The error names the
// field, never the values.
func (c Config) Validate() error {
	if strings.TrimSpace(c.CorpID) == "" {
		return errors.New("WeCom corp id is not configured")
	}
	if strings.ContainsAny(c.CorpID, " \t\r\n") {
		return errors.New("WeCom corp id contains whitespace")
	}
	if strings.TrimSpace(c.Secret) == "" {
		return errors.New("WeCom contact app secret is not configured")
	}
	if strings.ContainsAny(c.Secret, " \t\r\n") {
		return errors.New("WeCom contact app secret contains whitespace")
	}
	return nil
}

// Identity is one resolved (or explicitly unresolved) member.
type Identity struct {
	OpenUserID string
	UserID     string
	Name       string
	Alias      string
	Resolved   bool
	Reason     string
}

// DisplayName renders "name（alias）" the way the console shows members.
func (i Identity) DisplayName() string {
	if i.Name == "" {
		return ""
	}
	if i.Alias != "" {
		return i.Name + "（" + i.Alias + "）"
	}
	return i.Name
}

type cacheEntry struct {
	identity Identity
	expires  time.Time
}

// Resolver talks to the Contacts API. It is safe for concurrent use and keeps
// an in-process cache: a deployment runs a single app container, and names
// change rarely.
type Resolver struct {
	// BaseURL overrides the API origin in tests.
	BaseURL string
	// Client overrides the HTTP client in tests.
	Client *http.Client
	// Now overrides the clock in tests.
	Now func() time.Time

	mu         sync.Mutex
	token      string
	tokenKey   string
	tokenUntil time.Time
	cache      map[string]cacheEntry
}

// NewResolver returns a Resolver with production defaults.
func NewResolver() *Resolver {
	return &Resolver{
		Client: &http.Client{
			// The API contract has no redirects, and following one could
			// carry the access token or app secret to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		cache: make(map[string]cacheEntry),
	}
}

func (r *Resolver) clock() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Resolver) baseURL() string {
	if strings.TrimSpace(r.BaseURL) != "" {
		return strings.TrimRight(r.BaseURL, "/")
	}
	return defaultBaseURL
}

func cacheKey(cfg Config, openUserID string) string {
	sum := sha256.Sum256([]byte(cfg.Secret))
	return cfg.CorpID + ":" + hex.EncodeToString(sum[:16]) + ":" + openUserID
}

// Resolve maps each open_userid to a member identity. Individual failures are
// reported per identity (Resolved=false + Reason); only failures that make the
// whole batch unusable (token, transport, malformed response) return an error.
func (r *Resolver) Resolve(
	ctx context.Context, cfg Config, openUserIDs []string,
) (map[string]Identity, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	out := make(map[string]Identity, len(openUserIDs))
	misses := make([]string, 0, len(openUserIDs))
	seen := make(map[string]struct{}, len(openUserIDs))
	now := r.clock()

	for _, id := range openUserIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if identity, ok := r.cached(cfg, id, now); ok {
			out[id] = identity
			continue
		}
		misses = append(misses, id)
	}
	if len(misses) == 0 {
		return out, nil
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	token, err := r.accessToken(ctx, cfg)
	if err != nil {
		return nil, err
	}

	userIDs, invalid, err := r.openUserIDsToUserIDs(ctx, cfg, token, misses)
	if err != nil {
		return nil, err
	}
	for _, id := range invalid {
		identity := Identity{OpenUserID: id, Reason: ReasonInvalidOpenUserID}
		out[id] = identity
		r.store(cfg, identity)
	}

	if len(userIDs) > 0 {
		resolved := r.fetchUsers(ctx, token, userIDs)
		for _, identity := range resolved {
			out[identity.OpenUserID] = identity
			r.store(cfg, identity)
		}
	}

	// Any miss we could not map at all (should not happen) stays unresolved
	// so the UI can render a stable answer.
	for _, id := range misses {
		if _, ok := out[id]; !ok {
			identity := Identity{OpenUserID: id, Reason: ReasonEmptyUserID}
			out[id] = identity
			r.store(cfg, identity)
		}
	}
	return out, nil
}

func (r *Resolver) cached(cfg Config, openUserID string, now time.Time) (Identity, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.cache[cacheKey(cfg, openUserID)]
	if !ok || !now.Before(entry.expires) {
		return Identity{}, false
	}
	return entry.identity, true
}

func (r *Resolver) store(cfg Config, identity Identity) {
	ttl := unresolvedTTL
	if identity.Resolved {
		ttl = resolvedTTL
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= maxCacheItems {
		now := r.clock()
		for key, entry := range r.cache {
			if !now.Before(entry.expires) {
				delete(r.cache, key)
			}
		}
		// Still full after pruning expired rows: drop the map rather than grow
		// without bound. Names are cheap to fetch again.
		if len(r.cache) >= maxCacheItems {
			r.cache = make(map[string]cacheEntry)
		}
	}
	r.cache[cacheKey(cfg, identity.OpenUserID)] = cacheEntry{
		identity: identity,
		expires:  r.clock().Add(ttl),
	}
}

type tokenResponse struct {
	ErrCode     int    `json:"errcode"`
	ErrMsg      string `json:"errmsg"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

func (r *Resolver) accessToken(ctx context.Context, cfg Config) (string, error) {
	identity := cfg.CorpID + ":" + hashSecret(cfg.Secret)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.token != "" && r.tokenKey == identity && r.clock().Before(r.tokenUntil) {
		return r.token, nil
	}

	query := url.Values{"corpid": {cfg.CorpID}, "corpsecret": {cfg.Secret}}
	var resp tokenResponse
	if err := r.getJSON(ctx, tokenPath+"?"+query.Encode(), &resp); err != nil {
		return "", err
	}
	if resp.ErrCode != 0 {
		return "", fmt.Errorf("wecom gettoken failed: errcode %d: %s",
			resp.ErrCode, redact(resp.ErrMsg, cfg.Secret, ""))
	}
	if resp.AccessToken == "" || resp.ExpiresIn <= 0 {
		return "", errors.New("wecom gettoken returned no usable token")
	}
	ttl := time.Duration(resp.ExpiresIn) * time.Second
	margin := tokenMargin
	if ttl <= margin {
		margin = ttl / 2
	}
	r.token = resp.AccessToken
	r.tokenKey = identity
	r.tokenUntil = r.clock().Add(ttl - margin)
	return r.token, nil
}

type batchResponse struct {
	ErrCode    int    `json:"errcode"`
	ErrMsg     string `json:"errmsg"`
	UserIDList []struct {
		OpenUserID string `json:"open_userid"`
		UserID     string `json:"userid"`
	} `json:"userid_list"`
	InvalidOpenUserIDList []string `json:"invalid_open_userid_list"`
}

func (r *Resolver) openUserIDsToUserIDs(
	ctx context.Context, cfg Config, token string, openUserIDs []string,
) (map[string]string, []string, error) {
	userIDs := make(map[string]string, len(openUserIDs))
	invalid := make([]string, 0)
	for start := 0; start < len(openUserIDs); start += maxBatchSize {
		end := start + maxBatchSize
		if end > len(openUserIDs) {
			end = len(openUserIDs)
		}
		payload, err := json.Marshal(map[string]any{
			"open_userid_list": openUserIDs[start:end],
		})
		if err != nil {
			return nil, nil, err
		}
		var resp batchResponse
		path := openUserIDToUserIDPath + "?access_token=" + url.QueryEscape(token)
		if err := r.postJSON(ctx, path, payload, &resp); err != nil {
			return nil, nil, err
		}
		if resp.ErrCode != 0 {
			return nil, nil, fmt.Errorf("wecom openuserid_to_userid failed: errcode %d: %s",
				resp.ErrCode, redact(resp.ErrMsg, cfg.Secret, token))
		}
		for _, item := range resp.UserIDList {
			if item.OpenUserID != "" && item.UserID != "" {
				userIDs[item.OpenUserID] = item.UserID
			}
		}
		invalid = append(invalid, resp.InvalidOpenUserIDList...)
	}
	return userIDs, invalid, nil
}

type userResponse struct {
	ErrCode int    `json:"errcode"`
	ErrMsg  string `json:"errmsg"`
	UserID  string `json:"userid"`
	Name    string `json:"name"`
	Alias   string `json:"alias"`
}

func (r *Resolver) fetchUsers(
	ctx context.Context, token string, userIDs map[string]string,
) []Identity {
	type job struct {
		openUserID string
		userID     string
	}
	jobs := make(chan job)
	results := make(chan Identity, len(userIDs))

	workers := defaultWorkers
	if len(userIDs) < workers {
		workers = len(userIDs)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				results <- r.fetchUser(ctx, token, j.openUserID, j.userID)
			}
		}()
	}
	go func() {
		for openUserID, userID := range userIDs {
			select {
			case jobs <- job{openUserID: openUserID, userID: userID}:
			case <-ctx.Done():
				close(jobs)
				return
			}
		}
		close(jobs)
	}()
	wg.Wait()
	close(results)

	out := make([]Identity, 0, len(userIDs))
	for identity := range results {
		out = append(out, identity)
	}
	return out
}

func (r *Resolver) fetchUser(
	ctx context.Context, token, openUserID, userID string,
) Identity {
	query := url.Values{"access_token": {token}, "userid": {userID}}
	var resp userResponse
	if err := r.getJSON(ctx, userGetPath+"?"+query.Encode(), &resp); err != nil {
		return Identity{OpenUserID: openUserID, UserID: userID, Reason: "api_error"}
	}
	if resp.ErrCode == 60011 {
		// The app's visible scope does not include this member. Widening the
		// scope in the WeCom console is the only fix.
		return Identity{OpenUserID: openUserID, UserID: userID, Reason: ReasonNotVisibleScope}
	}
	if resp.ErrCode != 0 {
		return Identity{OpenUserID: openUserID, UserID: userID, Reason: fmt.Sprintf("api_%d", resp.ErrCode)}
	}
	if strings.TrimSpace(resp.Name) == "" {
		return Identity{OpenUserID: openUserID, UserID: userID, Reason: ReasonEmptyName}
	}
	return Identity{
		OpenUserID: openUserID,
		UserID:     userID,
		Name:       resp.Name,
		Alias:      resp.Alias,
		Resolved:   true,
	}
}

func (r *Resolver) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.baseURL()+path, nil)
	if err != nil {
		return err
	}
	return r.do(ctx, req, out)
}

func (r *Resolver) postJSON(ctx context.Context, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL()+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return r.do(ctx, req, out)
}

func (r *Resolver) do(_ context.Context, req *http.Request, out any) error {
	client := r.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		// *url.Error embeds the request URL, whose query carries corpsecret or
		// access_token. Redact before wrapping so the error can be logged.
		return fmt.Errorf("wecom contact request failed: %w", utils.RedactRequestError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wecom contact request returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("read wecom contact response: %w", err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode wecom contact response: %w", err)
	}
	return nil
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:16])
}

// redact removes credentials from upstream text before it reaches logs or an
// operator-facing error.
func redact(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text
}
