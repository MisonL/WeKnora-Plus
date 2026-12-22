package container

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestMigrateLegacyStorageBackends(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	// Schema is owned by the SQL migrations in production; provision it here so
	// the test exercises only the data-migration logic.
	require.NoError(t, db.Exec(`CREATE TABLE tenants (
		id INTEGER PRIMARY KEY, name TEXT, storage_engine_config TEXT,
		default_storage_backend_id TEXT, updated_at DATETIME, deleted_at DATETIME
	)`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases (
    profile_config TEXT,
    generated_profile TEXT,
		id TEXT PRIMARY KEY, tenant_id INTEGER, storage_provider_config TEXT,
		storage_backend_id TEXT, cos_config TEXT, updated_at DATETIME, deleted_at DATETIME
	)`).Error)
	require.NoError(t, db.AutoMigrate(&types.StorageBackend{}))
	tenantConfig, err := (&types.StorageEngineConfig{DefaultProvider: "local", Local: &types.LocalEngineConfig{PathPrefix: "workspace-a"}}).Value()
	require.NoError(t, err)
	providerConfig, err := (types.StorageProviderConfig{Provider: "local"}).Value()
	require.NoError(t, err)
	require.NoError(t, db.Exec("INSERT INTO tenants(id, name, storage_engine_config) VALUES (?, ?, ?)", 7, "workspace", tenantConfig).Error)
	require.NoError(t, db.Exec("INSERT INTO knowledge_bases(id, tenant_id, storage_provider_config, cos_config) VALUES (?, ?, ?, ?)", "kb-a", 7, providerConfig, []byte("{}")).Error)

	migrateLegacyStorageBackends(db)

	var backend types.StorageBackend
	require.NoError(t, db.Where("tenant_id = ? AND provider = ? AND legacy_alias = ?", 7, "local", true).First(&backend).Error)
	assert.Equal(t, "workspace-a", backend.Config.PathPrefix)

	var tenantDefault, kbBackend string
	require.NoError(t, db.Raw("SELECT default_storage_backend_id FROM tenants WHERE id = 7").Scan(&tenantDefault).Error)
	require.NoError(t, db.Raw("SELECT storage_backend_id FROM knowledge_bases WHERE id = 'kb-a'").Scan(&kbBackend).Error)
	assert.Equal(t, backend.ID, tenantDefault)
	assert.Equal(t, backend.ID, kbBackend)
}

// A failing alias refresh used to be discarded outright; the promote warning
// is the only signal that a rotated credential never reached the stored
// alias. Inject an update error via a GORM callback and assert the warning
// fires while the rest of the migration still runs.
func TestMigrateLegacyStorageBackendsWarnsOnAliasRefreshFailure(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(`CREATE TABLE tenants (
		id INTEGER PRIMARY KEY, name TEXT, storage_engine_config TEXT,
		default_storage_backend_id TEXT, updated_at DATETIME, deleted_at DATETIME
	)`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases (
    profile_config TEXT,
    generated_profile TEXT,
		id TEXT PRIMARY KEY, tenant_id INTEGER, storage_provider_config TEXT,
		storage_backend_id TEXT, cos_config TEXT, updated_at DATETIME, deleted_at DATETIME
	)`).Error)
	require.NoError(t, db.AutoMigrate(&types.StorageBackend{}))

	// Existing env-sourced alias that the promote branch would refresh.
	alias := &types.StorageBackend{
		TenantID: 7, Name: "System LOCAL", Provider: "local",
		Source: types.StorageBackendSourceEnv, Status: types.StorageBackendStatusActive,
		LegacyAlias: true,
	}
	require.NoError(t, db.Create(alias).Error)
	engineCfg := &types.StorageEngineConfig{
		DefaultProvider: "local",
		Local:           &types.LocalEngineConfig{PathPrefix: "workspace-a"},
	}
	tenantConfig, err := engineCfg.Value()
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO tenants(id, name, storage_engine_config) VALUES (?, ?, ?)",
		7, "workspace", tenantConfig).Error)

	var logBuf bytes.Buffer
	logger.SetOutput(&logBuf)
	t.Cleanup(func() { logger.SetOutput(os.Stdout) })

	failUpdates := false
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register(
		"test:fail_alias_refresh", func(tx *gorm.DB) {
			if failUpdates && tx.Statement.Table == "storage_backends" {
				_ = tx.AddError(errors.New("injected update failure"))
			}
		}))
	failUpdates = true

	migrateLegacyStorageBackends(db)

	out := logBuf.String()
	if !strings.Contains(out, "Failed to refresh local storage alias for workspace 7") {
		t.Fatalf("promote failure must be logged, got:\n%s", out)
	}
}

// newStorageMigrationTestDB provisions the schema the data migration expects.
func newStorageMigrationTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(`CREATE TABLE tenants (
		id INTEGER PRIMARY KEY, name TEXT, storage_engine_config TEXT,
		default_storage_backend_id TEXT, updated_at DATETIME, deleted_at DATETIME
	)`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases (
    profile_config TEXT,
    generated_profile TEXT,
		id TEXT PRIMARY KEY, tenant_id INTEGER, storage_provider_config TEXT,
		storage_backend_id TEXT, cos_config TEXT, updated_at DATETIME, deleted_at DATETIME
	)`).Error)
	require.NoError(t, db.AutoMigrate(&types.StorageBackend{}))
	return db
}

func TestMigrateLegacyStorageBackendsRefreshesECSRoleAliasFromEnvironment(t *testing.T) {
	for name, value := range map[string]string{
		"STORAGE_TYPE":                "oss",
		"OSS_ENDPOINT":                "oss-cn-hangzhou.aliyuncs.com",
		"OSS_REGION":                  "cn-hangzhou",
		"OSS_BUCKET_NAME":             "environment-bucket",
		"OSS_ACCESS_KEY":              "",
		"OSS_SECRET_KEY":              "",
		"OSS_AUTH_TYPE":               types.OSSAuthTypeECSRAMRole,
		"OSS_ROLE_ARN":                "",
		"OSS_ROLE_SESSION_NAME":       "",
		"OSS_ROLE_SESSION_EXPIRATION": "",
		"OSS_STS_ENDPOINT":            "",
		"OSS_POLICY":                  "",
		"OSS_EXTERNAL_ID":             "",
		"OSS_ROLE_EXTERNAL_ID":        "",
		"OSS_PRESIGN_TTL_SECONDS":     "",
	} {
		t.Setenv(name, value)
	}

	db := newStorageMigrationTestDB(t)
	legacy := &types.StorageEngineConfig{
		DefaultProvider: "oss",
		OSS: &types.OSSEngineConfig{
			Endpoint: "oss-cn-hangzhou.aliyuncs.com", Region: "cn-hangzhou",
			AccessKey: "legacy-access-key", SecretKey: "legacy-secret-key", BucketName: "legacy-bucket",
		},
	}
	legacyValue, err := legacy.Value()
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO tenants(id, name, storage_engine_config) VALUES (?, ?, ?)",
		7, "workspace", legacyValue).Error)

	alias := &types.StorageBackend{
		TenantID: 7, Name: "System OSS", Provider: "oss",
		Config: types.StorageBackendConfig{
			Endpoint: "old-environment-endpoint", Region: "old-region", BucketName: "old-bucket",
			AuthType: types.OSSAuthTypeECSRAMRole,
		},
		Source: types.StorageBackendSourceEnv, Status: types.StorageBackendStatusActive,
		LegacyAlias: true,
	}
	require.NoError(t, db.Create(alias).Error)

	migrateLegacyStorageBackends(db)

	var refreshed types.StorageBackend
	require.NoError(t, db.First(&refreshed, "id = ?", alias.ID).Error)
	assert.Equal(t, types.StorageBackendSourceEnv, refreshed.Source)
	assert.Equal(t, types.OSSAuthTypeECSRAMRole, refreshed.Config.AuthType)
	assert.Equal(t, "environment-bucket", refreshed.Config.BucketName)
	assert.Empty(t, refreshed.Config.AccessKeyID)
	assert.Empty(t, refreshed.Config.SecretAccessKey)
}

// Todo #8: a KB whose backend binding is unset must follow the workspace's
// explicit default backend, not its provider column. The provider column can
// be rewritten to "local" by a partial-update bug (#5204 class); trusting it
// at startup binds the row to the wrong backend permanently.
func TestMigrateLegacyStorageBackendsPrefersTenantDefaultForUnboundKBs(t *testing.T) {
	db := newStorageMigrationTestDB(t)
	legacy := &types.StorageEngineConfig{
		DefaultProvider: "oss",
		Local:           &types.LocalEngineConfig{PathPrefix: "workspace-a"},
		OSS: &types.OSSEngineConfig{
			Endpoint: "oss-cn-hangzhou.aliyuncs.com", Region: "cn-hangzhou",
			AccessKey: "ak", SecretKey: "sk", BucketName: "bucket-a",
		},
	}
	tenantConfig, err := legacy.Value()
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO tenants(id, name, storage_engine_config) VALUES (?, ?, ?)",
		7, "workspace", tenantConfig).Error)
	corrupted, err := (types.StorageProviderConfig{Provider: "local"}).Value()
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO knowledge_bases(id, tenant_id, storage_provider_config, cos_config) VALUES (?, ?, ?, ?)",
		"kb-corrupted", 7, corrupted, []byte("{}")).Error)

	migrateLegacyStorageBackends(db)

	var ossAlias, localAlias types.StorageBackend
	require.NoError(t, db.Where("tenant_id = ? AND provider = ? AND legacy_alias = ?",
		7, "oss", true).First(&ossAlias).Error)
	require.NoError(t, db.Where("tenant_id = ? AND provider = ? AND legacy_alias = ?",
		7, "local", true).First(&localAlias).Error)

	var kbBackend string
	require.NoError(t, db.Raw(
		"SELECT storage_backend_id FROM knowledge_bases WHERE id = 'kb-corrupted'").
		Scan(&kbBackend).Error)
	assert.Equal(t, ossAlias.ID, kbBackend,
		"the unbound KB must follow the workspace default backend, not the corrupted provider column")
	assert.NotEqual(t, localAlias.ID, kbBackend)
}

// The default backend id is validated before it is trusted: an id that
// belongs to another workspace (or no longer resolves) must never redirect
// this workspace's KBs into foreign storage.
func TestMigrateLegacyStorageBackendsRejectsForeignDefaultBackend(t *testing.T) {
	db := newStorageMigrationTestDB(t)
	require.NoError(t, db.Create(&types.StorageBackend{
		ID: "foreign-backend", TenantID: 8, Name: "Foreign OSS", Provider: "oss",
		Source: types.StorageBackendSourceUser, Status: types.StorageBackendStatusActive,
	}).Error)
	tenantConfig, err := (&types.StorageEngineConfig{
		DefaultProvider: "local", Local: &types.LocalEngineConfig{PathPrefix: "workspace-b"},
	}).Value()
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO tenants(id, name, storage_engine_config, default_storage_backend_id) VALUES (?, ?, ?, ?)",
		7, "workspace", tenantConfig, "foreign-backend").Error)
	providerConfig, err := (types.StorageProviderConfig{Provider: "local"}).Value()
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		"INSERT INTO knowledge_bases(id, tenant_id, storage_provider_config, cos_config) VALUES (?, ?, ?, ?)",
		"kb-a", 7, providerConfig, []byte("{}")).Error)

	migrateLegacyStorageBackends(db)

	var localAlias types.StorageBackend
	require.NoError(t, db.Where("tenant_id = ? AND provider = ? AND legacy_alias = ?",
		7, "local", true).First(&localAlias).Error)
	var kbBackend string
	require.NoError(t, db.Raw(
		"SELECT storage_backend_id FROM knowledge_bases WHERE id = 'kb-a'").
		Scan(&kbBackend).Error)
	assert.Equal(t, localAlias.ID, kbBackend,
		"a cross-tenant default must be ignored and the provider mapping used instead")
	assert.NotEqual(t, "foreign-backend", kbBackend)
}
