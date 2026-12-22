package handler

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// oidcHandoffTTL bounds how long the SPA has to redeem the hand-off after the
// IdP redirect comes back.
const oidcHandoffTTL = 2 * time.Minute

const oidcHandoffRedisPrefix = "weknora:oidc:handoff:"

// oidcHandoffStore parks a freshly issued OIDC session until the SPA redeems
// it. The redirect callback cannot set the session cookies itself: the SPA
// writes session cookies under a cross-tab lock, and a Set-Cookie that raced
// an in-flight refresh in another tab would leave the wrong pair in the jar.
// The callback therefore stores the pair behind a single-use random id, the
// redirect fragment carries only that id plus the user/tenant shape, and the
// SPA redeems it through /auth/oidc/exchange inside the session lock.
//
// With a shared Redis (multi-replica deployments) the entry lives there so the
// redeem call may land on any replica; without one the store is process-local
// and in memory.
// oidcHandoffBackend is the storage surface the auth handlers use. The
// in-memory/Redis store below implements it; tests inject wrappers that fail
// at specific points to exercise the handler's 401/503 classification.
type oidcHandoffBackend interface {
	put(ctx context.Context, response *types.OIDCCallbackResponse) (string, error)
	peek(ctx context.Context, id string) (*types.OIDCCallbackResponse, bool, error)
	take(ctx context.Context, id string) (*types.OIDCCallbackResponse, bool, error)
}

type oidcHandoffStore struct {
	mu      sync.Mutex
	entries map[string]oidcHandoffEntry
	now     func() time.Time
	redis   *redis.Client
}

type oidcHandoffEntry struct {
	response *types.OIDCCallbackResponse
	expires  time.Time
}

func newOIDCHandoffStore() *oidcHandoffStore {
	return &oidcHandoffStore{entries: make(map[string]oidcHandoffEntry), now: time.Now}
}

func newOIDCHandoffStoreWithRedis(client *redis.Client) *oidcHandoffStore {
	if client == nil {
		return newOIDCHandoffStore()
	}
	return &oidcHandoffStore{entries: make(map[string]oidcHandoffEntry), now: time.Now, redis: client}
}

func newOIDCHandoffID() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// put stores the response and returns the id the redirect carries.
func (s *oidcHandoffStore) put(ctx context.Context, response *types.OIDCCallbackResponse) (string, error) {
	id, err := newOIDCHandoffID()
	if err != nil {
		return "", err
	}
	if s.redis != nil {
		payload, err := json.Marshal(response)
		if err != nil {
			return "", err
		}
		if err := s.redis.Set(ctx, oidcHandoffRedisPrefix+id, payload, oidcHandoffTTL).Err(); err != nil {
			return "", err
		}
		return id, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for key, entry := range s.entries {
		if now.After(entry.expires) {
			delete(s.entries, key)
		}
	}
	stored := *response
	s.entries[id] = oidcHandoffEntry{response: &stored, expires: now.Add(oidcHandoffTTL)}
	return id, nil
}

// peek returns the response for id without removing it, so the handler can
// validate the parked session before consuming the single-use hand-off: an
// infrastructure failure during validation must leave the hand-off in place
// for a retry (take() below is the only consumer, so a peek racing another
// redeem still leaves exactly one taker). Storage errors are reported
// separately, same as take.
//
// The returned response is a copy: the caller mutates it (the takeover branch
// replaces the pair), and every other in-flight peek of the same id must not
// observe those writes.
func (s *oidcHandoffStore) peek(ctx context.Context, id string) (*types.OIDCCallbackResponse, bool, error) {
	if id == "" {
		return nil, false, nil
	}
	if s.redis != nil {
		raw, err := s.redis.Get(ctx, oidcHandoffRedisPrefix+id).Bytes()
		if err != nil {
			if err == redis.Nil {
				return nil, false, nil
			}
			logger.Warnf(ctx, "[oidc-handoff] redis peek failed: %v", err)
			return nil, false, err
		}
		var response types.OIDCCallbackResponse
		if err := json.Unmarshal(raw, &response); err != nil {
			return nil, false, nil
		}
		return &response, true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[id]
	if !ok || s.now().After(entry.expires) {
		return nil, false, nil
	}
	cp := *entry.response
	return &cp, true, nil
}

// take returns and removes the response for id; a second call finds nothing.
// A storage error is reported separately so the handler can tell "this id is
// invalid or expired" (401) from "the shared store is unavailable" (503): a
// transient store failure must not look like a bad hand-off.
func (s *oidcHandoffStore) take(ctx context.Context, id string) (*types.OIDCCallbackResponse, bool, error) {
	if id == "" {
		return nil, false, nil
	}
	if s.redis != nil {
		raw, err := s.redis.GetDel(ctx, oidcHandoffRedisPrefix+id).Bytes()
		if err != nil {
			if err == redis.Nil {
				return nil, false, nil
			}
			logger.Warnf(ctx, "[oidc-handoff] redis take failed: %v", err)
			return nil, false, err
		}
		var response types.OIDCCallbackResponse
		if err := json.Unmarshal(raw, &response); err != nil {
			return nil, false, nil
		}
		return &response, true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[id]
	delete(s.entries, id)
	if !ok || s.now().After(entry.expires) {
		return nil, false, nil
	}
	cp := *entry.response
	return &cp, true, nil
}
