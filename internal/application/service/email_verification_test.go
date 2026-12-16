// Email ownership verification for local password accounts (todo 新-2).
//
// The flow is opt-in: it activates only when auth.require_email_verification
// is on AND the mail channel is enabled. Sending mirrors password reset
// (hashed single-use token, mailed link, per-address budget); verifying
// consumes the token and stamps users.email_verified_at.
package service

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type verificationRepoStub struct {
	interfaces.EmailVerificationRepository
	replaceFn        func(ctx context.Context, token *types.EmailVerificationToken) error
	getFn            func(ctx context.Context, hash string) (*types.EmailVerificationToken, error)
	consumeFn        func(ctx context.Context, id string, at time.Time) (bool, error)
	consumeAndMarkFn func(ctx context.Context, tokenID, userID string, at time.Time) (bool, error)
	markFn           func(ctx context.Context, userID string, at time.Time) error
	deleteFn         func(ctx context.Context, before time.Time) error
}

func (s *verificationRepoStub) ReplaceForUser(
	ctx context.Context, token *types.EmailVerificationToken,
) error {
	if s.replaceFn != nil {
		return s.replaceFn(ctx, token)
	}
	return nil
}

func (s *verificationRepoStub) GetByHash(
	ctx context.Context, hash string,
) (*types.EmailVerificationToken, error) {
	if s.getFn != nil {
		return s.getFn(ctx, hash)
	}
	return nil, repository.ErrEmailVerificationTokenNotFound
}

func (s *verificationRepoStub) ConsumeIfActive(
	ctx context.Context, id string, at time.Time,
) (bool, error) {
	if s.consumeFn != nil {
		return s.consumeFn(ctx, id, at)
	}
	return true, nil
}

func (s *verificationRepoStub) MarkUserVerified(
	ctx context.Context, userID string, at time.Time,
) error {
	if s.markFn != nil {
		return s.markFn(ctx, userID, at)
	}
	return nil
}

func (s *verificationRepoStub) ConsumeAndMarkVerified(
	ctx context.Context, tokenID, userID string, at time.Time,
) (bool, error) {
	if s.consumeAndMarkFn != nil {
		return s.consumeAndMarkFn(ctx, tokenID, userID, at)
	}
	// Preserve the older two-step wiring so existing tests keep expressing
	// consume and mark failures independently.
	if s.consumeFn != nil {
		consumed, err := s.consumeFn(ctx, tokenID, at)
		if err != nil || !consumed {
			return consumed, err
		}
	}
	if s.markFn != nil {
		if err := s.markFn(ctx, userID, at); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *verificationRepoStub) DeleteExpired(ctx context.Context, before time.Time) error {
	if s.deleteFn != nil {
		return s.deleteFn(ctx, before)
	}
	return nil
}

type verificationUserSvcStub struct {
	interfaces.UserService
	user    *types.User
	err     error
	lookups []string
}

func (s *verificationUserSvcStub) GetUserByEmail(
	_ context.Context, email string,
) (*types.User, error) {
	s.lookups = append(s.lookups, email)
	return s.user, s.err
}

type verificationSettingsStub struct {
	interfaces.SystemSettingService
	bools   map[string]bool
	strings map[string]string
}

func (s *verificationSettingsStub) GetString(
	_ context.Context, key, _ string, def string,
) string {
	if v, ok := s.strings[key]; ok {
		return v
	}
	return def
}

func (s *verificationSettingsStub) GetBool(
	_ context.Context, key, _ string, def bool,
) bool {
	if v, ok := s.bools[key]; ok {
		return v
	}
	return def
}

type verificationMailStub struct {
	interfaces.MailService
	messages []interfaces.MailMessage
	err      error
}

func (s *verificationMailStub) EnqueueAsync(
	_ context.Context, msg interfaces.MailMessage,
) error {
	s.messages = append(s.messages, msg)
	return s.err
}

func activeVerificationSettings() *verificationSettingsStub {
	return &verificationSettingsStub{bools: map[string]bool{
		"auth.require_email_verification": true,
		"mail.enabled":                    true,
	}}
}

func newVerificationTestService(
	repo *verificationRepoStub, users *verificationUserSvcStub,
	mail interfaces.MailService, settings *verificationSettingsStub,
) *emailVerificationService {
	svc := NewEmailVerificationService(repo, users, mail, settings)
	return svc.(*emailVerificationService)
}

func TestEmailVerificationRequired(t *testing.T) {
	repo := &verificationRepoStub{}
	users := &verificationUserSvcStub{}
	mail := &verificationMailStub{}

	active := newVerificationTestService(repo, users, mail, activeVerificationSettings())
	require.True(t, active.Required(context.Background()))

	off := &verificationSettingsStub{bools: map[string]bool{"mail.enabled": true}}
	require.False(t, newVerificationTestService(repo, users, mail, off).Required(context.Background()),
		"the requirement must be off unless the operator turns it on")

	mailOff := &verificationSettingsStub{bools: map[string]bool{"auth.require_email_verification": true}}
	require.False(t, newVerificationTestService(repo, users, mail, mailOff).Required(context.Background()),
		"without a usable mail channel the gate must stay dormant or nobody could ever verify")

	withoutMail := newVerificationTestService(repo, users, nil, activeVerificationSettings())
	require.False(t, withoutMail.Required(context.Background()))
}

func TestSendForUserSkipsWhenNotRequired(t *testing.T) {
	replaced := 0
	repo := &verificationRepoStub{replaceFn: func(context.Context, *types.EmailVerificationToken) error {
		replaced++
		return nil
	}}
	mail := &verificationMailStub{}
	settings := &verificationSettingsStub{bools: map[string]bool{}}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, mail, settings)

	err := svc.SendForUser(context.Background(),
		&types.User{ID: "u1", Email: "alice@example.com"}, "https://app.example")
	require.NoError(t, err)
	assert.Zero(t, replaced)
	assert.Empty(t, mail.messages)
}

func TestSendForUserSkipsAlreadyVerifiedAccount(t *testing.T) {
	replaced := 0
	repo := &verificationRepoStub{replaceFn: func(context.Context, *types.EmailVerificationToken) error {
		replaced++
		return nil
	}}
	mail := &verificationMailStub{}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, mail, activeVerificationSettings())

	verifiedAt := time.Now()
	err := svc.SendForUser(context.Background(),
		&types.User{ID: "u1", Email: "alice@example.com", EmailVerifiedAt: &verifiedAt}, "https://app.example")
	require.NoError(t, err)
	assert.Zero(t, replaced)
	assert.Empty(t, mail.messages)
}

func TestSendForUserIssuesTokenAndMailsLink(t *testing.T) {
	var stored *types.EmailVerificationToken
	repo := &verificationRepoStub{replaceFn: func(_ context.Context, token *types.EmailVerificationToken) error {
		stored = token
		return nil
	}}
	mail := &verificationMailStub{}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, mail, activeVerificationSettings())

	before := time.Now()
	err := svc.SendForUser(context.Background(),
		&types.User{ID: "u1", Email: "alice@example.com"}, "https://app.example/")
	require.NoError(t, err)

	require.NotNil(t, stored)
	assert.Equal(t, "u1", stored.UserID)
	assert.Len(t, stored.TokenHash, 64, "only the SHA-256 hex is stored")
	assert.WithinDuration(t, before.Add(emailVerificationTTL), stored.ExpiresAt, time.Minute)

	require.Len(t, mail.messages, 1)
	msg := mail.messages[0]
	assert.Equal(t, "alice@example.com", msg.To)
	assert.Equal(t, mailer.TemplateEmailVerification, msg.Template)
	assert.Equal(t, "zh", msg.Locale, "the default outbound-mail language stays Chinese")
	assert.True(t, msg.SealVars, "the verification link is a bearer credential and must travel sealed")
	assert.Equal(t, "24", msg.Vars["ExpiresHours"])

	link, err := url.Parse(msg.Vars["VerifyURL"])
	require.NoError(t, err)
	assert.Equal(t, "https", link.Scheme)
	assert.Equal(t, "/verify-email", link.Path)
	plain := link.Query().Get("token")
	require.NotEmpty(t, plain)
	assert.Equal(t, stored.TokenHash, hashResetToken(plain),
		"the mailed token must be the plaintext behind the stored hash")
}

func TestSendForUserUsesConfiguredMailLocale(t *testing.T) {
	repo := &verificationRepoStub{}
	mail := &verificationMailStub{}
	settings := activeVerificationSettings()
	settings.strings = map[string]string{"mail.locale": "en"}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, mail, settings)

	err := svc.SendForUser(context.Background(),
		&types.User{ID: "u1", Email: "alice@example.com"}, "https://app.example")
	require.NoError(t, err)
	require.Len(t, mail.messages, 1)
	assert.Equal(t, "en", mail.messages[0].Locale,
		"operators can switch outbound mail to English")
}

func TestSendForUserRejectsRelativeFrontendBaseURL(t *testing.T) {
	replaced := 0
	repo := &verificationRepoStub{replaceFn: func(context.Context, *types.EmailVerificationToken) error {
		replaced++
		return nil
	}}
	mail := &verificationMailStub{}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, mail, activeVerificationSettings())

	err := svc.SendForUser(context.Background(),
		&types.User{ID: "u1", Email: "alice@example.com"}, "/relative")
	require.NoError(t, err, "an unusable base URL is a logged configuration problem, not a caller error")
	assert.Zero(t, replaced)
	assert.Empty(t, mail.messages)
}

func TestSendForUserRetiresTokenWhenEnqueueFails(t *testing.T) {
	var stored *types.EmailVerificationToken
	repo := &verificationRepoStub{
		replaceFn: func(_ context.Context, token *types.EmailVerificationToken) error {
			stored = token
			return nil
		},
		consumeFn: func(_ context.Context, id string, _ time.Time) (bool, error) {
			require.NotNil(t, stored)
			assert.Equal(t, stored.ID, id)
			return true, nil
		},
	}
	mail := &verificationMailStub{err: errors.New("redis down")}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, mail, activeVerificationSettings())

	err := svc.SendForUser(context.Background(),
		&types.User{ID: "u1", Email: "alice@example.com"}, "https://app.example")
	require.Error(t, err, "an undelivered send must surface to the caller")
}

func TestVerifyConsumesTokenAndMarksUser(t *testing.T) {
	now := time.Now()
	row := &types.EmailVerificationToken{
		ID: "tok-1", UserID: "u1", TokenHash: hashResetToken("plain-token"),
		ExpiresAt: now.Add(time.Hour), CreatedAt: now,
	}
	var consumedID, markedUser string
	repo := &verificationRepoStub{
		getFn: func(_ context.Context, hash string) (*types.EmailVerificationToken, error) {
			assert.Equal(t, row.TokenHash, hash)
			return row, nil
		},
		consumeFn: func(_ context.Context, id string, _ time.Time) (bool, error) {
			consumedID = id
			return true, nil
		},
		markFn: func(_ context.Context, userID string, _ time.Time) error {
			markedUser = userID
			return nil
		},
	}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, &verificationMailStub{},
		activeVerificationSettings())

	require.NoError(t, svc.Verify(context.Background(), "plain-token"))
	assert.Equal(t, "tok-1", consumedID)
	assert.Equal(t, "u1", markedUser, "verification must stamp the owning account")
}

func TestVerifyRejectsUnknownToken(t *testing.T) {
	repo := &verificationRepoStub{
		getFn: func(context.Context, string) (*types.EmailVerificationToken, error) {
			return nil, repository.ErrEmailVerificationTokenNotFound
		},
	}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, &verificationMailStub{},
		activeVerificationSettings())

	assert.ErrorIs(t, svc.Verify(context.Background(), "nope"), ErrInvalidVerificationToken)
	assert.ErrorIs(t, svc.Verify(context.Background(), "  "), ErrInvalidVerificationToken)
}

func TestVerifyRejectsExpiredTokenWithoutMarking(t *testing.T) {
	row := &types.EmailVerificationToken{
		ID: "tok-exp", UserID: "u1", TokenHash: hashResetToken("old-token"),
		ExpiresAt: time.Now().Add(-time.Minute), CreatedAt: time.Now().Add(-25 * time.Hour),
	}
	marked := false
	repo := &verificationRepoStub{
		getFn: func(context.Context, string) (*types.EmailVerificationToken, error) {
			return row, nil
		},
		markFn: func(context.Context, string, time.Time) error {
			marked = true
			return nil
		},
	}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, &verificationMailStub{},
		activeVerificationSettings())

	assert.ErrorIs(t, svc.Verify(context.Background(), "old-token"), ErrInvalidVerificationToken)
	assert.False(t, marked)
}

func TestVerifyLostRaceIsInvalid(t *testing.T) {
	row := &types.EmailVerificationToken{
		ID: "tok-race", UserID: "u1", TokenHash: hashResetToken("race-token"),
		ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now(),
	}
	marked := false
	repo := &verificationRepoStub{
		getFn: func(context.Context, string) (*types.EmailVerificationToken, error) {
			return row, nil
		},
		consumeFn: func(context.Context, string, time.Time) (bool, error) {
			return false, nil
		},
		markFn: func(context.Context, string, time.Time) error {
			marked = true
			return nil
		},
	}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, &verificationMailStub{},
		activeVerificationSettings())

	assert.ErrorIs(t, svc.Verify(context.Background(), "race-token"), ErrInvalidVerificationToken)
	assert.False(t, marked, "a token that lost the single-use race must not verify anyone")
}

func TestResendForEmailIsSilentForUnknownAddress(t *testing.T) {
	repo := &verificationRepoStub{replaceFn: func(context.Context, *types.EmailVerificationToken) error {
		t.Fatal("no token may be created for an unknown address")
		return nil
	}}
	mail := &verificationMailStub{}
	svc := newVerificationTestService(repo, &verificationUserSvcStub{}, mail, activeVerificationSettings())

	require.NoError(t, svc.ResendForEmail(context.Background(), "ghost@example.com", "https://app.example"))
	assert.Empty(t, mail.messages)
}

func TestResendForEmailSkipsVerifiedAccount(t *testing.T) {
	verifiedAt := time.Now()
	replaced := 0
	repo := &verificationRepoStub{replaceFn: func(context.Context, *types.EmailVerificationToken) error {
		replaced++
		return nil
	}}
	mail := &verificationMailStub{}
	svc := newVerificationTestService(
		repo,
		&verificationUserSvcStub{user: &types.User{ID: "u1", Email: "alice@example.com", EmailVerifiedAt: &verifiedAt}},
		mail, activeVerificationSettings())

	require.NoError(t, svc.ResendForEmail(context.Background(), "alice@example.com", "https://app.example"))
	assert.Zero(t, replaced)
	assert.Empty(t, mail.messages)
}

func TestResendForEmailCapsPerAddress(t *testing.T) {
	replaced := 0
	repo := &verificationRepoStub{replaceFn: func(context.Context, *types.EmailVerificationToken) error {
		replaced++
		return nil
	}}
	mail := &verificationMailStub{}
	svc := newVerificationTestService(
		repo,
		&verificationUserSvcStub{user: &types.User{ID: "u1", Email: "alice@example.com"}},
		mail, activeVerificationSettings())

	for i := 0; i < emailVerificationEmailCap+2; i++ {
		require.NoError(t, svc.ResendForEmail(context.Background(), "alice@example.com", "https://app.example"))
	}
	assert.Equal(t, emailVerificationEmailCap, replaced,
		"beyond the per-address cap the request must be dropped silently")
	assert.Len(t, mail.messages, emailVerificationEmailCap)
}

func TestResendForEmailIsNoOpWhenMailDisabled(t *testing.T) {
	repo := &verificationRepoStub{replaceFn: func(context.Context, *types.EmailVerificationToken) error {
		t.Fatal("disabled mail channel must not create tokens")
		return nil
	}}
	settings := &verificationSettingsStub{bools: map[string]bool{"auth.require_email_verification": true}}
	svc := newVerificationTestService(
		repo,
		&verificationUserSvcStub{user: &types.User{ID: "u1", Email: "alice@example.com"}},
		&verificationMailStub{}, settings)

	require.NoError(t, svc.ResendForEmail(context.Background(), "alice@example.com", "https://app.example"))
}

func TestVerificationTokenLooksOpaque(t *testing.T) {
	plain, hash, err := newResetToken()
	require.NoError(t, err)
	assert.NotEmpty(t, plain)
	assert.False(t, strings.ContainsAny(plain, "+/="), "the token must be URL-safe")
	assert.Len(t, hash, 64)
	assert.Equal(t, hash, hashResetToken(plain))
}

// The shared send counter must be atomic: INCR and the window TTL are one
// script, so a discarded EXPIRE can never leave a TTL-less key that would
// exhaust the address's budget forever.
func TestAllowEmailRequestSharedCounterAtomicTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	svc := NewEmailVerificationService(
		&verificationRepoStub{}, &verificationUserSvcStub{},
		&verificationMailStub{}, activeVerificationSettings(), client,
	).(*emailVerificationService)
	ctx := context.Background()
	email := "user@example.com"

	for i := 0; i < emailVerificationEmailCap; i++ {
		require.Truef(t, svc.allowEmailRequest(ctx, email), "send %d must pass", i+1)
	}
	require.False(t, svc.allowEmailRequest(ctx, email), "the cap must apply within one window")

	keys := mr.Keys()
	require.Len(t, keys, 1, "one counter per address digest")
	require.Greater(t, mr.TTL(keys[0]), time.Duration(0), "the counter key must carry a TTL")

	mr.FastForward(emailVerificationEmailWindow + time.Minute)
	require.True(t, svc.allowEmailRequest(ctx, email), "a new window must allow sends again")
}
