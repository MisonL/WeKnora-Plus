// Package handler — auth_email_verification.go implements the public
// endpoints of the opt-in email-verification flow
// (auth.require_email_verification): consume a mailed token, and resend a
// link. Both sit on the anonymous auth rate-limit bucket; the resend path
// additionally keeps every response indistinguishable so it cannot be used
// to enumerate accounts.
package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
)

const (
	// verificationResendResolveTimeout bounds the detached per-request work
	// once the response has been sent.
	verificationResendResolveTimeout = 30 * time.Second
	// verificationResendMaxEmailLength mirrors the service-side cap.
	verificationResendMaxEmailLength = 254
)

// verificationResendWorkSlots bounds the detached resend goroutines: a
// flood against a stalled database must not pile up unbounded background
// work. When every slot is busy the request is dropped — the 200 is
// unchanged, and the user can simply retry.
var verificationResendWorkSlots = make(chan struct{}, 32)

// verifyEmailRequest is the body for POST /auth/verify-email.
type verifyEmailRequest struct {
	Token string `json:"token" binding:"required"`
}

// VerifyEmail godoc
// @Summary      验证邮箱地址
// @Description  使用邮件中的一次性 token 验证邮箱地址。token 自发出起 24 小时内有效，且只能使用一次。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      handler.verifyEmailRequest  true  "验证 token"
// @Success      200      {object}  map[string]interface{}  "验证成功"
// @Failure      400      {object}  apperrors.AppError  "token 无效或已过期"
// @Router       /auth/verify-email [post]
func (h *AuthHandler) VerifyEmail(c *gin.Context) {
	ctx := c.Request.Context()

	var req verifyEmailRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	if h.verificationSvc == nil {
		_ = c.Error(&apperrors.AppError{
			Code:     apperrors.ErrInternalServer,
			Message:  "email verification is not available",
			HTTPCode: http.StatusServiceUnavailable,
		})
		return
	}
	err := h.verificationSvc.Verify(ctx, req.Token)
	if err == nil {
		c.JSON(http.StatusOK, gin.H{"success": true, "message": "Email verified"})
		return
	}
	if errors.Is(err, service.ErrInvalidVerificationToken) {
		// One message for unknown, expired, consumed and superseded tokens.
		_ = c.Error(apperrors.NewBadRequestError("Verification link is invalid or expired"))
		return
	}
	logger.Errorf(ctx, "[email-verification] verify failed: %v", err)
	_ = c.Error(apperrors.NewInternalServerError("Failed to verify email"))
}

// resendVerificationRequest is the body for POST /auth/resend-verification.
type resendVerificationRequest struct {
	Email string `json:"email" binding:"required"`
}

// ResendVerification godoc
// @Summary      重新发送验证邮件
// @Description  若该邮箱属于未验证账号且系统已开启邮箱验证，补发一封包含一次性链接的验证邮件。
// @Description  无论邮箱是否存在、账号是否已验证，响应完全一致，调用方无法据此判断账号状态。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      handler.resendVerificationRequest  true  "注册邮箱"
// @Success      200      {object}  map[string]interface{}  "已受理（不透露账号是否存在）"
// @Router       /auth/resend-verification [post]
func (h *AuthHandler) ResendVerification(c *gin.Context) {
	ctx := c.Request.Context()

	var req resendVerificationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	email := strings.TrimSpace(req.Email)
	if email == "" || strings.ContainsAny(email, "\r\n") {
		_ = c.Error(apperrors.NewValidationError("Email is required"))
		return
	}
	// Resolve off the response path, same reasoning as forgot-password: the
	// account lookup and mail enqueue take time that depends on whether the
	// address exists; responding first keeps the 200 indistinguishable.
	if h.verificationSvc != nil && len(email) <= verificationResendMaxEmailLength {
		select {
		case verificationResendWorkSlots <- struct{}{}:
			svc := h.verificationSvc
			base := frontendBaseURLFor(h.configInfo)
			go func() {
				defer func() { <-verificationResendWorkSlots }()
				workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), verificationResendResolveTimeout)
				defer cancel()
				defer func() {
					if r := recover(); r != nil {
						logger.Warnf(workCtx, "[email-verification] resend goroutine panicked: %v", r)
					}
				}()
				if err := svc.ResendForEmail(workCtx, email, base); err != nil {
					logger.Warnf(workCtx, "[email-verification] resend failed: %v", err)
				}
			}()
		default:
			// Saturated: drop the work silently; the response stays
			// identical and the client can retry.
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "If the address belongs to an unverified account, a verification email has been sent",
	})
}
