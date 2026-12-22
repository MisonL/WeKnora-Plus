package service

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

func init() {
	_ = os.Setenv("JWT_SECRET", "test-jwt-secret-for-user-auth-token-tests")
}

type stubAuthTokenRepo struct {
	tokens         map[string]*types.AuthToken
	revokedUserIDs []string
	// getErr, when set, is returned by every GetTokenByValue call, standing in
	// for a database error rather than for a missing row.
	getErr error
	// createErrs, when non-empty, is returned by the matching CreateToken call
	// (1-based); calls past the end succeed. A nil entry means "this one
	// succeeds", so a test can fail only the refresh-token write.
	createErrs  []error
	createCalls int
	// revokeIfActiveFails makes RevokeTokenIfActive report "already
	// revoked" without mutating the stored row, simulating a concurrent
	// rotation that consumed the token between GetTokenByValue and the
	// conditional update.
	revokeIfActiveFails bool
	// reuseMarked mirrors the persisted reuse marker.
	reuseMarked bool
	markCalls   int
	markErr     error
	// conditionalCalls records the expected generation of each conditional
	// teardown. generationMovedOn makes the stub report that a concurrent
	// bulk revoke already advanced the generation, so nothing is written.
	conditionalCalls  []int64
	generationMovedOn bool
	// revokeAllErr, when set, fails every RevokeTokensByUserID call (the
	// takeover bump path). onRevokeAll runs after a successful call so a test
	// can model the persisted generation bump.
	revokeAllErr error
	onRevokeAll  func()
	// onCreate runs after each successful CreateToken, letting a test inject
	// a replay loser into the window between the two token inserts.
	onCreate func()
}

func (s *stubAuthTokenRepo) CreateToken(_ context.Context, token *types.AuthToken) error {
	s.createCalls++
	if s.createCalls <= len(s.createErrs) {
		if err := s.createErrs[s.createCalls-1]; err != nil {
			return err
		}
	}
	if s.tokens != nil && token != nil {
		s.tokens[token.Token] = token
	}
	if s.onCreate != nil {
		s.onCreate()
	}
	return nil
}

func (s *stubAuthTokenRepo) GetTokenByValue(_ context.Context, tokenValue string) (*types.AuthToken, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	token, ok := s.tokens[tokenValue]
	if !ok {
		return nil, apprepo.ErrTokenNotFound
	}
	return token, nil
}

func (s *stubAuthTokenRepo) GetTokenByID(_ context.Context, id string) (*types.AuthToken, error) {
	for _, token := range s.tokens {
		if token != nil && token.ID == id {
			return token, nil
		}
	}
	return nil, apprepo.ErrTokenNotFound
}

func (s *stubAuthTokenRepo) GetTokensByUserID(context.Context, string) ([]*types.AuthToken, error) {
	return nil, nil
}
func (s *stubAuthTokenRepo) UpdateToken(context.Context, *types.AuthToken) error { return nil }
func (s *stubAuthTokenRepo) RevokeTokenIfActive(_ context.Context, tokenValue string) (bool, error) {
	if s.revokeIfActiveFails {
		return false, nil
	}
	token, ok := s.tokens[tokenValue]
	if !ok || token == nil || token.IsRevoked {
		return false, nil
	}
	token.IsRevoked = true
	return true, nil
}
func (s *stubAuthTokenRepo) DeleteToken(context.Context, string) error { return nil }
func (s *stubAuthTokenRepo) DeleteExpiredTokens(context.Context) error { return nil }
func (s *stubAuthTokenRepo) RevokeTokensByUserID(_ context.Context, userID string) error {
	if s.revokeAllErr != nil {
		return s.revokeAllErr
	}
	s.revokedUserIDs = append(s.revokedUserIDs, userID)
	if s.onRevokeAll != nil {
		s.onRevokeAll()
	}
	return nil
}

func (s *stubAuthTokenRepo) RevokeTokensByUserIDIfGeneration(
	_ context.Context, userID string, expectedGeneration int64,
) (bool, error) {
	s.conditionalCalls = append(s.conditionalCalls, expectedGeneration)
	if s.generationMovedOn {
		return false, nil
	}
	s.revokedUserIDs = append(s.revokedUserIDs, userID)
	return true, nil
}

func (s *stubAuthTokenRepo) MarkRefreshTokenReuse(_ context.Context, _ string) error {
	s.markCalls++
	if s.markErr != nil {
		return s.markErr
	}
	s.reuseMarked = true
	return nil
}

func (s *stubAuthTokenRepo) RefreshTokenReuseMarked(context.Context, string) (bool, error) {
	return s.reuseMarked, nil
}

type stubUserRepoForAuth struct {
	users       map[string]*types.User
	updateCalls int
	// prefsErr, when set, fails UpdateUserPreferencesOnly after the password
	// hash was already persisted.
	prefsErr error
	// getUserByIDErr, when set, fails every GetUserByID call. Login uses it
	// to exercise the fail-closed generation re-check.
	getUserByIDErr error
	// bumpGenerationOnGetUserByID models a concurrent bulk revocation (a
	// logout) that commits while a login is minting its pair: the re-read
	// observes a session generation that moved on. The copy keeps the stored
	// user untouched, so the caller's snapshot still holds the old value.
	bumpGenerationOnGetUserByID bool
}

func (s *stubUserRepoForAuth) CreateUser(context.Context, *types.User) error { return nil }
func (s *stubUserRepoForAuth) GetUserByID(_ context.Context, id string) (*types.User, error) {
	if s.getUserByIDErr != nil {
		return nil, s.getUserByIDErr
	}
	user, ok := s.users[id]
	if !ok {
		return nil, apprepo.ErrUserNotFound
	}
	if s.bumpGenerationOnGetUserByID {
		moved := *user
		moved.SessionsGeneration = user.SessionsGeneration + 1
		return &moved, nil
	}
	return user, nil
}

func (s *stubUserRepoForAuth) GetUsersByIDs(context.Context, []string) (map[string]*types.User, error) {
	return nil, nil
}

func (s *stubUserRepoForAuth) GetUserByEmail(_ context.Context, email string) (*types.User, error) {
	for _, user := range s.users {
		if user != nil && user.Email == email {
			return user, nil
		}
	}
	return nil, errors.New("user not found")
}

func (s *stubUserRepoForAuth) GetUserByOIDCIdentity(_ context.Context, issuer, subject string) (*types.User, error) {
	for _, user := range s.users {
		if user != nil && user.OIDCIssuer != nil && user.OIDCSubject != nil &&
			*user.OIDCIssuer == issuer && *user.OIDCSubject == subject {
			return user, nil
		}
	}
	return nil, errors.New("user not found")
}

func (s *stubUserRepoForAuth) GetUserByUsername(context.Context, string) (*types.User, error) {
	return nil, nil
}

func (s *stubUserRepoForAuth) GetUserByTenantID(context.Context, uint64) (*types.User, error) {
	return nil, nil
}

func (s *stubUserRepoForAuth) UpdateUser(context.Context, *types.User) error {
	s.updateCalls++
	return nil
}

func (s *stubUserRepoForAuth) UpdateUserPreferencesOnly(
	_ context.Context, id string, prefs types.UserPreferences,
) error {
	s.updateCalls++
	if s.prefsErr != nil {
		return s.prefsErr
	}
	if user := s.users[id]; user != nil {
		user.Preferences = prefs
	}
	return nil
}

func (s *stubUserRepoForAuth) UpdateUserTenantID(_ context.Context, id string, tenantID uint64) error {
	s.updateCalls++
	if user := s.users[id]; user != nil {
		user.TenantID = tenantID
	}
	return nil
}

func (s *stubUserRepoForAuth) UpdateUserPasswordHash(_ context.Context, id, hash string) error {
	s.updateCalls++
	if user := s.users[id]; user != nil {
		user.PasswordHash = hash
	}
	return nil
}

func (s *stubUserRepoForAuth) ResetPasswordHashAndRevoke(
	_ context.Context, id, hash string, _ time.Time,
) error {
	s.updateCalls++
	if user := s.users[id]; user != nil {
		user.PasswordHash = hash
		user.SessionsGeneration++
	}
	return nil
}

func (s *stubUserRepoForAuth) UpdateUserSystemAdmin(_ context.Context, id string, isAdmin bool) error {
	s.updateCalls++
	if user := s.users[id]; user != nil {
		user.IsSystemAdmin = isAdmin
	}
	return nil
}

func (s *stubUserRepoForAuth) UpdateUserOIDCIdentity(_ context.Context, id, issuer, subject string) (bool, error) {
	s.updateCalls++
	if user := s.users[id]; user != nil {
		user.OIDCIssuer = &issuer
		user.OIDCSubject = &subject
	}
	return true, nil
}
func (s *stubUserRepoForAuth) DeleteUser(context.Context, string) error { return nil }
func (s *stubUserRepoForAuth) ListUsers(context.Context, string, int, int) ([]*types.User, error) {
	return nil, nil
}

func (s *stubUserRepoForAuth) ListSystemAdmins(context.Context, int, int) ([]*types.User, int64, error) {
	return nil, 0, nil
}

func (s *stubUserRepoForAuth) RevokeSystemAdmin(context.Context, string, string) (*types.User, error) {
	return nil, nil
}

func (s *stubUserRepoForAuth) SearchUsers(context.Context, string, int) ([]*types.User, error) {
	return nil, nil
}

func newAuthTestUserService(tokenRepo *stubAuthTokenRepo) *userService {
	return &userService{
		userRepo: &stubUserRepoForAuth{
			users: map[string]*types.User{
				"user-1": {ID: "user-1", TenantID: 1, IsActive: true},
			},
		},
		tokenRepo: tokenRepo,
	}
}

func signTestJWT(claims jwt.MapClaims) string {
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(getJwtSecret()))
	if err != nil {
		panic(err)
	}
	return signed
}

func TestValidateTokenRejectsRefreshToken(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	refreshJWT := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "refresh",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	tokenRepo.tokens[refreshJWT] = &types.AuthToken{
		UserID:    "user-1",
		Token:     refreshJWT,
		TokenType: "refresh_token",
	}

	_, _, err := svc.ValidateToken(ctx, refreshJWT)
	if err == nil || err.Error() != "refresh token cannot be used as access token" {
		t.Fatalf("ValidateToken(refresh JWT) err = %v, want refresh rejection", err)
	}

	legacyRefresh := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	tokenRepo.tokens[legacyRefresh] = &types.AuthToken{
		UserID:    "user-1",
		Token:     legacyRefresh,
		TokenType: "refresh_token",
	}

	_, _, err = svc.ValidateToken(ctx, legacyRefresh)
	if err == nil || err.Error() != "refresh token cannot be used as access token" {
		t.Fatalf("ValidateToken(legacy refresh in DB) err = %v, want refresh rejection", err)
	}
}

func TestValidateTokenRejectsSandboxTerminalTicket(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	ticket := signTestJWT(jwt.MapClaims{
		"user_id":    "user-1",
		"tenant_id":  1,
		"session_id": "sess",
		"token_id":   "tok-1",
		"type":       sandboxTerminalTicketType,
		"exp":        time.Now().Add(time.Minute).Unix(),
	})

	_, _, err := svc.ValidateToken(ctx, ticket)
	if err == nil || err.Error() != "terminal ticket cannot be used as access token" {
		t.Fatalf("ValidateToken(terminal ticket) err = %v, want terminal ticket rejection", err)
	}
}

func TestRefreshTokenRejectsAccessTokenRecord(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	refreshJWT := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "refresh",
		"exp":     time.Now().Add(time.Hour).Unix(),
	})
	tokenRepo.tokens[refreshJWT] = &types.AuthToken{
		UserID:    "user-1",
		Token:     refreshJWT,
		TokenType: "access_token",
	}

	_, _, err := svc.RefreshToken(ctx, refreshJWT)
	if err == nil || err.Error() != "not a refresh token" {
		t.Fatalf("RefreshToken(access token record) err = %v, want not a refresh token", err)
	}
}

func TestLogoutRevokesAllUserTokens(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	expiredAccess := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "access",
		"exp":     time.Now().Add(-time.Hour).Unix(),
	})
	// No generation claim: a token minted before migration 000144. Logout
	// fences on the generation persisted on its row.
	tokenRepo.tokens[expiredAccess] = &types.AuthToken{
		UserID:     "user-1",
		Token:      expiredAccess,
		TokenType:  "access_token",
		Generation: 0,
	}

	if _, err := svc.Logout(ctx, expiredAccess); err != nil {
		t.Fatalf("Logout(expired access token) err = %v", err)
	}
	if len(tokenRepo.revokedUserIDs) != 1 || tokenRepo.revokedUserIDs[0] != "user-1" {
		t.Fatalf("RevokeTokensByUserID calls = %v, want [user-1]", tokenRepo.revokedUserIDs)
	}
}

// Logout is fenced on the presented token's session generation. A takeover
// sign-in advances the generation while the old logout request is still in
// flight; when that logout finally arrives it must not revoke the takeover
// session that now owns the account.
func TestLogoutIsFencedOnThePresentedTokensGeneration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	// The logout's token was minted at generation 2; a takeover sign-in has
	// since advanced the account to generation 3.
	tokenRepo.generationMovedOn = true
	stale := signTestJWT(jwt.MapClaims{
		"user_id":    "user-1",
		"type":       "access",
		"exp":        time.Now().Add(-time.Hour).Unix(),
		"generation": float64(2),
	})
	if revoked, err := svc.Logout(ctx, stale); err != nil || revoked {
		t.Fatalf("Logout(stale generation) = (%v, %v), want (false, nil) fenced no-op", revoked, err)
	}
	if len(tokenRepo.conditionalCalls) != 1 || tokenRepo.conditionalCalls[0] != 2 {
		t.Fatalf("conditional revoke calls = %v, want [2]", tokenRepo.conditionalCalls)
	}
	if len(tokenRepo.revokedUserIDs) != 0 {
		t.Fatalf("sessions revoked by a fenced logout: %v", tokenRepo.revokedUserIDs)
	}
}

func TestLogoutAtTheCurrentGenerationRevokes(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	current := signTestJWT(jwt.MapClaims{
		"user_id":    "user-1",
		"type":       "access",
		"exp":        time.Now().Add(-time.Hour).Unix(),
		"generation": float64(2),
	})
	if revoked, err := svc.Logout(ctx, current); err != nil {
		t.Fatalf("Logout(current generation) err = %v", err)
	} else if !revoked {
		t.Fatal("Logout(current generation) must report an actual revocation")
	}
	if len(tokenRepo.conditionalCalls) != 1 || tokenRepo.conditionalCalls[0] != 2 {
		t.Fatalf("conditional revoke calls = %v, want [2]", tokenRepo.conditionalCalls)
	}
	if len(tokenRepo.revokedUserIDs) != 1 || tokenRepo.revokedUserIDs[0] != "user-1" {
		t.Fatalf("revoked users = %v, want [user-1]", tokenRepo.revokedUserIDs)
	}
}

// A token minted before the generation claim existed carries no claim, so
// logout cannot learn its generation from the JWT. It fences on the
// generation persisted on the token row: fencing at 0 would silently no-op
// for any account that has since moved on, report success, and leave the
// session alive.
func TestLogoutOfLegacyTokenFencesAtPersistedRowGeneration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	legacy := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "access",
		"exp":     time.Now().Add(-time.Hour).Unix(),
	})
	tokenRepo.tokens[legacy] = &types.AuthToken{
		UserID:     "user-1",
		Token:      legacy,
		TokenType:  "access_token",
		Generation: 2,
	}
	revoked, err := svc.Logout(ctx, legacy)
	if err != nil {
		t.Fatalf("Logout(legacy token) err = %v", err)
	}
	if !revoked {
		t.Fatal("Logout(legacy token) must report an actual revocation")
	}
	if len(tokenRepo.conditionalCalls) != 1 || tokenRepo.conditionalCalls[0] != 2 {
		t.Fatalf("conditional revoke calls = %v, want [2] (persisted row generation)", tokenRepo.conditionalCalls)
	}
}

// A legacy-claim token with no persisted row refers to no live session of
// ours (validation rejects it for the same reason): logout must report it
// invalid rather than revoke at a guessed generation.
func TestLogoutOfLegacyTokenWithoutRowIsInvalid(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)

	legacy := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "access",
		"exp":     time.Now().Add(-time.Hour).Unix(),
	})
	revoked, err := svc.Logout(ctx, legacy)
	if err == nil || !errors.Is(err, ErrInvalidAuthToken) {
		t.Fatalf("Logout(legacy token without row) err = %v, want ErrInvalidAuthToken", err)
	}
	if revoked {
		t.Fatal("Logout(legacy token without row) must not report a revocation")
	}
	if len(tokenRepo.conditionalCalls) != 0 || len(tokenRepo.revokedUserIDs) != 0 {
		t.Fatalf("revocation attempted for a token with no row: %v / %v",
			tokenRepo.conditionalCalls, tokenRepo.revokedUserIDs)
	}
}

// A takeover sign-in (client took over a logout whose outcome was unknown)
// advances the session generation before minting, so the new pair carries a
// generation no older logout can revoke.
func TestTakeoverLoginAdvancesTheSessionGeneration(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	userRepo, ok := svc.userRepo.(*stubUserRepoForAuth)
	if !ok {
		t.Fatalf("unexpected user repo type %T", svc.userRepo)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("correct-horse-battery"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	user := userRepo.users["user-1"]
	user.Email = "ops@example.com"
	user.PasswordHash = string(hash)
	user.TenantID = 0
	user.SessionsGeneration = 4
	// The bulk revoke persists a generation bump; model it on the stored
	// user so the re-read after the revoke observes the advanced value.
	tokenRepo.onRevokeAll = func() { user.SessionsGeneration++ }

	resp, err := svc.Login(types.WithSessionTakeover(ctx), &types.LoginRequest{
		Email:    "ops@example.com",
		Password: "correct-horse-battery",
	})
	if err != nil {
		t.Fatalf("Login(takeover) err = %v", err)
	}
	if resp == nil || !resp.Success {
		t.Fatalf("Login(takeover) resp = %+v, want success", resp)
	}
	if len(tokenRepo.revokedUserIDs) != 1 || tokenRepo.revokedUserIDs[0] != "user-1" {
		t.Fatalf("takeover did not run the bulk revoke: %v", tokenRepo.revokedUserIDs)
	}
	// The minted pair must carry the advanced generation, not the one the
	// pre-login read saw.
	for tokenValue, record := range tokenRepo.tokens {
		if record == nil || record.Token != tokenValue {
			continue
		}
		if record.Generation != 5 {
			t.Fatalf("minted token generation = %d, want 5", record.Generation)
		}
	}
}

// A failed takeover bump must fail the sign-in: minting over a live revoke
// would hand out a pair the racing logout can still destroy.
func TestTakeoverLoginFailsClosedWhenTheBumpFails(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{
		tokens:       map[string]*types.AuthToken{},
		revokeAllErr: errors.New("database is down"),
	}
	svc := newAuthTestUserService(tokenRepo)
	userRepo, ok := svc.userRepo.(*stubUserRepoForAuth)
	if !ok {
		t.Fatalf("unexpected user repo type %T", svc.userRepo)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("correct-horse-battery"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	user := userRepo.users["user-1"]
	user.Email = "ops@example.com"
	user.PasswordHash = string(hash)

	resp, err := svc.Login(types.WithSessionTakeover(ctx), &types.LoginRequest{
		Email:    "ops@example.com",
		Password: "correct-horse-battery",
	})
	if err != nil {
		t.Fatalf("Login(takeover, failed bump) err = %v", err)
	}
	if resp == nil || resp.Success {
		t.Fatalf("Login(takeover, failed bump) resp = %+v, want failure", resp)
	}
	if tokenRepo.createCalls != 0 {
		t.Fatalf("tokens minted over a failed takeover bump: %d", tokenRepo.createCalls)
	}
}

// A sign-in that races a logout must not leave a usable session behind.
//
// Logout revokes every session for the user and bumps the user's session
// generation in the same transaction (RevokeTokensByUserID), so a pair minted
// before that transaction carries the older generation and validation rejects
// it. Login re-reads the generation after minting and fails closed when it
// moved, so the pair is revoked instead of being handed to the client.
func TestLoginFailsClosedWhenSessionGenerationMovesDuringLogin(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	userRepo, ok := svc.userRepo.(*stubUserRepoForAuth)
	if !ok {
		t.Fatalf("unexpected user repo type %T", svc.userRepo)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("correct-horse-battery"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	user := userRepo.users["user-1"]
	user.Email = "ops@example.com"
	user.PasswordHash = string(hash)
	user.TenantID = 0
	user.SessionsGeneration = 3
	// A logout commits while this login is minting its pair.
	userRepo.bumpGenerationOnGetUserByID = true

	resp, err := svc.Login(ctx, &types.LoginRequest{
		Email:    "ops@example.com",
		Password: "correct-horse-battery",
	})
	if err != nil {
		t.Fatalf("Login err = %v", err)
	}
	if resp.Success {
		t.Fatalf("Login succeeded while the session generation moved: %+v", resp)
	}
	if resp.Message != "Login failed" {
		t.Fatalf("Login message = %q, want %q", resp.Message, "Login failed")
	}
	if len(tokenRepo.tokens) != 2 {
		t.Fatalf("minted token rows = %d, want 2", len(tokenRepo.tokens))
	}
	for _, row := range tokenRepo.tokens {
		if !row.IsRevoked {
			t.Fatalf("minted %s was not revoked after the generation moved", row.TokenType)
		}
	}
}

func TestAdminResetPasswordHashesPasswordAndRevokesSessions(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	repo := svc.userRepo.(*stubUserRepoForAuth)

	if err := svc.AdminResetPassword(ctx, "user-1", "NewSecure9"); err != nil {
		t.Fatalf("AdminResetPassword() err = %v", err)
	}
	if repo.updateCalls != 1 {
		t.Fatalf("UpdateUser calls = %d, want 1", repo.updateCalls)
	}
	user := repo.users["user-1"]
	if user.PasswordHash == "NewSecure9" || user.PasswordHash == "" {
		t.Fatalf("password was not stored as a hash")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte("NewSecure9")); err != nil {
		t.Fatalf("stored hash does not match new password: %v", err)
	}
	// The hash write, the session revoke and the generation bump are one
	// repository transaction; the stub models it by bumping the generation.
	if user.SessionsGeneration != 1 {
		t.Fatalf("session generation = %d, want 1", user.SessionsGeneration)
	}
}

func TestAdminResetPasswordRejectsWeakPasswordBeforeWrite(t *testing.T) {
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	repo := svc.userRepo.(*stubUserRepoForAuth)

	err := svc.AdminResetPassword(context.Background(), "user-1", "password")
	if !errors.Is(err, ErrPasswordPolicy) {
		t.Fatalf("AdminResetPassword() err = %v, want ErrPasswordPolicy", err)
	}
	if repo.updateCalls != 0 || len(tokenRepo.revokedUserIDs) != 0 {
		t.Fatalf("weak password caused side effects: updates=%d revocations=%v",
			repo.updateCalls, tokenRepo.revokedUserIDs)
	}
}

func TestChangePasswordRequiresPolicyAndRevokesSessions(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	repo := svc.userRepo.(*stubUserRepoForAuth)

	hashed, err := bcrypt.GenerateFromPassword([]byte("OldSecure9"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash old password: %v", err)
	}
	repo.users["user-1"].PasswordHash = string(hashed)

	if err := svc.ChangePassword(ctx, "user-1", "OldSecure9", "weak"); !errors.Is(err, ErrPasswordPolicy) {
		t.Fatalf("ChangePassword(weak) err = %v, want ErrPasswordPolicy", err)
	}
	if repo.updateCalls != 0 || len(tokenRepo.revokedUserIDs) != 0 {
		t.Fatalf("weak password caused side effects: updates=%d revocations=%v",
			repo.updateCalls, tokenRepo.revokedUserIDs)
	}

	if err := svc.ChangePassword(ctx, "user-1", "wrong-pass", "NewSecure9"); !errors.Is(err, ErrInvalidOldPassword) {
		t.Fatalf("ChangePassword(wrong old) err = %v, want ErrInvalidOldPassword", err)
	}

	if err := svc.ChangePassword(ctx, "user-1", "OldSecure9", "NewSecure9"); err != nil {
		t.Fatalf("ChangePassword() err = %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(repo.users["user-1"].PasswordHash), []byte("NewSecure9")); err != nil {
		t.Fatalf("stored hash does not match new password: %v", err)
	}
	if len(tokenRepo.revokedUserIDs) != 1 || tokenRepo.revokedUserIDs[0] != "user-1" {
		t.Fatalf("revoked users = %v, want [user-1]", tokenRepo.revokedUserIDs)
	}
}

func TestChangePasswordRejectsSamePassword(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	repo := svc.userRepo.(*stubUserRepoForAuth)

	hashed, err := bcrypt.GenerateFromPassword([]byte("OldSecure9"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash old password: %v", err)
	}
	repo.users["user-1"].PasswordHash = string(hashed)

	if err := svc.ChangePassword(ctx, "user-1", "OldSecure9", "OldSecure9"); !errors.Is(err, ErrSamePassword) {
		t.Fatalf("ChangePassword(same) err = %v, want ErrSamePassword", err)
	}
	if repo.updateCalls != 0 || len(tokenRepo.revokedUserIDs) != 0 {
		t.Fatalf("same password caused side effects: updates=%d revocations=%v", repo.updateCalls, tokenRepo.revokedUserIDs)
	}
}

func TestChangePasswordHonoursRuntimeComplexPolicy(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	svc.systemSettingSvc = &stubComplexPasswordSettings{enabled: true}
	repo := svc.userRepo.(*stubUserRepoForAuth)

	hashed, err := bcrypt.GenerateFromPassword([]byte("OldSecure9"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("hash old password: %v", err)
	}
	repo.users["user-1"].PasswordHash = string(hashed)

	if err := svc.ChangePassword(ctx, "user-1", "wrong-pass", "weak"); !errors.Is(err, ErrInvalidOldPassword) {
		t.Fatalf("ChangePassword(wrong old, weak new) err = %v, want ErrInvalidOldPassword", err)
	}
	if err := svc.ChangePassword(ctx, "user-1", "OldSecure9", "NewSecure9"); !errors.Is(err, ErrComplexPasswordPolicy) {
		t.Fatalf("ChangePassword(simple new) err = %v, want ErrComplexPasswordPolicy", err)
	}
	if repo.updateCalls != 0 || len(tokenRepo.revokedUserIDs) != 0 {
		t.Fatalf("complex-policy reject caused side effects: updates=%d revocations=%v",
			repo.updateCalls, tokenRepo.revokedUserIDs)
	}
	if err := svc.ChangePassword(ctx, "user-1", "OldSecure9", "NewSecure9!"); err != nil {
		t.Fatalf("ChangePassword(complex new) err = %v", err)
	}
}

func TestUserIDFromSignedTokenAcceptsExpiredToken(t *testing.T) {
	expired := signTestJWT(jwt.MapClaims{
		"user_id": "user-1",
		"type":    "access",
		"exp":     time.Now().Add(-time.Hour).Unix(),
	})

	userID, err := userIDFromSignedToken(expired)
	if err != nil {
		t.Fatalf("userIDFromSignedToken(expired) err = %v", err)
	}
	if userID != "user-1" {
		t.Fatalf("userIDFromSignedToken(expired) = %q, want user-1", userID)
	}
}

func TestGetAccessTokenLookupsRedactJWT(t *testing.T) {
	ctx := context.Background()
	raw := "jwt-secret-value"
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{
		raw: {
			ID:        "tok-1",
			UserID:    "user-1",
			Token:     raw,
			TokenType: "access_token",
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}}
	svc := newAuthTestUserService(tokenRepo)

	byValue, err := svc.GetAccessTokenByValue(ctx, raw)
	if err != nil {
		t.Fatalf("GetAccessTokenByValue: %v", err)
	}
	if byValue.ID != "tok-1" || byValue.Token != "" {
		t.Fatalf("GetAccessTokenByValue = %+v, want id tok-1 with redacted token", byValue)
	}

	byID, err := svc.GetAccessTokenByID(ctx, "tok-1")
	if err != nil {
		t.Fatalf("GetAccessTokenByID: %v", err)
	}
	if byID.ID != "tok-1" || byID.Token != "" {
		t.Fatalf("GetAccessTokenByID = %+v, want id tok-1 with redacted token", byID)
	}
}

func (s *stubUserRepoForAuth) SetUserActive(context.Context, string, string, bool) (*types.User, error) {
	panic("unexpected SetUserActive call")
}

func TestValidateTokenRejectsDisabledAccount(t *testing.T) {
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	user := svc.userRepo.(*stubUserRepoForAuth).users["user-1"]
	access := signTestJWT(jwt.MapClaims{"user_id": user.ID, "type": "access", "exp": time.Now().Add(time.Hour).Unix()})
	tokenRepo.tokens[access] = &types.AuthToken{UserID: user.ID, Token: access, TokenType: "access_token"}
	if _, _, err := svc.ValidateToken(context.Background(), access); err != nil {
		t.Fatalf("active account rejected: %v", err)
	}
	user.IsActive = false
	_, _, err := svc.ValidateToken(context.Background(), access)
	if err == nil || err.Error() != "account is disabled" {
		t.Fatalf("disabled account with unrevoked token: got %v", err)
	}
}

// The password hash is written before the OIDC-only preference is cleared.
// If that second write fails, the new password is already live; returning an
// error would tell the user the rotation failed and their retry with the old
// password would be rejected.
func TestChangePasswordSucceedsWhenOnlyThePreferenceWriteFails(t *testing.T) {
	ctx := context.Background()
	tokenRepo := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newAuthTestUserService(tokenRepo)
	repo := svc.userRepo.(*stubUserRepoForAuth)
	user := repo.users["user-1"]
	hash, err := bcrypt.GenerateFromPassword([]byte("oldpass1"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash old password: %v", err)
	}
	user.PasswordHash = string(hash)
	oidcOnly := true
	user.Preferences = types.UserPreferences{OidcOnlyLogin: &oidcOnly}
	repo.prefsErr = errors.New("preference write failed")

	if err := svc.ChangePassword(ctx, "user-1", "oldpass1", "newpass2"); err != nil {
		t.Fatalf("ChangePassword = %v, want success after the hash was persisted", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte("newpass2")); err != nil {
		t.Fatalf("stored hash does not match the new password: %v", err)
	}
	if len(tokenRepo.revokedUserIDs) != 1 || tokenRepo.revokedUserIDs[0] != "user-1" {
		t.Fatalf("sessions revoked = %v, want [user-1]", tokenRepo.revokedUserIDs)
	}
}
