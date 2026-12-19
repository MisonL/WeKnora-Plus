package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func registrationOTPTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared&_busy_timeout=5000"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.User{}, &types.RegistrationEmailOTP{}))
	return db
}

func registrationOTPChallenge(addressHash, id string, at time.Time) *types.RegistrationEmailOTP {
	return &types.RegistrationEmailOTP{
		ID: id, AddressHash: addressHash, CodeSalt: "salt", CodeHash: "hash",
		ExpiresAt: at.Add(10 * time.Minute), CreatedAt: at,
	}
}

func registrationOTPUser(id string) *types.User {
	return &types.User{
		ID: id, Username: id, Email: "applicant@example.com", PasswordHash: "hash",
		IsActive: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
}

func TestCreateUserWithRegistrationOTPConsumesExactlyOnce(t *testing.T) {
	db := registrationOTPTestDB(t)
	repo := NewUserRepository(db).(*userRepository)
	at := time.Now()
	addressHash := secutils.HashRegistrationOTPAddress("applicant@example.com")
	challenge := registrationOTPChallenge(addressHash, "challenge", at)
	require.NoError(t, db.Create(challenge).Error)

	start := make(chan struct{})
	type result struct {
		consumed bool
		err      error
	}
	results := make(chan result, 2)
	var wait sync.WaitGroup
	for _, id := range []string{"first", "second"} {
		wait.Add(1)
		go func(id string) {
			defer wait.Done()
			<-start
			consumed, err := repo.CreateUserWithRegistrationOTP(context.Background(), registrationOTPUser(id),
				challenge.ID, addressHash, at)
			results <- result{consumed: consumed, err: err}
		}(id)
	}
	close(start)
	wait.Wait()
	close(results)

	succeeded := 0
	for result := range results {
		require.NoError(t, result.err)
		if result.consumed {
			succeeded++
		}
	}
	require.Equal(t, 1, succeeded)
	var users int64
	require.NoError(t, db.Model(&types.User{}).Count(&users).Error)
	require.EqualValues(t, 1, users)
	var saved types.RegistrationEmailOTP
	require.NoError(t, db.First(&saved, "id = ?", challenge.ID).Error)
	require.NotNil(t, saved.ConsumedAt)
}

func TestCreateUserWithRegistrationOTPInsertFailureRollsBackConsumption(t *testing.T) {
	db := registrationOTPTestDB(t)
	repo := NewUserRepository(db).(*userRepository)
	at := time.Now()
	challenge := registrationOTPChallenge(secutils.HashRegistrationOTPAddress("applicant@example.com"), "rollback-challenge", at)
	require.NoError(t, db.Create(challenge).Error)

	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("registration-otp-test-user-failure", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			tx.AddError(fmt.Errorf("injected user insert failure"))
		}
	}))
	consumed, err := repo.CreateUserWithRegistrationOTP(context.Background(), registrationOTPUser("rollback"),
		challenge.ID, challenge.AddressHash, at)
	require.Error(t, err)
	require.False(t, consumed)
	var saved types.RegistrationEmailOTP
	require.NoError(t, db.First(&saved, "id = ?", challenge.ID).Error)
	require.Nil(t, saved.ConsumedAt)
	var users int64
	require.NoError(t, db.Model(&types.User{}).Count(&users).Error)
	require.Zero(t, users)
}

func TestRegistrationOTPRepositoryIssueSupersedesAndCapsConcurrently(t *testing.T) {
	db := registrationOTPTestDB(t)
	repo := NewRegistrationEmailOTPRepository(db)
	now := time.Now()
	issued, err := repo.IssueForAddress(context.Background(), registrationOTPChallenge("same-address", "one", now))
	require.NoError(t, err)
	require.True(t, issued)

	issued, err = repo.IssueForAddress(context.Background(), registrationOTPChallenge("same-address", "two", now.Add(time.Minute)))
	require.NoError(t, err)
	require.True(t, issued)
	_, err = repo.GetByAddressHash(context.Background(), "same-address")
	require.NoError(t, err)
	var oldCount int64
	require.NoError(t, db.Model(&types.RegistrationEmailOTP{}).Where("id = ?", "one").Count(&oldCount).Error)
	require.Zero(t, oldCount)

	start := make(chan struct{})
	results := make(chan issueResult, 10)
	var wait sync.WaitGroup
	for index := range 10 {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			<-start
			allowed, issueErr := repo.IssueForAddress(context.Background(), registrationOTPChallenge(
				"concurrent-address", fmt.Sprintf("concurrent-%d", index), now))
			results <- issueResult{allowed: allowed, err: issueErr}
		}(index)
	}
	close(start)
	wait.Wait()
	close(results)
	allowedCount := 0
	for result := range results {
		require.NoError(t, result.err)
		if result.allowed {
			allowedCount++
		}
	}
	require.Equal(t, 1, allowedCount, "concurrent issuers share the persisted cooldown")
}

type issueResult struct {
	allowed bool
	err     error
}
