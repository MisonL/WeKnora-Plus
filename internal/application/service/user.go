package service

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// BootstrapSystemAdminEmailEnv names the environment variable identifying the
// initial system administrator email. When set and no system administrators
// exist yet, a matching account is promoted at sign-up (or on startup if the
// account was created before the variable was configured).
const BootstrapSystemAdminEmailEnv = "WEKNORA_BOOTSTRAP_SYSTEM_ADMIN_EMAIL"

// BootstrapSystemAdminTokenEnv names the shared secret a registrant must also
// present to be promoted to the bootstrap administrator. Registration does not
// verify mailbox ownership, so the matching email alone would let whoever
// claims the address first take the account.
const BootstrapSystemAdminTokenEnv = "WEKNORA_BOOTSTRAP_SYSTEM_ADMIN_TOKEN"

var (
	jwtSecretOnce sync.Once
	jwtSecret     string

	// ErrUserEmailExists is returned by Register when the target entity's
	// email already exists.
	ErrUserEmailExists = errors.New("user with this email already exists")

	// ErrUserUsernameExists is returned by Register when the target entity's
	// username already exists.
	ErrUserUsernameExists = errors.New("user with this username already exists")

	// ErrUserIdentityConflict is returned by AdminCreateUser when only part
	// of the requested identity (email or username) collides with an existing
	// user, so a blind idempotent retry would return the wrong account.
	ErrUserIdentityConflict = errors.New("email and username refer to conflicting existing identities")

	// ErrPasswordPolicy is returned when a newly chosen password does not
	// meet the product's public 8-32 character, letter-and-number contract.
	// It is exported so HTTP handlers can translate the failure to a 400
	// without exposing bcrypt or persistence errors.
	ErrPasswordPolicy = errors.New(
		"password must be 8-32 characters and contain at least one letter and one number")
	// ErrComplexPasswordPolicy is returned when the runtime complex-password
	// switch is on and the new password is missing a required character class.
	ErrComplexPasswordPolicy = errors.New(
		"password must be 8-32 characters and must contain uppercase and lowercase " +
			"letters, numbers, and special characters")

	// ErrInvalidOldPassword is returned by ChangePassword when the supplied
	// current password does not match the stored hash. Handlers map this to
	// a 400 so callers can prompt the user without treating it as a 500.
	ErrInvalidOldPassword = errors.New("invalid old password")

	// ErrSamePassword is returned when the new password equals the current
	// one so callers can reject no-op rotations that would still revoke
	// every session.
	ErrSamePassword = errors.New("new password must differ from current password")

	// ErrOIDCEmailNotVerified is returned when an OIDC login matches an
	// existing local account by email but the provider did not assert
	// email_verified. Binding on an unverified address would let whoever
	// controls that address at the IdP take over the local account.
	ErrOIDCEmailNotVerified = errors.New("邮箱未验证，无法绑定已有账号")

	// ErrOIDCIdentityConflict is returned when the email matches a local
	// account that is already bound to a different OIDC (issuer, subject)
	// pair. Rebinding would silently transfer the account to a second
	// external identity.
	ErrOIDCIdentityConflict = errors.New("该邮箱已绑定其他 OIDC 身份")

	// ErrOIDCMissingSubject is returned when the provider supplied no
	// stable `sub`. Without it the identity cannot be bound at all.
	ErrOIDCMissingSubject = errors.New("OIDC provider did not return a stable subject")
)

var (
	ErrInvalidRegistrationOTP = errors.New("registration email OTP is invalid or expired")
	ErrRegistrationOTPStorage = errors.New("registration email OTP storage failed")
)

type registrationOTPUserRepository interface {
	CreateUserWithRegistrationOTP(
		ctx context.Context, user *types.User, challengeID, addressHash string, at time.Time,
	) (bool, error)
}

// Machine-readable change-password failure reasons for HTTP details fields.
const (
	DetailInvalidOldPassword = "invalid_old_password"
	DetailPasswordPolicy     = "password_policy"
	DetailSamePassword       = "same_password"
)

// sessionCleanupTimeout bounds the best-effort revocation writes that run on
// a request's return path after the caller has already been rejected or
// answered. They use a detached context so the cleanup still runs when the
// client disconnects, and this deadline so a stalled pool or lock cannot keep
// the goroutine waiting past the request.
const sessionCleanupTimeout = 5 * time.Second

// getJwtSecret retrieves the JWT secret from the environment, falling back to a securely generated random secret.
func getJwtSecret() string {
	jwtSecretOnce.Do(func() {
		envSecret := strings.TrimSpace(os.Getenv("JWT_SECRET"))
		if envSecret != "" && envSecret != "weknora-jwt-secret" && envSecret != "CHANGE-ME-jwt-secret" {
			jwtSecret = envSecret
			return
		}

		randomBytes := make([]byte, 32)
		if _, err := rand.Read(randomBytes); err != nil {
			panic(fmt.Sprintf("failed to generate JWT secret: %v", err))
		}
		jwtSecret = base64.StdEncoding.EncodeToString(randomBytes)
	})

	return jwtSecret
}

// userService implements the UserService interface
type userService struct {
	userRepo         interfaces.UserRepository
	tokenRepo        interfaces.AuthTokenRepository
	tenantService    interfaces.TenantService
	memberService    interfaces.TenantMemberService
	config           *config.Config
	systemSettingSvc interfaces.SystemSettingService
	sandboxReleaser  SandboxOwnerReleaser
}

// NewUserService creates a new user service instance
func NewUserService(
	configInfo *config.Config,
	userRepo interfaces.UserRepository,
	tokenRepo interfaces.AuthTokenRepository,
	tenantService interfaces.TenantService,
	memberService interfaces.TenantMemberService,
	systemSettingSvc interfaces.SystemSettingService,
) interfaces.UserService {
	return &userService{
		userRepo:         userRepo,
		tokenRepo:        tokenRepo,
		tenantService:    tenantService,
		memberService:    memberService,
		config:           configInfo,
		systemSettingSvc: systemSettingSvc,
	}
}

func (s *userService) complexPasswordEnabled(ctx context.Context) bool {
	return ResolveComplexPasswordEnabled(ctx, s.config, s.systemSettingSvc)
}

// Register creates a new user account
func (s *userService) Register(ctx context.Context, req *types.RegisterRequest) (*types.User, error) {
	logger.Info(ctx, "Start user registration")

	// Validate input
	if req.Username == "" || req.Email == "" || req.Password == "" {
		return nil, errors.New("username, email and password are required")
	}

	// Check if user already exists
	existingUser, lookupErr := s.userRepo.GetUserByEmail(ctx, req.Email)
	if req.RegistrationOTPRequired && lookupErr != nil && !errors.Is(lookupErr, apprepo.ErrUserNotFound) {
		return nil, ErrRegistrationOTPStorage
	}
	if existingUser != nil {
		return nil, ErrUserEmailExists
	}

	existingUser, lookupErr = s.userRepo.GetUserByUsername(ctx, req.Username)
	if req.RegistrationOTPRequired && lookupErr != nil && !errors.Is(lookupErr, apprepo.ErrUserNotFound) {
		return nil, ErrRegistrationOTPStorage
	}
	if existingUser != nil {
		return nil, ErrUserUsernameExists
	}

	// Hash password
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		logger.Errorf(ctx, "Failed to hash password: %v", err)
		return nil, errors.New("failed to process password")
	}

	provisioning := req.TenantProvisioning
	if provisioning == "" {
		provisioning = types.TenantProvisioningCreatePersonal
	}
	if !provisioning.IsValid() {
		return nil, fmt.Errorf("invalid tenant provisioning mode %q", provisioning)
	}

	var createdTenant *types.Tenant
	if provisioning == types.TenantProvisioningCreatePersonal {
		// Note: RetrieverEngines is left empty - system will use defaults
		// from RETRIEVE_DRIVER env.
		tenant := &types.Tenant{
			Name:        fmt.Sprintf("%s's Workspace", secutils.SanitizeForLog(req.Username)),
			Description: "Default workspace",
			Status:      "active",
		}

		createdTenant, err = s.tenantService.CreateTenant(ctx, tenant)
		if err != nil {
			logger.Errorf(ctx, "Failed to create workspace")
			return nil, errors.New("failed to create workspace")
		}
	}

	// Create user
	user := &types.User{
		ID:           uuid.New().String(),
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: string(hashedPassword),
		TenantID:     0,
		IsActive:     true,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	if createdTenant != nil {
		user.TenantID = createdTenant.ID
	}
	// Administrator-provisioned accounts start verified: the admin took
	// responsibility for the identity and hands the credentials over
	// directly (types.RegisterRequest.EmailAlreadyVerified is
	// server-controlled, json:"-").
	if req.EmailAlreadyVerified || req.RegistrationOTPRequired {
		verifiedAt := user.CreatedAt
		user.EmailVerifiedAt = &verifiedAt
	}

	if shouldPromoteBootstrapSystemAdmin(ctx, s.userRepo, req.Email, req.BootstrapToken) {
		user.IsSystemAdmin = true
	}

	if req.RegistrationOTPRequired {
		otpRepo, ok := s.userRepo.(registrationOTPUserRepository)
		if !ok || req.RegistrationOTPChallengeID == "" {
			err = ErrRegistrationOTPStorage
		} else {
			consumed, consumeErr := otpRepo.CreateUserWithRegistrationOTP(
				ctx, user, req.RegistrationOTPChallengeID, secutils.HashRegistrationOTPAddress(req.Email), time.Now(),
			)
			switch {
			case consumeErr != nil:
				logger.Error(ctx, "Failed to atomically consume registration email OTP and create user")
				err = ErrRegistrationOTPStorage
			case !consumed:
				err = ErrInvalidRegistrationOTP
			}
		}
	} else {
		err = s.userRepo.CreateUser(ctx, user)
	}
	if err != nil {
		logger.Errorf(ctx, "Failed to create user: %v", err)
		if createdTenant != nil {
			if rollbackErr := s.tenantService.DeleteTenant(ctx, createdTenant.ID); rollbackErr != nil {
				logger.Errorf(ctx, "Failed to roll back tenant %d after user creation failure: %v", createdTenant.ID, rollbackErr)
			}
		}
		if req.RegistrationOTPRequired {
			return nil, err
		}
		return nil, errors.New("failed to create user")
	}

	// Bootstrap an Owner membership so the registrant has full control over
	// the tenant their account just created. Failure here only logs — the
	// user record exists and the auth middleware's orphan-tenant recovery
	// path will recreate the membership on next login.
	if createdTenant != nil && s.memberService != nil {
		if _, err := s.memberService.EnsureOwner(ctx, user.ID, createdTenant.ID); err != nil {
			logger.Errorf(ctx, "Failed to create owner membership for user %s tenant %d: %v",
				user.ID, createdTenant.ID, err)
			_ = s.userRepo.DeleteUser(ctx, user.ID)
			_ = s.tenantService.DeleteTenant(ctx, createdTenant.ID)
			return nil, errors.New("failed to finalise workspace ownership")
		}
	}

	if user.IsSystemAdmin {
		logger.Infof(ctx,
			"[bootstrap] promoted user %s (email ref %s) to system admin via %s on registration",
			user.ID, secutils.RedactEmail(user.Email), BootstrapSystemAdminEmailEnv,
		)
	}

	logger.Info(ctx, "User registered successfully")
	return user, nil
}

// dummyPasswordHash is a valid bcrypt hash compared against when the
// supplied email has no account. Without it, a missing user returns
// before any bcrypt work and the response latency enumerates registered
// addresses. Built once lazily; the cost matches bcrypt.DefaultCost so
// the timings line up with a real wrong-password check.
var (
	dummyPasswordHashOnce sync.Once
	dummyPasswordHash     []byte
)

func comparePasswordAgainstDummy(password string) {
	dummyPasswordHashOnce.Do(func() {
		hash, err := bcrypt.GenerateFromPassword([]byte("weknora-dummy-password"), bcrypt.DefaultCost)
		if err != nil {
			// Cryptographically improbable; fall back to a fixed valid
			// bcrypt hash so the timing path still does real bcrypt work.
			hash = []byte("$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy")
		}
		dummyPasswordHash = hash
	})
	_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
}

// shouldPromoteBootstrapSystemAdmin reports whether a newly registering email
// matches BootstrapSystemAdminEmailEnv, the registrant presented the configured
// BootstrapSystemAdminTokenEnv, and no system admins exist yet.
//
// The token is required because nothing verifies that the registrant owns the
// mailbox: on a fresh deployment open to the internet, whoever types the
// configured address first would otherwise become the platform administrator.
// Without a configured token there is no proof to check, so the promotion is
// refused and the misconfiguration is logged.
//
// Errors fail closed and only log a warning so registration itself is never
// blocked by a best-effort bootstrap check.
func shouldPromoteBootstrapSystemAdmin(
	ctx context.Context, userRepo interfaces.UserRepository, email, presentedToken string,
) bool {
	bootstrapEmail := strings.TrimSpace(os.Getenv(BootstrapSystemAdminEmailEnv))
	if bootstrapEmail == "" || !strings.EqualFold(strings.TrimSpace(email), bootstrapEmail) {
		return false
	}
	expectedToken := strings.TrimSpace(os.Getenv(BootstrapSystemAdminTokenEnv))
	if expectedToken == "" {
		logger.Warnf(ctx,
			"[bootstrap] %s=%s is set but %s is empty; refusing to promote on registration without a token",
			BootstrapSystemAdminEmailEnv, secutils.SanitizeForLog(bootstrapEmail), BootstrapSystemAdminTokenEnv,
		)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(expectedToken), []byte(strings.TrimSpace(presentedToken))) != 1 {
		logger.Warnf(ctx,
			"[bootstrap] %s: registration for %s did not present the configured bootstrap token; not promoting",
			BootstrapSystemAdminEmailEnv, secutils.SanitizeForLog(bootstrapEmail),
		)
		return false
	}
	_, total, err := userRepo.ListSystemAdmins(ctx, 0, 1)
	if err != nil {
		logger.Warnf(ctx,
			"[bootstrap] %s=%s: cannot verify existing system admins, skipping promotion: %v",
			BootstrapSystemAdminEmailEnv, secutils.SanitizeForLog(bootstrapEmail), err,
		)
		return false
	}
	if total > 0 {
		logger.Infof(ctx,
			"[bootstrap] %s=%s: %d system admin(s) already exist; not promoting on registration",
			BootstrapSystemAdminEmailEnv, secutils.SanitizeForLog(bootstrapEmail), total,
		)
		return false
	}
	return true
}

// IsBootstrapRegistration validates the deployment's first-admin credentials
// for the public registration gate using the same check as account promotion.
func (s *userService) IsBootstrapRegistration(ctx context.Context, email, token string) bool {
	return shouldPromoteBootstrapSystemAdmin(ctx, s.userRepo, email, token)
}

// Login authenticates a user and returns tokens
func (s *userService) Login(ctx context.Context, req *types.LoginRequest) (*types.LoginResponse, error) {
	logger.Info(ctx, "Start user login")
	// Get user by email
	user, err := s.userRepo.GetUserByEmail(ctx, req.Email)
	if err != nil {
		logger.Errorf(ctx, "Failed to get user by email: %v", err)
		// Equalise timing with the existing-user path so the response
		// does not reveal whether the address is registered.
		comparePasswordAgainstDummy(req.Password)
		return &types.LoginResponse{
			Success: false,
			Message: "Invalid email or password",
		}, nil
	}
	if user == nil {
		logger.Warn(ctx, "User not found for email")
		comparePasswordAgainstDummy(req.Password)
		return &types.LoginResponse{
			Success: false,
			Message: "Invalid email or password",
		}, nil
	}

	// Check if user is active
	if !user.IsActive {
		logger.Warn(ctx, "User account is disabled")
		return &types.LoginResponse{
			Success: false,
			Message: "Account is disabled",
		}, nil
	}

	// Verify password
	err = bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password))
	if err != nil {
		logger.Warn(ctx, "Password verification failed")
		return &types.LoginResponse{
			Success: false,
			Message: "Invalid email or password",
		}, nil
	}
	logger.Info(ctx, "Password verification successful")

	// Generate tokens. Resolve the target tenant once so the JWT claim
	// and the tenant we return below agree — otherwise an honoured
	// "last active tenant" preference would mint a token for tenant N
	// but tell the client they're in their home tenant.
	logger.Info(ctx, "Generating tokens")
	resolvedTenantID := s.resolveLoginTenantID(ctx, user)
	accessToken, refreshToken, err := s.generateTokensForTenant(ctx, user, resolvedTenantID)
	if err != nil {
		logger.Errorf(ctx, "Failed to generate tokens: %v", err)
		return &types.LoginResponse{
			Success: false,
			Message: "Login failed",
		}, nil
	}
	logger.Info(ctx, "Tokens generated successfully")

	// Get tenant information. A zero resolved ID is a valid tenantless
	// identity, not a failed tenant lookup.
	var tenant *types.Tenant
	if resolvedTenantID > 0 {
		tenant, err = s.tenantService.GetTenantByID(ctx, resolvedTenantID)
		if err != nil {
			logger.Warn(ctx, "Failed to get tenant info")
		} else {
			logger.Info(ctx, "Tenant information retrieved successfully")
		}
	}

	memberships := s.buildMembershipsForUser(ctx, user, tenant)

	logger.Info(ctx, "User logged in successfully")
	return &types.LoginResponse{
		Success:      true,
		Message:      "Login successful",
		User:         user,
		ActiveTenant: tenant,
		Memberships:  memberships,
		Token:        accessToken,
		RefreshToken: refreshToken,
	}, nil
}

// LoginVerified completes a sign-in whose credential checks (and any second
// factor, such as the new-device verification code) already passed: it mints
// a fresh session and describes it exactly like Login does.
func (s *userService) LoginVerified(ctx context.Context, userID string) (*types.LoginResponse, error) {
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil || user == nil {
		logger.Warn(ctx, "LoginVerified: user lookup failed")
		return &types.LoginResponse{Success: false, Message: "Login failed"}, nil
	}
	if !user.IsActive {
		logger.Warn(ctx, "LoginVerified: account is disabled")
		return &types.LoginResponse{Success: false, Message: "Account is disabled"}, nil
	}
	resolvedTenantID := s.resolveLoginTenantID(ctx, user)
	accessToken, refreshToken, err := s.generateTokensForTenant(ctx, user, resolvedTenantID)
	if err != nil {
		logger.Errorf(ctx, "LoginVerified: token generation failed: %v", err)
		return &types.LoginResponse{Success: false, Message: "Login failed"}, nil
	}
	var tenant *types.Tenant
	if resolvedTenantID > 0 {
		tenant, err = s.tenantService.GetTenantByID(ctx, resolvedTenantID)
		if err != nil {
			logger.Warn(ctx, "LoginVerified: tenant lookup failed")
		}
	}
	memberships := s.buildMembershipsForUser(ctx, user, tenant)
	return &types.LoginResponse{
		Success:      true,
		Message:      "Login successful",
		User:         user,
		ActiveTenant: tenant,
		Memberships:  memberships,
		Token:        accessToken,
		RefreshToken: refreshToken,
	}, nil
}

// buildMembershipsForUser returns the user's tenant memberships projected
// into the login-response shape. activeTenant (if non-nil and matching one
// of the rows) is used to reuse its already-fetched name without a second
// DB lookup; other tenants are looked up individually. Errors are logged
// but never propagated — a missing memberships array degrades gracefully
// to length 0 rather than failing the whole login.
//
// When the membership service is unavailable (e.g. in tests that wire only
// part of the dependency graph), this falls back to a single synthesized
// row built from User.TenantID + the active tenant so callers always get
// at least one entry.
func (s *userService) BuildLoginMemberships(
	ctx context.Context,
	user *types.User,
	activeTenant *types.Tenant,
) []types.Membership {
	return s.buildMembershipsForUser(ctx, user, activeTenant)
}

func (s *userService) buildMembershipsForUser(
	ctx context.Context,
	user *types.User,
	activeTenant *types.Tenant,
) []types.Membership {
	if user == nil {
		return []types.Membership{}
	}
	// Only synthesise a membership from User.TenantID when the membership
	// service is entirely unavailable (partial DI graphs / legacy tests).
	// Once ListByUser is reachable, an empty or fully-filtered result is
	// authoritative: inventing a row from a stale users.tenant_id is what
	// kept removed workspaces visible in the space switcher (#2586).
	if s.memberService == nil {
		return synthFallbackMembership(user, activeTenant)
	}
	rows, err := s.memberService.ListByUser(ctx, user.ID)
	if err != nil {
		logger.Warnf(ctx, "Failed to list memberships for user %s: %v", user.ID, err)
		return []types.Membership{}
	}
	if len(rows) == 0 {
		return []types.Membership{}
	}
	// 收集需要批量查询名称的 tenant id（跳过 activeTenant 因为它已经在手）。
	needsLookup := make([]uint64, 0, len(rows))
	for _, m := range rows {
		if m == nil || m.Status != types.TenantMemberStatusActive {
			continue
		}
		if activeTenant != nil && m.TenantID == activeTenant.ID {
			continue
		}
		needsLookup = append(needsLookup, m.TenantID)
	}
	tenantByID := map[uint64]*types.Tenant{}
	if len(needsLookup) > 0 {
		if found, terr := s.tenantService.GetTenantsByIDs(ctx, needsLookup); terr == nil {
			tenantByID = found
		} else {
			logger.Warnf(ctx, "Failed to batch-load tenants for memberships (user=%s): %v",
				user.ID, terr)
		}
	}

	out := make([]types.Membership, 0, len(rows))
	for _, m := range rows {
		if m == nil || m.Status != types.TenantMemberStatusActive {
			continue
		}
		name := ""
		if activeTenant != nil && m.TenantID == activeTenant.ID {
			name = activeTenant.Name
		} else if t, ok := tenantByID[m.TenantID]; ok && t != nil {
			name = t.Name
		}
		// Drop memberships whose tenant row is gone (deleted tenant or
		// stale tenant_members left over from before cascade delete).
		if strings.TrimSpace(name) == "" {
			continue
		}
		out = append(out, types.Membership{
			TenantID:   m.TenantID,
			TenantName: name,
			Role:       m.Role,
		})
	}
	return out
}

// synthFallbackMembership returns a single-row membership list inferred
// from User.TenantID. Used only when the membership service itself is
// unavailable (partial DI graphs in tests, or a rollout window where the
// service has not been wired yet) so the response shape stays consistent.
//
// Callers that successfully queried tenant_members must NOT use this
// helper: an empty membership list is authoritative and synthesising
// from users.tenant_id would re-surface workspaces the user was removed
// from (#2586).
//
// The fallback role is intentionally TenantRoleViewer (least privilege):
// the login response only feeds UI rendering, and the backend re-derives
// the real role from tenant_members on every request. If membership data
// is temporarily unavailable, showing a Viewer UI is preferable to
// granting a misleading Owner UI that would surface admin controls the
// backend will then 403. Once the membership row appears (via the auth
// middleware's home-tenant auto-promotion or an admin invitation) the
// next /auth/me-style refresh will upgrade the UI to the real role.
func synthFallbackMembership(user *types.User, activeTenant *types.Tenant) []types.Membership {
	if user == nil || user.TenantID == 0 {
		// Always return a non-nil slice so the login response carries an
		// empty array rather than `null`, preserving the documented
		// "always populated" contract on LoginResponse.Memberships.
		return []types.Membership{}
	}
	name := ""
	if activeTenant != nil && activeTenant.ID == user.TenantID {
		name = activeTenant.Name
	}
	return []types.Membership{{
		TenantID:   user.TenantID,
		TenantName: name,
		Role:       types.TenantRoleViewer,
	}}
}

// GetOIDCAuthorizationURL builds the OIDC authorization URL.
func (s *userService) GetOIDCAuthorizationURL(ctx context.Context, redirectURI string) (*types.OIDCAuthURLResponse, error) {
	cfg, err := s.getOIDCConfig(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(redirectURI) == "" {
		return nil, errors.New("redirect_uri is required")
	}

	nonce, err := generateRandomString(24)
	if err != nil {
		return nil, fmt.Errorf("failed to generate state: %w", err)
	}
	var codeVerifier string
	if cfg.PKCEEnabled {
		codeVerifier, err = generateRandomString(32)
		if err != nil {
			return nil, fmt.Errorf("failed to generate PKCE verifier: %w", err)
		}
	}

	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce:       nonce,
		RedirectURI: strings.TrimSpace(redirectURI),
		PKCEEnabled: cfg.PKCEEnabled,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to encode OIDC state: %w", err)
	}

	query := url.Values{}
	query.Set("response_type", "code")
	query.Set("client_id", cfg.ClientID)
	query.Set("redirect_uri", redirectURI)
	query.Set("scope", strings.Join(cfg.Scopes, " "))
	query.Set("state", state)
	if cfg.PKCEEnabled {
		challenge := sha256.Sum256([]byte(codeVerifier))
		query.Set("code_challenge", base64.RawURLEncoding.EncodeToString(challenge[:]))
		query.Set("code_challenge_method", "S256")
	}

	authURL := cfg.AuthorizationEndpoint
	if strings.Contains(authURL, "?") {
		authURL += "&" + query.Encode()
	} else {
		authURL += "?" + query.Encode()
	}

	return &types.OIDCAuthURLResponse{
		Success:             true,
		ProviderDisplayName: cfg.ProviderDisplayName,
		AuthorizationURL:    authURL,
		State:               state,
		Nonce:               nonce,
		PKCEVerifier:        codeVerifier,
	}, nil
}

// LoginWithOIDC exchanges code for tokens, loads user info, provisions user if
// needed, and returns local login tokens. provisioning is the default tenant
// mode applied only when a brand-new local user is auto-created; it is resolved
// by the caller from the shared auth.default_tenant_mode policy.
func (s *userService) LoginWithOIDC(
	ctx context.Context,
	code, redirectURI string,
	provisioning types.TenantProvisioningMode,
	codeVerifier string,
) (*types.OIDCCallbackResponse, error) {
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("code is required")
	}
	if strings.TrimSpace(redirectURI) == "" {
		return nil, errors.New("redirect_uri is required")
	}

	cfg, err := s.getOIDCConfig(ctx)
	if err != nil {
		return nil, err
	}

	tokenResp, err := s.exchangeOIDCCode(ctx, cfg, code, redirectURI, codeVerifier)
	if err != nil {
		return nil, err
	}

	userInfo, err := s.resolveOIDCUserInfo(ctx, cfg, tokenResp)
	if err != nil {
		return nil, err
	}
	return s.loginWithOIDCUserInfo(ctx, userInfo, provisioning)
}

// loginWithOIDCUserInfo completes an OIDC login from already-resolved
// claims. Split from LoginWithOIDC so the account-binding policy can be
// tested without a live IdP.
//
// Account resolution is identity-first:
//
//  1. (issuer, subject) already bound → log that account in. This is the
//     only path that can log in an existing account without an email
//     check; the pair is the provider's stable identifier.
//  2. Otherwise look up by email.
//     a. account bound to a different (issuer, subject) → refuse;
//     b. unbound account and email_verified=false → refuse with
//     ErrOIDCEmailNotVerified;
//     c. unbound account and email_verified=true → bind and log in.
//  3. No account at all → provision a new one and bind it.
//
// LoginWithOIDCUserInfo implements interfaces.UserService. It completes a
// login from claims another trusted flow (the CAS JWT exchange) has already
// verified, reusing the OIDC account-binding policy unchanged.
func (s *userService) LoginWithOIDCUserInfo(
	ctx context.Context,
	info *types.OIDCUserInfo,
	provisioning types.TenantProvisioningMode,
) (*types.OIDCCallbackResponse, error) {
	return s.loginWithOIDCUserInfo(ctx, info, provisioning)
}

func (s *userService) loginWithOIDCUserInfo(
	ctx context.Context,
	userInfo *types.OIDCUserInfo,
	provisioning types.TenantProvisioningMode,
) (*types.OIDCCallbackResponse, error) {
	if userInfo == nil {
		return nil, errors.New("OIDC user info is required")
	}
	subject := strings.TrimSpace(userInfo.Subject)
	if subject == "" {
		return nil, ErrOIDCMissingSubject
	}
	issuer := strings.TrimSpace(userInfo.Issuer)
	if issuer == "" {
		issuer = extractClaimAsString(userInfo.Claims, "iss")
	}
	if issuer == "" {
		return nil, errors.New("OIDC issuer is not configured and was not returned by the provider")
	}
	email := strings.TrimSpace(userInfo.Email)
	if email == "" {
		return nil, errors.New("OIDC provider did not return email")
	}

	user, err := s.userRepo.GetUserByOIDCIdentity(ctx, issuer, subject)
	if err != nil && !isUserLookupNotFound(err) {
		return nil, fmt.Errorf("failed to query user by OIDC identity: %w", err)
	}
	isNewUser := false
	if isUserLookupNotFound(err) || user == nil {
		// No account is bound to this external identity yet.
		user, err = s.userRepo.GetUserByEmail(ctx, email)
		if err != nil && !isUserLookupNotFound(err) {
			return nil, fmt.Errorf("failed to query user by email: %w", err)
		}
		if isUserLookupNotFound(err) || user == nil {
			user, err = s.provisionOIDCUser(ctx, userInfo, provisioning)
			if err != nil {
				return nil, err
			}
			isNewUser = true
			if err := s.bindOIDCIdentity(ctx, user, issuer, subject); err != nil {
				return nil, err
			}
		} else {
			if user.OIDCIssuer != nil && strings.TrimSpace(*user.OIDCIssuer) != "" {
				// The address already belongs to a different external
				// identity. Never rebind: that would move the account.
				return nil, ErrOIDCIdentityConflict
			}
			if !userInfo.EmailVerified {
				return nil, ErrOIDCEmailNotVerified
			}
			if err := s.bindOIDCIdentity(ctx, user, issuer, subject); err != nil {
				return nil, err
			}
		}
	}

	if !user.IsActive {
		return &types.OIDCCallbackResponse{Success: false, Message: "Account is disabled"}, nil
	}

	// Resolve target tenant once so the JWT claim and the tenant we
	// return below stay in sync; see Login for the rationale.
	resolvedTenantID := s.resolveLoginTenantID(ctx, user)
	accessToken, refreshToken, err := s.generateTokensForTenant(ctx, user, resolvedTenantID)
	if err != nil {
		return nil, fmt.Errorf("failed to generate local tokens: %w", err)
	}

	// 拉取 tenant + memberships，让 OIDC 登录的返回结构与本地登录一致，
	// 前端无须为 OIDC 单独走一次 /auth/me 才能拿到角色。
	var tenant *types.Tenant
	if resolvedTenantID > 0 {
		if t, terr := s.tenantService.GetTenantByID(ctx, resolvedTenantID); terr == nil {
			tenant = t
		} else {
			logger.Warnf(ctx, "OIDC login: failed to load tenant %d for user %s: %v",
				resolvedTenantID, user.ID, terr)
		}
	}
	memberships := s.buildMembershipsForUser(ctx, user, tenant)

	return &types.OIDCCallbackResponse{
		Success:      true,
		Message:      "登录成功",
		User:         user,
		Tenant:       tenant,
		Memberships:  memberships,
		Token:        accessToken,
		RefreshToken: refreshToken,
		IsNewUser:    isNewUser,
	}, nil
}

// GetUserByID gets a user by ID
func (s *userService) GetUserByID(ctx context.Context, id string) (*types.User, error) {
	return s.userRepo.GetUserByID(ctx, id)
}

// GetUsersByIDs proxies to the repository batch fetch. Returns an empty
// map for an empty input; missing ids are absent from the result.
func (s *userService) GetUsersByIDs(ctx context.Context, ids []string) (map[string]*types.User, error) {
	return s.userRepo.GetUsersByIDs(ctx, ids)
}

// GetUserByEmail gets a user by email
func (s *userService) GetUserByEmail(ctx context.Context, email string) (*types.User, error) {
	return s.userRepo.GetUserByEmail(ctx, email)
}

// GetUserByUsername gets a user by username
func (s *userService) GetUserByUsername(ctx context.Context, username string) (*types.User, error) {
	return s.userRepo.GetUserByUsername(ctx, username)
}

// GetUserByTenantID gets the first user (owner) of a tenant
func (s *userService) GetUserByTenantID(ctx context.Context, tenantID uint64) (*types.User, error) {
	return s.userRepo.GetUserByTenantID(ctx, tenantID)
}

// UpdateUser updates user information
func (s *userService) UpdateUser(ctx context.Context, user *types.User) error {
	user.UpdatedAt = time.Now()
	return s.userRepo.UpdateUser(ctx, user)
}

// SetUserTenantID changes only the user's default workspace pointer.
func (s *userService) SetUserTenantID(ctx context.Context, userID string, tenantID uint64) error {
	return s.userRepo.UpdateUserTenantID(ctx, userID, tenantID)
}

// SetUserSystemAdmin changes only the platform-admin flag. Authorization lives
// at the SystemAdmin-gated handler.
func (s *userService) SetUserSystemAdmin(ctx context.Context, userID string, isSystemAdmin bool) error {
	return s.userRepo.UpdateUserSystemAdmin(ctx, userID, isSystemAdmin)
}

// Account-status errors share repository identity for errors.Is at the HTTP boundary.
var (
	ErrCannotDisableSelf      = apprepo.ErrCannotDisableSelf
	ErrCannotDisableLastAdmin = apprepo.ErrCannotDisableLastAdmin
	ErrUserNotFound           = apprepo.ErrUserNotFound
)

// SetUserActive changes status and revokes sessions atomically with the
// repository's self-disable and last-active-admin guards.
func (s *userService) SetUserActive(ctx context.Context, userID, actorID string, active bool) (*types.User, error) {
	return s.userRepo.SetUserActive(ctx, userID, actorID, active)
}

// ListAllUsers lists every platform user newest-first for the system-admin
// user-management UI, optionally filtered by username or email. It fetches
// limit+1 rows to derive has_more without a separate COUNT. Role gating is the
// handler's responsibility.
func (s *userService) ListAllUsers(
	ctx context.Context, query string, offset, limit int,
) ([]*types.User, bool, error) {
	rows, err := s.userRepo.ListUsers(ctx, strings.TrimSpace(query), offset, limit+1)
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	return rows, hasMore, nil
}

// ListSystemAdmins lists users with IsSystemAdmin=true. Thin pass-through
// to the repository; the handler enforces SystemAdmin gating, so the
// service does not duplicate the role check here.
func (s *userService) ListSystemAdmins(
	ctx context.Context, offset, limit int,
) ([]*types.User, int64, error) {
	return s.userRepo.ListSystemAdmins(ctx, offset, limit)
}

// RevokeSystemAdmin removes system-admin privileges through the
// repository's transactional guard so concurrent revokes cannot remove
// the final administrator.
func (s *userService) RevokeSystemAdmin(ctx context.Context, userID, actorID string) (*types.User, error) {
	return s.userRepo.RevokeSystemAdmin(ctx, userID, actorID)
}

// UpdateUserPreferences applies a partial update over the user's
// preferences blob. PATCH semantics: only keys present in `patch`
// (non-nil pointer fields) replace the existing value; everything else
// is preserved. This lets the front-end PUT only the preference that
// changed without having to read-modify-write the whole struct, and
// also makes the endpoint forward-compatible — older clients that
// don't know about newer keys won't accidentally erase them.
func (s *userService) UpdateUserPreferences(
	ctx context.Context,
	userID string,
	patch types.UserPreferences,
) (types.UserPreferences, error) {
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return types.UserPreferences{}, err
	}

	merged := user.Preferences
	if patch.BrowserSearchInstructions != nil {
		value := strings.TrimSpace(*patch.BrowserSearchInstructions)
		if utf8.RuneCountInString(value) > types.MaxBrowserSearchInstructionsLength {
			return types.UserPreferences{}, fmt.Errorf(
				"browser search instructions must not exceed %d characters",
				types.MaxBrowserSearchInstructionsLength,
			)
		}
		merged.BrowserSearchInstructions = nil
		if value != "" && value != types.DefaultBrowserSearchInstructions {
			merged.BrowserSearchInstructions = &value
		}
	}
	if patch.LastActiveTenantID != nil {
		// *0 = "forget my preference, fall back to home on next login";
		// any positive value = set/replace. We do not validate membership
		// here — invalid values get culled on the next login via
		// resolveLoginTenantID, keeping this endpoint cheap.
		if *patch.LastActiveTenantID == 0 {
			merged.LastActiveTenantID = nil
		} else {
			v := *patch.LastActiveTenantID
			merged.LastActiveTenantID = &v
		}
	}
	if patch.Gallery != nil {
		// Whole-object replace per key: the gallery sends its complete
		// current state (mode + full status map) on every change, so there
		// is no meaningful partial-merge within the block. Values are
		// clamped so a stray client cannot bloat the column or poison the
		// mode.
		g := merged.Gallery
		if g == nil {
			g = &types.GalleryUserPrefs{}
		}
		if patch.Gallery.Mode == types.GalleryModeAll || patch.Gallery.Mode == types.GalleryModeCustom {
			g.Mode = patch.Gallery.Mode
		}
		if patch.Gallery.Status != nil {
			status := make(map[string]string, len(patch.Gallery.Status))
			for id, v := range patch.Gallery.Status {
				if (v == types.GalleryStatusOn || v == types.GalleryStatusOff) &&
					len(id) <= 128 && len(status) < 200 {
					status[id] = v
				}
			}
			g.Status = status
		}
		merged.Gallery = g
	}

	user.Preferences = merged
	if err := s.userRepo.UpdateUserPreferencesOnly(ctx, userID, merged); err != nil {
		return types.UserPreferences{}, err
	}
	return merged, nil
}

// SandboxOwnerReleaser frees a deleted account's user machines.
type SandboxOwnerReleaser interface {
	ReleaseOwnerAssignments(ctx context.Context, ownerID string) error
	ReclaimOwner(ctx context.Context, ownerID string)
}

// WithSandboxReleaser wires user-machine release into DeleteUser.
func (s *userService) WithSandboxReleaser(r SandboxOwnerReleaser) { s.sandboxReleaser = r }

// DeleteUser deletes a user. When a releaser is wired onto the allocation
// repository, one transaction locks the user, retires every session, and
// soft-deletes the row. A repository without that method (in-memory doubles)
// still releases assignments, then deletes, then reclaims. Reclaim after the
// row is gone is best-effort.
func (s *userService) DeleteUser(ctx context.Context, id string) error {
	if s.sandboxReleaser != nil {
		if retiring, ok := s.userRepo.(interface {
			DeleteUserRetiringSessions(context.Context, string, time.Time) error
		}); ok {
			if err := retiring.DeleteUserRetiringSessions(ctx, id, time.Now()); err != nil {
				return fmt.Errorf("release user sandboxes: %w", err)
			}
			bg := context.WithoutCancel(ctx)
			go s.sandboxReleaser.ReclaimOwner(bg, id)
			return nil
		}
		if err := s.sandboxReleaser.ReleaseOwnerAssignments(ctx, id); err != nil {
			return fmt.Errorf("release user sandboxes: %w", err)
		}
	}
	if err := s.userRepo.DeleteUser(ctx, id); err != nil {
		return err
	}
	if s.sandboxReleaser != nil {
		bg := context.WithoutCancel(ctx)
		go s.sandboxReleaser.ReclaimOwner(bg, id)
	}
	return nil
}

// ChangePassword changes user password after verifying the current
// credential. The new password must satisfy ValidatePasswordPolicy so
// self-service rotation cannot introduce weaker passwords than
// registration / admin reset allow. On success every outstanding session
// is revoked so a stolen token cannot survive the rotation.
func (s *userService) ChangePassword(ctx context.Context, userID, oldPassword, newPassword string) error {
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}

	// Verify old password before policy checks so callers with a wrong
	// current credential get a clear failure instead of a policy error.
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(oldPassword)); err != nil {
		return ErrInvalidOldPassword
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(newPassword)); err == nil {
		return ErrSamePassword
	}

	if err := ValidatePasswordPolicy(newPassword, s.complexPasswordEnabled(ctx)); err != nil {
		return err
	}

	// Hash new password
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}

	user.PasswordHash = string(hashedPassword)
	user.UpdatedAt = time.Now()
	clearOidcOnly := user.Preferences.OidcOnlyLogin != nil && *user.Preferences.OidcOnlyLogin
	if clearOidcOnly {
		cleared := false
		user.Preferences.OidcOnlyLogin = &cleared
	}

	// Column-scoped write: a full-row save from this stale snapshot could
	// otherwise undo a concurrent admin flag/status change.
	if err := s.userRepo.UpdateUserPasswordHash(ctx, userID, user.PasswordHash); err != nil {
		return err
	}
	// Past this point the new password is live. Every outstanding session must
	// die even when a later write fails: the caller sees the error and may
	// retry, but a half-finished rotation that left old tokens valid would
	// undercut the reason this rotation revokes anything.
	if clearOidcOnly {
		if err := s.userRepo.UpdateUserPreferencesOnly(ctx, userID, user.Preferences); err != nil {
			// The credential rotation itself succeeded. Reporting this error
			// would tell the caller the password did not change, and their
			// retry with the old password would then be rejected. The stale
			// OIDC-only flag is a preference, not the credential.
			logger.Errorf(ctx,
				"password changed for user %s but the OIDC-only preference could not be cleared: %v",
				userID, err)
		}
	}

	// Invalidate every outstanding session so a stolen token cannot
	// survive a password rotation.
	return s.tokenRepo.RevokeTokensByUserID(ctx, userID)
}

// AdminResetPassword replaces a user's password without checking the previous
// credential. Authorization and the cannot-reset-self rule live at the system
// admin HTTP boundary; this service owns the security-critical persistence and
// session invalidation so no caller can accidentally update only one of them.
func (s *userService) AdminResetPassword(ctx context.Context, userID, newPassword string) error {
	if err := ValidatePasswordPolicy(newPassword, s.complexPasswordEnabled(ctx)); err != nil {
		return err
	}

	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}

	// One transaction: new hash + revoke every session + bump the session
	// generation. Splitting them leaves a half-state — a changed password
	// with live sessions, or revoked sessions with the old password still
	// active — and a rotation racing the revoke can only be caught by the
	// generation bump (row revocation alone can miss a concurrent insert).
	user.PasswordHash = string(hashedPassword)
	user.UpdatedAt = time.Now()
	return s.userRepo.ResetPasswordHashAndRevoke(ctx, userID, user.PasswordHash, user.UpdatedAt)
}

// AdminCreateUser provisions a new local user on behalf of a SystemAdmin.
//
// An absent password generates a random one, returned exactly once.
// Any provided password, must satisfy ValidatePasswordPolicy.
//
// Delegates to Register, so duplicate checks, tenant provisioning and Owner
// membership bootstrapping match public registration.
func (s *userService) AdminCreateUser(
	ctx context.Context,
	req *types.AdminCreateUserRequest,
	provisioning types.TenantProvisioningMode,
) (*types.User, string, error) {
	if req == nil || strings.TrimSpace(req.Username) == "" || strings.TrimSpace(req.Email) == "" {
		return nil, "", errors.New("username and email are required")
	}

	password := ""
	generated := false
	complexPasswordEnabled := s.complexPasswordEnabled(ctx)

	if req.Password == nil {
		randomPassword, err := generatePolicyCompliantPassword(complexPasswordEnabled)
		if err != nil {
			return nil, "", fmt.Errorf("failed to generate password: %w", err)
		}
		password = randomPassword
		generated = true
	} else {
		password = *req.Password
	}
	// Generation triggers only on an absent password. Any provided
	// value, empty or whitespace-only, is hashed byte-for-byte and must
	// satisfy the password policy.
	if err := ValidatePasswordPolicy(password, complexPasswordEnabled); err != nil {
		return nil, "", err
	}

	user, err := s.Register(ctx, &types.RegisterRequest{
		Username:             strings.TrimSpace(req.Username),
		Email:                strings.TrimSpace(req.Email),
		Password:             password,
		TenantProvisioning:   provisioning,
		EmailAlreadyVerified: true,
	})
	// WARN: idempotency is sequential only. Two concurrent creates of the
	// same identity can race past Register's check; the loser gets a 500,
	// and a retry resolves idempotently.
	if err != nil {
		// Register owns duplicate detection; on a duplicate we surface
		// the existing row so the caller can respond idempotently. The
		// sentinel names the colliding identity, so the lookup is
		// targeted at exactly that key.
		switch {
		case errors.Is(err, ErrUserEmailExists):
			return s.adminCreateUserOnDuplicate(
				ctx, req, err,
				func(ctx context.Context) (*types.User, error) {
					return s.userRepo.GetUserByEmail(ctx, strings.TrimSpace(req.Email))
				},
			)
		case errors.Is(err, ErrUserUsernameExists):
			return s.adminCreateUserOnDuplicate(
				ctx, req, err,
				func(ctx context.Context) (*types.User, error) {
					return s.userRepo.GetUserByUsername(ctx, strings.TrimSpace(req.Username))
				},
			)
		}
		return nil, "", err
	}
	if generated {
		return user, password, nil
	}
	return user, "", nil
}

func (s *userService) adminCreateUserOnDuplicate(
	ctx context.Context,
	req *types.AdminCreateUserRequest,
	dupErr error,
	lookup func(context.Context) (*types.User, error),
) (*types.User, string, error) {
	existing, lookupErr := lookup(ctx)
	if lookupErr != nil || existing == nil {
		return nil, "", dupErr
	}
	if adminCreateIdentityMatches(existing, req.Username, req.Email) {
		return existing, "", dupErr
	}
	return nil, "", ErrUserIdentityConflict
}

// adminCreateIdentityMatches reports whether an existing row is the exact
// identity an admin create is idempotently retrying (both email and username).
func adminCreateIdentityMatches(existing *types.User, username, email string) bool {
	if existing == nil {
		return false
	}
	return existing.Username == strings.TrimSpace(username) &&
		existing.Email == strings.TrimSpace(email)
}

// ValidatePassword validates user password
func (s *userService) ValidatePassword(ctx context.Context, userID string, password string) error {
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}

	return bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password))
}

// crossTenantAccessEnabled reports whether this deployment allows users with
// CanAccessAllTenants to act in workspaces they are not a member of. The
// attribute alone is not an authorization: operators flip this switch to
// revoke every cross-tenant capability without editing user rows, so every
// path that would honour the attribute must also consult it.
func (s *userService) crossTenantAccessEnabled() bool {
	return s.config != nil && s.config.Tenant != nil && s.config.Tenant.EnableCrossTenantAccess
}

// GenerateTokens generates access and refresh tokens for user. The
// access token's tenant_id claim defaults to user.TenantID (home), but
// if the user has persisted a still-valid "last active tenant"
// preference we honour it instead — so login (and the refresh-token
// rotation path that also calls into here) lands the user back where
// they left off across devices. SwitchTenant remains the explicit tool
// for switching to an arbitrary membership.
func (s *userService) GenerateTokens(
	ctx context.Context,
	user *types.User,
) (accessToken, refreshToken string, err error) {
	return s.generateTokensForTenant(ctx, user, s.resolveLoginTenantID(ctx, user))
}

// resolveLoginTenantID picks the tenant whose ID should be encoded in a
// freshly minted access token. The contract:
//
//  1. If the user has no LastActiveTenantID preference set (or it points
//     at home), return home — the historical behaviour. A tenantless user
//     with an active membership adopts their earliest membership instead;
//     this repairs partial invitation/admin-assignment flows.
//  2. Otherwise validate the preference: the tenant must still exist and
//     the user must still have an active membership (or be a cross-tenant
//     superuser). Validation failure logs a warning, best-effort clears
//     the stale preference (so we don't waste a DB round-trip on every
//     subsequent login), and falls back to home.
//
// This is intentionally a private method on userService so it can reach
// memberService / tenantService / userRepo. Errors from the validation
// path never fail login; the worst case is the user lands in home.
func (s *userService) resolveLoginTenantID(ctx context.Context, user *types.User) uint64 {
	if user == nil {
		return 0
	}
	pref := user.Preferences.LastActiveTenantID
	if pref == nil || *pref == 0 || *pref == user.TenantID {
		return s.homeOrFirstMembershipTenant(ctx, user)
	}
	preferred := *pref

	// Tenant must still exist.
	if s.tenantService != nil {
		if _, err := s.tenantService.GetTenantByID(ctx, preferred); err != nil {
			logger.Warnf(ctx,
				"resolveLoginTenantID: preferred tenant %d not loadable for user %s, "+
					"clearing preference and falling back to home: %v",
				preferred, user.ID, err)
			s.clearLastActiveTenantPreference(ctx, user)
			return s.homeOrFirstMembershipTenant(ctx, user)
		}
	}

	// Membership (or cross-tenant superuser) must still be valid. Mirrors
	// the gate in SwitchTenant so the two entry points stay consistent. The
	// superuser bypass additionally requires the deployment switch: with
	// EnableCrossTenantAccess off, a lingering CanAccessAllTenants=true must
	// not mint a token for a workspace the user left.
	if !user.CanAccessAllTenants || !s.crossTenantAccessEnabled() {
		if s.memberService == nil {
			logger.Warnf(ctx,
				"resolveLoginTenantID: member service unavailable; falling back to home for user %s",
				user.ID)
			return user.TenantID
		}
		member, err := s.memberService.GetMembership(ctx, user.ID, preferred)
		if err != nil || member == nil || member.Status != types.TenantMemberStatusActive {
			logger.Warnf(ctx,
				"resolveLoginTenantID: user %s no longer has active membership in tenant %d, "+
					"clearing preference and falling back to home (err=%v)",
				user.ID, preferred, err)
			s.clearLastActiveTenantPreference(ctx, user)
			return s.homeOrFirstMembershipTenant(ctx, user)
		}
	}

	return preferred
}

// homeOrFirstMembershipTenant returns the user's home tenant, or — for a
// tenantless identity (TenantID == 0) — the earliest active membership.
// Shared by the happy path and the stale-preference fallbacks so a
// tenantless session with a valid membership never gets a zero-tenant
// token when a usable tenant is available (repairs partial
// invitation/admin-assignment flows). resolveFirstMembershipTenant
// best-effort persists the resolved tenant as the new home.
//
// When users.tenant_id is non-zero we still verify an active membership
// still exists (mirroring resolveLoginTenantID's check on
// LastActiveTenantID). A dangling home pointer is common after
// RemoveMember: the membership row is soft-deleted but users.tenant_id
// was historically left untouched, which made the removed workspace
// reappear via synthFallbackMembership (#2586). Superusers that can
// access every tenant skip the membership gate.
func (s *userService) homeOrFirstMembershipTenant(ctx context.Context, user *types.User) uint64 {
	if user == nil {
		return 0
	}
	if user.TenantID == 0 {
		return s.resolveFirstMembershipTenant(ctx, user)
	}
	// The superuser attribute only skips the home-membership gate when the
	// deployment enables cross-tenant access; a closed switch must not keep
	// landing a removed member in a workspace they no longer belong to.
	if (s.crossTenantAccessEnabled() && user.CanAccessAllTenants) || s.memberService == nil {
		return user.TenantID
	}
	member, err := s.memberService.GetMembership(ctx, user.ID, user.TenantID)
	if err == nil && member != nil && member.Status == types.TenantMemberStatusActive {
		return user.TenantID
	}
	logger.Warnf(ctx,
		"homeOrFirstMembershipTenant: user %s home tenant %d has no active membership, "+
			"clearing stale home and re-resolving (err=%v)",
		user.ID, user.TenantID, err)
	s.clearStaleHomeTenant(ctx, user)
	return s.resolveFirstMembershipTenant(ctx, user)
}

// clearStaleHomeTenant best-effort zeroes users.tenant_id (and a
// LastActiveTenantID that pointed at the same workspace) after the home
// membership is observed to be gone. Failures are logged but never
// fail login: the in-memory user is already corrected for this request.
func (s *userService) clearStaleHomeTenant(ctx context.Context, user *types.User) {
	if user == nil {
		return
	}
	staleHome := user.TenantID
	user.TenantID = 0
	if user.Preferences.LastActiveTenantID != nil && *user.Preferences.LastActiveTenantID == staleHome {
		user.Preferences.LastActiveTenantID = nil
	}
	if s.userRepo == nil {
		return
	}
	if err := s.userRepo.UpdateUserTenantID(ctx, user.ID, 0); err != nil {
		logger.Warnf(ctx,
			"clearStaleHomeTenant: failed to persist cleared home for user %s (was tenant %d): %v",
			user.ID, staleHome, err)
	}
	if err := s.userRepo.UpdateUserPreferencesOnly(ctx, user.ID, user.Preferences); err != nil {
		logger.Warnf(ctx,
			"clearStaleHomeTenant: failed to persist cleared preference for user %s: %v",
			user.ID, err)
	}
}

// resolveFirstMembershipTenant makes a tenantless identity usable when an
// active membership already exists (for example, an invitation was accepted
// but persisting the default tenant failed). ListByUser is stably ordered by
// join time, so the earliest valid membership is deterministic. Persisting it
// as home is best-effort: even if the repair write fails, the freshly issued
// token can still be scoped to the membership and the next login retries.
func (s *userService) resolveFirstMembershipTenant(ctx context.Context, user *types.User) uint64 {
	if user == nil || s.memberService == nil {
		return 0
	}
	members, err := s.memberService.ListByUser(ctx, user.ID)
	if err != nil {
		logger.Warnf(ctx, "resolveLoginTenantID: failed to list memberships for tenantless user %s: %v", user.ID, err)
		return 0
	}
	for _, member := range members {
		if member == nil || member.TenantID == 0 || member.Status != types.TenantMemberStatusActive {
			continue
		}
		if s.tenantService != nil {
			if _, err := s.tenantService.GetTenantByID(ctx, member.TenantID); err != nil {
				logger.Warnf(ctx, "resolveLoginTenantID: tenant %d for tenantless user %s is unavailable: %v",
					member.TenantID, user.ID, err)
				continue
			}
		}

		user.TenantID = member.TenantID
		if s.userRepo != nil {
			if err := s.userRepo.UpdateUserTenantID(ctx, user.ID, member.TenantID); err != nil {
				logger.Warnf(ctx, "resolveLoginTenantID: failed to persist tenant %d for tenantless user %s: %v",
					member.TenantID, user.ID, err)
				user.TenantID = 0
			}
		}
		return member.TenantID
	}
	return 0
}

// clearLastActiveTenantPreference is the best-effort cleanup half of
// resolveLoginTenantID. Failures here are logged but never propagated:
// the in-memory user already has the preference cleared for this login,
// and the next login will re-attempt the cleanup.
func (s *userService) clearLastActiveTenantPreference(ctx context.Context, user *types.User) {
	if user == nil {
		return
	}
	user.Preferences.LastActiveTenantID = nil
	if err := s.userRepo.UpdateUserPreferencesOnly(ctx, user.ID, user.Preferences); err != nil {
		logger.Warnf(ctx,
			"clearLastActiveTenantPreference: failed to persist cleared preference for user %s: %v",
			user.ID, err)
	}
}

// newTokenID returns the JWT `jti` for one minted token: 16 random bytes as
// hex. iat/exp only have second granularity, so two logins (or a login and a
// refresh rotation) in the same second would otherwise produce byte-identical
// tokens — colliding in the token table and undermining replay detection.
func newTokenID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// generateTokensForTenant is the shared implementation behind
// GenerateTokens and SwitchTenant. It encodes activeTenantID into the
// access token's tenant_id claim so the auth middleware scopes future
// requests there.
func (s *userService) generateTokensForTenant(
	ctx context.Context,
	user *types.User,
	activeTenantID uint64,
) (accessToken, refreshToken string, err error) {
	if user == nil {
		return "", "", errors.New("user is required")
	}
	// A disabled account must never be minted a fresh pair, from any path.
	// Disable bumps the generation in the same transaction, so a pair minted
	// while disabled would carry the post-bump generation few seconds later —
	// and re-enabling the account does not bump again, so that pair would
	// become valid the moment the account comes back. Login and refresh check
	// IsActive before calling here; the OIDC hand-off takeover path and any
	// future caller get the same gate at the single mint point.
	if !user.IsActive {
		return "", "", errors.New("account is disabled")
	}
	// Session takeover: the client is signing in over a logout whose outcome
	// it never observed, so that logout request may still be in flight. Move
	// the generation on before minting: the old logout presents a token of
	// the previous generation and its fenced teardown (Logout uses
	// RevokeTokensByUserIDIfGeneration) becomes a no-op once the generation
	// has advanced, while this pair below carries the new one. The caller's
	// user value is refreshed in place so post-mint checks in Login see the
	// generation the pair actually carries.
	if types.SessionTakeoverFromContext(ctx) {
		generation, terr := s.takeoverBumpGeneration(ctx, user.ID)
		if terr != nil {
			return "", "", terr
		}
		user.SessionsGeneration = generation
	}
	// Capture the generation this pair is minted under once, so the
	// fail-closed re-read below compares against the value actually stamped
	// into the claims and rows even if the caller's user value is mutated
	// concurrently (tests mutate the shared pointer; production code re-reads).
	mintedGeneration := user.SessionsGeneration
	accessJTI, err := newTokenID()
	if err != nil {
		return "", "", fmt.Errorf("generate access token id: %w", err)
	}
	// Generate access token (expires in 24 hours)
	accessClaims := jwt.MapClaims{
		"user_id":    user.ID,
		"email":      user.Email,
		"tenant_id":  activeTenantID,
		"exp":        time.Now().Add(24 * time.Hour).Unix(),
		"iat":        time.Now().Unix(),
		"jti":        accessJTI,
		"type":       "access",
		"generation": mintedGeneration,
	}

	accessTokenObj := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims)
	accessToken, err = accessTokenObj.SignedString([]byte(getJwtSecret()))
	if err != nil {
		return "", "", err
	}

	refreshJTI, err := newTokenID()
	if err != nil {
		return "", "", fmt.Errorf("generate refresh token id: %w", err)
	}
	// Generate refresh token (expires in 7 days)
	refreshClaims := jwt.MapClaims{
		"user_id":    user.ID,
		"exp":        time.Now().Add(7 * 24 * time.Hour).Unix(),
		"iat":        time.Now().Unix(),
		"jti":        refreshJTI,
		"type":       "refresh",
		"generation": mintedGeneration,
	}

	refreshTokenObj := jwt.NewWithClaims(jwt.SigningMethodHS256, refreshClaims)
	refreshToken, err = refreshTokenObj.SignedString([]byte(getJwtSecret()))
	if err != nil {
		return "", "", err
	}

	// Store tokens in database
	accessTokenRecord := &types.AuthToken{
		ID:         uuid.New().String(),
		UserID:     user.ID,
		Token:      accessToken,
		TokenType:  "access_token",
		ExpiresAt:  time.Now().Add(24 * time.Hour),
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
		Generation: mintedGeneration,
	}

	refreshTokenRecord := &types.AuthToken{
		ID:         uuid.New().String(),
		UserID:     user.ID,
		Token:      refreshToken,
		TokenType:  "refresh_token",
		ExpiresAt:  time.Now().Add(7 * 24 * time.Hour),
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
		Generation: mintedGeneration,
	}

	// Persist before returning the pair: a signed token the database has no row
	// for is rejected by ValidateToken / RefreshToken on the very next request,
	// so swallowing a write error turns a transient database failure into a
	// login that looks successful and then loses the session immediately.
	if err := s.tokenRepo.CreateToken(ctx, accessTokenRecord); err != nil {
		return "", "", fmt.Errorf("persist access token: %w", err)
	}
	if err := s.tokenRepo.CreateToken(ctx, refreshTokenRecord); err != nil {
		return "", "", fmt.Errorf("persist refresh token: %w", err)
	}

	// Fail-closed generation re-read: a bulk revoke (password reset, account
	// disable, logout) that committed between the caller's user snapshot and
	// these inserts leaves the pair stamped with the pre-bump generation,
	// which validation rejects on first use — but only the login caller used
	// to check. Every mint path (password login, OIDC, CAS, invite
	// registration, switch-tenant, auto-setup, refresh rotation) funnels
	// through here, so the check lives here: on a changed or unreadable
	// generation the freshly minted pair is torn down and the mint fails.
	// A disabled account is checked too: disable bumps the generation, so a
	// disable that landed before this read is already caught by the
	// generation comparison, and the IsActive check covers any path that
	// changed status without a bump.
	refreshed, gerr := s.userRepo.GetUserByID(ctx, user.ID)
	if gerr != nil || refreshed == nil || refreshed.SessionsGeneration != mintedGeneration || !refreshed.IsActive {
		s.revokeMintedPair(ctx, accessToken, refreshToken)
		logger.Warnf(ctx,
			"session generation changed or unreadable during token mint for user %s; minted session revoked (%v)",
			user.ID, gerr)
		if gerr != nil {
			return "", "", fmt.Errorf("session generation re-read: %w", gerr)
		}
		return "", "", errors.New("sessions were invalidated during token mint")
	}

	return accessToken, refreshToken, nil
}

// SwitchTenant verifies that user has an active membership in
// targetTenantID and issues a new token pair scoped to that tenant.
// The previous refresh token (if provided) is revoked so the old session
// can no longer roll forward into the source tenant.
//
// On success the target is also recorded as the user's last-active-
// tenant preference. Refresh tokens do not carry tenant_id, so
// RefreshToken / the next login re-resolve from this preference;
// a successful switch therefore has to persist it before minting
// tokens. A write failure aborts the switch so we never return a
// token pair whose later refresh would bounce to a different workspace.
//
// Returns ErrMembershipNotFound when the user is not a member of the
// target tenant. Cross-tenant superuser access (CanAccessAllTenants)
// is allowed without a membership row, mirroring the auth middleware's
// resolveTenantRole behaviour.
func (s *userService) SwitchTenant(
	ctx context.Context,
	user *types.User,
	targetTenantID uint64,
	currentRefreshToken string,
) (*types.LoginResponse, error) {
	if user == nil {
		return nil, errors.New("user is required")
	}
	if targetTenantID == 0 {
		return nil, errors.New("target workspace ID is required")
	}

	// Verify membership unless the caller is a cross-tenant superuser
	// switching outside their home tenant, and the deployment enables
	// cross-workspace access. The attribute without the switch is not an
	// authorization: a closed switch must reject a switch into a workspace
	// the user has no active membership in.
	if !user.CanAccessAllTenants || !s.crossTenantAccessEnabled() || targetTenantID == user.TenantID {
		if s.memberService == nil {
			return nil, errors.New("workspace membership service unavailable")
		}
		member, err := s.memberService.GetMembership(ctx, user.ID, targetTenantID)
		if err != nil {
			return nil, fmt.Errorf("lookup membership: %w", err)
		}
		if member == nil || member.Status != types.TenantMemberStatusActive {
			return nil, ErrMembershipNotFound
		}
	}

	tenant, err := s.tenantService.GetTenantByID(ctx, targetTenantID)
	if err != nil {
		return nil, fmt.Errorf("load target workspace: %w", err)
	}

	// Persist before minting tokens so a 200 response is also a
	// durable landing-preference update. RefreshToken re-reads this
	// field; writing after issue would leave a window where access
	// is scoped to targetTenantID but refresh falls back to home.
	if err := s.recordLastActiveTenant(ctx, user, targetTenantID); err != nil {
		return nil, fmt.Errorf("record last-active-tenant preference: %w", err)
	}

	accessToken, refreshToken, err := s.generateTokensForTenant(ctx, user, targetTenantID)
	if err != nil {
		return nil, fmt.Errorf("generate tokens: %w", err)
	}

	// Best-effort revoke of the previous refresh token. Failure is
	// logged but not fatal — the new tokens are already issued and the
	// old refresh token will expire naturally.
	if strings.TrimSpace(currentRefreshToken) != "" {
		if err := s.RevokeToken(ctx, currentRefreshToken); err != nil {
			logger.Warnf(ctx, "Failed to revoke previous refresh token during tenant switch: %v", err)
		}
	}

	memberships := s.buildMembershipsForUser(ctx, user, tenant)

	return &types.LoginResponse{
		Success:      true,
		Message:      "Workspace switched",
		User:         user,
		ActiveTenant: tenant,
		Memberships:  memberships,
		Token:        accessToken,
		RefreshToken: refreshToken,
	}, nil
}

// recordLastActiveTenant records tenantID as the user's last-active-
// tenant preference so fresh logins and refresh-token rotations land
// in the last activated workspace. Switching home writes the home ID
// rather than clearing; resolveLoginTenantID treats *home the same as
// nil today. (The SPA still sends 0 when switching home — landing is
// equivalent unless home tenant_id is later rewritten while the old
// home membership remains.) Errors are returned to the caller.
func (s *userService) recordLastActiveTenant(ctx context.Context, user *types.User, tenantID uint64) error {
	if user == nil || tenantID == 0 {
		return nil
	}
	patch := types.UserPreferences{LastActiveTenantID: &tenantID}
	merged, err := s.UpdateUserPreferences(ctx, user.ID, patch)
	if err != nil {
		return err
	}
	// Reflect the persisted preferences in the switch response.
	user.Preferences = merged
	return nil
}

// ValidateToken validates an access token. The second return value is
// the JWT's `tenant_id` claim — i.e. the tenant the token was minted
// for, which may differ from user.TenantID after a /auth/switch-tenant
// call. Tokens minted before tenant-level RBAC don't carry the claim;
// in that case we fall back to user.TenantID for backward compatibility.
func (s *userService) ValidateToken(ctx context.Context, tokenString string) (*types.User, uint64, error) {
	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(getJwtSecret()), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())

	if err != nil || !token.Valid {
		return nil, 0, rejectedSession(errors.New("invalid token"))
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return nil, 0, rejectedSession(errors.New("invalid token claims"))
	}

	userID, ok := claims["user_id"].(string)
	if !ok {
		return nil, 0, rejectedSession(errors.New("invalid user ID in token"))
	}

	if isRefreshTokenClaims(claims) {
		return nil, 0, rejectedSession(errors.New("refresh token cannot be used as access token"))
	}
	if isSandboxTerminalTicketClaims(claims) {
		return nil, 0, rejectedSession(errors.New("terminal ticket cannot be used as access token"))
	}

	// Check if token is revoked. A failed lookup is an infrastructure error and
	// is reported as such: collapsing it into "token is revoked" claims a
	// revocation that never happened and sends operators down the wrong path.
	// A missing row, on the other hand, is a definitive rejection — the row was
	// deleted or never persisted, so the session cannot be live.
	tokenRecord, err := s.tokenRepo.GetTokenByValue(ctx, tokenString)
	if err != nil {
		if errors.Is(err, apprepo.ErrTokenNotFound) {
			// Keep the sentinel and the lookup context reachable through
			// Unwrap while still classifying the session as definitively
			// rejected; logs must keep saying "look up token".
			return nil, 0, rejectedSession(fmt.Errorf("look up token: %w", err))
		}
		return nil, 0, fmt.Errorf("look up token: %w", err)
	}
	if tokenRecord == nil || tokenRecord.IsRevoked {
		return nil, 0, rejectedSession(errors.New("token is revoked"))
	}
	if tokenRecord.TokenType == "refresh_token" {
		return nil, 0, rejectedSession(errors.New("refresh token cannot be used as access token"))
	}

	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, apprepo.ErrUserNotFound) {
			// Preserve the sentinel and the original message for callers
			// while classifying the session as definitively rejected.
			return nil, 0, rejectedSession(err)
		}
		return nil, 0, err
	}
	if user == nil {
		return nil, 0, rejectedSession(errors.New("user not found"))
	}

	// Defence in depth: a token minted before the account was disabled must
	// stop working even if revocation missed it. Login also rejects disabled
	// accounts, but long-lived access tokens are checked here per request.
	if !user.IsActive {
		return nil, 0, rejectedSession(errors.New("account is disabled"))
	}
	// Credential generation: any token issued before a bulk revocation
	// (password reset, disable, logout) is invalid even if the revoke
	// statement's snapshot missed its row — e.g. a rotation that inserted
	// its pair after the revoke UPDATE ran.
	if tokenRecord.Generation < user.SessionsGeneration {
		return nil, 0, rejectedSession(errors.New("token is revoked"))
	}

	// Extract active tenant from the JWT. Anything missing or unparseable
	// falls back to the user's home tenant so old tokens (and tokens issued
	// by code paths that don't yet set the claim) keep working.
	activeTenantID := tenantIDFromClaims(claims, user.TenantID)

	return user, activeTenantID, nil
}

func redactAuthToken(token *types.AuthToken) *types.AuthToken {
	if token == nil {
		return nil
	}
	cp := *token
	cp.Token = ""
	return &cp
}

// GetAccessTokenByValue looks up the stored token row for a JWT string.
// The JWT itself is stripped so callers cannot log or re-play it.
func (s *userService) GetAccessTokenByValue(ctx context.Context, tokenString string) (*types.AuthToken, error) {
	tokenString = strings.TrimSpace(tokenString)
	if tokenString == "" {
		return nil, apprepo.ErrTokenNotFound
	}
	token, err := s.tokenRepo.GetTokenByValue(ctx, tokenString)
	if err != nil {
		return nil, err
	}
	return redactAuthToken(token), nil
}

// GetAccessTokenByID looks up a stored token row by primary key.
func (s *userService) GetAccessTokenByID(ctx context.Context, id string) (*types.AuthToken, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, apprepo.ErrTokenNotFound
	}
	token, err := s.tokenRepo.GetTokenByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return redactAuthToken(token), nil
}

func isRefreshTokenClaims(claims jwt.MapClaims) bool {
	tokenType, ok := claims["type"].(string)
	return ok && tokenType == "refresh"
}

func isSandboxTerminalTicketClaims(claims jwt.MapClaims) bool {
	tokenType, ok := claims["type"].(string)
	return ok && tokenType == sandboxTerminalTicketType
}

// ErrInvalidAuthToken marks a presented session token that cannot be parsed
// as one of ours at all (bad signature, missing expiry, missing user id).
// Logout callers treat it as "nothing to revoke" rather than a revocation
// failure: there is no session a garbage token could stand for.
var ErrInvalidAuthToken = errors.New("invalid token")

// ErrSessionRejected marks a ValidateToken failure that definitively rejects
// the presented session — malformed token, revoked row, stale generation,
// disabled account, deleted user — as opposed to an infrastructure failure
// where the session may still be live. Handlers that must choose between
// "tell the client to sign in again" (401) and "try again shortly" (503)
// classify with errors.Is(err, ErrSessionRejected).
var ErrSessionRejected = errors.New("session rejected")

// sessionRejectedError marks a definitive session rejection as
// ErrSessionRejected while keeping the original message byte-identical for
// existing logs and callers.
type sessionRejectedError struct{ err error }

func (e *sessionRejectedError) Error() string        { return e.err.Error() }
func (e *sessionRejectedError) Unwrap() error        { return e.err }
func (e *sessionRejectedError) Is(target error) bool { return target == ErrSessionRejected }

func rejectedSession(err error) error {
	if err == nil {
		return nil
	}
	return &sessionRejectedError{err: err}
}

func userIDFromSignedToken(tokenString string) (string, error) {
	userID, _, _, err := userIDAndGenerationFromSignedToken(tokenString)
	return userID, err
}

// userIDAndGenerationFromSignedToken extracts the user id plus the session
// generation the token was minted under. The bool reports whether the
// generation claim was present. Tokens minted before the generation claim
// existed carry no claim and report 0 with hasClaim=false; callers fence on
// the persisted token row's generation instead (see service Logout), so a
// legacy-claim token is never mistaken for one minted at generation 0.
func userIDAndGenerationFromSignedToken(tokenString string) (string, int64, bool, error) {
	token, err := jwt.Parse(tokenString, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(getJwtSecret()), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithoutClaimsValidation())
	if err != nil || token == nil || !token.Valid {
		return "", 0, false, ErrInvalidAuthToken
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return "", 0, false, fmt.Errorf("%w: invalid token claims", ErrInvalidAuthToken)
	}
	// Claims validation is intentionally disabled so logout still works
	// after the access token expired, but a token with no exp claim at
	// all is never acceptable: it would be replayable forever.
	if _, ok := claims["exp"]; !ok {
		return "", 0, false, ErrInvalidAuthToken
	}

	userID, ok := claims["user_id"].(string)
	if !ok || strings.TrimSpace(userID) == "" {
		return "", 0, false, fmt.Errorf("%w: invalid user ID in token", ErrInvalidAuthToken)
	}
	generation := int64(0)
	hasClaim := false
	if g, ok := claims["generation"].(float64); ok && g >= 0 {
		generation = int64(g)
		hasClaim = true
	}
	return userID, generation, hasClaim, nil
}

// tenantIDFromClaims pulls the active tenant ID out of a parsed JWT
// claim map. Returns fallback when the claim is missing or has an
// unrecognised type. Extracted as a free function so it can be unit
// tested without standing up the full userService dependency graph.
//
// JSON numbers come back as float64 from jwt.MapClaims; the int64 /
// uint64 branches cover legacy code paths and tests that build claims
// directly. Negative values are treated as missing.
func tenantIDFromClaims(claims jwt.MapClaims, fallback uint64) uint64 {
	raw, ok := claims["tenant_id"]
	if !ok {
		return fallback
	}
	switch v := raw.(type) {
	case float64:
		if v > 0 {
			return uint64(v)
		}
	case int64:
		if v > 0 {
			return uint64(v)
		}
	case uint64:
		if v > 0 {
			return v
		}
	}
	return fallback
}

// RefreshToken refreshes access token using refresh token
func (s *userService) RefreshToken(
	ctx context.Context,
	refreshTokenString string,
) (accessToken, newRefreshToken string, err error) {
	token, err := jwt.Parse(refreshTokenString, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return []byte(getJwtSecret()), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())

	if err != nil || !token.Valid {
		return "", "", errors.New("invalid refresh token")
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return "", "", errors.New("invalid token claims")
	}

	tokenType, ok := claims["type"].(string)
	if !ok || tokenType != "refresh" {
		return "", "", errors.New("not a refresh token")
	}

	userID, ok := claims["user_id"].(string)
	if !ok {
		return "", "", errors.New("invalid user ID in token")
	}

	// Check if token is revoked. See ValidateToken: a lookup failure must not be
	// reported as a revocation.
	tokenRecord, err := s.tokenRepo.GetTokenByValue(ctx, refreshTokenString)
	if err != nil {
		return "", "", fmt.Errorf("look up refresh token: %w", err)
	}
	if tokenRecord == nil || tokenRecord.IsRevoked {
		// A revoked token presented again is usually the replay signal, but
		// a bulk revocation (password reset, disable, logout) revokes every
		// row of the account and is not replay evidence. Distinguish by
		// generation: a token older than the user's current generation was
		// swept by that bulk revoke, and tearing down again would also kill
		// sessions established legitimately after it. Only a same-generation
		// recurrence is treated as replay. The pre-check is an optimization
		// only; when the generation cannot be read the teardown still runs,
		// and its conditional update re-checks the generation atomically, so
		// a transient read failure cannot keep a replayed token alive.
		if tokenRecord != nil {
			stale, gone := s.refreshTokenPredatesGeneration(ctx, userID, tokenRecord.Generation)
			if stale || gone {
				return "", "", errors.New("refresh token is revoked")
			}
			s.markRefreshTokenReuse(ctx, refreshTokenString, userID)
			s.revokeAllSessionsForReuse(ctx, userID, tokenRecord.Generation)
		}
		return "", "", errors.New("refresh token is revoked")
	}
	if tokenRecord.TokenType != "refresh_token" {
		return "", "", errors.New("not a refresh token")
	}

	// Get user
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return "", "", err
	}
	// A refresh token minted before the account was disabled must not
	// roll the session forward. Disable revokes tokens too, but that
	// write can lag or fail; this is the authoritative check.
	if user == nil || !user.IsActive {
		return "", "", errors.New("account is disabled")
	}
	// Credential generation: a bulk revoke (password reset, disable,
	// logout) that ran after this token was minted invalidates it even if
	// the revoke statement's snapshot missed its row.
	if tokenRecord.Generation < user.SessionsGeneration {
		return "", "", errors.New("refresh token is revoked")
	}
	issuedGeneration := user.SessionsGeneration

	// Revoke the old refresh token with a conditional update: exactly one
	// concurrent rotation can flip is_revoked from false to true. If our
	// update matched nothing, another request already consumed this
	// token — treat it as replay and tear down every session for the user.
	rotated, err := s.tokenRepo.RevokeTokenIfActive(ctx, refreshTokenString)
	if err != nil {
		return "", "", fmt.Errorf("revoke refresh token: %w", err)
	}
	if !rotated {
		// The token was active when read, so a zero-row CAS means another
		// request consumed it — or a bulk revoke swept it after our read.
		// The conditional teardown tells the two apart: it writes only while
		// the generation is still the one this token belongs to. A bulk
		// revoke that committed in between advanced the generation and
		// already invalidated the leaked family; the sessions it left are
		// legitimate and survive.
		s.markRefreshTokenReuse(ctx, refreshTokenString, userID)
		s.revokeAllSessionsForReuse(ctx, userID, issuedGeneration)
		logger.Warnf(ctx, "Refresh token reuse detected for user %s; all sessions revoked", userID)
		return "", "", errors.New("refresh token reuse detected")
	}

	// Generate new tokens
	accessToken, newRefreshToken, err = s.GenerateTokens(ctx, user)
	if err != nil {
		return "", "", err
	}
	// Close the mint/revoke race: a concurrent replay marks the token before
	// its bulk revoke, and that revoke may have run before these rows existed.
	// Re-reading the mark after the inserts makes either order tear the new
	// session down.
	marked, markErr := s.tokenRepo.RefreshTokenReuseMarked(ctx, refreshTokenString)
	if markErr != nil {
		// The replay state is unknown: fail closed on this pair and tear the
		// account down only if it is still in this rotation's generation.
		s.revokeMintedPair(ctx, accessToken, newRefreshToken)
		s.revokeAllSessionsForReuse(ctx, userID, issuedGeneration)
		return "", "", fmt.Errorf("check refresh token reuse: %w", markErr)
	}
	if marked {
		// The rotation that detected the replay already tore the account
		// down; this pair may have been inserted after that revoke's
		// snapshot, so it must not survive. Tear the account down again only
		// while the generation still matches — a bulk revoke that moved it
		// on has already invalidated this pair, and its newer sessions are
		// legitimate.
		s.revokeMintedPair(ctx, accessToken, newRefreshToken)
		s.revokeAllSessionsForReuse(ctx, userID, issuedGeneration)
		logger.Warnf(ctx, "Refresh token reuse detected for user %s during rotation; minted session revoked", userID)
		return "", "", errors.New("refresh token reuse detected")
	}
	// Close the generation race the same way: a bulk revoke that ran while
	// this rotation was minting bumps the generation. The pair just minted
	// carries the pre-bump generation, so validation would reject it; catch
	// it here so the caller gets an error instead of a dead pair. Only the
	// pair minted by THIS call is revoked — sessions established after the
	// bulk revocation are legitimate and must survive.
	currentUser, genErr := s.userRepo.GetUserByID(ctx, userID)
	if genErr != nil {
		s.revokeMintedPair(ctx, accessToken, newRefreshToken)
		return "", "", fmt.Errorf("check session generation: %w", genErr)
	}
	if currentUser == nil || currentUser.SessionsGeneration != issuedGeneration {
		s.revokeMintedPair(ctx, accessToken, newRefreshToken)
		logger.Warnf(ctx, "session generation changed for user %s during rotation; minted session revoked", userID)
		return "", "", errors.New("sessions were invalidated during refresh")
	}
	return accessToken, newRefreshToken, nil
}

// refreshTokenPredatesGeneration reports whether the token was minted
// before the user's current session generation, i.e. it was swept by a
// bulk revoke rather than replayed within the live generation. A failed
// generation read reports false: the conditional teardown that follows
// re-checks the generation atomically inside its transaction, so proceeding
// is safe and a transient read failure cannot be exploited to keep a
// replayed token in circulation. gone=true reports that the account itself
// no longer exists: there is no live session to tear down and the
// conditional update would be a guaranteed no-op, so the caller rejects
// without the replay bookkeeping (and without error-log noise on every
// presentation of a deleted account's token).
func (s *userService) refreshTokenPredatesGeneration(
	ctx context.Context, userID string, tokenGeneration int64,
) (stale, gone bool) {
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return false, true
		}
		logger.Errorf(ctx, "refresh token generation check failed for user %s: %v", userID, err)
		return false, false
	}
	if user == nil {
		return false, true
	}
	return tokenGeneration < user.SessionsGeneration, false
}

// revokeMintedPair tears down the tokens a racing rotation just minted
// without touching the rest of the account's sessions. Best-effort: the rows
// carry the stale generation, so validation rejects them even when the
// revocation write fails. The detached, bounded context keeps the cleanup
// off the caller's cancellation while still capping a stalled write.
func (s *userService) revokeMintedPair(ctx context.Context, tokens ...string) {
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCleanupTimeout)
	defer cancel()
	for _, token := range tokens {
		if token == "" {
			continue
		}
		if _, err := s.tokenRepo.RevokeTokenIfActive(revokeCtx, token); err != nil {
			logger.Errorf(ctx, "failed to revoke a minted token during rotation cleanup: %v", err)
		}
	}
}

// markRefreshTokenReuse flags a replayed token before the bulk revoke. A
// failure is logged rather than surfaced: the caller is rejected either way
// and the bulk revoke still runs. The detached, bounded context keeps the
// cleanup off the caller's cancellation while still capping a stalled
// write — this mark is the first write of the teardown sequence, so an
// unbounded write here would block the request goroutine on a dead
// connection before the revoke even starts.
func (s *userService) markRefreshTokenReuse(ctx context.Context, tokenValue, userID string) {
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCleanupTimeout)
	defer cancel()
	if err := s.tokenRepo.MarkRefreshTokenReuse(markCtx, tokenValue); err != nil {
		logger.Errorf(ctx,
			"refresh token reuse detected for user %s but the reuse mark could not be written: %v",
			userID, err)
	}
}

// revokeAllSessionsForReuse tears down every session of a user whose refresh
// token was replayed, but only while the account is still in the generation
// the replay belongs to: the check and the bump share one transaction, so a
// concurrent bulk revoke that already advanced the generation makes this a
// no-op. That bulk revoke invalidated the whole leaked family on its own,
// and the sessions established after it carry the newer generation and must
// survive. A failure is logged rather than surfaced: the caller is already
// being rejected, and the rejection must not turn into a retryable error
// that keeps the leaked token in circulation.
func (s *userService) revokeAllSessionsForReuse(ctx context.Context, userID string, expectedGeneration int64) {
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionCleanupTimeout)
	defer cancel()
	revoked, err := s.tokenRepo.RevokeTokensByUserIDIfGeneration(revokeCtx, userID, expectedGeneration)
	if err != nil {
		logger.Errorf(ctx,
			"Refresh token reuse detected for user %s and session revocation failed: %v",
			userID, err)
		return
	}
	if !revoked {
		logger.Warnf(ctx,
			"Refresh token reuse detected for user %s but the session generation had moved on; teardown skipped",
			userID)
	}
}

// takeoverBumpGeneration advances the user's session generation by one
// (revoking all outstanding tokens in the same transaction) and returns the
// new generation. Used by session-takeover sign-ins: the client is signing in
// over a logout whose outcome it never observed, so that logout request may
// still be in flight. Moving the generation on makes the late logout — fenced
// on the generation it was issued under — a no-op, while the pair minted
// afterwards carries the new generation and survives it. A failed bump fails
// the sign-in: minting over a live revoke would hand out a pair the racing
// logout can still destroy.
func (s *userService) takeoverBumpGeneration(ctx context.Context, userID string) (int64, error) {
	if err := s.tokenRepo.RevokeTokensByUserID(ctx, userID); err != nil {
		return 0, fmt.Errorf("session takeover generation bump: %w", err)
	}
	// The bumped value lives in the database; a failed re-read fails closed.
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil || user == nil {
		return 0, fmt.Errorf("session takeover generation re-read: %v", err)
	}
	return user.SessionsGeneration, nil
}

// Logout invalidates every outstanding session for the user identified by
// the presented JWT. Access and refresh tokens are both accepted so clients
// can end the session without refreshing first; expired tokens are allowed
// so logout still works after the access token TTL.
//
// The returned bool reports whether a revocation actually happened: the
// handler uses it to keep trying remaining credentials when one is a fenced
// no-op. An infra failure is returned as the error; nil error with
// revoked=false means "this credential had nothing to revoke".
//
// The revocation is fenced on the presented token's session generation: it
// bumps and revokes only while the account is still in the generation the
// token was minted under. A logout request that arrives after the generation
// moved on — because a takeover sign-in advanced it (see
// takeoverBumpGeneration), or because another bulk revoke already ended that
// family — must not tear down the sessions established since; those belong
// to a newer family and the old logout has nothing left to revoke.
//
// A token without the generation claim (minted before migration 000144) is
// fenced on the generation persisted on its token row, not on 0: the claim
// default of 0 would make a valid family look like the legacy one and turn
// a revocable logout into a silent no-op. A missing row means the value is
// not a live token of ours, so it is reported as invalid.
func (s *userService) Logout(ctx context.Context, tokenString string) (bool, error) {
	userID, generation, hasClaim, err := userIDAndGenerationFromSignedToken(tokenString)
	if err != nil {
		// ErrInvalidAuthToken means the value is not a token of ours at all;
		// the handler treats it as "nothing to revoke", not as a failure.
		return false, err
	}
	if !hasClaim {
		row, rowErr := s.tokenRepo.GetTokenByValue(ctx, tokenString)
		if rowErr != nil {
			if errors.Is(rowErr, apprepo.ErrTokenNotFound) {
				return false, fmt.Errorf("%w: token row not found", ErrInvalidAuthToken)
			}
			return false, rowErr
		}
		generation = row.Generation
	}
	revoked, err := s.tokenRepo.RevokeTokensByUserIDIfGeneration(ctx, userID, generation)
	if err != nil {
		return false, err
	}
	if !revoked {
		logger.Infof(ctx,
			"logout for user %s presented a token from session generation %d that has since moved on; nothing to revoke",
			userID, generation)
	}
	return revoked, nil
}

// RevokeToken revokes a token
func (s *userService) RevokeToken(ctx context.Context, tokenString string) error {
	tokenRecord, err := s.tokenRepo.GetTokenByValue(ctx, tokenString)
	if err != nil {
		return err
	}

	tokenRecord.IsRevoked = true
	tokenRecord.UpdatedAt = time.Now()

	return s.tokenRepo.UpdateToken(ctx, tokenRecord)
}

// GetCurrentUser gets current user from context
func (s *userService) GetCurrentUser(ctx context.Context) (*types.User, error) {
	user, ok := ctx.Value(types.UserContextKey).(*types.User)
	if !ok {
		return nil, errors.New("user not found in context")
	}

	return user, nil
}

// SearchUsers searches users by username or email
func (s *userService) SearchUsers(ctx context.Context, query string, limit int) ([]*types.User, error) {
	if query == "" {
		return []*types.User{}, nil
	}
	return s.userRepo.SearchUsers(ctx, query, limit)
}

type oidcDiscoveryDocument struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserInfoEndpoint      string `json:"userinfo_endpoint"`
	JwksURI               string `json:"jwks_uri"`
	Issuer                string `json:"issuer"`
}

type oidcTokenResponse struct {
	AccessToken string `json:"access_token"`
	IDToken     string `json:"id_token"`
	TokenType   string `json:"token_type"`
}

func newOIDCHTTPClient() *http.Client {
	cfg := secutils.DefaultSSRFSafeHTTPClientConfig()
	cfg.Timeout = 30 * time.Second
	return secutils.NewSSRFSafeHTTPClient(cfg)
}

func validateOIDCEndpoint(label, endpoint string, required bool) error {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		if required {
			return fmt.Errorf("OIDC %s endpoint is required", label)
		}
		return nil
	}
	if err := secutils.ValidateURLForSSRF(endpoint); err != nil {
		return fmt.Errorf("OIDC %s endpoint failed SSRF validation: %w", label, err)
	}
	return nil
}

func validateOIDCEndpoints(cfg *config.OIDCAuthConfig) error {
	if err := validateOIDCEndpoint("authorization", cfg.AuthorizationEndpoint, true); err != nil {
		return err
	}
	if err := validateOIDCEndpoint("token", cfg.TokenEndpoint, true); err != nil {
		return err
	}
	if err := validateOIDCEndpoint("userinfo", cfg.UserInfoEndpoint, false); err != nil {
		return err
	}
	if err := validateOIDCEndpoint("jwks", cfg.JwksURI, false); err != nil {
		return err
	}
	return nil
}

func (s *userService) getOIDCConfig(ctx context.Context) (*config.OIDCAuthConfig, error) {
	if s.config == nil || s.config.OIDCAuth == nil || !s.config.OIDCAuth.Enable {
		return nil, errors.New("OIDC login is disabled")
	}
	cfg := *s.config.OIDCAuth
	if cfg.UserInfoMapping == nil {
		cfg.UserInfoMapping = &config.OIDCUserInfoMapping{Username: "name", Email: "email"}
	}
	if err := s.populateOIDCEndpoints(ctx, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func oidcNeedsDiscovery(cfg *config.OIDCAuthConfig) bool {
	return strings.TrimSpace(cfg.AuthorizationEndpoint) == "" ||
		strings.TrimSpace(cfg.TokenEndpoint) == "" ||
		strings.TrimSpace(cfg.JwksURI) == "" ||
		strings.TrimSpace(cfg.IssuerURL) == ""
}

func (s *userService) populateOIDCEndpoints(ctx context.Context, cfg *config.OIDCAuthConfig) error {
	if oidcNeedsDiscovery(cfg) {
		if strings.TrimSpace(cfg.DiscoveryURL) == "" {
			if strings.TrimSpace(cfg.AuthorizationEndpoint) == "" || strings.TrimSpace(cfg.TokenEndpoint) == "" {
				return errors.New("OIDC discovery_url or explicit endpoints are required")
			}
		} else if err := s.applyOIDCDiscoveryDocument(ctx, cfg); err != nil {
			return err
		}
	}
	if strings.TrimSpace(cfg.AuthorizationEndpoint) == "" || strings.TrimSpace(cfg.TokenEndpoint) == "" {
		return errors.New("OIDC discovery document missing required endpoints")
	}
	return validateOIDCEndpoints(cfg)
}

func (s *userService) applyOIDCDiscoveryDocument(ctx context.Context, cfg *config.OIDCAuthConfig) error {
	if err := validateOIDCEndpoint("discovery", cfg.DiscoveryURL, true); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.DiscoveryURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create OIDC discovery request: %w", err)
	}

	resp, err := newOIDCHTTPClient().Do(req)
	if err != nil {
		return fmt.Errorf("failed to load OIDC discovery document: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("OIDC discovery request failed: status=%d body=%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var doc oidcDiscoveryDocument
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return fmt.Errorf("failed to decode OIDC discovery document: %w", err)
	}
	if strings.TrimSpace(cfg.AuthorizationEndpoint) == "" {
		cfg.AuthorizationEndpoint = doc.AuthorizationEndpoint
	}
	if strings.TrimSpace(cfg.TokenEndpoint) == "" {
		cfg.TokenEndpoint = doc.TokenEndpoint
	}
	if strings.TrimSpace(cfg.UserInfoEndpoint) == "" {
		cfg.UserInfoEndpoint = doc.UserInfoEndpoint
	}
	if strings.TrimSpace(cfg.JwksURI) == "" {
		cfg.JwksURI = doc.JwksURI
	}
	if strings.TrimSpace(cfg.IssuerURL) == "" {
		cfg.IssuerURL = doc.Issuer
	}
	return nil
}

func (s *userService) exchangeOIDCCode(
	ctx context.Context, cfg *config.OIDCAuthConfig, code, redirectURI, codeVerifier string,
) (*oidcTokenResponse, error) {
	if err := validateOIDCEndpoint("token", cfg.TokenEndpoint, true); err != nil {
		return nil, err
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", cfg.ClientID)
	form.Set("client_secret", cfg.ClientSecret)
	if cfg.PKCEEnabled {
		if codeVerifier == "" {
			return nil, errors.New("OIDC PKCE verifier is required")
		}
		form.Set("code_verifier", codeVerifier)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("failed to create OIDC token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := newOIDCHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to exchange OIDC code: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("OIDC token exchange failed: status=%d", resp.StatusCode)
	}

	var tokenResp oidcTokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return nil, fmt.Errorf("failed to decode OIDC token response: %w", err)
	}
	if strings.TrimSpace(tokenResp.AccessToken) == "" && strings.TrimSpace(tokenResp.IDToken) == "" {
		return nil, errors.New("OIDC token response missing access_token and id_token")
	}
	return &tokenResp, nil
}

func (s *userService) resolveOIDCUserInfo(ctx context.Context, cfg *config.OIDCAuthConfig, tokenResp *oidcTokenResponse) (*types.OIDCUserInfo, error) {
	claims := map[string]interface{}{}
	verifiedFromIDToken := false

	if idToken := strings.TrimSpace(tokenResp.IDToken); idToken != "" {
		if strings.TrimSpace(cfg.JwksURI) == "" {
			if strings.TrimSpace(cfg.UserInfoEndpoint) == "" || strings.TrimSpace(tokenResp.AccessToken) == "" {
				return nil, errors.New("cannot verify OIDC id_token: no jwks_uri configured")
			}
			logger.Warnf(ctx, "OIDC id_token ignored: no jwks_uri configured; relying on userinfo endpoint")
		} else {
			idTokenClaims, err := s.verifyOIDCIDToken(ctx, cfg, idToken)
			if err != nil {
				return nil, fmt.Errorf("OIDC id_token verification failed: %w", err)
			}
			for k, v := range idTokenClaims {
				claims[k] = v
			}
			verifiedFromIDToken = true
		}
	}

	if strings.TrimSpace(cfg.UserInfoEndpoint) != "" && strings.TrimSpace(tokenResp.AccessToken) != "" {
		userInfoClaims, err := s.fetchOIDCUserInfo(ctx, cfg.UserInfoEndpoint, tokenResp.AccessToken)
		if err != nil {
			if !verifiedFromIDToken {
				return nil, fmt.Errorf("failed to fetch OIDC userinfo: %w", err)
			}
			logger.Warnf(ctx, "Failed to fetch OIDC userinfo, using verified id_token claims: %v", err)
		} else {
			for k, v := range userInfoClaims {
				claims[k] = v
			}
		}
	}

	if len(claims) == 0 {
		return nil, errors.New("OIDC provider returned no user claims")
	}

	info := &types.OIDCUserInfo{Claims: claims}
	if sub, _ := claims["sub"].(string); sub != "" {
		info.Subject = sub
	}
	info.Issuer = strings.TrimSpace(cfg.IssuerURL)
	if info.Issuer == "" {
		info.Issuer = extractClaimAsString(claims, "iss")
	}
	info.EmailVerified = extractClaimAsBool(claims, "email_verified")
	info.Username = extractClaimAsString(claims, cfg.UserInfoMapping.Username)
	info.Email = extractClaimAsString(claims, cfg.UserInfoMapping.Email)
	if info.Username == "" {
		info.Username = extractClaimAsString(claims, "preferred_username")
	}
	if info.Username == "" {
		info.Username = extractClaimAsString(claims, "name")
	}
	if info.Username == "" && info.Email != "" {
		info.Username = strings.Split(info.Email, "@")[0]
	}
	return info, nil
}

func (s *userService) fetchOIDCUserInfo(ctx context.Context, endpoint, accessToken string) (map[string]interface{}, error) {
	if err := validateOIDCEndpoint("userinfo", endpoint, true); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := newOIDCHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("userinfo request failed: status=%d", resp.StatusCode)
	}

	var claims map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// provisionOIDCUser auto-creates a local account for a first-time OIDC
// login. The provisioning mode is decided by the caller (the OIDC callback
// handler resolves it from the same auth.default_tenant_mode system-setting
// that governs public password registration) so both entry points share a
// single deployment policy. An empty mode falls back to create_personal via
// Register's own defaulting.
func (s *userService) provisionOIDCUser(
	ctx context.Context,
	info *types.OIDCUserInfo,
	provisioning types.TenantProvisioningMode,
) (*types.User, error) {
	username := s.generateOIDCUsername(ctx, info)
	randomPassword, err := generateRandomString(32)
	if err != nil {
		return nil, fmt.Errorf("failed to generate password for OIDC user: %w", err)
	}

	user, err := s.Register(ctx, &types.RegisterRequest{
		Username:           username,
		Email:              info.Email,
		Password:           randomPassword,
		TenantProvisioning: provisioning,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to auto-provision OIDC user: %w", err)
	}

	oidcOnly := true
	user.Preferences.OidcOnlyLogin = &oidcOnly
	if err := s.userRepo.UpdateUserPreferencesOnly(ctx, user.ID, user.Preferences); err != nil {
		return nil, fmt.Errorf("failed to mark OIDC-only login preference: %w", err)
	}
	return user, nil
}

// bindOIDCIdentity persists the (issuer, subject) pair onto a local
// account. The unique index (see migration 000137) is the final arbiter
// against two accounts claiming one external identity.
func (s *userService) bindOIDCIdentity(ctx context.Context, user *types.User, issuer, subject string) error {
	if user == nil {
		return errors.New("user is required")
	}
	issuer = strings.TrimSpace(issuer)
	subject = strings.TrimSpace(subject)
	if issuer == "" || subject == "" {
		return ErrOIDCMissingSubject
	}
	bound, err := s.userRepo.UpdateUserOIDCIdentity(ctx, user.ID, issuer, subject)
	if err != nil {
		return fmt.Errorf("failed to bind OIDC identity: %w", err)
	}
	if !bound {
		// Between this request's read and its write another request bound the
		// account to a different identity. Binding it anyway would move the
		// account; two stale snapshots must not take turns overwriting.
		return ErrOIDCIdentityConflict
	}
	user.OIDCIssuer = &issuer
	user.OIDCSubject = &subject
	user.UpdatedAt = time.Now()
	return nil
}

func (s *userService) generateOIDCUsername(ctx context.Context, info *types.OIDCUserInfo) string {
	base := sanitizeUsernameCandidate(info.Username)
	if base == "" {
		base = sanitizeUsernameCandidate(strings.Split(info.Email, "@")[0])
	}
	if base == "" {
		base = "oidc-user"
	}

	candidate := base
	for i := 0; i < 20; i++ {
		existing, err := s.userRepo.GetUserByUsername(ctx, candidate)
		if isUserLookupNotFound(err) || (err == nil && existing == nil) {
			return candidate
		}
		if err != nil && !isUserLookupNotFound(err) {
			logger.Warnf(ctx, "Failed to check existing OIDC username %q: %v", candidate, err)
		}
		candidate = fmt.Sprintf("%s-%d", base, i+1)
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix())
}

func generateRandomString(length int) (string, error) {
	buffer := make([]byte, length)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func getRandomChar(charset string) (byte, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(charset))))
	if err != nil {
		return 0, err
	}
	return charset[n.Int64()], nil
}

func generateComplexPassword(length int) (string, error) {
	if length < 4 {
		return "", fmt.Errorf("password length must be at least 4")
	}

	password := make([]byte, 0, length)

	c, err := getRandomChar(upperChars)
	if err != nil {
		return "", err
	}
	password = append(password, c)

	c, err = getRandomChar(lowerChars)
	if err != nil {
		return "", err
	}
	password = append(password, c)

	c, err = getRandomChar(digitChars)
	if err != nil {
		return "", err
	}
	password = append(password, c)

	c, err = getRandomChar(passwordSpecialChars)
	if err != nil {
		return "", err
	}
	password = append(password, c)

	for len(password) < length {
		c, err = getRandomChar(allChars)
		if err != nil {
			return "", err
		}
		password = append(password, c)
	}

	// Fisher-Yates shuffle
	for i := len(password) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}

		j := int(n.Int64())
		password[i], password[j] = password[j], password[i]
	}

	return string(password), nil
}

// generatePolicyCompliantPassword returns a cryptographically random
// password that satisfies ValidatePasswordPolicy.
//
// Simple policies may require regeneration (a single 32-char base64url
// draw misses digits ~0.4% of the time). Complex policies are satisfied
// in a single pass.
func generatePolicyCompliantPassword(complexPasswordEnabled bool) (string, error) {
	var password string
	var err error
	for {
		if complexPasswordEnabled {
			password, err = generateComplexPassword(16)
		} else {
			password, err = generateRandomString(24)
		}

		if err != nil {
			return "", err
		}

		if ValidatePasswordPolicy(password, complexPasswordEnabled) == nil {
			return password, nil
		}
	}
}

// oidcJWK / oidcJWKS model the subset of a JWKS document we need to rebuild an
// RSA signing key. Only RSA keys are supported (the overwhelmingly common OIDC
// id_token signing type); other key types are skipped during lookup.
type oidcJWK struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type oidcJWKS struct {
	Keys []oidcJWK `json:"keys"`
}

// rsaPublicKey rebuilds an *rsa.PublicKey from the base64url modulus/exponent of
// a JWK (RFC 7518 §6.3.1).
func decodeJWKBase64(value string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(value); err == nil && len(b) > 0 {
		return b, nil
	}
	return base64.URLEncoding.DecodeString(value)
}

func (k oidcJWK) rsaPublicKey() (*rsa.PublicKey, error) {
	if !strings.EqualFold(k.Kty, "RSA") {
		return nil, fmt.Errorf("unsupported JWK key type: %s", k.Kty)
	}
	nBytes, err := decodeJWKBase64(k.N)
	if err != nil {
		return nil, fmt.Errorf("invalid JWK modulus: %w", err)
	}
	eBytes, err := decodeJWKBase64(k.E)
	if err != nil {
		return nil, fmt.Errorf("invalid JWK exponent: %w", err)
	}
	if len(nBytes) == 0 || len(eBytes) == 0 {
		return nil, errors.New("empty JWK modulus or exponent")
	}
	eInt := new(big.Int).SetBytes(eBytes)
	if !eInt.IsInt64() {
		return nil, errors.New("invalid JWK exponent value")
	}
	e := int(eInt.Int64())
	if e <= 0 {
		return nil, errors.New("invalid JWK exponent value")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: e}, nil
}

func (jwks *oidcJWKS) rsaKeyForKid(kid string) (*rsa.PublicKey, error) {
	var usable []oidcJWK
	for _, k := range jwks.Keys {
		if k.Use != "" && !strings.EqualFold(k.Use, "sig") {
			continue
		}
		if k.Kty != "" && !strings.EqualFold(k.Kty, "RSA") {
			continue
		}
		if kid != "" && k.Kid != kid {
			continue
		}
		if _, err := k.rsaPublicKey(); err != nil {
			continue
		}
		usable = append(usable, k)
	}
	if kid != "" {
		if len(usable) == 0 {
			return nil, fmt.Errorf("no matching JWKS RSA key for kid %q", kid)
		}
		return usable[0].rsaPublicKey()
	}
	if len(usable) == 0 {
		return nil, errors.New("no matching JWKS key for id_token")
	}
	if len(usable) > 1 {
		return nil, errors.New("id_token missing kid and JWKS contains multiple RSA signing keys")
	}
	return usable[0].rsaPublicKey()
}

// fetchOIDCJWKS loads the provider's JWKS document over the SSRF-safe client.
func (s *userService) fetchOIDCJWKS(ctx context.Context, jwksURI string) (*oidcJWKS, error) {
	if err := validateOIDCEndpoint("jwks", jwksURI, true); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := newOIDCHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("JWKS request failed: status=%d", resp.StatusCode)
	}

	var jwks oidcJWKS
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&jwks); err != nil {
		return nil, fmt.Errorf("failed to decode JWKS document: %w", err)
	}
	if len(jwks.Keys) == 0 {
		return nil, errors.New("JWKS document contains no keys")
	}
	return &jwks, nil
}

const oidcIDTokenLeeway = 2 * time.Minute

// verifyOIDCIDToken cryptographically verifies an OIDC id_token: it checks the
// RSA signature against the provider's JWKS (matched by kid) and validates the
// issuer, audience (client_id), expiry and subject. It returns the verified claims.
func (s *userService) verifyOIDCIDToken(
	ctx context.Context, cfg *config.OIDCAuthConfig, idToken string,
) (map[string]interface{}, error) {
	if strings.TrimSpace(cfg.JwksURI) == "" {
		return nil, errors.New("cannot verify OIDC id_token: no jwks_uri configured")
	}
	if strings.TrimSpace(cfg.IssuerURL) == "" {
		return nil, errors.New("cannot verify OIDC id_token: issuer is not configured")
	}
	if strings.TrimSpace(cfg.ClientID) == "" {
		return nil, errors.New("cannot verify OIDC id_token: client_id is not configured")
	}

	jwks, err := s.fetchOIDCJWKS(ctx, cfg.JwksURI)
	if err != nil {
		return nil, err
	}

	keyFunc := func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodRSA); !ok {
			return nil, fmt.Errorf("unexpected id_token signing method: %v", token.Header["alg"])
		}
		kid, _ := token.Header["kid"].(string)
		return jwks.rsaKeyForKid(kid)
	}

	claims := jwt.MapClaims{}
	if _, err := jwt.NewParser(
		jwt.WithValidMethods([]string{"RS256", "RS384", "RS512"}),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(oidcIDTokenLeeway),
		jwt.WithIssuer(strings.TrimSpace(cfg.IssuerURL)),
		jwt.WithAudience(strings.TrimSpace(cfg.ClientID)),
	).ParseWithClaims(idToken, claims, keyFunc); err != nil {
		return nil, fmt.Errorf("id_token verification failed: %w", err)
	}
	verified := map[string]interface{}(claims)
	if strings.TrimSpace(extractClaimAsString(verified, "sub")) == "" {
		return nil, errors.New("id_token missing sub claim")
	}
	return verified, nil
}

func extractClaimAsString(claims map[string]interface{}, key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	value, ok := claims[key]
	if !ok || value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

// extractClaimAsBool reads a boolean-ish claim. OIDC providers encode
// email_verified as a JSON boolean, but string "true"/"false" (and the
// occasional numeric) appear in the wild; anything unrecognised is false
// so an odd encoding can never be read as "verified".
func extractClaimAsBool(claims map[string]interface{}, key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	switch v := claims[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	case float64:
		return v == 1
	case int64:
		return v == 1
	case json.Number:
		n, err := v.Int64()
		return err == nil && n == 1
	default:
		return false
	}
}

func sanitizeUsernameCandidate(value string) string {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return ""
	}
	var b strings.Builder
	lastDash := false
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.' {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	result := strings.Trim(b.String(), "-._")
	if len(result) > 50 {
		result = strings.Trim(result[:50], "-._")
	}
	return result
}

func isUserLookupNotFound(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, apprepo.ErrUserNotFound) || strings.Contains(strings.ToLower(err.Error()), "user not found")
}
