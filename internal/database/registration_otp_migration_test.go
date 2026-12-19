package database

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSQLiteRegistrationOTPMigrationAppliesAndRollsBack(t *testing.T) {
	root := sqliteRepoRoot(t)
	db := openSQLiteDB(t, filepath.Join(t.TempDir(), "registration-otp.db"))
	up, err := os.ReadFile(filepath.Join(root, "migrations", "sqlite", "000066_registration_email_otp.up.sql"))
	require.NoError(t, err)
	down, err := os.ReadFile(filepath.Join(root, "migrations", "sqlite", "000066_registration_email_otp.down.sql"))
	require.NoError(t, err)

	_, err = db.Exec(string(up))
	require.NoError(t, err)
	for _, column := range []string{"address_hash", "code_salt", "code_hash", "expires_at", "attempt_count", "send_times", "created_at"} {
		require.Truef(t, sqliteColumnExists(t, db, "registration_email_otps", column),
			"SQLite OTP migration must create %s", column)
	}
	_, err = db.Exec(string(down))
	require.NoError(t, err)
	require.False(t, sqliteTableExists(t, db, "registration_email_otps"))
}

func TestPostgresRegistrationOTPMigrationAppliesAndRollsBack(t *testing.T) {
	dsn := os.Getenv("WEKNORA_MIGRATION_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_MIGRATION_TEST_POSTGRES_DSN to run PostgreSQL migration tests")
	}
	root := sqliteRepoRoot(t)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })

	schema := fmt.Sprintf("registration_otp_test_%d", time.Now().UnixNano())
	_, err = tx.Exec("CREATE SCHEMA " + schema)
	require.NoError(t, err)
	_, err = tx.Exec("SET LOCAL search_path TO " + schema)
	require.NoError(t, err)
	up, err := os.ReadFile(filepath.Join(root, "migrations", "versioned", "000151_registration_email_otp.up.sql"))
	require.NoError(t, err)
	down, err := os.ReadFile(filepath.Join(root, "migrations", "versioned", "000151_registration_email_otp.down.sql"))
	require.NoError(t, err)
	_, err = tx.Exec(string(up))
	require.NoError(t, err)
	var columns int
	require.NoError(t, tx.QueryRow(`SELECT count(*) FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = 'registration_email_otps'`, schema).Scan(&columns))
	require.GreaterOrEqual(t, columns, 8)
	_, err = tx.Exec(string(down))
	require.NoError(t, err)
	var relation sql.NullString
	require.NoError(t, tx.QueryRow("SELECT to_regclass($1)", schema+".registration_email_otps").Scan(&relation))
	require.False(t, relation.Valid)
	var exists bool
	require.NoError(t, tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.tables
		WHERE table_schema = $1 AND table_name = 'registration_email_otps')`, schema).Scan(&exists))
	require.False(t, exists)
}
