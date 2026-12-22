package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type fakeLoginVerificationRepo struct {
	trusted    map[string]bool
	touched    int
	retired    int
	challenges map[string]*types.LoginVerificationChallenge
	attempts   map[string]int
	consumed   map[string]bool
	createErr  error
}

func newFakeLoginVerificationRepo() *fakeLoginVerificationRepo {
	return &fakeLoginVerificationRepo{
		trusted:    map[string]bool{},
		challenges: map[string]*types.LoginVerificationChallenge{},
		attempts:   map[string]int{},
		consumed:   map[string]bool{},
	}
}

func (r *fakeLoginVerificationRepo) key(userID, deviceHash string) string {
	return userID + "|" + deviceHash
}

func (r *fakeLoginVerificationRepo) IsTrustedDevice(_ context.Context, userID, deviceHash string) (bool, error) {
	return r.trusted[r.key(userID, deviceHash)], nil
}

func (r *fakeLoginVerificationRepo) TouchTrustedDevice(_ context.Context, _, _ string, _ time.Time) error {
	r.touched++
	return nil
}

func (r *fakeLoginVerificationRepo) TrustDevice(_ context.Context, userID, deviceHash string, _ time.Time) error {
	r.trusted[r.key(userID, deviceHash)] = true
	return nil
}

func (r *fakeLoginVerificationRepo) ReplaceChallenge(_ context.Context, row *types.LoginVerificationChallenge) error {
	if r.createErr != nil {
		return r.createErr
	}
	if err := r.RetireChallenges(context.Background(), row.UserID, row.DeviceHash, row.CreatedAt); err != nil {
		return err
	}
	copyRow := *row
	r.challenges[row.ID] = &copyRow
	return nil
}

func (r *fakeLoginVerificationRepo) SumAttemptCountSince(
	_ context.Context, userID string, since time.Time,
) (int64, error) {
	var total int64
	for _, row := range r.challenges {
		if row.UserID == userID && !row.CreatedAt.Before(since) {
			total += int64(row.AttemptCount)
		}
	}
	return total, nil
}

func (r *fakeLoginVerificationRepo) CountChallengesSince(
	_ context.Context, userID string, since time.Time,
) (int64, error) {
	var count int64
	for _, row := range r.challenges {
		if row.UserID == userID && !row.CreatedAt.Before(since) {
			count++
		}
	}
	return count, nil
}

func (r *fakeLoginVerificationRepo) DeleteExpiredChallenges(_ context.Context, at time.Time) error {
	for id, row := range r.challenges {
		if row.ExpiresAt.Before(at) {
			delete(r.challenges, id)
		}
	}
	return nil
}

func (r *fakeLoginVerificationRepo) GetChallenge(_ context.Context, id string) (*types.LoginVerificationChallenge, error) {
	row, ok := r.challenges[id]
	if !ok {
		return nil, repository.ErrLoginVerificationChallengeNotFound
	}
	copyRow := *row
	return &copyRow, nil
}

func (r *fakeLoginVerificationRepo) RetireChallenges(_ context.Context, userID, deviceHash string, at time.Time) error {
	r.retired++
	for _, row := range r.challenges {
		if row.UserID == userID && row.DeviceHash == deviceHash && row.ConsumedAt == nil {
			burned := at
			row.ConsumedAt = &burned
		}
	}
	return nil
}

func (r *fakeLoginVerificationRepo) RecordFailedAttempt(_ context.Context, id string, at time.Time) error {
	row, ok := r.challenges[id]
	if !ok {
		return nil
	}
	row.AttemptCount++
	r.attempts[id] = row.AttemptCount
	if row.AttemptCount >= types.LoginVerificationMaxAttempts {
		burned := at
		row.ConsumedAt = &burned
	}
	return nil
}

func (r *fakeLoginVerificationRepo) ConsumeChallenge(
	_ context.Context, id, deviceHash string, at time.Time,
) (bool, error) {
	row, ok := r.challenges[id]
	if !ok || row.DeviceHash != deviceHash || row.ConsumedAt != nil ||
		!at.Before(row.ExpiresAt) || row.AttemptCount >= types.LoginVerificationMaxAttempts {
		return false, nil
	}
	if r.consumed[id] {
		return false, nil
	}
	r.consumed[id] = true
	burned := at
	row.ConsumedAt = &burned
	return true, nil
}

type fakeLoginVerificationSettings struct {
	interfaces.SystemSettingService
	enabled   bool
	strictErr error
	bools     map[string]bool
	strings   map[string]string
}

func (s *fakeLoginVerificationSettings) GetBool(_ context.Context, key, _ string, def bool) bool {
	if v, ok := s.bools[key]; ok {
		return v
	}
	return def
}

func (s *fakeLoginVerificationSettings) GetString(_ context.Context, key, _ string, def string) string {
	if v, ok := s.strings[key]; ok {
		return v
	}
	return def
}

func (s *fakeLoginVerificationSettings) GetBoolStrict(_ context.Context, key string) (bool, error) {
	if s.strictErr != nil {
		return false, s.strictErr
	}
	if key == LoginDeviceVerificationSettingKey {
		return s.enabled, nil
	}
	return false, nil
}

type recordingMailService struct {
	interfaces.MailService
	messages   []interfaces.MailMessage
	err        error
	configured bool
}

func (m *recordingMailService) Configured(_ context.Context) bool {
	return m.configured
}

func (m *recordingMailService) EnqueueAsync(_ context.Context, msg interfaces.MailMessage) error {
	if m.err != nil {
		return m.err
	}
	m.messages = append(m.messages, msg)
	return nil
}

func (m *recordingMailService) SendNow(_ context.Context, msg interfaces.MailMessage) error {
	m.messages = append(m.messages, msg)
	return nil
}

func mailReadySettings(enabled bool) *fakeLoginVerificationSettings {
	return &fakeLoginVerificationSettings{
		enabled: enabled,
		bools: map[string]bool{
			"mail.enabled": true,
		},
		strings: map[string]string{
			"mail.transport": "smtp",
			"mail.smtp.host": "smtp.example.com",
			"mail.smtp.from": "noreply@example.com",
		},
	}
}

func newLoginVerificationForTest(
	repo *fakeLoginVerificationRepo, mail *recordingMailService, settings *fakeLoginVerificationSettings,
) *loginVerificationService {
	svc := NewLoginVerificationService(repo, mail, settings).(*loginVerificationService)
	svc.now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	return svc
}

func TestPrepareChallengeDisabledIssuesNothing(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(false))

	challengeID, required, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	require.NoError(t, err)
	assert.False(t, required)
	assert.Empty(t, challengeID)
	assert.Empty(t, mail.messages)
	assert.Empty(t, repo.challenges)
}

func TestPrepareChallengeTrustedDeviceSkipsChallenge(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	repo.trusted[repo.key("user-1", "device-1")] = true
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))

	challengeID, required, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	require.NoError(t, err)
	assert.False(t, required)
	assert.Empty(t, challengeID)
	assert.Equal(t, 1, repo.touched, "a trusted sign-in refreshes last_seen_at")
	assert.Empty(t, mail.messages)
	assert.Empty(t, repo.challenges)
}

func TestPrepareChallengeTrustedDeviceIgnoresMailOutage(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	repo.trusted[repo.key("user-1", "device-1")] = true
	mail := &recordingMailService{configured: false}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))

	challengeID, required, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	require.NoError(t, err, "a trusted device never needs a code, so mail availability must not matter")
	assert.False(t, required)
	assert.Empty(t, challengeID)
	assert.Equal(t, 1, repo.touched)
}

func TestPrepareChallengeRefusesAfterAttemptBudgetSpent(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()

	// Four full challenges, five failed comparisons each: 20 spent, the
	// account-wide budget. Each re-sign-in retires the previous challenge, so
	// this is exactly the reset path the per-challenge cap cannot see.
	for i := 0; i < loginVerificationAttemptBudget/types.LoginVerificationMaxAttempts; i++ {
		challengeID, required, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
		require.NoError(t, err)
		require.True(t, required)
		for attempt := 0; attempt < types.LoginVerificationMaxAttempts; attempt++ {
			_, verr := svc.VerifyChallenge(ctx, challengeID, "000000", "device-1")
			assert.ErrorIs(t, verr, ErrInvalidLoginVerification)
		}
	}

	_, required, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")

	assert.False(t, required)
	assert.ErrorIs(t, err, ErrLoginVerificationThrottled, "a fresh challenge must not reset the account-wide budget")
}

func TestPrepareChallengeBudgetSurvivesChallengeExpiry(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()
	base := time.Unix(1_800_000_000, 0)

	// Four challenges, five wrong codes each, with the clock moving past each
	// challenge's ten-minute expiry in between. The rows must survive the
	// opportunistic purge for the whole one-hour budget window.
	for i := 0; i < loginVerificationAttemptBudget/types.LoginVerificationMaxAttempts; i++ {
		svc.now = func() time.Time { return base.Add(time.Duration(i) * 11 * time.Minute) }
		challengeID, required, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
		require.NoError(t, err)
		require.True(t, required, "request %d", i+1)
		for attempt := 0; attempt < types.LoginVerificationMaxAttempts; attempt++ {
			_, verr := svc.VerifyChallenge(ctx, challengeID, "000000", "device-1")
			assert.ErrorIs(t, verr, ErrInvalidLoginVerification)
		}
	}

	svc.now = func() time.Time { return base.Add(45 * time.Minute) }
	_, required, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")

	assert.False(t, required)
	assert.ErrorIs(t, err, ErrLoginVerificationThrottled,
		"expiry cleanup must not erase comparisons still inside the one-hour budget window")
}

func TestPrepareChallengeRefusesAfterIssueBudgetSpent(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()

	for i := 0; i < loginVerificationIssueBudget; i++ {
		_, required, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
		require.NoError(t, err)
		require.True(t, required, "request %d", i+1)
	}

	_, _, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")

	assert.ErrorIs(t, err, ErrLoginVerificationThrottled, "the mailbox cannot be flooded by re-signing in")
}

func TestPrepareChallengeSendsSealedCode(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))

	challengeID, required, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	require.NoError(t, err)
	assert.True(t, required)
	require.NotEmpty(t, challengeID)
	require.Len(t, mail.messages, 1)
	msg := mail.messages[0]
	assert.Equal(t, "a@example.com", msg.To)
	assert.Equal(t, "verification_code", msg.Template)
	assert.True(t, msg.SealVars, "the sign-in code is a bearer credential")
	assert.Equal(t, "10", msg.Vars["ExpiresMinutes"])
	assert.Len(t, msg.Vars["Code"], 6)
	require.Contains(t, repo.challenges, challengeID)
	stored := repo.challenges[challengeID]
	assert.Equal(t, "user-1", stored.UserID)
	assert.Equal(t, "device-1", stored.DeviceHash)
	assert.NotEqual(t, msg.Vars["Code"], stored.CodeHash, "the code must not be stored in clear")
	assert.Equal(t, 1, repo.retired, "a new sign-in retires the previous challenge for the pair")
}

func TestPrepareChallengeFailsClosedWithoutMail(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: false}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))

	_, required, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	assert.False(t, required)
	assert.ErrorIs(t, err, ErrLoginVerificationUnavailable)
	assert.Empty(t, repo.challenges, "no challenge is stored when its mail cannot be delivered")
}

func TestPrepareChallengeFailsClosedOnSettingsError(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	settings := mailReadySettings(true)
	settings.strictErr = errors.New("settings backend down")
	svc := newLoginVerificationForTest(repo, mail, settings)

	_, _, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	assert.ErrorIs(t, err, ErrLoginVerificationUnavailable)
}

func TestPrepareChallengeQueueFailureRetiresChallenge(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{err: errors.New("redis down")}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))

	_, _, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	assert.ErrorIs(t, err, ErrLoginVerificationUnavailable)
	for _, row := range repo.challenges {
		assert.NotNil(t, row.ConsumedAt, "a challenge whose mail never queued must not stay redeemable")
	}
}

func TestVerifyChallengeConsumesAndTrustsDevice(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()

	challengeID, required, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	require.True(t, required)
	code := mail.messages[0].Vars["Code"]

	userID, err := svc.VerifyChallenge(ctx, challengeID, code, "device-1")

	require.NoError(t, err)
	assert.Equal(t, "user-1", userID)
	assert.True(t, repo.trusted[repo.key("user-1", "device-1")])

	_, err = svc.VerifyChallenge(ctx, challengeID, code, "device-1")
	assert.ErrorIs(t, err, ErrInvalidLoginVerification, "a code is single-use")

	nextID, nextRequired, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	assert.False(t, nextRequired, "the device is trusted after a successful verification")
	assert.Empty(t, nextID)
}

func TestVerifyChallengeRejectsWrongCodeAndBurnsAfterLimit(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()

	challengeID, _, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	code := mail.messages[0].Vars["Code"]
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}

	for i := 1; i <= types.LoginVerificationMaxAttempts; i++ {
		_, verr := svc.VerifyChallenge(ctx, challengeID, wrong, "device-1")
		assert.ErrorIs(t, verr, ErrInvalidLoginVerification)
		assert.Equal(t, i, repo.attempts[challengeID])
	}

	_, err = svc.VerifyChallenge(ctx, challengeID, code, "device-1")
	assert.ErrorIs(t, err, ErrInvalidLoginVerification, "the challenge is burned once the attempt budget is spent")
	assert.False(t, repo.trusted[repo.key("user-1", "device-1")])
}

func TestVerifyChallengeRejectsOtherDevice(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()

	challengeID, _, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	code := mail.messages[0].Vars["Code"]

	_, err = svc.VerifyChallenge(ctx, challengeID, code, "device-2")

	assert.ErrorIs(t, err, ErrInvalidLoginVerification)
	assert.False(t, repo.trusted[repo.key("user-1", "device-2")])
	assert.False(t, repo.trusted[repo.key("user-1", "device-1")])
}

func TestVerifyChallengeRejectsExpired(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()

	challengeID, _, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	code := mail.messages[0].Vars["Code"]

	svc.now = func() time.Time { return time.Unix(1_800_000_000, 0).Add(11 * time.Minute) }
	_, err = svc.VerifyChallenge(ctx, challengeID, code, "device-1")

	assert.ErrorIs(t, err, ErrInvalidLoginVerification)
	assert.False(t, repo.trusted[repo.key("user-1", "device-1")])
}

func TestVerifyChallengeUnknownID(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	svc := newLoginVerificationForTest(repo, &recordingMailService{configured: true}, mailReadySettings(true))

	_, err := svc.VerifyChallenge(context.Background(), "does-not-exist", "123456", "device-1")

	assert.ErrorIs(t, err, ErrInvalidLoginVerification)
}

func TestVerifyChallengeRejectsOverlongCode(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	svc := newLoginVerificationForTest(repo, mail, mailReadySettings(true))
	ctx := context.Background()

	challengeID, _, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	code := mail.messages[0].Vars["Code"]

	_, err = svc.VerifyChallenge(ctx, challengeID, code+"00", "device-1")

	assert.ErrorIs(t, err, ErrInvalidLoginVerification)
}

func TestPrepareChallengeDisabledSkipsWithoutDependencies(t *testing.T) {
	svc := NewLoginVerificationService(nil, nil, mailReadySettings(false)).(*loginVerificationService)

	challengeID, required, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	require.NoError(t, err, "a deployment that never enabled the gate must not fail sign-in for missing mail wiring")
	assert.False(t, required)
	assert.Empty(t, challengeID)
}

func TestPrepareChallengeEnabledWithoutDependenciesIsUnavailable(t *testing.T) {
	svc := NewLoginVerificationService(nil, nil, mailReadySettings(true)).(*loginVerificationService)

	_, _, err := svc.PrepareChallenge(context.Background(), "user-1", "a@example.com", "device-1")

	assert.ErrorIs(t, err, ErrLoginVerificationUnavailable)
}

func TestVerifyChallengeRejectsCodeAfterGateIsDisabled(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	settings := mailReadySettings(true)
	svc := newLoginVerificationForTest(repo, mail, settings)
	ctx := context.Background()

	challengeID, _, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	code := mail.messages[0].Vars["Code"]

	settings.enabled = false
	_, err = svc.VerifyChallenge(ctx, challengeID, code, "device-1")

	assert.ErrorIs(t, err, ErrInvalidLoginVerification, "turning the switch off retires pending codes")
	assert.False(t, repo.trusted[repo.key("user-1", "device-1")], "a retired code must not trust the device")
}

func TestVerifyChallengeFailsClosedOnSettingsError(t *testing.T) {
	repo := newFakeLoginVerificationRepo()
	mail := &recordingMailService{configured: true}
	settings := mailReadySettings(true)
	svc := newLoginVerificationForTest(repo, mail, settings)
	ctx := context.Background()

	challengeID, _, err := svc.PrepareChallenge(ctx, "user-1", "a@example.com", "device-1")
	require.NoError(t, err)
	code := mail.messages[0].Vars["Code"]

	settings.strictErr = errors.New("settings backend down")
	_, err = svc.VerifyChallenge(ctx, challengeID, code, "device-1")

	assert.ErrorIs(t, err, ErrLoginVerificationUnavailable, "a settings outage must not let an old challenge through")
	assert.False(t, repo.trusted[repo.key("user-1", "device-1")])
}
