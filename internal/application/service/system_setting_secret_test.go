package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 64 hex characters decode to the 32 raw bytes the AES helper expects.
const testAESKeyHex = "6162636465666768696a6b6c6d6e6f706162636465666768696a6b6c6d6e6f70"

type capturingAuditService struct {
	interfaces.AuditLogService
	entries []*types.AuditLog
}

func (c *capturingAuditService) Log(_ context.Context, entry *types.AuditLog) error {
	c.entries = append(c.entries, entry)
	return nil
}

func newSecretTestService() *systemSettingService {
	return &systemSettingService{
		repo:  &registrationSettingRepo{},
		cache: make(map[string]*types.SystemSetting),
	}
}

func TestSecretSettingIsEncryptedHiddenAndMaskedInAudit(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testAESKeyHex)
	audit := &capturingAuditService{}
	svc := newSecretTestService()
	svc.audit = audit

	row, err := svc.Update(context.Background(), "mail.smtp.password", "s3cret-pass")
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.True(t, row.IsSecret, "the first write must inherit the secret flag from the registry")

	var stored string
	require.NoError(t, json.Unmarshal(row.Value, &stored))
	assert.True(t, strings.HasPrefix(stored, utils.EncPrefix),
		"the stored value must be ciphertext, got %q", stored)
	plain, err := utils.DecryptStoredSecret(stored)
	require.NoError(t, err)
	assert.Equal(t, "s3cret-pass", plain)

	// The management UI surfaces summaries, never row values; a secret row
	// must stay hidden even though the first write did not come from a
	// pre-seeded is_secret row.
	summaries := SummarizeSystemSettings([]*types.SystemSetting{row}, "")
	require.Len(t, summaries, 1)
	assert.True(t, summaries[0].ValueHidden)
	assert.Empty(t, summaries[0].ValueJSON)

	// The audit row must carry neither plaintext nor ciphertext.
	require.Len(t, audit.entries, 1)
	details := string(audit.entries[0].Details)
	assert.NotContains(t, details, "s3cret-pass")
	assert.NotContains(t, details, stored)
	assert.Contains(t, details, "***")
}

func TestSecretSettingRequiresAESKey(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "")
	svc := newSecretTestService()

	_, err := svc.Update(context.Background(), "mail.smtp.password", "s3cret-pass")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SYSTEM_AES_KEY",
		"storing a secret without a key must fail closed instead of writing plaintext")

	// Clearing the password stays possible without a key: an empty value
	// stores nothing secret and must not lock an operator out.
	row, err := svc.Update(context.Background(), "mail.smtp.password", "")
	require.NoError(t, err)
	assert.JSONEq(t, `""`, string(row.Value))
}

func TestSecretSettingDoesNotDoubleEncrypt(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testAESKeyHex)
	svc := newSecretTestService()

	first, err := svc.Update(context.Background(), "mail.smtp.password", "pw")
	require.NoError(t, err)
	var cipher string
	require.NoError(t, json.Unmarshal(first.Value, &cipher))
	require.True(t, strings.HasPrefix(cipher, utils.EncPrefix))

	second, err := svc.Update(context.Background(), "mail.smtp.password", cipher)
	require.NoError(t, err)
	var stored string
	require.NoError(t, json.Unmarshal(second.Value, &stored))
	assert.Equal(t, cipher, stored, "an already encrypted value must be stored as-is")
}

func TestValidateMailSettingBounds(t *testing.T) {
	tests := []struct {
		name    string
		key     string
		value   any
		wantErr bool
	}{
		{name: "port zero", key: "mail.smtp.port", value: 0, wantErr: true},
		{name: "port too high", key: "mail.smtp.port", value: 70000, wantErr: true},
		{name: "port minimum", key: "mail.smtp.port", value: 1},
		{name: "port default", key: "mail.smtp.port", value: 587},
		{name: "timeout zero", key: "mail.smtp.timeout_seconds", value: 0, wantErr: true},
		{name: "timeout too high", key: "mail.smtp.timeout_seconds", value: 121, wantErr: true},
		{name: "timeout ok", key: "mail.smtp.timeout_seconds", value: 15},
		{name: "rate limit zero", key: "mail.rate_limit_per_domain_hour", value: 0, wantErr: true},
		{name: "rate limit too high", key: "mail.rate_limit_per_domain_hour", value: 10001, wantErr: true},
		{name: "rate limit ok", key: "mail.rate_limit_per_domain_hour", value: 60},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateRegistryEntry(tt.key, tt.value)
			if tt.wantErr && err == nil {
				t.Fatal("expected validation error")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected validation error: %v", err)
			}
		})
	}
}

func TestMailSecurityModeEnumIsEnforced(t *testing.T) {
	svc := newSecretTestService()
	ctx := context.Background()

	if _, err := svc.Update(ctx, "mail.smtp.security", "tls"); err == nil {
		t.Fatal("expected an enum rejection for an unknown security mode")
	}
	for _, mode := range []string{"starttls", "ssl", "plain"} {
		if _, err := svc.Update(ctx, "mail.smtp.security", mode); err != nil {
			t.Fatalf("mode %q must be accepted: %v", mode, err)
		}
	}
}

// emptySettingRepo serves an empty settings table so List/Get fall through
// to the env/default-backed virtual rows.
type emptySettingRepo struct {
	interfaces.SystemSettingRepository
}

func (emptySettingRepo) List(context.Context) ([]*types.SystemSetting, error) { return nil, nil }

func (emptySettingRepo) Get(context.Context, string) (*types.SystemSetting, error) { return nil, nil }

func TestEnvBackedSecretRowsAreMarkedSecret(t *testing.T) {
	t.Setenv("WEKNORA_SMTP_PASSWORD", "env-plaintext")
	svc := &systemSettingService{
		repo:  emptySettingRepo{},
		cache: make(map[string]*types.SystemSetting),
	}

	rows, err := svc.List(context.Background())
	require.NoError(t, err)
	var found *types.SystemSetting
	for _, row := range rows {
		if row.Key == "mail.smtp.password" {
			found = row
		}
	}
	require.NotNil(t, found, "the registry must expose the secret key")
	assert.True(t, found.IsSecret,
		"an env-backed secret row must carry is_secret, or the API would echo the env value")

	summaries := SummarizeSystemSettings(rows, "mail.smtp.password")
	require.Len(t, summaries, 1)
	assert.True(t, summaries[0].ValueHidden)
	assert.Empty(t, summaries[0].ValueJSON)

	row, err := svc.Get(context.Background(), "mail.smtp.password")
	require.NoError(t, err)
	require.NotNil(t, row)
	assert.True(t, row.IsSecret)
}

// persistedSettingRepo stores rows by key and supports List/Delete, so
// List, Get, Update-on-existing and Reset can all be exercised against a
// table that started with an out-of-band row.
type persistedSettingRepo struct {
	interfaces.SystemSettingRepository
	rows map[string]*types.SystemSetting
}

func newPersistedSettingRepo() *persistedSettingRepo {
	return &persistedSettingRepo{rows: make(map[string]*types.SystemSetting)}
}

func (r *persistedSettingRepo) Get(_ context.Context, key string) (*types.SystemSetting, error) {
	return r.rows[key], nil
}

func (r *persistedSettingRepo) Upsert(_ context.Context, row *types.SystemSetting) error {
	r.rows[row.Key] = row
	return nil
}

func (r *persistedSettingRepo) Delete(_ context.Context, key string) (bool, error) {
	_, ok := r.rows[key]
	delete(r.rows, key)
	return ok, nil
}

func (r *persistedSettingRepo) List(context.Context) ([]*types.SystemSetting, error) {
	out := make([]*types.SystemSetting, 0, len(r.rows))
	for _, row := range r.rows {
		out = append(out, row)
	}
	return out, nil
}

// A row that predates the registry's secret flag (hand-inserted, or
// written before the registry declared mail.smtp.password secret) must be
// corrected on every read path and on the next Update — otherwise the API
// lists the value and the post-Update response returns new ciphertext.
func TestPersistedRowSecretFlagMergedOnRead(t *testing.T) {
	repo := newPersistedSettingRepo()
	repo.rows["mail.smtp.password"] = &types.SystemSetting{
		Key:       "mail.smtp.password",
		Value:     types.JSON(`"legacy-plain"`),
		ValueType: "string",
		Category:  "mail",
		IsSecret:  false,
	}
	svc := &systemSettingService{repo: repo, cache: make(map[string]*types.SystemSetting)}

	rows, err := svc.List(context.Background())
	require.NoError(t, err)
	var listed *types.SystemSetting
	for _, row := range rows {
		if row.Key == "mail.smtp.password" {
			listed = row
		}
	}
	require.NotNil(t, listed)
	assert.True(t, listed.IsSecret, "List must merge the registry secret flag onto persisted rows")

	got, err := svc.Get(context.Background(), "mail.smtp.password")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.True(t, got.IsSecret, "Get must merge the registry secret flag onto persisted rows")
}

func TestPersistedRowSecretFlagMergedOnUpdate(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testAESKeyHex)
	repo := newPersistedSettingRepo()
	repo.rows["mail.smtp.password"] = &types.SystemSetting{
		Key:       "mail.smtp.password",
		Value:     types.JSON(`"legacy-plain"`),
		ValueType: "string",
		Category:  "mail",
		IsSecret:  false,
	}
	svc := &systemSettingService{repo: repo, cache: make(map[string]*types.SystemSetting)}

	// Straight to Update, no read path first: a hand-inserted row must not
	// stay is_secret=false merely because the pre-image lacked the flag.
	updated, err := svc.Update(context.Background(), "mail.smtp.password", "new-pass")
	require.NoError(t, err)
	assert.True(t, updated.IsSecret,
		"the Update response must be redacted, or it hands back the new ciphertext")
	stored := repo.rows["mail.smtp.password"]
	require.NotNil(t, stored)
	assert.True(t, stored.IsSecret, "Update must persist the registry secret flag")
	var storedValue string
	require.NoError(t, json.Unmarshal(stored.Value, &storedValue))
	assert.True(t, strings.HasPrefix(storedValue, utils.EncPrefix))
}

// Resetting a secret override deletes the row; the audit pre-image must
// be masked, or the ciphertext lands in audit_logs.
func TestResetSecretSettingMasksAuditPreImage(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testAESKeyHex)
	audit := &capturingAuditService{}
	repo := newPersistedSettingRepo()
	svc := &systemSettingService{repo: repo, cache: make(map[string]*types.SystemSetting), audit: audit}

	_, err := svc.Update(context.Background(), "mail.smtp.password", "s3cret-pass")
	require.NoError(t, err)
	audit.entries = nil

	require.NoError(t, svc.Reset(context.Background(), "mail.smtp.password"))
	require.Len(t, audit.entries, 1)
	details := string(audit.entries[0].Details)
	assert.Contains(t, details, `"***"`)
	assert.NotContains(t, details, utils.EncPrefix, "the audit trail must not carry ciphertext")
	assert.NotContains(t, details, "s3cret-pass")
}
