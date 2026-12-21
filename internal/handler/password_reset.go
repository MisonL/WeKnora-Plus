package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

const (
	// forgotPasswordResolveTimeout bounds the detached per-request work
	// (account lookup, token row, enqueue) once the response has been
	// sent. The bound also caps how long a goroutine may outlive a
	// shutdown.
	forgotPasswordResolveTimeout = 30 * time.Second
	// passwordResetMaxEmailLength mirrors the service-side cap; checking
	// it here keeps absurdly long input out of the goroutine entirely.
	passwordResetMaxEmailLength = 254
)

// forgotPasswordWorkSlots bounds the detached resolution goroutines: a
// flood of requests against a stalled database must not pile up
// unbounded background work. When every slot is busy the request is
// dropped — the 200 is unchanged, and the user can simply retry.
var forgotPasswordWorkSlots = make(chan struct{}, 32)

// isTestMailRequest reports whether the caller asked for an operator test
// mail. The subject is then prefixed so the recipient cannot mistake it for
// a real transactional message; the request itself stays ordinary.
func isTestMailRequest(c *gin.Context) bool {
	value := strings.TrimSpace(c.GetHeader("X-WeKnora-Mail-Test"))
	return strings.EqualFold(value, "1") || strings.EqualFold(value, "true")
}

// PasswordResetHandler serves the public forgot/reset-password flow.
// Both endpoints are rate-limited by IP at the route layer; the service
// adds a per-address cap and keeps every response indistinguishable so
// the surface cannot be used to enumerate accounts.
type PasswordResetHandler struct {
	resetSvc   interfaces.PasswordResetService
	configInfo *config.Config
}

// NewPasswordResetHandler wires the handler. configInfo supplies the
// FrontendBaseURL used to build the reset link.
func NewPasswordResetHandler(
	resetSvc interfaces.PasswordResetService, configInfo *config.Config,
) *PasswordResetHandler {
	return &PasswordResetHandler{resetSvc: resetSvc, configInfo: configInfo}
}

// forgotPasswordRequest is the body for POST /auth/forgot-password.
type forgotPasswordRequest struct {
	Email string `json:"email" binding:"required"`
}

// ForgotPassword godoc
// @Summary      请求密码重置邮件
// @Description  若该邮箱属于已注册账号，发送一封包含一次性重置链接的邮件（30 分钟内有效）。
// @Description  无论邮箱是否存在、邮件通道是否可用，响应完全一致，调用方无法据此判断账号是否存在。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      handler.forgotPasswordRequest  true  "注册邮箱"
// @Success      200      {object}  map[string]interface{}  "已受理（不透露账号是否存在）"
// @Router       /auth/forgot-password [post]
func (h *PasswordResetHandler) ForgotPassword(c *gin.Context) {
	ctx := c.Request.Context()

	var req forgotPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	email := strings.TrimSpace(req.Email)
	if email == "" || strings.ContainsAny(email, "\r\n") {
		_ = c.Error(apperrors.NewValidationError("Email is required"))
		return
	}
	// Resolve the request OFF the response path. The account lookup, token
	// row writes and Redis enqueue all take time that depends on whether
	// the address exists; responding first keeps the 200 indistinguishable
	// in wall-clock terms. The detached goroutine needs its own budget
	// and its own recover (the gin Recovery middleware only guards the
	// request goroutine).
	if h.resetSvc != nil && len(email) <= passwordResetMaxEmailLength {
		select {
		case forgotPasswordWorkSlots <- struct{}{}:
			svc := h.resetSvc
			base := frontendBaseURLFor(h.configInfo)
			testMail := isTestMailRequest(c)
			go func() {
				defer func() { <-forgotPasswordWorkSlots }()
				workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forgotPasswordResolveTimeout)
				defer cancel()
				if testMail {
					workCtx = types.WithMailTest(workCtx)
				}
				defer func() {
					if r := recover(); r != nil {
						logger.Warnf(workCtx, "[password-reset] request goroutine panicked: %v", r)
					}
				}()
				if !absoluteFrontendBaseURL(base) {
					// A reset mail built on a relative base carries a link no
					// mail client can open. Skip it (and the token row) and
					// log loudly; the caller still gets the indistinguishable
					// 200, so this cannot be used to probe the configuration.
					logger.Error(workCtx,
						"[password-reset] skipped: FRONTEND_BASE_URL is not an absolute URL; the reset link cannot be built")
					return
				}
				if err := svc.RequestReset(workCtx, email, base); err != nil {
					// Never surface the difference between "sent" and any
					// internal failure: that difference is the enumeration
					// signal.
					logger.Warnf(workCtx, "[password-reset] request failed: %v", err)
				}
			}()
		default:
			// Saturated: drop the work silently. The response stays
			// identical and the client can retry; logging here would put
			// I/O back on the response path.
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "If the address belongs to an account, a reset email has been sent",
	})
}

// resetPasswordRequest is the body for POST /auth/reset-password.
type resetPasswordRequest struct {
	Token       string `json:"token"        binding:"required"`
	NewPassword string `json:"new_password" binding:"required"`
}

// ResetPassword godoc
// @Summary      使用重置链接设置新密码
// @Description  校验一次性 token 后设置新密码，并吊销该账号的全部现有会话。
// @Description  token 仅可使用一次，自邮件发出起 30 分钟内有效；密码需满足当前密码策略。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      handler.resetPasswordRequest  true  "重置 token 与新密码"
// @Success      200      {object}  map[string]interface{}  "重置成功"
// @Failure      400      {object}  apperrors.AppError  "token 无效/过期或密码策略不满足"
// @Router       /auth/reset-password [post]
func (h *PasswordResetHandler) ResetPassword(c *gin.Context) {
	ctx := c.Request.Context()

	var req resetPasswordRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	if h.resetSvc == nil {
		_ = c.Error(apperrors.NewInternalServerError("password reset is not available"))
		return
	}
	err := h.resetSvc.ResetPassword(ctx, req.Token, req.NewPassword)
	if err == nil {
		c.JSON(http.StatusOK, gin.H{"success": true, "message": "Password has been reset"})
		return
	}
	switch {
	case service.IsPasswordPolicyError(err):
		_ = c.Error(apperrors.NewValidationError("Password policy violation").
			WithDetails(service.DetailPasswordPolicy))
	case errors.Is(err, service.ErrInvalidResetToken):
		// One message for unknown, expired, consumed and superseded tokens.
		_ = c.Error(apperrors.NewBadRequestError("Reset link is invalid or expired"))
	default:
		logger.Errorf(ctx, "[password-reset] reset failed: %v", err)
		_ = c.Error(apperrors.NewInternalServerError("Failed to reset password"))
	}
}
