package service

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type fakeTenantAPIKeyRepo struct {
	byHash              map[string]*types.TenantAPIKey
	nextID              uint64
	lastUsedUpdateCount int
	// revokeErrID makes RevokeAPIKey fail for one key id, so the rotation
	// compensation path can be exercised.
	revokeErrID uint64
}

func TestTenantAPIKeyServiceCreateAPIKeyUsesSKPrefix(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)

	result, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID: 42,
		Name:     "integration",
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}
	if !strings.HasPrefix(result.Token, "sk-") {
		t.Fatalf("created token = %q, want sk- prefix", result.Token)
	}
	if result.APIKey.APIKey != result.Token {
		t.Fatalf("created api_key = %q, want token %q", result.APIKey.APIKey, result.Token)
	}
}

func newFakeTenantAPIKeyRepo() *fakeTenantAPIKeyRepo {
	return &fakeTenantAPIKeyRepo{byHash: map[string]*types.TenantAPIKey{}, nextID: 1}
}

func (r *fakeTenantAPIKeyRepo) CreateAPIKey(_ context.Context, key *types.TenantAPIKey) error {
	if _, ok := r.byHash[key.KeyHash]; ok {
		return errors.New("duplicate key hash")
	}
	cp := *key
	cp.ID = r.nextID
	r.nextID++
	r.byHash[cp.KeyHash] = &cp
	key.ID = cp.ID
	return nil
}

func (r *fakeTenantAPIKeyRepo) GetAPIKeyByHash(_ context.Context, hash string) (*types.TenantAPIKey, error) {
	key, ok := r.byHash[hash]
	if !ok {
		return nil, apprepo.ErrTenantAPIKeyNotFound
	}
	cp := *key
	return &cp, nil
}

func (r *fakeTenantAPIKeyRepo) ListAPIKeys(_ context.Context, tenantID uint64) ([]*types.TenantAPIKey, error) {
	out := []*types.TenantAPIKey{}
	for _, key := range r.byHash {
		if key.TenantIDValue() == tenantID && key.RevokedAt == nil {
			cp := *key
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *fakeTenantAPIKeyRepo) ListPlatformAPIKeys(_ context.Context) ([]*types.TenantAPIKey, error) {
	out := []*types.TenantAPIKey{}
	for _, key := range r.byHash {
		if key.IsPlatform() && key.RevokedAt == nil {
			cp := *key
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *fakeTenantAPIKeyRepo) RevokeAPIKey(_ context.Context, tenantID uint64, id uint64) error {
	now := time.Now()
	if r.revokeErrID == id {
		return errors.New("revoke failed")
	}
	for _, key := range r.byHash {
		if key.ID == id && key.TenantIDValue() == tenantID && key.RevokedAt == nil {
			key.RevokedAt = &now
			return nil
		}
	}
	return apprepo.ErrTenantAPIKeyNotFound
}

// RotateAPIKey mirrors the repository transaction: either the old key is
// revoked and the replacement becomes live together, or nothing changes.
func (r *fakeTenantAPIKeyRepo) RotateAPIKey(
	_ context.Context, tenantID uint64, oldID uint64, replacement *types.TenantAPIKey,
) error {
	if r.revokeErrID == oldID {
		return errors.New("revoke failed")
	}
	var old *types.TenantAPIKey
	for _, key := range r.byHash {
		if key.ID == oldID && key.TenantIDValue() == tenantID && key.RevokedAt == nil {
			old = key
			break
		}
	}
	if old == nil {
		return apprepo.ErrTenantAPIKeyNotFound
	}
	if _, ok := r.byHash[replacement.KeyHash]; ok {
		return errors.New("duplicate key hash")
	}
	now := time.Now()
	old.RevokedAt = &now
	cp := *replacement
	cp.ID = r.nextID
	r.nextID++
	r.byHash[cp.KeyHash] = &cp
	replacement.ID = cp.ID
	return nil
}

func (r *fakeTenantAPIKeyRepo) GetAPIKeyByID(
	_ context.Context, tenantID uint64, id uint64,
) (*types.TenantAPIKey, error) {
	for _, key := range r.byHash {
		if key.ID == id && key.TenantIDValue() == tenantID && key.RevokedAt == nil {
			cp := *key
			return &cp, nil
		}
	}
	return nil, apprepo.ErrTenantAPIKeyNotFound
}

// UpdateAPIKey 模拟仓储的租户边界并覆盖 API Key 的可配置属性。
// 传入租户 ID、Key ID 和新配置，返回更新后的 Key；跨租户或已撤销目标返回未找到。
func (r *fakeTenantAPIKeyRepo) UpdateAPIKey(
	_ context.Context, tenantID uint64, id uint64, update *types.TenantAPIKey,
) (*types.TenantAPIKey, error) {
	for _, key := range r.byHash {
		if key.ID == id && key.TenantIDValue() == tenantID && key.RevokedAt == nil {
			key.Name = update.Name
			key.FullAccess = update.FullAccess
			key.KnowledgeBaseIDs = append(types.StringArray(nil), update.KnowledgeBaseIDs...)
			key.Capabilities = append(types.StringArray(nil), update.Capabilities...)
			key.AgentID = update.AgentID
			key.RateLimitPerMinute = update.RateLimitPerMinute
			key.DailyQuota = update.DailyQuota
			key.ExpiresAt = update.ExpiresAt
			cp := *key
			return &cp, nil
		}
	}
	return nil, apprepo.ErrTenantAPIKeyNotFound
}

// TestTenantAPIKeyServiceUpdateNormalizesConfiguration 验证通用更新的输入规范化。
// 输入包含重复 ID/能力和 UTC+8 到期时间，输出应去重、清理名称并统一为 UTC。
func TestTenantAPIKeyServiceUpdateNormalizesConfiguration(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)
	created, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID: 42, Name: "scoped", Capabilities: []string{"retrieve"},
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}

	expiresAt := time.Date(2026, 9, 1, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))
	agentID := " agent-a "
	rateLimit := 60
	dailyQuota := 5000
	updated, err := svc.UpdateAPIKey(ctx, interfaces.TenantAPIKeyUpdateRequest{
		TenantID: 42, APIKeyID: created.APIKey.ID,
		Name: " updated ", Capabilities: []string{"retrieve", "chat", "retrieve"},
		KnowledgeBaseIDs:   []string{" kb-1 ", "", "kb-2", "kb-1"},
		AgentID:            &agentID,
		RateLimitPerMinute: &rateLimit,
		DailyQuota:         &dailyQuota,
		ExpiresAt:          &expiresAt,
	})
	if err != nil {
		t.Fatalf("UpdateAPIKey returned error: %v", err)
	}
	if updated.Name != "updated" {
		t.Fatalf("name = %q, want updated", updated.Name)
	}
	if updated.RateLimitPerMinute != 60 || updated.DailyQuota != 5000 {
		t.Fatalf("limits = %d/%d, want 60/5000", updated.RateLimitPerMinute, updated.DailyQuota)
	}
	if got, want := []string(updated.KnowledgeBaseIDs), []string{"kb-1", "kb-2"}; !apiKeyEqualStrings(got, want) {
		t.Fatalf("knowledge_base_ids = %#v, want %#v", got, want)
	}
	if got, want := []string(updated.Capabilities), []string{"retrieve", "chat"}; !apiKeyEqualStrings(got, want) {
		t.Fatalf("capabilities = %#v, want %#v", got, want)
	}
	if updated.ExpiresAt == nil || updated.ExpiresAt.Location() != time.UTC {
		t.Fatalf("expires_at = %v, want UTC", updated.ExpiresAt)
	}
	if updated.AgentID != "agent-a" {
		t.Fatalf("agent_id = %q, want agent-a", updated.AgentID)
	}

	full, err := svc.UpdateAPIKey(ctx, interfaces.TenantAPIKeyUpdateRequest{
		TenantID: 42, APIKeyID: created.APIKey.ID, Name: "full", FullAccess: true,
		KnowledgeBaseIDs: []string{"kb-ignored"}, Capabilities: []string{"retrieve"},
	})
	if err != nil {
		t.Fatalf("updating to full access returned error: %v", err)
	}
	if !full.FullAccess || len(full.KnowledgeBaseIDs) != 0 || len(full.Capabilities) != 0 {
		t.Fatalf("full access scope = full:%v kbs:%v caps:%v, want true/empty/empty",
			full.FullAccess, full.KnowledgeBaseIDs, full.Capabilities)
	}
	// Omitting the r40 fields keeps the stored binding and limits.
	if full.AgentID != "agent-a" || full.RateLimitPerMinute != 60 || full.DailyQuota != 5000 {
		t.Fatalf("omitted fields lost: agent=%q limits=%d/%d, want agent-a 60/5000",
			full.AgentID, full.RateLimitPerMinute, full.DailyQuota)
	}

	// Sending explicit empty/zero clears the same fields.
	empty := ""
	zero := 0
	cleared, err := svc.UpdateAPIKey(ctx, interfaces.TenantAPIKeyUpdateRequest{
		TenantID: 42, APIKeyID: created.APIKey.ID, Name: "full", FullAccess: true,
		AgentID: &empty, RateLimitPerMinute: &zero, DailyQuota: &zero,
	})
	if err != nil {
		t.Fatalf("clearing r40 fields returned error: %v", err)
	}
	if cleared.AgentID != "" || cleared.RateLimitPerMinute != 0 || cleared.DailyQuota != 0 {
		t.Fatalf("explicit clear = agent:%q limits:%d/%d, want empty/0/0",
			cleared.AgentID, cleared.RateLimitPerMinute, cleared.DailyQuota)
	}
}

func apiKeyEqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestTenantAPIKeyServiceRotateKeepsConfiguration verifies rotation issues a
// new secret with the same scope while the old secret stops working.
func TestTenantAPIKeyServiceRotateKeepsConfiguration(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)
	expiresAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)

	created, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID: 42, Name: "partner-portal", Capabilities: []string{"retrieve", "chat"},
		KnowledgeBaseIDs: []string{"kb-1"}, AgentID: "agent-a",
		RateLimitPerMinute: 120, DailyQuota: 5000, ExpiresAt: &expiresAt,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}

	rotated, err := svc.RotateAPIKey(ctx, 42, created.APIKey.ID)
	if err != nil {
		t.Fatalf("RotateAPIKey returned error: %v", err)
	}
	if rotated.Token == created.Token {
		t.Fatal("rotation must issue a new secret")
	}
	if rotated.APIKey.ID == created.APIKey.ID {
		t.Fatal("rotation must create a new key row")
	}
	if rotated.APIKey.Name != "partner-portal" || !apiKeyEqualStrings(
		[]string(rotated.APIKey.Capabilities), []string{"retrieve", "chat"}) {
		t.Fatalf("rotated scope = name:%q caps:%v, want the original configuration",
			rotated.APIKey.Name, rotated.APIKey.Capabilities)
	}
	if got := []string(rotated.APIKey.KnowledgeBaseIDs); !apiKeyEqualStrings(got, []string{"kb-1"}) {
		t.Fatalf("rotated knowledge bases = %v, want kb-1", got)
	}
	if rotated.APIKey.AgentID != "agent-a" {
		t.Fatalf("rotated agent binding = %q, want agent-a", rotated.APIKey.AgentID)
	}
	if rotated.APIKey.RateLimitPerMinute != 120 || rotated.APIKey.DailyQuota != 5000 {
		t.Fatalf("rotated limits = %d/%d, want 120/5000",
			rotated.APIKey.RateLimitPerMinute, rotated.APIKey.DailyQuota)
	}
	if rotated.APIKey.ExpiresAt == nil || !rotated.APIKey.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("rotated expiry = %v, want %v", rotated.APIKey.ExpiresAt, expiresAt)
	}

	if _, err := svc.AuthenticateAPIKey(ctx, created.Token); err == nil {
		t.Fatal("the old secret must stop authenticating after rotation")
	}
	auth, err := svc.AuthenticateAPIKey(ctx, rotated.Token)
	if err != nil {
		t.Fatalf("the new secret must authenticate: %v", err)
	}
	if auth.ID != rotated.APIKey.ID {
		t.Fatalf("authenticated key id = %d, want %d", auth.ID, rotated.APIKey.ID)
	}
}

// TestTenantAPIKeyServiceRotateRejectsForeignKey keeps the tenant boundary.
func TestTenantAPIKeyServiceRotateRejectsForeignKey(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)
	created, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID: 43, Name: "other", Capabilities: []string{"retrieve"},
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}
	if _, err := svc.RotateAPIKey(ctx, 42, created.APIKey.ID); err == nil {
		t.Fatal("rotating another workspace's key must fail")
	}
}

// TestTenantAPIKeyServiceRotateLeavesNoReplacementWhenRevokeFails pins the
// all-or-nothing outcome: if the old secret cannot be revoked, the rotation
// fails and no replacement key row exists at all.
func TestTenantAPIKeyServiceRotateLeavesNoReplacementWhenRevokeFails(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)
	created, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID: 42, Name: "partner-portal", Capabilities: []string{"retrieve"},
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}
	repo.revokeErrID = created.APIKey.ID

	if _, err := svc.RotateAPIKey(ctx, 42, created.APIKey.ID); err == nil {
		t.Fatal("rotation must fail when the old key cannot be revoked")
	}
	if len(repo.byHash) != 1 {
		t.Fatalf("key rows after a failed rotation = %d, want 1 (no replacement persisted)", len(repo.byHash))
	}
	live := 0
	for _, key := range repo.byHash {
		if key.RevokedAt == nil {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("live keys after a failed rotation = %d, want 1 (only the original)", live)
	}
}

func (r *fakeTenantAPIKeyRepo) RevokePlatformAPIKey(_ context.Context, id uint64) error {
	now := time.Now()
	for _, key := range r.byHash {
		if key.ID == id && key.IsPlatform() && key.RevokedAt == nil {
			key.RevokedAt = &now
			return nil
		}
	}
	return apprepo.ErrTenantAPIKeyNotFound
}

func (r *fakeTenantAPIKeyRepo) UpdateAPIKeyHash(_ context.Context, id uint64, hash string) error {
	for oldHash, key := range r.byHash {
		if key.ID == id && key.RevokedAt == nil {
			delete(r.byHash, oldHash)
			key.KeyHash = hash
			r.byHash[hash] = key
			return nil
		}
	}
	return apprepo.ErrTenantAPIKeyNotFound
}

func (r *fakeTenantAPIKeyRepo) HasKeysWithPlaceholderHash(_ context.Context) (bool, error) {
	for _, key := range r.byHash {
		if key.RevokedAt == nil && strings.HasPrefix(key.KeyHash, "migrated-tenant-") {
			return true, nil
		}
	}
	return false, nil
}

func (r *fakeTenantAPIKeyRepo) ListKeysWithPlaceholderHash(_ context.Context) ([]*types.TenantAPIKey, error) {
	out := []*types.TenantAPIKey{}
	for _, key := range r.byHash {
		if key.RevokedAt == nil && strings.HasPrefix(key.KeyHash, "migrated-tenant-") {
			cp := *key
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *fakeTenantAPIKeyRepo) UpdateAPIKeyLastUsed(_ context.Context, id uint64, at time.Time) error {
	r.lastUsedUpdateCount++
	for _, key := range r.byHash {
		if key.ID == id && key.RevokedAt == nil {
			key.LastUsedAt = &at
		}
	}
	return nil
}

func TestTenantAPIKeyServiceBackfillMissingKeyHashes(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)

	token := "sk-legacy-token-value"
	legacy := &types.TenantAPIKey{
		TenantID:   uint64Pointer(7),
		Name:       "legacy",
		KeyHash:    "migrated-tenant-7",
		APIKey:     token,
		FullAccess: true,
	}
	if err := repo.CreateAPIKey(ctx, legacy); err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}

	n, err := svc.BackfillMissingKeyHashes(ctx)
	if err != nil {
		t.Fatalf("BackfillMissingKeyHashes returned error: %v", err)
	}
	if n != 1 {
		t.Fatalf("backfilled = %d, want 1", n)
	}
	if _, err := svc.AuthenticateAPIKey(ctx, token); err != nil {
		t.Fatalf("AuthenticateAPIKey after backfill returned error: %v", err)
	}
	if n, err := svc.BackfillMissingKeyHashes(ctx); err != nil || n != 0 {
		t.Fatalf("second BackfillMissingKeyHashes = (%d, %v), want (0, nil)", n, err)
	}
}

func uint64Pointer(value uint64) *uint64 { return &value }

func TestTenantAPIKeyServiceCreatesPlatformKeyWithoutTenant(t *testing.T) {
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)
	created, err := svc.CreateAPIKey(context.Background(), interfaces.TenantAPIKeyCreateRequest{
		ScopeType:    types.APIKeyScopePlatform,
		Name:         "automation",
		Capabilities: []string{string(types.APIKeyCapabilityRetrieve)},
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}
	if !created.APIKey.IsPlatform() || created.APIKey.TenantID != nil {
		t.Fatalf("created key scope = %q tenant=%v, want platform with nil tenant", created.APIKey.ScopeType, created.APIKey.TenantID)
	}
	if created.APIKey.FullAccess {
		t.Fatal("platform API key must not be full-access")
	}
}

func TestTenantAPIKeyServiceRejectsFullAccessPlatformKey(t *testing.T) {
	svc := NewTenantAPIKeyService(newFakeTenantAPIKeyRepo())
	_, err := svc.CreateAPIKey(context.Background(), interfaces.TenantAPIKeyCreateRequest{
		ScopeType: types.APIKeyScopePlatform,
		Name:      "unsafe", FullAccess: true,
	})
	if err == nil {
		t.Fatal("full-access platform key should be rejected")
	}
}

func TestTenantAPIKeyServiceRevokeAPIKey(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)

	created, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID: 42,
		Name:     "integration",
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}
	if err := svc.RevokeAPIKey(ctx, 42, created.APIKey.ID); err != nil {
		t.Fatalf("RevokeAPIKey returned error: %v", err)
	}
	if _, err := svc.AuthenticateAPIKey(ctx, created.Token); err == nil {
		t.Fatal("revoked key should not authenticate")
	}
}

func TestTenantAPIKeyServiceAuthenticateThrottlesLastUsedUpdates(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)

	created, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID: 42,
		Name:     "integration",
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}

	for i := 0; i < 5; i++ {
		if _, err := svc.AuthenticateAPIKey(ctx, created.Token); err != nil {
			t.Fatalf("AuthenticateAPIKey #%d returned error: %v", i+1, err)
		}
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for repo.lastUsedUpdateCount == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if repo.lastUsedUpdateCount != 1 {
		t.Fatalf("last_used update count = %d, want 1 (throttled async write)", repo.lastUsedUpdateCount)
	}
}

func TestTenantAPIKeyServiceAuthenticateRejectsExpiredKey(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)

	expired := time.Now().UTC().Add(-time.Minute)
	created, err := svc.CreateAPIKey(ctx, interfaces.TenantAPIKeyCreateRequest{
		TenantID:  42,
		Name:      "short-lived",
		ExpiresAt: &expired,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey returned error: %v", err)
	}
	if _, err := svc.AuthenticateAPIKey(ctx, created.Token); err == nil {
		t.Fatal("expired key should not authenticate")
	}
}

// TestTenantAPIKeyServiceListAPIKeysPageWalksWithACursor covers the cross-workspace
// overview contract: a page holds at most limit keys newer-first by id, the
// returned cursor continues the walk, has_more is true while a further page
// exists, and a non-positive limit never falls through to an unbounded read.
func TestTenantAPIKeyServiceListAPIKeysPageWalksWithACursor(t *testing.T) {
	ctx := context.Background()
	repo := newFakeTenantAPIKeyRepo()
	svc := NewTenantAPIKeyService(repo)
	for _, req := range []interfaces.TenantAPIKeyCreateRequest{
		{TenantID: 1, Name: "a1"},
		{TenantID: 1, Name: "a2"},
		{TenantID: 2, Name: "b1"},
	} {
		if _, err := svc.CreateAPIKey(ctx, req); err != nil {
			t.Fatalf("CreateAPIKey(%q) returned error: %v", req.Name, err)
		}
	}

	first, cursor, hasMore, err := svc.ListAPIKeysPage(ctx, 0, 2)
	if err != nil {
		t.Fatalf("ListAPIKeysPage(0, 2) returned error: %v", err)
	}
	if len(first) != 2 || !hasMore {
		t.Fatalf("first page = %d rows, hasMore=%v; want 2 rows and hasMore", len(first), hasMore)
	}
	if first[0].Name != "b1" || first[1].Name != "a2" {
		t.Fatalf("first page order = %q, %q; want b1, a2", first[0].Name, first[1].Name)
	}
	if cursor != first[1].ID {
		t.Fatalf("cursor = %d, want the last returned key id %d", cursor, first[1].ID)
	}

	second, next, hasMore, err := svc.ListAPIKeysPage(ctx, cursor, 2)
	if err != nil {
		t.Fatalf("ListAPIKeysPage(cursor, 2) returned error: %v", err)
	}
	if len(second) != 1 || second[0].Name != "a1" || hasMore {
		t.Fatalf("second page = %d rows (hasMore=%v); want only a1 without hasMore", len(second), hasMore)
	}
	if next != second[0].ID {
		t.Fatalf("second cursor = %d, want %d", next, second[0].ID)
	}

	done, kept, hasMore, err := svc.ListAPIKeysPage(ctx, next, 2)
	if err != nil || len(done) != 0 || hasMore {
		t.Fatalf("walk past the last row = %d rows, hasMore=%v, err=%v; want an empty page", len(done), hasMore, err)
	}
	if kept != next {
		t.Fatalf("empty page moved the cursor to %d, want it kept at %d", kept, next)
	}

	none, _, _, err := svc.ListAPIKeysPage(ctx, 0, 0)
	if err != nil || len(none) != 0 {
		t.Fatalf("ListAPIKeysPage(0, 0) = %d rows, err=%v; want an empty page", len(none), err)
	}
}

// ListAPIKeysPage mirrors the repository's keyset query: live workspace keys
// only, newest first by id, ids below the cursor, limit applied last.
func (r *fakeTenantAPIKeyRepo) ListAPIKeysPage(_ context.Context, afterID uint64, limit int) ([]*types.TenantAPIKey, error) {
	all := make([]*types.TenantAPIKey, 0, len(r.byHash))
	for _, key := range r.byHash {
		if key.IsPlatform() || key.RevokedAt != nil {
			continue
		}
		if afterID > 0 && key.ID >= afterID {
			continue
		}
		cp := *key
		all = append(all, &cp)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
	if limit >= 0 && limit < len(all) {
		all = all[:limit]
	}
	return all, nil
}
