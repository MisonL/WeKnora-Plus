package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// apiKeyLastUsedMinInterval bounds how often we persist last_used_at per key.
// The UI only needs minute-level freshness; throttling avoids a DB write on
// every authenticated request under high QPS.
const apiKeyLastUsedMinInterval = time.Minute

type tenantAPIKeyService struct {
	repo          interfaces.TenantAPIKeyRepository
	lastUsedTouch sync.Map // key ID (uint64) -> time.Time of last persisted touch
}

func NewTenantAPIKeyService(repo interfaces.TenantAPIKeyRepository) interfaces.TenantAPIKeyService {
	return &tenantAPIKeyService{repo: repo}
}

func (s *tenantAPIKeyService) CreateAPIKey(
	ctx context.Context, req interfaces.TenantAPIKeyCreateRequest,
) (*interfaces.TenantAPIKeyCreateResult, error) {
	scopeType := types.NormalizeAPIKeyScopeType(req.ScopeType)
	if scopeType == types.APIKeyScopeTenant && req.TenantID == 0 {
		return nil, errors.New("tenant_id is required")
	}
	if scopeType == types.APIKeyScopePlatform && req.FullAccess {
		return nil, errors.New("platform API keys require explicit capabilities")
	}
	capabilities := types.NormalizeAPIKeyCapabilities(types.StringArray(req.Capabilities))
	if scopeType == types.APIKeyScopePlatform && len(capabilities) == 0 {
		return nil, errors.New("platform API keys require at least one capability")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	token, err := generateTenantAPIKeyToken()
	if err != nil {
		return nil, err
	}
	expiresAt := req.ExpiresAt
	if expiresAt != nil {
		utc := expiresAt.UTC()
		expiresAt = &utc
	}
	var tenantID *uint64
	if scopeType == types.APIKeyScopeTenant {
		tenantID = &req.TenantID
	}
	key := &types.TenantAPIKey{
		TenantID:           tenantID,
		ScopeType:          scopeType,
		Name:               name,
		KeyHash:            hashTenantAPIKey(token),
		APIKey:             token,
		FullAccess:         req.FullAccess,
		KnowledgeBaseIDs:   normalizeAPIKeyIDs(req.KnowledgeBaseIDs),
		Capabilities:       capabilities,
		AgentID:            strings.TrimSpace(req.AgentID),
		RateLimitPerMinute: req.RateLimitPerMinute,
		DailyQuota:         req.DailyQuota,
		ExpiresAt:          expiresAt,
	}
	if key.FullAccess {
		key.KnowledgeBaseIDs = nil
		key.Capabilities = nil
	}
	if err := s.repo.CreateAPIKey(ctx, key); err != nil {
		return nil, err
	}
	return &interfaces.TenantAPIKeyCreateResult{APIKey: key, Token: token}, nil
}

func (s *tenantAPIKeyService) AuthenticateAPIKey(ctx context.Context, token string) (*types.TenantAPIKey, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, apprepo.ErrTenantAPIKeyNotFound
	}
	key, err := s.repo.GetAPIKeyByHash(ctx, hashTenantAPIKey(token))
	if err != nil {
		return nil, err
	}
	if key.RevokedAt != nil {
		return nil, apprepo.ErrTenantAPIKeyNotFound
	}
	if key.ExpiresAt != nil && time.Now().UTC().After(key.ExpiresAt.UTC()) {
		return nil, apprepo.ErrTenantAPIKeyNotFound
	}
	s.touchAPIKeyLastUsedAsync(key.ID)
	return key, nil
}

// touchAPIKeyLastUsedAsync persists last_used_at at most once per key per
// apiKeyLastUsedMinInterval. The write runs in a detached goroutine so auth
// latency is not tied to an UPDATE on the hot path.
func (s *tenantAPIKeyService) touchAPIKeyLastUsedAsync(keyID uint64) {
	now := time.Now().UTC()
	if v, ok := s.lastUsedTouch.Load(keyID); ok {
		if now.Sub(v.(time.Time)) < apiKeyLastUsedMinInterval {
			return
		}
	}
	s.lastUsedTouch.Store(keyID, now)
	go func(id uint64, at time.Time) {
		if err := s.repo.UpdateAPIKeyLastUsed(context.Background(), id, at); err != nil {
			logger.Warnf(context.Background(),
				"failed to update tenant api key last_used_at (id=%d): %v", id, err)
			s.lastUsedTouch.Delete(id)
		}
	}(keyID, now)
}

func (s *tenantAPIKeyService) ListAPIKeys(ctx context.Context, tenantID uint64) ([]*types.TenantAPIKey, error) {
	return s.repo.ListAPIKeys(ctx, tenantID)
}

// ListAPIKeysPage loads one keyset page of workspace API keys across all
// workspaces: up to limit keys older than afterID (0 = from the newest), the
// cursor to continue from (the last returned id), and whether another page
// follows. One extra row is read to answer has_more without a second COUNT
// query. A non-positive limit is rejected here because gorm treats
// Limit(<=0) as "no limit", which would turn the overview query unbounded.
func (s *tenantAPIKeyService) ListAPIKeysPage(
	ctx context.Context, afterID uint64, limit int,
) ([]*types.TenantAPIKey, uint64, bool, error) {
	if limit <= 0 {
		return nil, 0, false, nil
	}
	rows, err := s.repo.ListAPIKeysPage(ctx, afterID, limit+1)
	if err != nil {
		return nil, 0, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	cursor := afterID
	if len(rows) > 0 {
		cursor = rows[len(rows)-1].ID
	}
	return rows, cursor, hasMore, nil
}

func (s *tenantAPIKeyService) ListPlatformAPIKeys(ctx context.Context) ([]*types.TenantAPIKey, error) {
	return s.repo.ListPlatformAPIKeys(ctx)
}

// UpdateAPIKey 按创建接口的相同语义更新租户 API Key 配置。
// scoped Key 需要至少一个能力；full-access Key 会清空细粒度能力和知识库范围。
func (s *tenantAPIKeyService) UpdateAPIKey(
	ctx context.Context, req interfaces.TenantAPIKeyUpdateRequest,
) (*types.TenantAPIKey, error) {
	if req.TenantID == 0 {
		return nil, errors.New("tenant_id is required")
	}
	if req.APIKeyID == 0 {
		return nil, errors.New("api_key_id is required")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	capabilities := types.NormalizeAPIKeyCapabilities(types.StringArray(req.Capabilities))
	if !req.FullAccess && len(capabilities) == 0 {
		return nil, errors.New("capabilities are required for scoped API keys")
	}
	expiresAt := req.ExpiresAt
	if expiresAt != nil {
		utc := expiresAt.UTC()
		expiresAt = &utc
	}
	existing, err := s.repo.GetAPIKeyByID(ctx, req.TenantID, req.APIKeyID)
	if err != nil {
		return nil, err
	}
	// r40 added agent binding and limits to PUT; older callers that omit them
	// must keep the stored values instead of silently clearing them.
	agentID := existing.AgentID
	if req.AgentID != nil {
		agentID = strings.TrimSpace(*req.AgentID)
	}
	rateLimit := existing.RateLimitPerMinute
	if req.RateLimitPerMinute != nil {
		rateLimit = *req.RateLimitPerMinute
	}
	dailyQuota := existing.DailyQuota
	if req.DailyQuota != nil {
		dailyQuota = *req.DailyQuota
	}
	key := &types.TenantAPIKey{
		Name:               name,
		FullAccess:         req.FullAccess,
		KnowledgeBaseIDs:   normalizeAPIKeyIDs(req.KnowledgeBaseIDs),
		Capabilities:       capabilities,
		AgentID:            agentID,
		RateLimitPerMinute: rateLimit,
		DailyQuota:         dailyQuota,
		ExpiresAt:          expiresAt,
	}
	if key.FullAccess {
		key.KnowledgeBaseIDs = nil
		key.Capabilities = nil
	}
	return s.repo.UpdateAPIKey(ctx, req.TenantID, req.APIKeyID, key)
}

// RotateAPIKey issues a fresh secret for an existing key and keeps its whole
// configuration: name, access mode, capabilities, knowledge-base scope, agent
// binding and expiry. Long-lived integration credentials are rotated by
// creating a new key and revoking the old one; doing that here means the
// operator cannot silently drop a scope field while retyping it.
//
// The replacement insert and old-secret revoke commit in one database
// transaction (see TenantAPIKeyRepository.RotateAPIKey), so a failed rotation
// never leaves two live secrets or a revoked secret without its replacement.
func (s *tenantAPIKeyService) RotateAPIKey(
	ctx context.Context, tenantID uint64, id uint64,
) (*interfaces.TenantAPIKeyCreateResult, error) {
	if tenantID == 0 {
		return nil, errors.New("tenant_id is required")
	}
	if id == 0 {
		return nil, errors.New("api_key_id is required")
	}
	existing, err := s.repo.GetAPIKeyByID(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	token, err := generateTenantAPIKeyToken()
	if err != nil {
		return nil, err
	}
	replacement := &types.TenantAPIKey{
		TenantID:           &tenantID,
		ScopeType:          types.APIKeyScopeTenant,
		Name:               existing.Name,
		KeyHash:            hashTenantAPIKey(token),
		APIKey:             token,
		FullAccess:         existing.FullAccess,
		KnowledgeBaseIDs:   append(types.StringArray(nil), existing.KnowledgeBaseIDs...),
		Capabilities:       append(types.StringArray(nil), existing.Capabilities...),
		AgentID:            strings.TrimSpace(existing.AgentID),
		RateLimitPerMinute: existing.RateLimitPerMinute,
		DailyQuota:         existing.DailyQuota,
		ExpiresAt:          existing.ExpiresAt,
	}
	if err := s.repo.RotateAPIKey(ctx, tenantID, id, replacement); err != nil {
		return nil, err
	}
	return &interfaces.TenantAPIKeyCreateResult{APIKey: replacement, Token: token}, nil
}

func (s *tenantAPIKeyService) RevokeAPIKey(ctx context.Context, tenantID uint64, id uint64) error {
	return s.repo.RevokeAPIKey(ctx, tenantID, id)
}

func (s *tenantAPIKeyService) RevokePlatformAPIKey(ctx context.Context, id uint64) error {
	return s.repo.RevokePlatformAPIKey(ctx, id)
}

func (s *tenantAPIKeyService) BackfillMissingKeyHashes(ctx context.Context) (int, error) {
	has, err := s.repo.HasKeysWithPlaceholderHash(ctx)
	if err != nil {
		return 0, err
	}
	if !has {
		return 0, nil
	}
	keys, err := s.repo.ListKeysWithPlaceholderHash(ctx)
	if err != nil {
		return 0, err
	}
	backfilled := 0
	for _, key := range keys {
		if key == nil || strings.TrimSpace(key.APIKey) == "" {
			continue
		}
		hash := hashTenantAPIKey(key.APIKey)
		if key.KeyHash == hash {
			continue
		}
		if err := s.repo.UpdateAPIKeyHash(ctx, key.ID, hash); err != nil {
			return backfilled, err
		}
		backfilled++
	}
	return backfilled, nil
}

func generateTenantAPIKeyToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "sk-" + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hashTenantAPIKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func normalizeAPIKeyIDs(in []string) types.StringArray {
	out := types.StringArray{}
	seen := map[string]struct{}{}
	for _, id := range in {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
