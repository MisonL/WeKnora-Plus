package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

func activeRefreshFixture(t *testing.T) (*userService, *stubAuthTokenRepo, *types.User, string) {
	t.Helper()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	user := &types.User{ID: "user-1", TenantID: 1, IsActive: true}
	svc.userRepo.(*stubUserRepoForAuth).users["user-1"] = user

	refresh := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "refresh",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	tokenRepo.tokens[refresh] = &types.AuthToken{
		ID:        "tok-old",
		UserID:    "user-1",
		Token:     refresh,
		TokenType: "refresh_token",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	return svc, tokenRepo, user, refresh
}

// A disabled account must not roll a refresh token forward even if the
// token row itself was never revoked (e.g. the revoke write failed).
func TestRefreshTokenRejectsDisabledAccount(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, user, refresh := activeRefreshFixture(t)
	user.IsActive = false

	_, _, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "account is disabled")
	require.False(t, tokenRepo.tokens[refresh].IsRevoked,
		"the token must not be consumed by a rejected refresh")
}

// The happy path rotates: the presented token is atomically revoked and a
// fresh pair is persisted before it is returned.
func TestRefreshTokenRotatesOldTokenAtomically(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, _, refresh := activeRefreshFixture(t)

	access, newRefresh, err := svc.RefreshToken(ctx, refresh)
	require.NoError(t, err)
	require.NotEmpty(t, access)
	require.NotEmpty(t, newRefresh)
	require.NotEqual(t, refresh, newRefresh)
	require.True(t, tokenRepo.tokens[refresh].IsRevoked,
		"the old refresh token must be revoked")
	require.Contains(t, tokenRepo.tokens, access)
	require.Contains(t, tokenRepo.tokens, newRefresh)
}

// Two refreshes racing on the same token: the loser observes that the
// conditional revoke matched nothing. That is replay evidence, so every
// session of the user is revoked and the refresh is refused.
func TestRefreshTokenReuseRevokesAllSessions(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, _, refresh := activeRefreshFixture(t)
	tokenRepo.revokeIfActiveFails = true

	_, _, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "reuse")
	require.Equal(t, []string{"user-1"}, tokenRepo.revokedUserIDs)
	require.Equal(t, 1, tokenRepo.markCalls, "the replay must be marked before the bulk revoke")
}

// The bulk revoke can commit before the winning rotation has inserted its new
// token rows, in which case it cannot revoke them. The winner must re-read the
// reuse mark after minting and tear its own session down; without that check a
// stolen token raced against the legitimate client keeps a live session.
func TestRefreshTokenRevokesTheMintedPairWhenReplayIsMarkedMidRotation(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, _, refresh := activeRefreshFixture(t)
	tokenRepo.onCreate = func() { tokenRepo.reuseMarked = true }

	access, fresh, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "reuse")
	require.Empty(t, access)
	require.Empty(t, fresh)
	require.Contains(t, tokenRepo.revokedUserIDs, "user-1")
}

func TestValidateTokenRejectsMissingExpiration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	noExp := signTestJWT(jwt.MapClaims{"user_id": "user-1", "type": "access"})
	tokenRepo.tokens[noExp] = &types.AuthToken{UserID: "user-1", Token: noExp, TokenType: "access_token"}

	_, _, err := svc.ValidateToken(ctx, noExp)
	require.Error(t, err)
	require.Equal(t, "invalid token", err.Error())
}

func TestValidateTokenRejectsNonHS256(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	hs512, err := jwt.NewWithClaims(jwt.SigningMethodHS512, jwt.MapClaims{
		"user_id": "user-1",
		"type":    "access",
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(getJwtSecret()))
	require.NoError(t, err)
	tokenRepo.tokens[hs512] = &types.AuthToken{UserID: "user-1", Token: hs512, TokenType: "access_token"}

	_, _, err = svc.ValidateToken(ctx, hs512)
	require.Error(t, err)
	require.Equal(t, "invalid token", err.Error())
}

// A token minted before a bulk revocation carries an older generation and
// must be rejected even though its own row was never revoked (the revoke
// statement's snapshot can miss rows inserted concurrently).
func TestRefreshTokenRejectsStaleGeneration(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, user, refresh := activeRefreshFixture(t)
	user.SessionsGeneration = 1 // bumped by a reset after the token was minted

	_, _, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "revoked")
	require.False(t, tokenRepo.tokens[refresh].IsRevoked,
		"a stale token is rejected without being consumed")
}

// A bulk revoke that commits while this rotation is minting bumps the
// generation; the winner must tear down the pair it just minted instead of
// handing out a session that validation will reject anyway.
func TestRefreshTokenRevokesMintedPairWhenGenerationBumpsMidRotation(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, user, refresh := activeRefreshFixture(t)
	tokenRepo.onCreate = func() { user.SessionsGeneration++ }

	access, fresh, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalidated")
	require.Empty(t, access)
	require.Empty(t, fresh)
	require.Empty(t, tokenRepo.revokedUserIDs,
		"the bump must tear down the minted pair, not every session of the user")
	minted := 0
	for value, tok := range tokenRepo.tokens {
		if value == refresh {
			continue
		}
		minted++
		require.True(t, tok.IsRevoked, "minted token must be revoked")
	}
	require.Equal(t, 2, minted, "rotation mints exactly one access/refresh pair")
}

// A bulk revoke that commits before the rotation's CAS makes the CAS match
// zero rows; the conditional teardown then finds the generation already
// advanced, so the late replay report must not touch the sessions the bulk
// revoke left behind.
func TestRefreshTokenCASLossAfterBulkRevokeSkipsTeardown(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, _, refresh := activeRefreshFixture(t)
	tokenRepo.revokeIfActiveFails = true // the bulk revoke swept the row first
	tokenRepo.generationMovedOn = true   // and it already advanced the generation

	access, fresh, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "reuse detected")
	require.Empty(t, access)
	require.Empty(t, fresh)
	require.Equal(t, 1, tokenRepo.markCalls,
		"the mark is still written before the teardown (a racing winner may need it)")
	require.Equal(t, []int64{0}, tokenRepo.conditionalCalls,
		"the teardown must be attempted with the rotation's generation")
	require.Empty(t, tokenRepo.revokedUserIDs,
		"a bulk revoke that moved the generation makes the account teardown a no-op")
}

// The conditional teardown must carry the rotation's real generation. The
// fixture above pins everything to zero, so an implementation that dropped
// or hardcoded the argument would still match its assertion; a non-zero
// generation makes the threaded value observable.
func TestRefreshTokenCASLossTeardownCarriesRealGeneration(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, user, refresh := activeRefreshFixture(t)
	user.SessionsGeneration = 3
	tokenRepo.tokens[refresh].Generation = 3
	tokenRepo.revokeIfActiveFails = true
	tokenRepo.generationMovedOn = true

	_, _, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "reuse detected")
	require.Equal(t, []int64{3}, tokenRepo.conditionalCalls,
		"the teardown must receive the rotation's generation, not a zero value")
	require.Empty(t, tokenRepo.revokedUserIDs)
}

// A token swept by a bulk revoke is presented again: its generation is
// older than the account's, so it is rejected as revoked without being
// marked as replay evidence and without touching other sessions.
func TestRefreshTokenStaleRevokedTokenRejectedWithoutTeardown(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, user, refresh := activeRefreshFixture(t)
	tokenRepo.tokens[refresh].IsRevoked = true
	user.SessionsGeneration = 1 // bumped by the bulk revoke that swept it

	_, _, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "revoked")
	require.Zero(t, tokenRepo.markCalls, "a bulk-revoked token is not replay evidence")
	require.Empty(t, tokenRepo.conditionalCalls)
	require.Empty(t, tokenRepo.revokedUserIDs)
}

// A failed generation read must not skip the teardown: the conditional
// update re-checks the generation atomically inside its transaction, so
// proceeding is safe, and a transient read failure must not become a way
// to keep a replayed token in circulation.
func TestRefreshTokenGenerationReadFailureStillTearsDown(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, _, refresh := activeRefreshFixture(t)
	tokenRepo.tokens[refresh].IsRevoked = true
	svc.userRepo.(*stubUserRepoForAuth).getUserByIDErr = errors.New("db down")

	_, _, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "revoked")
	require.Equal(t, 1, tokenRepo.markCalls)
	require.Equal(t, []int64{0}, tokenRepo.conditionalCalls,
		"the teardown must be attempted even when the pre-check read failed")
	require.Equal(t, []string{"user-1"}, tokenRepo.revokedUserIDs)
}

// A token for an account that no longer exists is rejected without replay
// bookkeeping: there is no live session to tear down, and the conditional
// update would be a guaranteed no-op, so marking and logging on every
// presentation would only pollute the audit trail.
func TestRefreshTokenDeletedUserSkipsTeardown(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, _, refresh := activeRefreshFixture(t)
	tokenRepo.tokens[refresh].IsRevoked = true
	svc.userRepo.(*stubUserRepoForAuth).getUserByIDErr = apprepo.ErrUserNotFound

	_, _, err := svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Contains(t, err.Error(), "revoked")
	require.Zero(t, tokenRepo.markCalls)
	require.Empty(t, tokenRepo.conditionalCalls)
	require.Empty(t, tokenRepo.revokedUserIDs)
}

// An access token older than the user's current generation is rejected by
// ValidateToken even when its row still looks active.
func TestValidateTokenRejectsStaleGeneration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	svc.userRepo.(*stubUserRepoForAuth).users["user-1"].SessionsGeneration = 1

	access := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "access",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	tokenRepo.tokens[access] = &types.AuthToken{
		ID: "tok-access", UserID: "user-1", Token: access, TokenType: "access_token",
		ExpiresAt: time.Now().Add(time.Hour),
	}

	_, _, err := svc.ValidateToken(ctx, access)
	require.Error(t, err)
	require.Contains(t, err.Error(), "revoked")
}

func TestRefreshTokenRejectsMissingExpiration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	noExp := signTestJWT(jwt.MapClaims{"user_id": "user-1", "type": "refresh"})
	tokenRepo.tokens[noExp] = &types.AuthToken{UserID: "user-1", Token: noExp, TokenType: "refresh_token"}

	_, _, err := svc.RefreshToken(ctx, noExp)
	require.Error(t, err)
	require.Equal(t, "invalid refresh token", err.Error())
}

// Logout tolerates an expired token (so users can end a stale session),
// but a token with no exp at all is malformed and must be rejected.
func TestLogoutRejectsMissingExpiration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	noExp := signTestJWT(jwt.MapClaims{"user_id": "user-1", "type": "access"})
	noExpRevoked, noExpErr := svc.Logout(ctx, noExp)
	require.Error(t, noExpErr)
	require.False(t, noExpRevoked)
	require.Empty(t, tokenRepo.revokedUserIDs)

	expired := signTestJWT(jwt.MapClaims{
		"user_id": "user-1", "type": "access", "exp": time.Now().Add(-time.Hour).Unix(),
	})
	// A legacy-claim token is fenced on its persisted row's generation, so
	// the expired-but-real session needs its row to be revocable.
	tokenRepo.tokens[expired] = &types.AuthToken{UserID: "user-1", Token: expired, TokenType: "access_token"}
	expiredRevoked, expiredErr := svc.Logout(ctx, expired)
	require.NoError(t, expiredErr)
	require.True(t, expiredRevoked)
}

func TestParseSandboxTerminalTicketRejectsMissingExpiration(t *testing.T) {
	ticket := signTestJWT(jwt.MapClaims{
		"user_id": "user-1", "tenant_id": 1, "session_id": "s", "token_id": "t",
		"type": sandboxTerminalTicketType,
	})
	_, err := ParseSandboxTerminalTicket(ticket)
	require.Error(t, err)
}

// The attack Codex flagged does not need a race: the attacker rotates the
// stolen token first, and the legitimate client's later use of the same token
// hits the already-revoked row. Before, that path returned a plain rejection
// and left the attacker's freshly minted session alive. It must revoke too.
func TestRefreshTokenReplayOfAnAlreadyRevokedTokenRevokesAllSessions(t *testing.T) {
	ctx := context.Background()
	svc, tokenRepo, _, refresh := activeRefreshFixture(t)

	// Attacker wins the rotation.
	attackerAccess, attackerRefresh, err := svc.RefreshToken(ctx, refresh)
	require.NoError(t, err)
	tokenRepo.revokedUserIDs = nil // ignore anything recorded before the replay

	// Victim replays the same (now revoked) token.
	_, _, err = svc.RefreshToken(ctx, refresh)
	require.Error(t, err)
	require.Equal(t, []string{"user-1"}, tokenRepo.revokedUserIDs,
		"a replay of an already-revoked refresh token must tear down the session it minted")
	require.Contains(t, tokenRepo.tokens, attackerAccess)
	require.NotNil(t, tokenRepo.tokens[attackerRefresh], "the reuse teardown is a DB-wide revoke; the row still exists")
}
