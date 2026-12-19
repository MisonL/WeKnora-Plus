package handler

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

const registrationOTPInvalidMessage = "Verification code is invalid or expired"

const registrationCodeRequestTimeout = 30 * time.Second

var registrationCodeWorkSlots = make(chan struct{}, 32)

type registrationCodeRequest struct {
	Email string `json:"email"`
}

// RegistrationCode godoc
// @Summary      请求注册邮箱验证码
// @Description  允许匿名调用，使用公共认证 IP 限流桶。对符合注册条件的邮箱异步发送一次性验证码，所有格式有效的邮箱都返回相同响应，避免泄露账号状态。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      handler.registrationCodeRequest  true  "注册邮箱"
// @Success      200      {object}  map[string]interface{}  "已受理"
// @Failure      400      {object}  apperrors.AppError  "邮箱格式错误"
// @Router       /auth/registration-code [post]
func (h *AuthHandler) RegistrationCode(c *gin.Context) {
	var req registrationCodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("Email address is invalid"))
		return
	}
	if strings.ContainsAny(req.Email, "\r\n") {
		_ = c.Error(apperrors.NewValidationError("Email address is invalid"))
		return
	}
	req.Email = strings.TrimSpace(req.Email)
	if !validRegistrationEmail(req.Email) {
		_ = c.Error(apperrors.NewValidationError("Email address is invalid"))
		return
	}
	if h.registrationOTPSvc != nil {
		select {
		case registrationCodeWorkSlots <- struct{}{}:
			svc := h.registrationOTPSvc
			ctx := c.Request.Context()
			locale := c.GetHeader("Accept-Language")
			go func() {
				defer func() { <-registrationCodeWorkSlots }()
				workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), registrationCodeRequestTimeout)
				defer cancel()
				defer func() {
					if recover() != nil {
						logger.Warn(workCtx, "[registration-otp] send worker panicked")
					}
				}()
				if err := svc.SendCode(workCtx, req.Email, locale); err != nil {
					logger.Warn(workCtx, "[registration-otp] send request was skipped after an internal error")
				}
			}()
		default:
			logger.Warn(c.Request.Context(), "[registration-otp] send worker capacity reached")
		}
	} else {
		logger.Warn(c.Request.Context(), "[registration-otp] send skipped: service unavailable")
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "If the address is eligible, a verification code has been sent",
	})
}

func (h *AuthHandler) prepareRegistrationOTP(
	ctx context.Context, email, code string, req *types.RegisterRequest,
) (bool, error) {
	if h.systemSettingSvc == nil {
		if h.registrationOTPSvc != nil {
			logger.Warn(ctx, "[registration-otp] setting service unavailable")
			return false, errRegistrationOTPSetting
		}
		return false, nil
	}
	enabled, err := service.RegistrationOTPEnabled(ctx, h.systemSettingSvc)
	if err != nil {
		logger.Warn(ctx, "[registration-otp] setting lookup failed")
		return false, errRegistrationOTPSetting
	}
	if !enabled {
		return false, nil
	}
	// Only a server-validated first-admin credential can bypass mailbox OTP.
	// The service also verifies the configured address and absence of admins.
	if bootstrap, ok := h.userService.(interface {
		IsBootstrapRegistration(context.Context, string, string) bool
	}); ok && bootstrap.IsBootstrapRegistration(ctx, email, req.BootstrapToken) {
		return false, nil
	}
	if h.registrationOTPSvc == nil {
		logger.Warn(ctx, "[registration-otp] verification service unavailable")
		return false, errRegistrationOTPSetting
	}
	challengeID, err := h.registrationOTPSvc.PrepareRegistration(ctx, email, code)
	if errors.Is(err, service.ErrInvalidRegistrationOTP) {
		return false, service.ErrInvalidRegistrationOTP
	}
	if err != nil {
		logger.Warn(ctx, "[registration-otp] verification storage failed")
		return false, errRegistrationOTPSetting
	}
	req.RegistrationOTPRequired = true
	req.RegistrationOTPChallengeID = challengeID
	req.EmailAlreadyVerified = true
	return true, nil
}

var (
	errRegistrationOTPSetting = errors.New("registration OTP setting or storage unavailable")
)

func reportRegistrationOTPError(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, service.ErrInvalidRegistrationOTP) {
		_ = c.Error(apperrors.NewBadRequestError(registrationOTPInvalidMessage))
		return true
	}
	if errors.Is(err, errRegistrationOTPSetting) ||
		errors.Is(err, service.ErrRegistrationOTPUnavailable) ||
		errors.Is(err, service.ErrRegistrationOTPStorage) {
		_ = c.Error(apperrors.NewInternalServerError("Registration verification is unavailable"))
		return true
	}
	return false
}

func validRegistrationEmail(email string) bool {
	if email == "" || len(email) > 254 || strings.ContainsAny(email, "\r\n") {
		return false
	}
	address, err := mail.ParseAddress(email)
	return err == nil && address.Address == email
}
