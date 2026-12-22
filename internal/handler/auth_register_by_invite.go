package handler

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/handler/dto"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// registerByInviteRequest is the body for /auth/register-by-invite.
//
// Email is collected from the invitee themselves: share-link rows have
// no specific invitee, so we cannot pre-bind any address. The token
// IS the authorisation; the email is whatever account the invitee
// wants to register.
type registerByInviteRequest struct {
	Token    string `json:"token"    binding:"required"`
	Email    string `json:"email"    binding:"required,email"`
	Username string `json:"username" binding:"required"`
	Password string `json:"password" binding:"required,min=6"`
	OTP      string `json:"otp,omitempty"`
	// BootstrapToken carries the deployment's WEKNORA_BOOTSTRAP_SYSTEM_ADMIN_TOKEN.
	// Invite-only deployments cannot use self-serve registration, so this is
	// their only route to promote the first system administrator.
	BootstrapToken string `json:"bootstrap_token,omitempty"`
}

// invitationLookupResponse is the public projection of a share-link
// row returned by /auth/invitations/lookup. Kept narrow on purpose:
// just enough for the registration page to render context ("X invited
// you to Y") without exposing inviter audit fields.
type invitationLookupResponse struct {
	TenantID   uint64           `json:"tenant_id"`
	TenantName string           `json:"tenant_name,omitempty"`
	Role       types.TenantRole `json:"role"`
	ExpiresAt  string           `json:"expires_at"`
}

// invitationLookupRequest carries the token in the request body
// instead of the URL path: GET /auth/invitations/:token would have
// landed the plaintext token in access logs, browser history, and
// tracing spans. POST + body keeps the token out of those surfaces
// at the cost of "this endpoint reads, why is it POST" — worth it
// because the token is the sole authorisation for registration.
type invitationLookupRequest struct {
	Token string `json:"token" binding:"required"`
}

// LookupInvitationByToken godoc
// @Summary      解析共享邀请链接 token
// @Description  根据邀请链接中的 token 返回邀请上下文（空间名 / 角色 / 过期时间），
// @Description  供注册页展示。无认证；token 无效或被撤销返回 410。
// @Description  使用 POST + body 而非 GET + path，避免 token 落入访问日志 / 浏览器历史 / tracing。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      invitationLookupRequest  true  "邀请 token"
// @Success      200      {object}  invitationLookupResponse
// @Failure      410      {object}  apperrors.AppError  "链接无效或已撤销"
// @Router       /auth/invitations/lookup [post]
func (h *AuthHandler) LookupInvitationByToken(c *gin.Context) {
	ctx := c.Request.Context()

	if h.invitationSvc == nil {
		c.Error(apperrors.NewInternalServerError("invitation service unavailable"))
		return
	}

	var req invitationLookupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewValidationError("token is required").WithDetails(err.Error()))
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		c.Error(apperrors.NewValidationError("token is required"))
		return
	}

	inv, err := h.invitationSvc.LookupByToken(ctx, token)
	if err != nil {
		// Collapse "unknown / expired / revoked" into 410 to avoid
		// leaking which slot a stolen token used to occupy.
		c.Error(&apperrors.AppError{
			Code:     apperrors.ErrNotFound,
			Message:  "invitation link is invalid or has been revoked",
			HTTPCode: http.StatusGone,
		})
		return
	}

	resp := invitationLookupResponse{
		TenantID:  inv.TenantID,
		Role:      inv.Role,
		ExpiresAt: inv.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
	}
	if tenant, terr := h.tenantService.GetTenantByID(ctx, inv.TenantID); terr == nil && tenant != nil {
		resp.TenantName = tenant.Name
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    resp,
	})
}

// RegisterByInvite godoc
// @Summary      使用共享链接注册
// @Description  通过共享邀请链接 token 完成注册，仅 self_serve / invite_register 模式允许。
// @Description  注册者自填邮箱（与 token 不绑定）；注册成功后自动加入对应空间。
// @Description  可选的 bootstrap_token 携带 WEKNORA_BOOTSTRAP_SYSTEM_ADMIN_TOKEN，使 invite_register 部署也能提升首个系统管理员。
// @Description  启用 auth.registration_otp 时先校验邮箱验证码，再查询邀请链接状态。服务端确认有效的首管理员 bootstrap 凭据可跳过验证码。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      registerByInviteRequest  true  "邀请注册请求"
// @Success      201      {object}  types.LoginResponse
// @Failure      400      {object}  apperrors.AppError  "请求参数错误"
// @Failure      403      {object}  apperrors.AppError  "注册功能已禁用或邮箱域不在白名单内"
// @Failure      409      {object}  apperrors.AppError  "邮箱已注册"
// @Failure      410      {object}  apperrors.AppError  "链接无效或已撤销"
// @Router       /auth/register-by-invite [post]
//
// RegisterByInvite requires both an enabled registration mode and a valid token.
func (h *AuthHandler) RegisterByInvite(c *gin.Context) {
	ctx := c.Request.Context()

	if !requireBrowserOrigin(c) {
		return
	}

	mode := h.resolveRegistrationMode(ctx)
	if mode != config.AuthRegistrationModeSelfServe && mode != config.AuthRegistrationModeInviteRegister {
		_ = c.Error(apperrors.NewForbiddenError("Registration is disabled"))
		return
	}

	if h.invitationSvc == nil {
		c.Error(apperrors.NewInternalServerError("invitation service unavailable"))
		return
	}

	var req registerByInviteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(apperrors.NewValidationError("Invalid registration parameters").WithDetails(err.Error()))
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	req.Username = strings.TrimSpace(req.Username)
	// Password is intentionally NOT sanitized: SanitizeForLog strips
	// \n, \r, \t and control chars to make a string safe to write into
	// a log line — applying it to a real password would silently
	// rewrite the stored credential and lock the user out. Passwords
	// must never be logged, so they don't need that defence here.
	if req.Token == "" || req.Email == "" || req.Username == "" || req.Password == "" {
		c.Error(apperrors.NewValidationError("token, email, username and password are required"))
		return
	}

	// Email-domain allowlist (auth.allowed_email_domains), same gate as
	// POST /auth/register: a leaked invitation link must not open
	// registration to arbitrary email domains when the operator has
	// restricted them. Checked before the token lookup so rejected
	// domains do no database work.
	if !emailDomainAllowed(req.Email, h.resolveAllowedEmailDomains(ctx)) {
		logger.Warn(ctx, "register-by-invite: rejected by auth.allowed_email_domains")
		_ = c.Error(apperrors.NewForbiddenError("Registration is not open to this email domain"))
		return
	}

	registerReq := &types.RegisterRequest{
		Username:           req.Username,
		Email:              req.Email,
		Password:           req.Password,
		OTP:                req.OTP,
		BootstrapToken:     req.BootstrapToken,
		TenantProvisioning: types.TenantProvisioningTenantless,
	}
	// Verify mailbox control before revealing invitation state. Preparing
	// a challenge leaves consumption to the account-creation transaction.
	otpPassed, otpErr := h.prepareRegistrationOTP(ctx, req.Email, req.OTP, registerReq)
	if otpErr != nil {
		if !reportRegistrationOTPError(c, otpErr) {
			logger.Warn(ctx, "[registration-otp] invited registration verification failed")
			_ = c.Error(apperrors.NewInternalServerError("Registration verification is unavailable"))
		}
		return
	}

	inv, err := h.invitationSvc.LookupByToken(ctx, req.Token)
	if err != nil {
		c.Error(&apperrors.AppError{
			Code:     apperrors.ErrNotFound,
			Message:  "invitation link is invalid or has been revoked",
			HTTPCode: http.StatusGone,
		})
		return
	}

	if err := service.ValidatePasswordPolicy(req.Password, h.complexPasswordEnabled(ctx)); err != nil {
		logger.Error(ctx, "Invalid password policy")
		_ = c.Error(apperrors.NewValidationError(err.Error()))
		return
	}

	// If the email already has an account we shouldn't quietly succeed
	// here: register would fail with a duplicate-email error, but the
	// share-link flow is "create new account + join tenant", not "join
	// my existing account". Surface 409 so the SPA can prompt them to
	// log in instead, and the invitation can be applied to their
	// existing account via /me/invitations once we wire that path.
	if existing, _ := h.userService.GetUserByEmail(ctx, req.Email); existing != nil {
		c.Error(apperrors.NewConflictError(
			"this email already has an account; please log in to join the workspace"))
		return
	}

	// Same guard as POST /auth/register: never create an account the gate
	// would lock while no verification mail can be built.
	if !otpPassed && h.verificationSvc != nil && h.verificationSvc.Required(ctx) &&
		!absoluteFrontendBaseURL(frontendBaseURLFor(h.configInfo)) {
		logger.Error(ctx, "register-by-invite blocked: auth.require_email_verification is enabled "+
			"but FRONTEND_BASE_URL is not absolute")
		_ = c.Error(apperrors.NewServiceUnavailableError(
			"Email verification is enabled but the verification link cannot be built; contact the administrator"))
		return
	}

	user, err := h.userService.Register(ctx, registerReq)
	if err != nil {
		if reportRegistrationOTPError(c, err) {
			return
		}
		if registerReq.RegistrationOTPRequired &&
			!errors.Is(err, service.ErrUserEmailExists) &&
			!errors.Is(err, service.ErrUserUsernameExists) {
			logger.Warn(ctx, "[registration-otp] invited account creation failed after code verification")
			_ = c.Error(apperrors.NewInternalServerError("Registration verification is unavailable"))
			return
		}
		logger.Errorf(ctx, "register-by-invite: user create failed (email ref: %s): %v",
			secutils.RedactEmail(req.Email), err)
		c.Error(apperrors.NewBadRequestError(err.Error()))
		return
	}

	// The invited tenant becomes the user's initial/default tenant. No
	user.TenantID = inv.TenantID
	if err := h.userService.SetUserTenantID(ctx, user.ID, inv.TenantID); err != nil {
		logger.Errorf(ctx, "register-by-invite: failed to set home tenant for user %s: %v", user.ID, err)
		_ = h.userService.DeleteUser(ctx, user.ID)
		if registerReq.RegistrationOTPRequired {
			c.Error(apperrors.NewInternalServerError("Registration verification is unavailable"))
		} else {
			c.Error(apperrors.NewInternalServerError("failed to finalise invited account").WithDetails(err.Error()))
		}
		return
	}

	if _, err := h.invitationSvc.AcceptByToken(ctx, req.Token, user.ID); err != nil {
		// Race: link was revoked between Lookup and Accept. Keep the new
		// account, but restore it to tenantless so it does not point at a
		// tenant for which no membership was created. If even that repair
		// fails, remove the half-provisioned identity.
		logger.Errorf(ctx, "register-by-invite: accept failed for user %s: %v", user.ID, err)
		user.TenantID = 0
		if rollbackErr := h.userService.SetUserTenantID(ctx, user.ID, 0); rollbackErr != nil {
			logger.Errorf(ctx, "register-by-invite: failed to restore tenantless user %s: %v", user.ID, rollbackErr)
			_ = h.userService.DeleteUser(ctx, user.ID)
		}
		c.Error(&apperrors.AppError{
			Code:     apperrors.ErrNotFound,
			Message:  "invitation link is no longer valid; please log in to your new account",
			HTTPCode: http.StatusGone,
		})
		return
	}

	// When verification is required the new member must prove the address
	// before any session exists: mail the link and answer without tokens.
	// The invite path is exactly where an unproven address can appear
	// (shareable link), so it must not bypass the gate.
	if h.verificationSvc != nil && h.verificationSvc.Required(ctx) && user.EmailVerifiedAt == nil {
		if err := h.verificationSvc.SendForUser(ctx, user, frontendBaseURLFor(h.configInfo)); err != nil {
			logger.Warnf(ctx, "register-by-invite: verification send failed for user %s: %v", user.ID, err)
		}
		tenant, _ := h.tenantService.GetTenantByID(ctx, inv.TenantID)
		c.JSON(http.StatusCreated, dto.NewAuthLoginResponse(&types.LoginResponse{
			Success:      true,
			Message:      "Registration successful",
			User:         user,
			ActiveTenant: tenant,
			Memberships: []types.Membership{{
				TenantID:   inv.TenantID,
				TenantName: tenantNameOrEmpty(tenant),
				Role:       inv.Role,
			}},
			EmailVerificationRequired: true,
		}))
		return
	}

	if sessioncookie.WantsSessionTakeover(c.Request) {
		ctx = types.WithSessionTakeover(ctx)
	}

	accessToken, refreshToken, err := h.userService.GenerateTokens(ctx, user)
	if err != nil {
		logger.Errorf(ctx, "register-by-invite: token generation failed for user %s: %v", user.ID, err)
		if registerReq.RegistrationOTPRequired {
			c.Error(apperrors.NewInternalServerError("Registration verification is unavailable"))
		} else {
			c.Error(apperrors.NewInternalServerError("token generation failed").WithDetails(err.Error()))
		}
		return
	}

	tenant, _ := h.tenantService.GetTenantByID(ctx, inv.TenantID)
	out := dto.NewAuthLoginResponse(&types.LoginResponse{
		Success:      true,
		Message:      "Registration successful",
		User:         user,
		ActiveTenant: tenant,
		Memberships: []types.Membership{{
			TenantID:   inv.TenantID,
			TenantName: tenantNameOrEmpty(tenant),
			Role:       inv.Role,
		}},
		Token:        accessToken,
		RefreshToken: refreshToken,
	})
	if sessionPairInBody(c) {
		sessioncookie.Set(c, accessToken, refreshToken)
	} else {
		// Browser caller — a spoofed bearer header included — gets the pair
		// only through HttpOnly cookies: the invite token was readable from
		// the share-link URL, so script on the page must not be able to
		// receive a session for it in the response body.
		sessioncookie.SetForced(c, accessToken, refreshToken)
		out.Token = ""
		out.RefreshToken = ""
	}
	c.JSON(http.StatusCreated, out)
}
