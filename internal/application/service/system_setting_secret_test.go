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
