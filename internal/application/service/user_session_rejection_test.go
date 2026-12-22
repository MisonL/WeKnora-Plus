package service

import (
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

// A missing token row is a definitive rejection, but it must stay reachable
// as ErrTokenNotFound and keep the "look up token" message: callers and logs
// distinguish "no row" from "row revoked", and only the sentinel survives a
// message rewrite.
func TestValidateTokenMissingRowKeepsCauseAndRejectionClass(t *testing.T) {
	access := signTestJWT(jwt.MapClaims{
		"user_id": "user-1", "type": "access", "exp": time.Now().Add(time.Hour).Unix(),
	})
	svc := newAuthTestUserService(&stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}})

	_, _, err := svc.ValidateToken(context.Background(), access)
	require.ErrorIs(t, err, ErrSessionRejected)
	require.ErrorIs(t, err, apprepo.ErrTokenNotFound)
	require.Contains(t, err.Error(), "look up token")
}

func TestValidateTokenMissingUserKeepsCauseAndRejectionClass(t *testing.T) {
	ctx := context.Background()
	access := signTestJWT(jwt.MapClaims{
		"user_id": "user-1", "type": "access", "exp": time.Now().Add(time.Hour).Unix(),
	})
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{
		access: {ID: "tok-1", UserID: "user-1", Token: access, TokenType: "access_token"},
	}}
	svc := newAuthTestUserService(tokenRepo)
	svc.userRepo.(*stubUserRepoForAuth).getUserByIDErr = apprepo.ErrUserNotFound

	_, _, err := svc.ValidateToken(ctx, access)
	require.ErrorIs(t, err, ErrSessionRejected)
	require.ErrorIs(t, err, apprepo.ErrUserNotFound)
	require.Contains(t, err.Error(), "user not found")
}

// An infrastructure failure stays an infrastructure failure: it must not be
// classifiable as a definitive rejection, or the OIDC exchange would consume
// the hand-off for a transient database error.
func TestValidateTokenInfrastructureFailureIsNotARejection(t *testing.T) {
	lookupErr := context.DeadlineExceeded
	svc := newAuthTestUserService(&stubAuthTokenRepo{
		tokens: map[string]*types.AuthToken{}, getErr: lookupErr,
	})
	access := signTestJWT(jwt.MapClaims{
		"user_id": "user-1", "type": "access", "exp": time.Now().Add(time.Hour).Unix(),
	})

	_, _, err := svc.ValidateToken(context.Background(), access)
	require.ErrorIs(t, err, lookupErr)
	require.NotErrorIs(t, err, ErrSessionRejected)
}
