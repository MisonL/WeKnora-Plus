package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	stderrors "errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/handler/dto"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sessioncookie"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

const (
	loginDeviceCookieName = "weknora_login_device"
	loginDeviceCookieAge  = 365 * 24 * 60 * 60
	loginDeviceIDBytes    = 32
)

// loginDeviceID reads the long-lived device cookie, minting a fresh id when
// the caller has none (or a malformed one). The boolean reports whether a new
// device id was minted and must be delivered to the caller. A bearer
// declaration never consults the cookie jar: the desktop shell has no
// durable cookies and receives the id in the response body instead.
func loginDeviceID(c *gin.Context) (string, bool) {
	if !sessioncookie.WantsBearerTransport(c.Request) {
		if value, err := c.Cookie(loginDeviceCookieName); err == nil && isLoginDeviceID(value) {
			return value, false
		}
	}
	raw := make([]byte, loginDeviceIDBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", false
	}
	return hex.EncodeToString(raw), true
}

func isLoginDeviceID(value string) bool {
	if len(value) != loginDeviceIDBytes*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func setLoginDeviceCookie(c *gin.Context, id string) {
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(loginDeviceCookieName, id, loginDeviceCookieAge, "/", "",
		secutils.TrustedProxyHTTPS(c.Request), true)
}

// loginDeviceHash is what gets persisted: the cookie value itself never
// reaches the database.
func loginDeviceHash(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// VerifyLoginDevice exchanges a new-device verification code for a session.
// It is the second half of POST /auth/login when the gate asks for a code:
// the challenge is bound to the device cookie the login response set, or to
// the device_token the response carried for a bearer-transport caller.
//
// @Summary      新设备登录验证
// @Description  用邮件验证码兑换会话。浏览器须携带登录响应下发的设备 Cookie；bearer 传输（桌面壳）须在请求体回传登录响应下发的 device_token。验证码错误、过期或缺少设备凭据返回 400，邮箱验证门禁拦截返回 403，请求过于频繁返回 429，邮件通道或存储不可用时返回 503。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      LoginDeviceVerifyRequest  true  "验证参数"
// @Success      200      {object}  dto.AuthLoginResponse
// @Failure      400      {object}  errors.AppError  "验证码无效或过期"
// @Failure      403      {object}  errors.AppError  "邮箱尚未验证"
// @Failure      429      {object}  errors.AppError  "请求过于频繁"
// @Failure      503      {object}  errors.AppError  "验证服务不可用"
// @Router       /auth/login/verify [post]
func (h *AuthHandler) VerifyLoginDevice(c *gin.Context) {
	ctx := c.Request.Context()
	if !requireBrowserOrigin(c) {
		return
	}
	// The takeover mark is applied only after every gate passes (see the
	// re-mint below): advancing the generation before a refusal would end
	// the account's other sessions for a sign-in that was never completed.
	if h.loginVerification == nil {
		_ = c.Error(errors.NewServiceUnavailableError("New-device verification is unavailable"))
		return
	}
	var req LoginDeviceVerifyRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(errors.NewValidationError("Invalid verification parameters").WithDetails(err.Error()))
		return
	}
	// A caller without the device proof cannot be the device this challenge
	// was issued to, and minting one here would bind nothing: reject before
	// the attempt is counted against the challenge. A bearer caller presents
	// the body token it received with the challenge; everyone else presents
	// the cookie, and a fresh id means the browser lost it.
	var deviceID string
	if sessioncookie.WantsBearerTransport(c.Request) {
		deviceID = strings.TrimSpace(req.DeviceToken)
		if !isLoginDeviceID(deviceID) {
			_ = c.Error(errors.NewBadRequestError("Verification code is invalid or expired"))
			return
		}
	} else {
		id, fresh := loginDeviceID(c)
		if id == "" || fresh {
			_ = c.Error(errors.NewBadRequestError("Verification code is invalid or expired"))
			return
		}
		deviceID = id
	}
	userID, err := h.loginVerification.VerifyChallenge(ctx, req.ChallengeID, strings.TrimSpace(req.Code), loginDeviceHash(deviceID))
	if err != nil {
		if stderrors.Is(err, service.ErrInvalidLoginVerification) {
			_ = c.Error(errors.NewBadRequestError("Verification code is invalid or expired"))
			return
		}
		logger.Errorf(ctx, "New-device verification failed: %v", err)
		_ = c.Error(errors.NewServiceUnavailableError("New-device verification failed; try again"))
		return
	}
	response, err := h.userService.LoginVerified(ctx, userID)
	if err != nil {
		// Token persistence and other server-side failures are not credential
		// rejections; reporting them as 401 would make the panel tell the user
		// their code was wrong.
		logger.Errorf(ctx, "Login after device verification failed: %v", err)
		_ = c.Error(errors.NewServiceUnavailableError("Login failed; try again"))
		return
	}
	if response == nil || !response.Success {
		logger.Warnf(ctx, "Login after device verification was refused (ID: %s)", userID)
		_ = c.Error(errors.NewUnauthorizedError("Login failed"))
		return
	}
	// The mailbox gate applies here exactly as it does to the password
	// path: a deployment that requires a verified address must not let the
	// second factor stand in for it. The pair is discarded, never served.
	if h.verificationSvc != nil && h.verificationSvc.Required(ctx) &&
		response.User != nil && response.User.EmailVerifiedAt == nil {
		logger.Warnf(ctx, "Login after device verification blocked, email not verified (ID: %s)", userID)
		h.discardMintedTokens(ctx, response)
		c.JSON(http.StatusForbidden, dto.NewAuthLoginResponse(&types.LoginResponse{
			Success: false,
			Message: "Email address is not verified",
			Code:    "email_not_verified",
		}))
		return
	}
	// Every gate passed. A takeover sign-in now re-mints with the generation
	// bump, discarding the pair minted without it.
	if sessioncookie.WantsSessionTakeover(c.Request) {
		h.discardMintedTokens(ctx, response)
		verified, verr := h.userService.LoginVerified(types.WithSessionTakeover(ctx), userID)
		if verr != nil {
			logger.Errorf(ctx, "Login after device verification failed while applying the session takeover: %v", verr)
			_ = c.Error(errors.NewServiceUnavailableError("Login failed; try again"))
			return
		}
		if verified == nil || !verified.Success {
			logger.Warnf(ctx, "Login refused while applying the session takeover after device verification (ID: %s)", userID)
			_ = c.Error(errors.NewUnauthorizedError("Login failed"))
			return
		}
		response = verified
	}
	logger.Infof(ctx, "User logged in after new-device verification (ID: %s)", userID)
	sessioncookie.Set(c, response.Token, response.RefreshToken)
	resp := dto.NewAuthLoginResponse(response)
	if sessioncookie.ShouldWithholdTokens(c.Request) {
		resp.Token = ""
		resp.RefreshToken = ""
	}
	c.JSON(http.StatusOK, resp)
}
