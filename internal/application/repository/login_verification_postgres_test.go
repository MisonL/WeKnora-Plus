package repository

// The new-device challenge table leans on conditional UPDATEs for its two
// security invariants: the attempt budget never exceeds the cap and a code
// can be consumed exactly once. SQLite in-memory tests cannot exercise the
// row-lock semantics those UPDATEs rely on, so this runs gated against a
// real PostgreSQL server.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

func newLoginVerificationPostgresTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return newLoginVerificationPostgresSchema(t,
		"000152_login_device_verification.up.sql",
		"000153_login_device_live_challenge_index.up.sql")
}

func newLoginVerificationPostgresSchema(t *testing.T, migrations ...string) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("WEKNORA_REPOSITORY_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_REPOSITORY_TEST_POSTGRES_DSN for login verification repository tests")
	}
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	adminSQL, err := admin.DB()
	require.NoError(t, err)

	schema := "login_verify_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		require.NoError(t, admin.Exec("DROP SCHEMA "+schema+" CASCADE").Error)
		require.NoError(t, adminSQL.Close())
	})

	separator := " "
	if strings.Contains(dsn, "://") {
		separator = "?"
		if strings.Contains(dsn, "?") {
			separator = "&"
		}
	}
	db, err := gorm.Open(postgres.Open(dsn+separator+"search_path="+schema), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	for _, name := range migrations {
		up, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "versioned", name))
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(up)).Error, name)
	}
	return db
}

func newChallengeRow(userID, deviceHash string, now time.Time) *types.LoginVerificationChallenge {
	return &types.LoginVerificationChallenge{
		ID:         uuid.NewString(),
		UserID:     userID,
		DeviceHash: deviceHash,
		CodeSalt:   strings.Repeat("a", 32),
		CodeHash:   strings.Repeat("b", 64),
		ExpiresAt:  now.Add(10 * time.Minute),
		CreatedAt:  now,
	}
}

func TestLoginVerificationAttemptBudgetSurvivesConcurrency(t *testing.T) {
	db := newLoginVerificationPostgresTestDB(t)
	repo := NewLoginVerificationRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	row := newChallengeRow("user-1", strings.Repeat("d", 64), now)
	row.AttemptCount = types.LoginVerificationMaxAttempts - 1
	require.NoError(t, repo.ReplaceChallenge(ctx, row))

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = repo.RecordFailedAttempt(ctx, row.ID, now)
		}()
	}
	wg.Wait()

	// The last permitted attempt burns the challenge; parallel callers must
	// not push the counter past the cap or revive a burned row.
	var stored types.LoginVerificationChallenge
	require.NoError(t, db.Where("id = ?", row.ID).First(&stored).Error)
	assert.Equal(t, types.LoginVerificationMaxAttempts, stored.AttemptCount)
	assert.NotNil(t, stored.ConsumedAt)
}

func TestLoginVerificationConsumeIsSingleUseUnderConcurrency(t *testing.T) {
	db := newLoginVerificationPostgresTestDB(t)
	repo := NewLoginVerificationRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	deviceHash := strings.Repeat("e", 64)
	row := newChallengeRow("user-2", deviceHash, now)
	require.NoError(t, repo.ReplaceChallenge(ctx, row))

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		wins  int
		fails int
	)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.ConsumeChallenge(ctx, row.ID, deviceHash, now)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				fails++
				return
			}
			if ok {
				wins++
			}
		}()
	}
	wg.Wait()

	assert.Zero(t, fails)
	assert.Equal(t, 1, wins, "a verification code must be redeemable exactly once")
}

func TestLoginVerificationTrustDeviceIsIdempotent(t *testing.T) {
	db := newLoginVerificationPostgresTestDB(t)
	repo := NewLoginVerificationRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	deviceHash := strings.Repeat("f", 64)
	require.NoError(t, repo.TrustDevice(ctx, "user-3", deviceHash, now))
	require.NoError(t, repo.TrustDevice(ctx, "user-3", deviceHash, now.Add(time.Minute)))

	trusted, err := repo.IsTrustedDevice(ctx, "user-3", deviceHash)
	require.NoError(t, err)
	assert.True(t, trusted)
	other, err := repo.IsTrustedDevice(ctx, "user-4", deviceHash)
	require.NoError(t, err)
	assert.False(t, other, "trust is scoped to the account, not the browser alone")
}

func TestLoginVerificationIndexMigrationRetiresDuplicateLiveRows(t *testing.T) {
	// Simulates a database that already applied 000152 before the index
	// existed and holds two live challenges for one (account, device).
	db := newLoginVerificationPostgresSchema(t, "000152_login_device_verification.up.sql")
	now := time.Now().UTC()
	deviceHash := strings.Repeat("4", 64)

	older := newChallengeRow("user-9", deviceHash, now)
	newer := newChallengeRow("user-9", deviceHash, now.Add(time.Minute))
	other := newChallengeRow("user-10", deviceHash, now)
	require.NoError(t, db.Create(older).Error)
	require.NoError(t, db.Create(newer).Error)
	require.NoError(t, db.Create(other).Error)

	up, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "versioned",
		"000153_login_device_live_challenge_index.up.sql"))
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(up)).Error)

	var live int64
	require.NoError(t, db.Model(&types.LoginVerificationChallenge{}).
		Where("user_id = ? AND device_hash = ? AND consumed_at IS NULL", "user-9", deviceHash).
		Count(&live).Error)
	assert.Equal(t, int64(1), live, "the migration keeps only the newest live row")

	var kept types.LoginVerificationChallenge
	require.NoError(t, db.Where("user_id = ? AND consumed_at IS NULL", "user-9").First(&kept).Error)
	assert.Equal(t, newer.ID, kept.ID)

	// Another account's live challenge is untouched.
	require.NoError(t, db.Model(&types.LoginVerificationChallenge{}).
		Where("user_id = ? AND consumed_at IS NULL", "user-10").Count(&live).Error)
	assert.Equal(t, int64(1), live)

	// A second live row for the same pair is now refused by the index.
	require.Error(t, db.Create(newChallengeRow("user-9", deviceHash, now)).Error)
}

func TestLoginVerificationReplaceKeepsOneLiveChallenge(t *testing.T) {
	db := newLoginVerificationPostgresTestDB(t)
	repo := NewLoginVerificationRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	deviceHash := strings.Repeat("2", 64)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			row := newChallengeRow("user-7", deviceHash, now)
			// A concurrent replace may lose the unique index race; that is a
			// refused sign-in, not an invariant break.
			_ = repo.ReplaceChallenge(ctx, row)
		}()
	}
	wg.Wait()

	var live int64
	require.NoError(t, db.Model(&types.LoginVerificationChallenge{}).
		Where("user_id = ? AND device_hash = ? AND consumed_at IS NULL", "user-7", deviceHash).
		Count(&live).Error)
	assert.Equal(t, int64(1), live)
}

func TestLoginVerificationAttemptBudgetSpansChallenges(t *testing.T) {
	db := newLoginVerificationPostgresTestDB(t)
	repo := NewLoginVerificationRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	deviceHash := strings.Repeat("3", 64)
	first := newChallengeRow("user-8", deviceHash, now)
	require.NoError(t, repo.ReplaceChallenge(ctx, first))
	require.NoError(t, repo.RecordFailedAttempt(ctx, first.ID, now))
	require.NoError(t, repo.RecordFailedAttempt(ctx, first.ID, now))

	// Re-signing in replaces the challenge; the spent comparisons must stay
	// visible to the account-wide budget.
	second := newChallengeRow("user-8", deviceHash, now.Add(time.Minute))
	require.NoError(t, repo.ReplaceChallenge(ctx, second))

	spent, err := repo.SumAttemptCountSince(ctx, "user-8", now.Add(-time.Hour))
	require.NoError(t, err)
	assert.Equal(t, int64(2), spent)
}

func TestLoginVerificationRetireBurnsOnlyLiveChallenges(t *testing.T) {
	db := newLoginVerificationPostgresTestDB(t)
	repo := NewLoginVerificationRepository(db)
	ctx := context.Background()
	now := time.Now().UTC()

	deviceHash := strings.Repeat("0", 64)
	first := newChallengeRow("user-5", deviceHash, now)
	require.NoError(t, repo.ReplaceChallenge(ctx, first))

	require.NoError(t, repo.RetireChallenges(ctx, "user-5", deviceHash, now))

	ok, err := repo.ConsumeChallenge(ctx, first.ID, deviceHash, now)
	require.NoError(t, err)
	assert.False(t, ok, "a retired challenge cannot be redeemed")

	second := newChallengeRow("user-6", strings.Repeat("1", 64), now)
	require.NoError(t, repo.ReplaceChallenge(ctx, second))
	ok, err = repo.ConsumeChallenge(ctx, second.ID, second.DeviceHash, now)
	require.NoError(t, err)
	assert.True(t, ok, "another account's challenge is untouched")
}
