package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestLoginVerifiedMintsSessionAndStoresTokens(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	user := svc.userRepo.(*stubUserRepoForAuth).users["user-1"]
	user.TenantID = 0
	user.Email = "ops@example.com"

	resp, err := svc.LoginVerified(ctx, "user-1")

	if err != nil {
		t.Fatalf("LoginVerified err = %v", err)
	}
	if resp == nil || !resp.Success {
		t.Fatalf("LoginVerified resp = %+v, want success", resp)
	}
	if resp.Token == "" || resp.RefreshToken == "" {
		t.Fatalf("LoginVerified minted an empty pair: %+v", resp)
	}
	if resp.User == nil || resp.User.ID != "user-1" {
		t.Fatalf("LoginVerified resp user = %+v", resp.User)
	}
	if len(tokenRepo.tokens) != 2 {
		t.Fatalf("stored token rows = %d, want 2", len(tokenRepo.tokens))
	}
	for _, row := range tokenRepo.tokens {
		if row.UserID != "user-1" || row.IsRevoked {
			t.Fatalf("unexpected stored token row: %+v", row)
		}
	}
}

func TestLoginVerifiedRefusesDisabledAccount(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	svc.userRepo.(*stubUserRepoForAuth).users["user-1"].IsActive = false

	resp, err := svc.LoginVerified(ctx, "user-1")

	if err != nil {
		t.Fatalf("LoginVerified err = %v", err)
	}
	if resp == nil || resp.Success {
		t.Fatalf("LoginVerified resp = %+v, want refusal", resp)
	}
	if len(tokenRepo.tokens) != 0 {
		t.Fatalf("a disabled account must not be minted a session: %d rows", len(tokenRepo.tokens))
	}
}

func TestLoginVerifiedRefusesUnknownUser(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	resp, err := svc.LoginVerified(ctx, "missing-user")

	if err != nil {
		t.Fatalf("LoginVerified err = %v", err)
	}
	if resp == nil || resp.Success {
		t.Fatalf("LoginVerified resp = %+v, want refusal", resp)
	}
	if len(tokenRepo.tokens) != 0 {
		t.Fatalf("unknown user minted tokens: %d rows", len(tokenRepo.tokens))
	}
}

// The second factor completes a sign-in exactly like the password path:
// a takeover request advances the generation before minting so the new
// pair carries a generation no older logout can revoke.
func TestLoginVerifiedTakeoverAdvancesGeneration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	user := svc.userRepo.(*stubUserRepoForAuth).users["user-1"]
	user.TenantID = 0
	user.SessionsGeneration = 4
	tokenRepo.onRevokeAll = func() { user.SessionsGeneration++ }

	resp, err := svc.LoginVerified(types.WithSessionTakeover(ctx), "user-1")

	if err != nil {
		t.Fatalf("LoginVerified(takeover) err = %v", err)
	}
	if resp == nil || !resp.Success {
		t.Fatalf("LoginVerified(takeover) resp = %+v, want success", resp)
	}
	if len(tokenRepo.revokedUserIDs) != 1 || tokenRepo.revokedUserIDs[0] != "user-1" {
		t.Fatalf("takeover did not run the bulk revoke: %v", tokenRepo.revokedUserIDs)
	}
	for tokenValue, record := range tokenRepo.tokens {
		if record == nil || record.Token != tokenValue {
			continue
		}
		if record.Generation != 5 {
			t.Fatalf("minted token generation = %d, want 5", record.Generation)
		}
	}
}
