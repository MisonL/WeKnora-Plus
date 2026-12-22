package handler

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/handler/dto"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

var liteSetupToken string

// SetLiteSetupToken is called by the native desktop host before serving requests.
// Web deployments leave it empty and cannot issue anonymous administrator tokens.
func SetLiteSetupToken(token string) { liteSetupToken = token }

// desktopCapabilityPresent reports whether the request proves it comes from
// the native desktop host by presenting the per-launch capability token. Web
// deployments have liteSetupToken == "" and can never pass.
func desktopCapabilityPresent(c *gin.Context) bool {
	if c == nil || liteSetupToken == "" {
		return false
	}
	got := c.GetHeader("X-WeKnora-Desktop-Token")
	return subtle.ConstantTimeCompare([]byte(got), []byte(liteSetupToken)) == 1
}

// sessionPairInBody decides whether a token-issuing handler returns the raw
// session pair in its JSON body instead of the HttpOnly cookies.
//
// Endpoints that accept a credential page script can read — the OIDC
// hand-off and the CAS ticket arrive in URL fragments, the invite token in a
// share link — must never hand the pair to a browser caller: script that
// claims bearer transport is told apart from the desktop shell only by the
// native capability token, and every other browser request goes through the
// cookies (SetForced). Non-browser API clients send no Origin/Referer and
// keep the body contract.
func sessionPairInBody(c *gin.Context) bool {
	if sessioncookie.WantsBearerTransport(c.Request) && desktopCapabilityPresent(c) {
		return true
	}
	return !sessioncookie.HasBrowserOrigin(c.Request) && !sessioncookie.ShouldWithholdTokens(c.Request)
}

const (
	oidcNonceCookieName   = "weknora_oidc_nonce"
	oidcPKCECookieName    = "weknora_oidc_pkce"
	oidcNonceCookieMaxAge = 600
)

// AuthHandler implements HTTP request handlers for user authentication
// Provides functionality for user registration, login, logout, and token management
// through the REST API endpoints
type AuthHandler struct {
	userService      interfaces.UserService
	tenantService    interfaces.TenantService
	configInfo       *config.Config
	systemSettingSvc interfaces.SystemSettingService
	// invitationSvc is required for the share-link registration path
	// (POST /auth/register-by-invite). When nil — e.g. legacy test
	// fixtures — the share-link endpoints respond 503 rather than
	// blocking the rest of the auth surface.
	invitationSvc interfaces.TenantInvitationService
	// verificationSvc drives the opt-in email-ownership gate
	// (auth.require_email_verification). Nil is a valid state: the whole
	// gate stays dormant, which is every deployment that never enables
	// the setting.
	verificationSvc    interfaces.EmailVerificationService
	registrationOTPSvc interfaces.RegistrationEmailOTPService
	loginVerification  interfaces.LoginVerificationService
	// casReplay keeps CAS tickets single-use; nil disables the check
	// (legacy tests, or a handler built without a cache).
	casReplay *casReplayGuard
	// oidcHandoff parks OIDC sessions between the redirect callback and the
	// SPA's cookie-writing exchange.
	oidcHandoff oidcHandoffBackend
}

// WithCASReplay attaches the ticket replay guard (Redis-backed when the
// deployment has a shared cache, process-local otherwise).
func (h *AuthHandler) WithCASReplay(redisClient *redis.Client) *AuthHandler {
	h.casReplay = newCASReplayGuard(redisClient)
	h.oidcHandoff = newOIDCHandoffStoreWithRedis(redisClient)
	return h
}

// WithEmailVerification attaches the email-verification service that
// enforces auth.require_email_verification. Kept as a builder so existing
// call sites (and tests) that do not exercise the gate stay untouched.
func (h *AuthHandler) WithEmailVerification(svc interfaces.EmailVerificationService) *AuthHandler {
	h.verificationSvc = svc
	return h
}

// WithRegistrationEmailOTP attaches the opt-in registration code service.
func (h *AuthHandler) WithRegistrationEmailOTP(svc interfaces.RegistrationEmailOTPService) *AuthHandler {
	h.registrationOTPSvc = svc
	return h
}

// WithLoginVerification attaches the new-device login verification service.
func (h *AuthHandler) WithLoginVerification(svc interfaces.LoginVerificationService) *AuthHandler {
	h.loginVerification = svc
	return h
}

// NewAuthHandler creates a new auth handler instance with the provided services
// Parameters:
//   - userService: An implementation of the UserService interface for business logic
//   - tenantService: An implementation of the TenantService interface for tenant management
//   - systemSettingSvc: 3-tier resolver for runtime-tunable settings such as
//     auth.registration_mode (P3). When DB has a row, it overrides cfg's
//     startup value; otherwise we fall back to cfg.Auth.RegistrationMode
//     (which already accounted for the legacy DISABLE_REGISTRATION env coerce
//     during config load). Mismatch impossible by construction since the
//     handler always passes cfg's value as the def parameter to GetString.
//
// Returns a pointer to the newly created AuthHandler
func NewAuthHandler(configInfo *config.Config,
	userService interfaces.UserService, tenantService interfaces.TenantService,
	systemSettingSvc interfaces.SystemSettingService,
	invitationSvc interfaces.TenantInvitationService,
) *AuthHandler {
	// Boot-time guard: a nil-or-empty Auth section silently disables the
	// invite_only gate (see Register below). Emit a loud one-shot log
	// pointing at the misconfiguration so operators notice on startup
	// instead of discovering it the day someone hits /auth/register.
	if configInfo == nil || configInfo.Auth == nil {
		logger.Errorf(context.Background(),
			"[auth] AuthHandler constructed with nil/incomplete config (cfg=%v); "+
				"registration_mode enforcement is disabled. This is almost certainly a wiring bug.",
			configInfo)
	}
	return &AuthHandler{
		configInfo:       configInfo,
		userService:      userService,
		tenantService:    tenantService,
		systemSettingSvc: systemSettingSvc,
		invitationSvc:    invitationSvc,
		oidcHandoff:      newOIDCHandoffStore(),
	}
}

// resolveRegistrationMode returns the currently active registration mode.
// Priority: DB system_settings > cfg (which already absorbed the legacy
// DISABLE_REGISTRATION env coerce at startup) > "self_serve" hard default.
//
// Centralised here so /auth/register and /auth/config stay in lock-step —
// otherwise a SystemAdmin's UI edit could affect one path and not the other.
func (h *AuthHandler) resolveRegistrationMode(ctx context.Context) string {
	// cfg-derived default: empty is impossible after applyAuthAndTenantDefaults,
	// but be defensive in case AuthHandler was constructed before that ran
	// (the NewAuthHandler guard already logged in that case).
	def := config.AuthRegistrationModeSelfServe
	if h.configInfo != nil && h.configInfo.Auth != nil {
		if m := strings.TrimSpace(h.configInfo.Auth.RegistrationMode); m != "" {
			def = m
		}
	}
	if h.systemSettingSvc == nil {
		return def
	}
	// envName = "" because DISABLE_REGISTRATION is a boolean and
	// auth.registration_mode is a string — the legacy env was already
	// coerced into `def` above. Mixing the two semantics at the resolver
	// layer would mean a UI delete (DB row absent) silently flipped to
	// the legacy boolean read again, which is surprising.
	return h.systemSettingSvc.GetString(ctx, "auth.registration_mode", "", def)
}

// resolveDefaultTenantMode returns the provisioning policy for a new
// local user account.
// Priority: DB system_settings > cfg.Auth > hard default (create_personal).
// Shared by public registration and the SystemAdmin create-user endpoint.
//
// Invitation registration never uses this value: the invitation itself
// supplies the target tenant.
func resolveDefaultTenantMode(
	ctx context.Context,
	configInfo *config.Config,
	systemSettingSvc interfaces.SystemSettingService,
) types.TenantProvisioningMode {
	def := config.AuthDefaultTenantModeCreatePersonal
	if configInfo != nil && configInfo.Auth != nil {
		if mode := strings.TrimSpace(configInfo.Auth.DefaultTenantMode); mode != "" {
			def = mode
		}
	}
	mode := def
	if systemSettingSvc != nil {
		mode = systemSettingSvc.GetString(
			ctx,
			"auth.default_tenant_mode",
			"WEKNORA_AUTH_DEFAULT_TENANT_MODE",
			def,
		)
	}
	if mode == config.AuthDefaultTenantModeTenantless {
		return types.TenantProvisioningTenantless
	}
	return types.TenantProvisioningCreatePersonal
}

// resolveDefaultTenantMode returns the provisioning policy for ordinary
// public password registrations.
func (h *AuthHandler) resolveDefaultTenantMode(ctx context.Context) types.TenantProvisioningMode {
	return resolveDefaultTenantMode(ctx, h.configInfo, h.systemSettingSvc)
}

// resolveDefaultTenantMode resolves the same policy for users provisioned
// by a SystemAdmin via POST /api/v1/system/admin/users/create.
func (h *SystemHandler) resolveDefaultTenantMode(ctx context.Context) types.TenantProvisioningMode {
	return resolveDefaultTenantMode(ctx, h.cfg, h.systemSettingSvc)
}

func (h *AuthHandler) complexPasswordEnabled(ctx context.Context) bool {
	return service.ResolveComplexPasswordEnabled(ctx, h.configInfo, h.systemSettingSvc)
}

func (h *SystemHandler) complexPasswordEnabled(ctx context.Context) bool {
	return service.ResolveComplexPasswordEnabled(ctx, h.cfg, h.systemSettingSvc)
}

// Register godoc
// @Summary      用户注册
// @Description  注册新用户账号
// @Description  当系统设置 auth.allowed_email_domains 非空时，只有该白名单内的邮箱域（精确匹配）可以注册。
// @Description  启用 auth.registration_otp 时需提供有效邮箱验证码。服务端确认有效的首管理员 bootstrap 凭据可跳过验证码。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      types.RegisterRequest  true  "注册请求参数"
// @Success      201      {object}  types.RegisterResponse
// @Failure      400      {object}  errors.AppError  "请求参数错误"
// @Failure      403      {object}  errors.AppError  "注册功能已禁用或邮箱域不在白名单内"
// @Router       /auth/register [post]
func (h *AuthHandler) Register(c *gin.Context) {
	ctx := c.Request.Context()

	logger.Info(ctx, "Start user registration")

	// Only self_serve permits registration without an invitation. Resolve
	// each request so system-settings changes take effect immediately.
	if h.resolveRegistrationMode(ctx) != config.AuthRegistrationModeSelfServe {
		logger.Warn(ctx, "Public registration rejected by auth.registration_mode")
		_ = c.Error(errors.NewForbiddenError("Public registration is disabled"))
		return
	}

	var req types.RegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		logger.Error(ctx, "Failed to parse registration request parameters", err)
		appErr := errors.NewValidationError("Invalid registration parameters").WithDetails(err.Error())
		c.Error(appErr)
		return
	}
	req.Username = secutils.SanitizeForLog(req.Username)
	req.Email = secutils.SanitizeForLog(req.Email)
	// Password is intentionally NOT sanitized: SanitizeForLog replaces
	// \n, \r, \t and strips other control characters so a string is safe
	// to write into a log line. Applying it to a real password would
	// silently rewrite the credential before hashing, so registration
	// would succeed but login with the original password would fail.
	// Passwords must never be logged, so they don't need that defence.

	// Validate required fields
	if req.Username == "" || req.Email == "" || req.Password == "" {
		logger.Error(ctx, "Missing required registration fields")
		appErr := errors.NewValidationError("Username, email and password are required")
		c.Error(appErr)
		return
	}

	// Email-domain allowlist (auth.allowed_email_domains). Checked before
	// the password policy so a rejected domain costs no bcrypt work and
	// the client sees a stable 403 regardless of password strength.
	if !emailDomainAllowed(req.Email, h.resolveAllowedEmailDomains(ctx)) {
		logger.Warn(ctx, "Registration rejected by auth.allowed_email_domains")
		_ = c.Error(errors.NewForbiddenError("Registration is not open to this email domain"))
		return
	}

	// Validate password against the runtime policy (DB system_settings
	// first). Register itself does not enforce this because OIDC
	// auto-provision uses an untyped random secret the user never types.
	if err := service.ValidatePasswordPolicy(req.Password, h.complexPasswordEnabled(ctx)); err != nil {
		logger.Error(ctx, "Invalid password policy")
		appErr := errors.NewValidationError(err.Error())
		_ = c.Error(appErr)
		return
	}

	req.Username = secutils.SanitizeForLog(req.Username)
	req.Email = secutils.SanitizeForLog(req.Email)
	req.TenantProvisioning = h.resolveDefaultTenantMode(ctx)

	// Fail before creating an account the new user could never unlock: with
	// the gate on and no usable frontend base URL, SendForUser mails
	// nothing while login stays blocked.
	otpPassed, otpErr := h.prepareRegistrationOTP(ctx, req.Email, req.OTP, &req)
	if otpErr != nil {
		if !reportRegistrationOTPError(c, otpErr) {
			logger.Warn(ctx, "[registration-otp] registration verification failed")
			_ = c.Error(errors.NewInternalServerError("Registration verification is unavailable"))
		}
		return
	}

	if !otpPassed && h.verificationSvc != nil && h.verificationSvc.Required(ctx) &&
		!absoluteFrontendBaseURL(frontendBaseURLFor(h.configInfo)) {
		logger.Error(ctx, "Registration blocked: auth.require_email_verification is enabled "+
			"but FRONTEND_BASE_URL is not absolute")
		_ = c.Error(errors.NewServiceUnavailableError(
			"Email verification is enabled but the verification link cannot be built; contact the administrator"))
		return
	}

	// Call service to register user
	user, err := h.userService.Register(ctx, &req)
	if err != nil {
		if reportRegistrationOTPError(c, err) {
			return
		}
		if req.RegistrationOTPRequired &&
			!stderrors.Is(err, service.ErrUserEmailExists) &&
			!stderrors.Is(err, service.ErrUserUsernameExists) {
			logger.Warn(ctx, "[registration-otp] account creation failed after code verification")
			_ = c.Error(errors.NewInternalServerError("Registration verification is unavailable"))
			return
		}
		logger.Errorf(ctx, "Failed to register user: %v", err)
		appErr := errors.NewBadRequestError(err.Error())
		c.Error(appErr)
		return
	}

	// Return success response
	// When the deployment requires email ownership, mail the first
	// verification link now. A delivery failure must not fail the
	// registration: the account exists and the user can resend later.
	verificationRequired := h.verificationSvc != nil && h.verificationSvc.Required(ctx) && user.EmailVerifiedAt == nil
	if verificationRequired {
		if err := h.verificationSvc.SendForUser(ctx, user, frontendBaseURLFor(h.configInfo)); err != nil {
			logger.Warnf(ctx, "Failed to send verification email: %v", err)
		}
	}
	response := &types.RegisterResponse{
		Success:                   true,
		Message:                   "Registration successful",
		User:                      user,
		EmailVerificationRequired: verificationRequired,
	}

	logger.Infof(ctx, "User registered successfully (ID: %s, email ref: %s)", user.ID, secutils.RedactEmail(user.Email))
	c.JSON(http.StatusCreated, response)
}

// Login godoc
// @Summary      用户登录
// @Description  用户登录并获取访问令牌。启用 auth.new_device_verification 且设备未信任时返回 device_verification_required 与 challenge_id，此时不签发会话；浏览器传输同时下发设备 Cookie，bearer 传输（桌面壳）在响应体返回 device_token（不种 cookie）；随后用 /auth/login/verify 兑换验证码。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      types.LoginRequest  true  "登录请求参数"
// @Success      200      {object}  dto.AuthLoginResponse
// @Failure      401      {object}  errors.AppError  "认证失败"
// @Failure      403      {object}  errors.AppError  "邮箱尚未验证"
// @Failure      429      {object}  errors.AppError  "请求过于频繁"
// @Failure      503      {object}  errors.AppError  "验证服务不可用"
// @Router       /auth/login [post]
func (h *AuthHandler) Login(c *gin.Context) {
	ctx := c.Request.Context()

	// Anonymous and cookie-writing: a sibling-origin form/fetch must not be
	// able to log the browser into an attacker-supplied account.
	if !requireBrowserOrigin(c) {
		return
	}

	logger.Info(ctx, "Start user login")

	var req types.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		logger.Error(ctx, "Failed to parse login request parameters", err)
		appErr := errors.NewValidationError("Invalid login parameters").WithDetails(err.Error())
		c.Error(appErr)
		return
	}
	email := secutils.SanitizeForLog(req.Email)

	// Validate required fields
	if req.Email == "" || req.Password == "" {
		logger.Error(ctx, "Missing required login fields")
		appErr := errors.NewValidationError("Email and password are required")
		c.Error(appErr)
		return
	}

	// A sign-in that took over a logout whose outcome the client never
	// observed asks the token minting to advance the session generation
	// first (see sessioncookie.WantsSessionTakeover and
	// types.WithSessionTakeover). It is applied only once every gate passed:
	// applying it up front would let a password-only caller revoke the whole
	// account's sessions even when the sign-in is then stopped for device
	// verification.
	takeover := sessioncookie.WantsSessionTakeover(c.Request)

	// Call service to authenticate user
	response, err := h.userService.Login(ctx, &req)
	if err != nil {
		logger.Errorf(ctx, "Failed to login user: %v", err)
		appErr := errors.NewUnauthorizedError("Login failed").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	// Check if login was successful
	if !response.Success {
		logger.Warnf(ctx, "Login failed: %s", response.Message)
		c.JSON(http.StatusUnauthorized, dto.NewAuthLoginResponse(response))
		return
	}

	// Email ownership gate: the credential check passed, but the address
	// was never proven. The tokens minted by the service are discarded here
	// — they are never sent to the client, so they grant nothing.
	if h.verificationSvc != nil && h.verificationSvc.Required(ctx) &&
		response.User != nil && response.User.EmailVerifiedAt == nil {
		logger.Warnf(ctx, "Login blocked, email not verified, user: %s", response.User.ID)
		h.discardMintedTokens(ctx, response)
		c.JSON(http.StatusForbidden, dto.NewAuthLoginResponse(&types.LoginResponse{
			Success: false,
			Message: "Email address is not verified",
			Code:    "email_not_verified",
		}))
		return
	}

	// New-device secondary verification: a password-correct sign-in from a
	// device this account has never trusted must prove mailbox control before
	// any session is issued. The pair minted above is revoked here — it is
	// never sent to the client and must not survive as a usable session.
	if h.loginVerification != nil && response.User != nil {
		deviceID, fresh := loginDeviceID(c)
		challengeID, required, verr := h.loginVerification.PrepareChallenge(
			ctx, response.User.ID, response.User.Email, loginDeviceHash(deviceID))
		if verr != nil {
			logger.Errorf(ctx, "Login blocked: new-device verification unavailable: %v", verr)
			h.discardMintedTokens(ctx, response)
			if stderrors.Is(verr, service.ErrLoginVerificationThrottled) {
				// The budget is a rolling one-hour window; the worst case is the
				// full window, so do not invite a retry at ten minutes.
				_ = c.Error(errors.NewTooManyRequestsError(
					"Too many new-device verification requests; try again later").WithRetryAfter(3600))
				return
			}
			_ = c.Error(errors.NewServiceUnavailableError(
				"New-device verification is enabled but unavailable; contact the administrator"))
			return
		}
		if required {
			h.discardMintedTokens(ctx, response)
			deviceToken := ""
			if fresh {
				if sessioncookie.WantsBearerTransport(c.Request) {
					// The desktop shell keeps no durable cookies, so the
					// device proof travels in the body and comes back on the
					// verify call. Nothing is planted in its cookie jar.
					deviceToken = deviceID
				} else {
					// Written only when the check actually applies, so the
					// cookie is not introduced to accounts that never opted in.
					setLoginDeviceCookie(c, deviceID)
				}
			}
			logger.Infof(ctx, "Login needs new-device verification (ID: %s)", response.User.ID)
			c.JSON(http.StatusOK, dto.NewAuthLoginResponse(&types.LoginResponse{
				Success:                    true,
				Message:                    "Device verification required",
				DeviceVerificationRequired: true,
				ChallengeID:                challengeID,
				DeviceToken:                deviceToken,
				Memberships:                []types.Membership{},
			}))
			return
		}
	}

	// Every gate passed. A takeover sign-in now re-mints with the generation
	// bump, discarding the pair minted without it.
	if takeover && response.User != nil {
		h.discardMintedTokens(ctx, response)
		verified, verr := h.userService.LoginVerified(types.WithSessionTakeover(ctx), response.User.ID)
		if verr != nil {
			logger.Errorf(ctx, "Login failed while applying the session takeover: %v", verr)
			_ = c.Error(errors.NewServiceUnavailableError("Login failed; try again"))
			return
		}
		if verified == nil || !verified.Success {
			logger.Warnf(ctx, "Login refused while applying the session takeover (ID: %s)", response.User.ID)
			_ = c.Error(errors.NewUnauthorizedError("Login failed"))
			return
		}
		response = verified
	}

	logger.Infof(ctx, "User logged in successfully (ID: %s, email ref: %s)", response.User.ID, secutils.RedactEmail(email))
	// Session credentials always go into HttpOnly cookies. Callers that asked
	// for cookie transport (the web SPA) do not receive raw tokens in the
	// body; API clients and the desktop shell keep the legacy body shape.
	sessioncookie.Set(c, response.Token, response.RefreshToken)
	resp := dto.NewAuthLoginResponse(response)
	if sessioncookie.ShouldWithholdTokens(c.Request) {
		resp.Token = ""
		resp.RefreshToken = ""
	}
	c.JSON(http.StatusOK, resp)
}

// discardMintedTokens revokes the pair a gate rejected so it cannot outlive
// the request as an unreachable-but-valid session row.
func (h *AuthHandler) discardMintedTokens(ctx context.Context, response *types.LoginResponse) {
	if h.userService == nil || response == nil {
		return
	}
	// The client may already be gone; the revoke must still land so the pair
	// cannot outlive the request as a valid session.
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, token := range []string{response.Token, response.RefreshToken} {
		if token == "" {
			continue
		}
		if err := h.userService.RevokeToken(revokeCtx, token); err != nil {
			logger.Warnf(ctx, "Could not revoke a discarded login token: %v", err)
		}
	}
}

// requestOrigin derives the scheme://host the caller addressed. Host is set
// by the browser (or the fronting proxy), not by page script, so a drive-by
// cross-site request carries the deployment's own origin here. X-Forwarded-Proto
// is read the same way the OIDC callback URL and cookie flags are derived.
func requestOrigin(req *http.Request) string {
	if req == nil || strings.TrimSpace(req.Host) == "" {
		return ""
	}
	scheme := "http"
	if secutils.TrustedProxyHTTPS(req) {
		scheme = "https"
	}
	return scheme + "://" + req.Host
}

// GetOIDCAuthorizationURL godoc
// @Summary      获取OIDC授权地址
// @Description  根据后端OIDC配置生成第三方登录跳转地址
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        redirect_uri  query     string  true  "OIDC回调地址"
// @Success      200           {object}  types.OIDCAuthURLResponse
// @Failure      400           {object}  errors.AppError  "请求参数错误"
// @Failure      403           {object}  errors.AppError  "OIDC未启用"
// @Router       /auth/oidc/url [get]
func (h *AuthHandler) GetOIDCAuthorizationURL(c *gin.Context) {
	ctx := c.Request.Context()
	redirectURI := strings.TrimSpace(c.Query("redirect_uri"))
	if redirectURI == "" {
		appErr := errors.NewValidationError("redirect_uri is required")
		c.Error(appErr)
		return
	}
	// The value is signed into the OIDC state and later sent to the IdP
	// as redirect_uri, so it must not be an open redirect: only the
	// configured frontend origin (or, if unset, the origin of this very
	// request) or a site-relative path is accepted.
	if err := validateOIDCRedirectURI(h.configInfo, c.Request, redirectURI); err != nil {
		logger.Warnf(ctx, "Rejected OIDC redirect_uri %q: %v", redirectURI, err)
		appErr := errors.NewValidationError("redirect_uri is not allowed").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	resp, err := h.userService.GetOIDCAuthorizationURL(ctx, redirectURI)
	if err != nil {
		logger.Errorf(ctx, "Failed to generate OIDC authorization URL: %v", err)
		appErr := errors.NewForbiddenError("OIDC authorization unavailable").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	// Bind the state nonce to this browser so an attacker cannot replay
	// their own authorization code into a victim's callback.
	setOIDCNonceCookie(c, resp.Nonce)
	setOIDCPKCECookie(c, resp.PKCEVerifier)

	c.JSON(http.StatusOK, resp)
}

// validateOIDCRedirectURI restricts the caller-supplied redirect_uri to
// the frontend's own origin (scheme + host + port) or a site-relative
// path ("/...", but not "//host" which browsers treat as another origin).
// Anything else would turn /auth/oidc/url into an open-redirect helper
// and feed an attacker-chosen redirect_uri to the IdP.
func validateOIDCRedirectURI(cfg *config.Config, req *http.Request, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return stderrors.New("redirect_uri is required")
	}
	if strings.HasPrefix(raw, "/") {
		if strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/\\") ||
			strings.ContainsAny(raw, "\\\r\n\t") {
			return stderrors.New("redirect_uri must be a site-relative path")
		}
		return nil
	}

	target, err := url.Parse(raw)
	if err != nil || !target.IsAbs() || target.Host == "" || target.User != nil {
		return stderrors.New("redirect_uri must be an absolute URL or a site-relative path")
	}

	base := frontendBaseURLFor(cfg)
	if base == "" {
		// No configured origin to compare against: fall back to the origin of
		// this very request. A browser sets Host from the URL it is talking to,
		// so a drive-by /auth/oidc?url?redirect_uri=https://evil cannot make
		// the comparison pass; only a caller that already controls the Host
		// header of its own request can, and that caller owns its session.
		// This keeps the SPA's absolute redirect_uri working on deployments
		// that never set FRONTEND_BASE_URL (refusing it broke OIDC login).
		base = requestOrigin(req)
	}
	if base == "" {
		return stderrors.New("redirect_uri must be a site-relative path when no frontend origin can be determined")
	}
	baseURL, err := url.Parse(base)
	if err != nil || baseURL.Host == "" {
		return stderrors.New("configured frontend base URL is invalid")
	}
	if !sameOriginURL(baseURL, target) {
		return stderrors.New("redirect_uri must share the frontend origin (scheme, host and port)")
	}
	return nil
}

// sameOriginURL compares scheme, hostname and effective port. Explicit
// default ports (https://x:443) are equivalent to the implicit ones.
func sameOriginURL(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	if !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	if !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	return effectiveURLPort(a) == effectiveURLPort(b)
}

func effectiveURLPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// setOIDCNonceCookie binds the OIDC state nonce to this browser so an
// attacker cannot replay their own authorization code into a victim's
// callback. Shared by /auth/oidc/url (JSON) and /auth/oidc/start (302).
func setOIDCNonceCookie(c *gin.Context, nonce string) {
	if nonce == "" {
		return
	}
	secure := secutils.TrustedProxyHTTPS(c.Request)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oidcNonceCookieName, nonce, oidcNonceCookieMaxAge, "/", "", secure, true)
}

func setOIDCPKCECookie(c *gin.Context, verifier string) {
	if verifier == "" {
		return
	}
	secure := secutils.TrustedProxyHTTPS(c.Request)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(oidcPKCECookieName, verifier, oidcNonceCookieMaxAge, "/", "", secure, true)
}

// oidcCallbackURL derives the absolute /auth/oidc/callback URL from the
// request's own origin (scheme + host), so external platforms can deep-link
// to /auth/oidc/start without supplying a redirect_uri.
func oidcCallbackURL(c *gin.Context, cfg *config.Config) string {
	if base := frontendBaseURLFor(cfg); base != "" {
		return base + "/api/v1/auth/oidc/callback"
	}
	return requestOrigin(c.Request) + "/api/v1/auth/oidc/callback"
}

// absoluteFrontendBaseURL reports whether a mailed link built from base can
// be opened from a mail client: an absolute http(s) URL. A host-relative or
// unsupported-scheme value silently produces no usable link (SendForUser
// logs and returns nil); under the verification gate that would lock the
// account the gate exists to protect, so registration refuses up front.
func absoluteFrontendBaseURL(base string) bool {
	parsed, err := url.Parse(strings.TrimSpace(base))
	if err != nil || parsed.Host == "" {
		return false
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// OIDCStart godoc
// @Summary      发起 OIDC 登录（直接 302）
// @Description  与 /auth/oidc/url 不同，此端点直接 302 重定向到 OIDC Provider 的授权页，
// @Description  无需前端 JS 介入。适用于外部平台（如企业门户）直接给出一个链接即可
// @Description  触发 OIDC 授权码流程，借助 IdP 的 SSO session 实现免再次输密码。
// @Tags         认证
// @Success      302
// @Router       /auth/oidc/start [get]
func (h *AuthHandler) OIDCStart(c *gin.Context) {
	ctx := c.Request.Context()
	resp, err := h.userService.GetOIDCAuthorizationURL(ctx, oidcCallbackURL(c, h.configInfo))
	if err != nil {
		logger.Errorf(ctx, "Failed to generate OIDC authorization URL: %v", err)
		appErr := errors.NewForbiddenError("OIDC authorization unavailable").WithDetails(err.Error())
		c.Error(appErr)
		return
	}
	setOIDCNonceCookie(c, resp.Nonce)
	setOIDCPKCECookie(c, resp.PKCEVerifier)
	c.Redirect(http.StatusFound, resp.AuthorizationURL)
}

// GetOIDCConfig godoc
// @Summary      获取OIDC登录配置
// @Description  返回OIDC是否启用以及provider展示名称，供前端决定是否展示OIDC登录入口
// @Tags         认证
// @Accept       json
// @Produce      json
// @Success      200  {object}  types.OIDCConfigResponse
// @Router       /auth/oidc/config [get]
func (h *AuthHandler) GetOIDCConfig(c *gin.Context) {
	providerDisplayName := ""
	enabled := false

	if h.configInfo != nil && h.configInfo.OIDCAuth != nil {
		enabled = h.configInfo.OIDCAuth.Enable
		providerDisplayName = strings.TrimSpace(h.configInfo.OIDCAuth.ProviderDisplayName)
	}

	c.JSON(http.StatusOK, &types.OIDCConfigResponse{
		Success:             true,
		Enabled:             enabled,
		ProviderDisplayName: providerDisplayName,
	})
}

// OIDCRedirectCallback godoc
// @Summary      OIDC登录重定向回调
// @Description  接收OIDC provider回调并由后端完成code交换，随后重定向回前端登录页
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        code   query string false "OIDC授权码"
// @Param        state  query string false "OIDC状态"
// @Param        error  query string false "OIDC错误码"
// @Success      302
// @Router       /auth/oidc/callback [get]
func (h *AuthHandler) OIDCRedirectCallback(c *gin.Context) {
	ctx := c.Request.Context()
	frontendRedirectURI := frontendBaseURLFor(h.configInfo) + "/"

	if providerError := strings.TrimSpace(c.Query("error")); providerError != "" {
		redirectURL := frontendRedirectURI + "#oidc_error=" + urlQueryEscape(providerError)
		if description := strings.TrimSpace(c.Query("error_description")); description != "" {
			redirectURL += "&oidc_error_description=" + urlQueryEscape(description)
		}
		c.Redirect(http.StatusFound, redirectURL)
		return
	}

	state := strings.TrimSpace(c.Query("state"))
	decodedState, err := decodeOIDCState(state, c.Request)
	if err != nil {
		logger.Errorf(ctx, "Failed to decode OIDC state: %v", err)
		c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_error="+urlQueryEscape("invalid_state"))
		return
	}
	// One-time use: clear the binding cookie as soon as it is checked.
	c.SetCookie(oidcNonceCookieName, "", -1, "/", "", false, true)
	c.SetCookie(oidcPKCECookieName, "", -1, "/", "", false, true)

	code := strings.TrimSpace(c.Query("code"))
	if code == "" {
		c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_error="+urlQueryEscape("missing_code"))
		return
	}

	resp, err := h.userService.LoginWithOIDC(
		ctx, code, strings.TrimSpace(decodedState.RedirectURI),
		h.resolveDefaultTenantMode(ctx), decodedState.PKCEVerifier,
	)
	if err != nil {
		logger.Errorf(ctx, "Failed to complete OIDC login via redirect callback: %v", err)
		c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_error="+urlQueryEscape("login_failed")+"&oidc_error_description="+urlQueryEscape(err.Error()))
		return
	}
	if !resp.Success {
		c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_error="+urlQueryEscape("login_failed")+"&oidc_error_description="+urlQueryEscape(resp.Message))
		return
	}

	// The callback runs in the IdP's navigation, outside the SPA's cross-tab
	// session lock. Writing the session cookies here could race an in-flight
	// refresh in another tab and leave the wrong pair in the jar, so the pair
	// is parked behind a single-use id; the SPA redeems it through
	// /auth/oidc/exchange, which runs inside its lock.
	handoff, err := h.oidcHandoffStore().put(ctx, resp)
	if err != nil {
		logger.Errorf(ctx, "Failed to store OIDC session hand-off: %v", err)
		c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_error="+urlQueryEscape("handoff_failed"))
		return
	}
	out := dto.NewAuthOIDCCallbackResponse(resp)
	out.Token = ""
	out.RefreshToken = ""
	out.Handoff = handoff
	payload, err := json.Marshal(out)
	if err != nil {
		logger.Errorf(ctx, "Failed to encode OIDC callback payload: %v", err)
		c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_error="+urlQueryEscape("payload_encode_failed"))
		return
	}

	c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_result="+urlQueryEscape(base64.RawURLEncoding.EncodeToString(payload)))
}

// oidcHandoffStore returns the hand-off store, creating it lazily so handlers
// built as literals in tests work too.
func (h *AuthHandler) oidcHandoffStore() oidcHandoffBackend {
	if h.oidcHandoff == nil {
		h.oidcHandoff = newOIDCHandoffStore()
	}
	return h.oidcHandoff
}

// ExchangeOIDCHandoff godoc
// @Summary      OIDC 回调会话兑换
// @Description  用重定向片段里的一次性 handoff 换取会话 cookie；每个 id 只能兑换一次。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      handler.oidcExchangeRequest  true  "handoff id"
// @Success      200      {object}  dto.AuthOIDCCallbackResponse  "登录成功"
// @Failure      401      {object}  errors.AppError  "handoff 无效或已过期"
// @Router       /auth/oidc/exchange [post]
func (h *AuthHandler) ExchangeOIDCHandoff(c *gin.Context) {
	var req oidcExchangeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	// Browser callers (Origin or Referer present, including a spoofed bearer
	// header) must come from our own origin. Non-browser API clients send
	// neither header; the hand-off id alone authenticates them and they may
	// keep the body-token contract.
	if !requireBrowserOrigin(c) {
		return
	}
	store := h.oidcHandoffStore()
	handoffID := strings.TrimSpace(req.Handoff)
	resp, ok, err := store.peek(c.Request.Context(), handoffID)
	if err != nil {
		c.Error(errors.NewServiceUnavailableError("OIDC session hand-off is temporarily unavailable"))
		return
	}
	if !ok {
		c.Error(errors.NewUnauthorizedError("OIDC session hand-off is invalid or expired"))
		return
	}
	if sessioncookie.WantsSessionTakeover(c.Request) && resp.User != nil {
		// Consume the hand-off before the bump+mint: a concurrent redemption
		// must not be able to bump the generation a second time after this
		// request already minted its pair.
		if _, taken, terr := store.take(c.Request.Context(), handoffID); terr != nil {
			c.Error(errors.NewServiceUnavailableError("OIDC session hand-off is temporarily unavailable"))
			return
		} else if !taken {
			c.Error(errors.NewUnauthorizedError("OIDC session hand-off is invalid or expired"))
			return
		}
		// The SPA is redeeming this hand-off while taking over a logout whose
		// outcome it never observed. The parked pair was minted during the IdP
		// callback — before this request existed — so it carries the old
		// generation and a late arrival of that logout could still revoke it.
		// Advance the generation (revoking the parked pair in the same
		// transaction) and mint a fresh pair at the new one; the old logout's
		// fenced teardown then no-ops.
		takeoverCtx := types.WithSessionTakeover(c.Request.Context())
		user, uerr := h.userService.GetUserByID(takeoverCtx, resp.User.ID)
		if uerr != nil && !stderrors.Is(uerr, service.ErrUserNotFound) {
			sessioncookie.Clear(c)
			c.Error(errors.NewServiceUnavailableError("OIDC session hand-off is temporarily unavailable"))
			return
		}
		if user == nil {
			// The parked session's user was deleted between callback and
			// redemption: a definitive rejection, not an outage.
			sessioncookie.Clear(c)
			c.Error(errors.NewUnauthorizedError("user not found"))
			return
		}
		// Minting for a disabled account would hand out a pair stamped with
		// the post-disable generation that becomes valid again the moment the
		// account is re-enabled. GenerateTokens enforces the same gate.
		if !user.IsActive {
			sessioncookie.Clear(c)
			c.Error(errors.NewUnauthorizedError("account is disabled"))
			return
		}
		accessToken, refreshToken, gerr := h.userService.GenerateTokens(takeoverCtx, user)
		if gerr != nil {
			sessioncookie.Clear(c)
			c.Error(errors.NewServiceUnavailableError("OIDC session hand-off is temporarily unavailable"))
			return
		}
		resp.Token = accessToken
		resp.RefreshToken = refreshToken
	} else {
		// The parked pair was minted during the IdP callback. A bulk revoke
		// that committed between callback and redemption (logout, password
		// reset, disable) already invalidated it; delivering it would apply a
		// dead session that fails on the very next /auth/me. A definitive
		// rejection consumes the hand-off and tells the SPA to sign in again;
		// an infrastructure failure keeps the hand-off in place (it is only
		// consumed below) and answers 503 so the redemption can be retried.
		if _, _, verr := h.userService.ValidateToken(c.Request.Context(), resp.Token); verr != nil {
			logger.Warnf(c.Request.Context(), "[oidc-handoff] parked session rejected: %v", verr)
			if stderrors.Is(verr, service.ErrSessionRejected) {
				if _, _, terr := store.take(c.Request.Context(), handoffID); terr != nil {
					c.Error(errors.NewServiceUnavailableError("OIDC session hand-off is temporarily unavailable"))
					return
				}
				c.Error(errors.NewUnauthorizedError("OIDC session hand-off is invalid or expired"))
				return
			}
			c.Error(errors.NewServiceUnavailableError("OIDC session hand-off is temporarily unavailable"))
			return
		}
		// Consume the hand-off; a concurrent redemption that got here first
		// leaves nothing to take.
		if _, taken, terr := store.take(c.Request.Context(), handoffID); terr != nil {
			c.Error(errors.NewServiceUnavailableError("OIDC session hand-off is temporarily unavailable"))
			return
		} else if !taken {
			c.Error(errors.NewUnauthorizedError("OIDC session hand-off is invalid or expired"))
			return
		}
	}
	out := dto.NewAuthOIDCCallbackResponse(resp)
	// A browser caller (even one spoofing the bearer header) receives the
	// session only through HttpOnly cookies: the hand-off id lived in the URL
	// fragment, which any script on the page can read. The native desktop
	// shell proves itself with its per-launch capability token and keeps the
	// pair in the body so its WebView never holds a usable cookie session.
	if sessionPairInBody(c) && sessioncookie.WantsBearerTransport(c.Request) {
		out.Token = resp.Token
		out.RefreshToken = resp.RefreshToken
	} else {
		sessioncookie.SetForced(c, resp.Token, resp.RefreshToken)
		out.Token = ""
		out.RefreshToken = ""
	}
	c.JSON(http.StatusOK, out)
}

type oidcExchangeRequest struct {
	Handoff string `json:"handoff" binding:"required"`
}

type oidcStatePayload struct {
	Nonce        string
	RedirectURI  string
	PKCEVerifier string
}

func decodeOIDCState(raw string, req *http.Request) (*oidcStatePayload, error) {
	payload, err := secutils.VerifyOIDCState(raw)
	if err != nil {
		return nil, err
	}
	cookieNonce, err := req.Cookie(oidcNonceCookieName)
	if err != nil || cookieNonce == nil || strings.TrimSpace(cookieNonce.Value) == "" {
		return nil, errors.NewValidationError("oidc nonce cookie missing")
	}
	if cookieNonce.Value != payload.Nonce {
		return nil, errors.NewValidationError("oidc nonce mismatch")
	}
	var verifier string
	if payload.PKCEEnabled {
		cookie, err := req.Cookie(oidcPKCECookieName)
		if err != nil || cookie == nil || cookie.Value == "" {
			return nil, errors.NewValidationError("oidc PKCE verifier cookie missing")
		}
		verifier = cookie.Value
	}
	return &oidcStatePayload{
		Nonce:        payload.Nonce,
		RedirectURI:  strings.TrimSpace(payload.RedirectURI),
		PKCEVerifier: verifier,
	}, nil
}

func urlQueryEscape(value string) string {
	replacer := strings.NewReplacer(
		"%", "%25",
		" ", "%20",
		"#", "%23",
		"&", "%26",
		"+", "%2B",
		"=", "%3D",
		"?", "%3F",
	)
	return replacer.Replace(value)
}

// Logout godoc
// @Summary      用户登出
// @Description  撤销当前访问令牌并登出
// @Tags         认证
// @Accept       json
// @Produce      json
// @Success      200  {object}  handler.MessageResponse  "登出成功"
// @Failure      400  {object}  errors.AppError         "请求参数错误"
// @Security     Bearer
// @Router       /auth/logout [post]
func (h *AuthHandler) Logout(c *gin.Context) {
	ctx := c.Request.Context()

	logger.Info(ctx, "Start user logout")

	// The session credential may arrive as an Authorization header (desktop
	// shell / CLI), the access cookie, or only the refresh cookie (the access
	// cookie has already expired). userService.Logout verifies the token's
	// signature and revokes every session for that user, so presenting any
	// one valid signed token is enough.
	//
	// This route is not behind the Auth middleware (logout must work once the
	// access cookie has expired), so the cookie path repeats the middleware's
	// same-origin check: a sibling-origin page must not be able to revoke a
	// user's sessions with a cross-site POST that carries the cookies.
	bearer, hasBearer := bearerToken(c)
	_, hasAccessCookie := sessioncookie.AccessToken(c.Request)
	_, hasRefreshCookie := sessioncookie.RefreshToken(c.Request)
	if (hasAccessCookie || hasRefreshCookie) && !sessioncookie.SameOriginRequest(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Forbidden: cross-site request rejected"})
		return
	}
	var candidates []string
	if hasBearer {
		candidates = append(candidates, bearer)
	}
	if token, ok := sessioncookie.AccessToken(c.Request); ok {
		candidates = append(candidates, token)
	}
	if token, ok := sessioncookie.RefreshToken(c.Request); ok {
		candidates = append(candidates, token)
	}

	revoked := false
	var revokeErr error
	var invalidErr error
	for _, token := range candidates {
		tokenRevoked, err := h.userService.Logout(ctx, token)
		if tokenRevoked {
			revoked = true
			break
		}
		if err == nil {
			// A fenced no-op: the credential was valid but its session
			// generation has already moved on, so there is nothing left for
			// it to revoke. Keep trying the remaining candidates — a later
			// one (e.g. the refresh cookie) may still hold a live session.
			continue
		}
		if stderrors.Is(err, service.ErrInvalidAuthToken) {
			// A credential that is not a token of ours (corrupt cookie, junk
			// bearer): there is no session it could end, so it is not a
			// revocation failure. Keep trying the remaining candidates.
			invalidErr = err
			continue
		}
		revokeErr = err
	}
	// Always expire the cookies: a logout whose token was already revoked
	// must still leave the browser signed out.
	sessioncookie.Clear(c)
	if !revoked && revokeErr != nil {
		logger.Warnf(ctx, "Failed to revoke token: %v", revokeErr)
		// Credentials were presented and the revocation failed in the
		// backend: the server-side session lives on. Answering 200 would
		// tell the client the logout succeeded when it did not — the SPA
		// would settle its session marker as ended while the tokens remain
		// valid. The cookies are still expired above, so the browser is
		// signed out either way; the 503 tells the client this attempt
		// failed so it keeps its conservative unsettled state.
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"success": false,
			"message": "Logout failed; the session may still be active. Please retry.",
		})
		return
	}
	if !revoked && invalidErr != nil {
		logger.Warnf(ctx, "Logout presented no valid session token: %v", invalidErr)
	}

	logger.Info(ctx, "User logged out successfully")
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Logout successful",
	})
}

// RefreshToken godoc
// @Summary      刷新令牌
// @Description  使用刷新令牌获取新的访问令牌
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      object{refreshToken=string}  true  "刷新令牌"
// @Success      200      {object}  handler.RefreshTokenResponse       "新令牌"
// @Failure      401      {object}  errors.AppError              "令牌无效"
// @Router       /auth/refresh [post]
func (h *AuthHandler) RefreshToken(c *gin.Context) {
	ctx := c.Request.Context()

	// Both branches below set fresh session cookies on success: a browser
	// request must be same-origin whether it carries a cookie or a body token.
	if !requireBrowserOrigin(c) {
		return
	}

	logger.Info(ctx, "Start token refresh")

	var req struct {
		RefreshToken string `json:"refreshToken"`
	}

	// The body is optional: the web SPA sends no refresh token and relies on
	// the HttpOnly refresh cookie, while API clients and the desktop shell
	// keep posting the token they hold.
	if err := c.ShouldBindJSON(&req); err != nil && !stderrors.Is(err, io.EOF) {
		logger.Error(ctx, "Failed to parse refresh token request", err)
		appErr := errors.NewValidationError("Invalid refresh token request").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	refreshToken := strings.TrimSpace(req.RefreshToken)
	fromCookie := false
	if refreshToken == "" {
		if cookieToken, ok := sessioncookie.RefreshToken(c.Request); ok {
			// This route is not behind the Auth middleware (refresh must work
			// without a valid access token), so the cookie path repeats its
			// same-origin check: a sibling-origin page must not be able to
			// rotate the session cookies with a cross-site POST.
			if !sessioncookie.SameOriginRequest(c.Request) {
				c.JSON(http.StatusForbidden, gin.H{"error": "Forbidden: cross-site request rejected"})
				return
			}
			refreshToken = cookieToken
			fromCookie = true
		}
	}
	if refreshToken == "" {
		appErr := errors.NewUnauthorizedError("Token refresh failed").WithDetails("refresh token is required")
		c.Error(appErr)
		return
	}

	// Call service to refresh token
	accessToken, newRefreshToken, err := h.userService.RefreshToken(ctx, refreshToken)
	if err != nil {
		logger.Errorf(ctx, "Failed to refresh token: %v", err)
		// Do not clear the cookies here: with two tabs racing on the same
		// refresh cookie, the losing request fails while the winner has
		// already written the rotated pair. An expiring Set-Cookie from the
		// loser would wipe the winner's fresh session. Dead cookies are
		// cleaned up by the client's logout flow instead.
		appErr := errors.NewUnauthorizedError("Token refresh failed").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	sessioncookie.Set(c, accessToken, newRefreshToken)
	logger.Info(ctx, "Token refreshed successfully")
	// A refresh driven by the HttpOnly cookie must never echo the new tokens
	// to page script; only the legacy body-token flow returns them.
	if fromCookie || sessioncookie.ShouldWithholdTokens(c.Request) {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "Token refreshed successfully",
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success":       true,
		"message":       "Token refreshed successfully",
		"access_token":  accessToken,
		"refresh_token": newRefreshToken,
	})
}

// GetCurrentUser godoc
// @Summary      获取当前用户信息
// @Description  获取当前登录用户的详细信息
// @Tags         认证
// @Accept       json
// @Produce      json
// @Success      200  {object}  handler.DataResponse{data=handler.CurrentUserData}  "用户信息"
// @Failure      401  {object}  errors.AppError         "未授权"
// @Security     Bearer
// @Router       /auth/me [get]
func (h *AuthHandler) GetCurrentUser(c *gin.Context) {
	ctx := c.Request.Context()

	// Get current user from service (which extracts from context)
	user, err := h.userService.GetCurrentUser(ctx)
	if err != nil {
		logger.Errorf(ctx, "Failed to get current user: %v", err)
		appErr := errors.NewUnauthorizedError("Failed to get user information").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	// Get tenant information for the *active* tenant (the one the
	// auth middleware resolved against the X-Tenant-ID header), not
	// the user's home tenant. user.TenantID is the row stored on the
	// users table at signup time and never changes; reading it here
	// would make /auth/me always return the home tenant even after
	// the user switched into a peer tenant. The frontend then re-keys
	// `authStore.tenant.id` to the home tenant, and every UI gate
	// computed against it (currentTenantRole, isOwner, ...) leaks
	// the wrong role. Pull the active tenant id from context instead.
	var tenant *types.Tenant
	activeTenantID, _ := types.TenantIDFromContext(ctx)
	if activeTenantID == 0 {
		activeTenantID = user.TenantID
	}
	if activeTenantID > 0 {
		tenant, err = h.tenantService.GetTenantByID(ctx, activeTenantID)
		if err != nil {
			logger.Warnf(ctx, "Failed to get tenant info for user %s, tenant ID %d: %v", user.ID, activeTenantID, err)
			// Don't fail the request if tenant info is not available
		}
	}
	userInfo := user.ToUserInfo()
	userInfo.CanAccessAllTenants = user.CanAccessAllTenants && h.configInfo.Tenant.EnableCrossTenantAccess
	// 同步返回当前用户的 memberships，让前端在页面刷新（仅命中 /auth/me）
	// 后也能恢复 currentTenantRole，避免角色信息只在 login 那一刻可用。
	memberships := h.userService.BuildLoginMemberships(ctx, user, tenant)
	canCreateTenant := user.CanAccessAllTenants ||
		resolveTenantSelfServiceCreationEnabled(ctx, h.configInfo, h.systemSettingSvc)
	autoAcceptInvitation := h.systemSettingSvc != nil &&
		h.systemSettingSvc.GetBool(ctx, "tenant.auto_accept_invitation", "WEKNORA_TENANT_AUTO_ACCEPT_INVITATION", false)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"user":                userInfo,
			"preference_defaults": gin.H{"browser_search_instructions": types.DefaultBrowserSearchInstructions},
			"tenant":              dto.NewTenantResponse(ctx, tenant),
			"memberships":         memberships,
			"tenant_required":     tenant == nil,
			"capabilities": gin.H{
				"can_create_tenant":      canCreateTenant,
				"auto_accept_invitation": autoAcceptInvitation,
			},
		},
	})
}

// updateMyPreferencesRequest is the body for PUT /auth/me/preferences.
// Fields are pointers so the handler can distinguish "key not present"
// (preserve existing value) from "explicit false". See
// types.UserPreferences for the persistence-layer counterpart.
type updateMyPreferencesRequest struct {
	BrowserSearchInstructions *string `json:"browser_search_instructions" binding:"omitempty,max=4000"`
	// LastActiveTenantID lets clients persist "after a fresh login,
	// drop me back into this workspace" across devices. The SPA sends
	// this after every tenant switch; POST /auth/switch-tenant records
	// the same preference server-side. Send a positive workspace id to
	// set / replace, or 0 to clear. Membership is validated at next
	// login, not here. Nil = field omitted from the PATCH and stays
	// untouched.
	LastActiveTenantID *uint64 `json:"last_active_tenant_id"`
}

// UpdateMyPreferences godoc
// @Summary      更新当前用户的个性化设置
// @Description  按 PATCH 语义合并用户偏好（仅覆盖请求体里出现的字段，其余字段保持不变），
// @Description  数据存放在 users.preferences (JSON)，跨设备/浏览器自动同步。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      updateMyPreferencesRequest  true  "Preferences patch"
// @Success      200      {object}  handler.DataResponse{data=types.UserPreferences}      "更新后的偏好"
// @Failure      400      {object}  errors.AppError             "请求参数错误"
// @Failure      401      {object}  errors.AppError             "未授权"
// @Security     Bearer
// @Router       /auth/me/preferences [put]
func (h *AuthHandler) UpdateMyPreferences(c *gin.Context) {
	ctx := c.Request.Context()

	user, err := h.userService.GetCurrentUser(ctx)
	if err != nil {
		appErr := errors.NewUnauthorizedError("Failed to get user information").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	var req updateMyPreferencesRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		appErr := errors.NewValidationError("Invalid preferences request").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	patch := types.UserPreferences{
		LastActiveTenantID:        req.LastActiveTenantID,
		BrowserSearchInstructions: req.BrowserSearchInstructions,
	}
	prefs, err := h.userService.UpdateUserPreferences(ctx, user.ID, patch)
	if err != nil {
		logger.Errorf(ctx, "Failed to update preferences for user %s: %v", user.ID, err)
		appErr := errors.NewBadRequestError("Failed to update preferences").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    prefs,
	})
}

// ChangePassword godoc
// @Summary      修改密码
// @Description  修改当前用户的登录密码。新密码须满足 8–32 位且同时包含字母与数字；开启复杂密码后还需包含大小写与特殊字符。成功后所有会话被撤销，需重新登录。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      object{old_password=string,new_password=string}  true  "密码修改请求"
// @Success      200      {object}  handler.MessageResponse                           "修改成功"
// @Failure      400      {object}  errors.AppError                                  "请求参数错误"
// @Security     Bearer
// @Router       /auth/change-password [post]
func (h *AuthHandler) ChangePassword(c *gin.Context) {
	ctx := c.Request.Context()

	logger.Info(ctx, "Start password change")

	var req struct {
		OldPassword string `json:"old_password" binding:"required"`
		NewPassword string `json:"new_password" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		logger.Error(ctx, "Failed to parse password change request", err)
		appErr := errors.NewValidationError("Invalid password change request").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	// Get current user
	user, err := h.userService.GetCurrentUser(ctx)
	if err != nil {
		logger.Errorf(ctx, "Failed to get current user: %v", err)
		appErr := errors.NewUnauthorizedError("Failed to get user information").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	// Change password. Policy is enforced in the service after the old
	// password is verified so a wrong current credential is not masked
	// by a complexity error.
	err = h.userService.ChangePassword(ctx, user.ID, req.OldPassword, req.NewPassword)
	if err != nil {
		switch {
		case service.IsPasswordPolicyError(err):
			appErr := errors.NewValidationError("Password policy violation").
				WithDetails(service.DetailPasswordPolicy)
			_ = c.Error(appErr)
			return
		case stderrors.Is(err, service.ErrInvalidOldPassword):
			appErr := errors.NewBadRequestError("Current password is incorrect").
				WithDetails(service.DetailInvalidOldPassword)
			c.Error(appErr)
			return
		case stderrors.Is(err, service.ErrSamePassword):
			appErr := errors.NewValidationError("New password must differ from current password").
				WithDetails(service.DetailSamePassword)
			c.Error(appErr)
			return
		default:
			logger.Errorf(ctx, "Failed to change password: %v", err)
			appErr := errors.NewBadRequestError("Password change failed").WithDetails(err.Error())
			c.Error(appErr)
			return
		}
	}

	logger.Infof(ctx, "Password changed successfully for user: %s", user.ID)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Password changed successfully",
	})
}

// GetAuthConfig godoc
// @Summary      获取认证配置
// @Description  返回当前部署的注册模式、密码复杂度开关、注册邮箱域名白名单与邮件/验证码开关，供前端决定是否展示注册入口、提示允许的邮箱域并在提交前做同样校验
// @Tags         认证
// @Accept       json
// @Produce      json
// @Success      200  {object}  handler.GetAuthConfigResponse  "认证配置"
// @Router       /auth/config [get]
//
// GetAuthConfig is intentionally a no-auth endpoint: the frontend reads
// it on app load to decide whether to show the Register tab and which
// password complexity rules to apply. We expose only what the UI
// strictly needs; other config stays internal.
func (h *AuthHandler) GetAuthConfig(c *gin.Context) {
	// Same source-of-truth as Register's gate, so the UI hide-the-button
	// signal can never disagree with the API enforcement signal.
	mode := h.resolveRegistrationMode(c.Request.Context())

	complexPasswordEnabled := service.ResolveComplexPasswordEnabled(
		c.Request.Context(),
		h.configInfo,
		h.systemSettingSvc,
	)
	// mail_enabled lets the forgot-password page warn that no email can be
	// delivered. It must not gate anything else: the request endpoint stays
	// indistinguishable for known and unknown addresses.
	mailEnabled := false
	registrationOTP := false
	allowedEmailDomains := []string{}
	if h.systemSettingSvc != nil {
		mailEnabled = h.systemSettingSvc.GetBool(
			c.Request.Context(), "mail.enabled", "WEKNORA_MAIL_ENABLED", false,
		)
		registrationOTP = h.systemSettingSvc.GetBool(
			c.Request.Context(), service.RegistrationOTPSettingKey, "", false,
		)
		// Same source of truth as the registration gate: the public
		// allowlist lets the form show the permitted domains and refuse a
		// rejected address before spending a request (or a mail code).
		if list := h.systemSettingSvc.GetStringList(
			c.Request.Context(), allowedEmailDomainsKey, "AUTH_ALLOWED_EMAIL_DOMAINS", nil,
		); len(list) > 0 {
			allowedEmailDomains = list
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success":                  true,
		"registration_mode":        mode,
		"complex_password_enabled": complexPasswordEnabled,
		"mail_enabled":             mailEnabled,
		"registration_otp":         registrationOTP,
		"allowed_email_domains":    allowedEmailDomains,
	})
}

// SwitchTenant godoc
// @Summary      切换激活空间
// @Description  为当前用户在目标空间重新签发访问令牌；要求该用户在目标空间存在 active 成员关系（跨租户超级用户除外）。
// @Description  成功换签会把目标空间写入「最近活跃租户」偏好，下次登录与 refresh 都落在该空间（refresh JWT 不含 tenant_id）。
// @Description  该偏好是账号级的：一次换签会改变该用户所有设备的下次登录/refresh 落点。偏好写入失败则整次换签失败，不会发出新 token。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      object{tenant_id=integer,refresh_token=string}  true  "切换请求"
// @Success      200      {object}  types.LoginResponse
// @Failure      400      {object}  errors.AppError  "参数错误"
// @Failure      403      {object}  errors.AppError  "无该空间成员关系或偏好写入失败"
// @Security     Bearer
// @Router       /auth/switch-tenant [post]
//
// SwitchTenant is the v1 backend hook for the tenant-switcher UI added
// in PR 3. The current PR ships the endpoint so multi-tenant tests can
// exercise the membership flow end-to-end before the frontend lands.
func (h *AuthHandler) SwitchTenant(c *gin.Context) {
	ctx := c.Request.Context()

	var req struct {
		TenantID     uint64 `json:"tenant_id"     binding:"required"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		appErr := errors.NewValidationError("Invalid workspace switch request").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	user, err := h.userService.GetCurrentUser(ctx)
	if err != nil || user == nil {
		appErr := errors.NewUnauthorizedError("not authenticated")
		c.Error(appErr)
		return
	}

	refreshToken := strings.TrimSpace(req.RefreshToken)
	if refreshToken == "" {
		// Cookie-driven browser sessions do not send the refresh token in
		// the body; use the HttpOnly cookie so the old session is revoked.
		if cookieToken, ok := sessioncookie.RefreshToken(c.Request); ok {
			refreshToken = cookieToken
		}
	}

	resp, err := h.userService.SwitchTenant(ctx, user, req.TenantID, refreshToken)
	if err != nil {
		logger.Errorf(ctx, "SwitchTenant failed user=%s target=%d: %v", user.ID, req.TenantID, err)
		appErr := errors.NewForbiddenError("workspace switch failed").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	sessioncookie.Set(c, resp.Token, resp.RefreshToken)
	out := dto.NewAuthLoginResponse(resp)
	if types.AuthTransportFromContext(ctx) == types.AuthTransportCookie || sessioncookie.ShouldWithholdTokens(c.Request) {
		out.Token = ""
		out.RefreshToken = ""
	}
	c.JSON(http.StatusOK, out)
}

// @Summary      自动初始化（Lite 桌面版）
// @Description  Lite 版专用：首次启动时自动创建默认用户和空间并返回令牌，首次及后续启动均须通过桌面原生凭据认证，免除手动注册/登录流程
// @Tags         认证
// @Accept       json
// @Produce      json
// @Success      200  {object}  types.LoginResponse
// @Failure      403  {object}  errors.AppError  "非 Lite 版本"
// @Router       /auth/auto-setup [post]
func (h *AuthHandler) AutoSetup(c *gin.Context) {
	ctx := c.Request.Context()

	if !requireBrowserOrigin(c) {
		return
	}

	if Edition != "lite" {
		appErr := errors.NewForbiddenError("auto-setup is only available in lite edition")
		c.Error(appErr)
		return
	}

	if !desktopCapabilityPresent(c) {
		_ = c.Error(errors.NewUnauthorizedError("desktop authentication is required"))
		return
	}

	const defaultEmail = "admin@weknora.local"

	user, _ := h.userService.GetUserByEmail(ctx, defaultEmail)
	if user == nil {
		logger.Info(ctx, "Auto-setup: creating default user and tenant for lite edition")

		randomBytes := make([]byte, 24)
		if _, err := rand.Read(randomBytes); err != nil {
			appErr := errors.NewInternalServerError("auto-setup failed: unable to generate credentials")
			c.Error(appErr)
			return
		}
		randomPassword := base64.RawURLEncoding.EncodeToString(randomBytes)
		randomUsername := fmt.Sprintf("user_%s", base64.RawURLEncoding.EncodeToString(randomBytes[:6]))

		// The bootstrap account is created by the desktop app itself with a
		// synthetic address, exactly like an administrator-provisioned
		// account: it starts verified so enabling
		// auth.require_email_verification can never lock the one-time setup
		// user out once the setup session ends.
		_, err := h.userService.Register(ctx, &types.RegisterRequest{
			Username:             randomUsername,
			Email:                defaultEmail,
			Password:             randomPassword,
			EmailAlreadyVerified: true,
		})
		if err != nil {
			logger.Errorf(ctx, "Auto-setup: failed to register default user: %v", err)
			appErr := errors.NewInternalServerError("auto-setup failed").WithDetails(err.Error())
			c.Error(appErr)
			return
		}
		user, _ = h.userService.GetUserByEmail(ctx, defaultEmail)
		if user == nil {
			appErr := errors.NewInternalServerError("auto-setup failed: user not found after registration")
			c.Error(appErr)
			return
		}
	}

	accessToken, refreshToken, err := h.userService.GenerateTokens(ctx, user)
	if err != nil {
		logger.Errorf(ctx, "Auto-setup: failed to generate tokens: %v", err)
		appErr := errors.NewInternalServerError("auto-setup failed").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	tenant, _ := h.tenantService.GetTenantByID(ctx, user.TenantID)

	logger.Info(ctx, "Auto-setup: completed successfully")
	sessioncookie.Set(c, accessToken, refreshToken)
	out := dto.NewAuthLoginResponse(&types.LoginResponse{
		Success:      true,
		Message:      "Auto-setup successful",
		User:         user,
		ActiveTenant: tenant,
		Memberships: []types.Membership{{
			TenantID:   user.TenantID,
			TenantName: tenantNameOrEmpty(tenant),
			Role:       types.TenantRoleOwner,
		}},
		Token:        accessToken,
		RefreshToken: refreshToken,
	})
	if sessioncookie.ShouldWithholdTokens(c.Request) {
		out.Token = ""
		out.RefreshToken = ""
	}
	c.JSON(http.StatusOK, out)
}

// tenantNameOrEmpty returns t.Name when t is non-nil, "" otherwise.
// Used by AutoSetup to populate Membership.TenantName without crashing
// if the tenant lookup failed.
func tenantNameOrEmpty(t *types.Tenant) string {
	if t == nil {
		return ""
	}
	return t.Name
}

// ValidateToken godoc
// @Summary      验证令牌
// @Description  验证访问令牌是否有效
// @Tags         认证
// @Accept       json
// @Produce      json
// @Success      200  {object}  handler.ValidateTokenResponse  "令牌有效"
// @Failure      401  {object}  errors.AppError         "令牌无效"
// @Security     Bearer
// @Router       /auth/validate [get]
func (h *AuthHandler) ValidateToken(c *gin.Context) {
	ctx := c.Request.Context()

	logger.Info(ctx, "Start token validation")

	// Authorization header keeps working for API clients; browser sessions
	// carry the token in the HttpOnly access cookie instead.
	token, ok := bearerToken(c)
	if !ok {
		token, ok = sessioncookie.AccessToken(c.Request)
	}
	if !ok {
		logger.Error(ctx, "Missing session credential")
		appErr := errors.NewValidationError("Authorization header is required")
		c.Error(appErr)
		return
	}

	// Validate token
	user, _, err := h.userService.ValidateToken(ctx, token)
	if err != nil {
		logger.Errorf(ctx, "Failed to validate token: %v", err)
		appErr := errors.NewUnauthorizedError("Token validation failed").WithDetails(err.Error())
		c.Error(appErr)
		return
	}

	logger.Infof(ctx, "Token validated successfully for user: %s", user.ID)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Token is valid",
		"user":    user.ToUserInfo(),
	})
}

// SessionStatusResponse is the anonymous session probe payload.
type SessionStatusResponse struct {
	Success       bool `json:"success"`
	Authenticated bool `json:"authenticated"`
	// Refreshable is true when no valid access token was presented but a
	// refresh cookie is present, telling the SPA to attempt one refresh.
	Refreshable bool `json:"refreshable"`
}

// GetSessionStatus godoc
// @Summary      会话状态探测
// @Description  探测当前请求是否持有有效的访问令牌（Bearer 头或 HttpOnly access cookie），以及是否存在可用于刷新的 refresh cookie。始终返回 200，供 SPA 启动时判断登录态而无需触发 401 刷新路径
// @Tags         认证
// @Accept       json
// @Produce      json
// @Success      200  {object}  handler.SessionStatusResponse  "会话状态"
// @Router       /auth/session [get]
//
// GetSessionStatus reports whether the caller currently holds a valid access
// token (Bearer header or access cookie) and whether a refresh cookie is
// present. It always answers 200 so the SPA can probe the cookie session on
// boot without triggering the 401-refresh path.
func (h *AuthHandler) GetSessionStatus(c *gin.Context) {
	ctx := c.Request.Context()
	authenticated := false
	token, ok := bearerToken(c)
	if !ok {
		token, ok = sessioncookie.AccessToken(c.Request)
	}
	if ok {
		if user, _, err := h.userService.ValidateToken(ctx, token); err == nil && user != nil {
			authenticated = true
		}
	}
	_, refreshable := sessioncookie.RefreshToken(c.Request)
	c.JSON(http.StatusOK, SessionStatusResponse{
		Success:       true,
		Authenticated: authenticated,
		Refreshable:   !authenticated && refreshable,
	})
}

// requireBrowserOrigin permits the request only when it is not a browser
// cross-site request that would set session cookies. Non-browser clients
// (CLI, SDK) send no Origin/Referer and are unaffected. A browser always
// sends Origin on unsafe methods, so if we see one it must match us.
func requireBrowserOrigin(c *gin.Context) bool {
	if sessioncookie.SameOriginOrNonBrowser(c.Request) {
		return true
	}
	c.JSON(http.StatusForbidden, gin.H{"error": "Forbidden: cross-site request rejected"})
	return false
}

// bearerToken extracts the Bearer token from the Authorization header.
func bearerToken(c *gin.Context) (string, bool) {
	authHeader := c.GetHeader("Authorization")
	if !strings.HasPrefix(authHeader, "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
	if token == "" {
		return "", false
	}
	return token, true
}
