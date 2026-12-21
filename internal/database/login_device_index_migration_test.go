package database

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The live-challenge index migration must also repair databases that already
// applied 000067 and hold duplicate live rows: SQLite is the local/desktop
// store, so the same upgrade path matters there.
func TestSQLiteLoginDeviceIndexMigrationRetiresDuplicates(t *testing.T) {
	root := sqliteRepoRoot(t)
	db := openSQLiteDB(t, filepath.Join(t.TempDir(), "login-device-index.db"))
	up, err := os.ReadFile(filepath.Join(root, "migrations", "sqlite", "000067_login_device_verification.up.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(up))
	require.NoError(t, err)

	insert := func(id, userID, deviceHash string, createdAt time.Time) error {
		_, err := db.Exec(`INSERT INTO login_verification_challenges
			(id, user_id, device_hash, code_salt, code_hash, expires_at, attempt_count, created_at)
			VALUES (?, ?, ?, ?, ?, ?, 0, ?)`,
			id, userID, deviceHash, strings.Repeat("a", 32), strings.Repeat("b", 64),
			createdAt.Add(10*time.Minute).UTC().Format(time.RFC3339), createdAt.UTC().Format(time.RFC3339))
		return err
	}

	now := time.Now().UTC().Add(-time.Minute)
	deviceHash := strings.Repeat("4", 64)
	require.NoError(t, insert("older", "user-9", deviceHash, now))
	require.NoError(t, insert("newer", "user-9", deviceHash, now.Add(time.Second)))
	require.NoError(t, insert("other", "user-10", deviceHash, now))
	// Equal timestamps fall back to the larger id, so the tie must resolve
	// deterministically toward "tie-b".
	tie := now.Add(2 * time.Second)
	require.NoError(t, insert("tie-a", "user-11", deviceHash, tie))
	require.NoError(t, insert("tie-b", "user-11", deviceHash, tie))

	idx, err := os.ReadFile(filepath.Join(root, "migrations", "sqlite", "000068_login_device_live_challenge_index.up.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(idx))
	require.NoError(t, err)

	var live int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM login_verification_challenges
		WHERE user_id = ? AND device_hash = ? AND consumed_at IS NULL`, "user-9", deviceHash).Scan(&live))
	require.Equal(t, 1, live, "only the newest live row survives")

	var keptID string
	require.NoError(t, db.QueryRow(`SELECT id FROM login_verification_challenges
		WHERE user_id = ? AND consumed_at IS NULL`, "user-9").Scan(&keptID))
	require.Equal(t, "newer", keptID)

	var otherLive int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM login_verification_challenges
		WHERE user_id = ? AND consumed_at IS NULL`, "user-10").Scan(&otherLive))
	require.Equal(t, 1, otherLive, "another account's challenge is untouched")

	var tieID string
	require.NoError(t, db.QueryRow(`SELECT id FROM login_verification_challenges
		WHERE user_id = ? AND consumed_at IS NULL`, "user-11").Scan(&tieID))
	require.Equal(t, "tie-b", tieID, "equal created_at resolves by id")

	require.True(t, sqliteIndexExists(t, db, "uq_login_verification_challenges_live"))
	require.Error(t, insert("duplicate", "user-9", deviceHash, now.Add(2*time.Second)),
		"the unique index refuses a second live row")

	// The down migration removes the index; the table and rows stay.
	down, err := os.ReadFile(filepath.Join(root, "migrations", "sqlite", "000068_login_device_live_challenge_index.down.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(down))
	require.NoError(t, err)
	require.False(t, sqliteIndexExists(t, db, "uq_login_verification_challenges_live"))
}
