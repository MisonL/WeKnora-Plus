package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/infrastructure/mailer"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/gin-gonic/gin"
)

// sendTestMailRequest is the body for POST /system/admin/mail/test.
type sendTestMailRequest struct {
	To string `json:"to" binding:"required"`
}

// SendTestMail godoc
// @Summary      发送测试邮件
// @Description  使用当前邮件通道（SMTP 或企业微信应用邮箱）立即发送一封测试邮件。发送不受出站邮件开关限制，便于配置阶段自检。
// @Description  失败时返回分类错误（config/connect/tls/auth/protocol/timeout/rate_limited），SMTP 口令与企微 secret 不会出现在任何响应中。
// @Tags         系统管理
// @Accept       json
// @Produce      json
// @Param        request  body      handler.sendTestMailRequest  true  "收件人"
// @Success      200      {object}  map[string]interface{}  "code=0 已发送；code=1 发送失败（含 category 与 error）"
// @Security     Bearer
// @Router       /system/admin/mail/test [post]
func (h *SystemHandler) SendTestMail(c *gin.Context) {
	var req sendTestMailRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	to := strings.TrimSpace(req.To)
	if to == "" || strings.ContainsAny(to, "\r\n") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "recipient address is required"})
		return
	}
	if h.mailSvc == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "mail service is not initialized"})
		return
	}

	ctx, cancel := context.WithTimeout(logger.CloneContext(c.Request.Context()), 2*time.Minute)
	defer cancel()
	if err := h.mailSvc.SendTest(ctx, to); err != nil {
		category := "error"
		var sendErr *mailer.SendError
		if errors.As(err, &sendErr) {
			category = sendErr.Category
		}
		// The service guarantees the SMTP password is redacted from the
		// error text; the recipient is only logged, masked, by the service.
		logger.Warnf(ctx, "[mail] test send failed (%s)", category)
		c.JSON(http.StatusOK, gin.H{
			"code":     1,
			"msg":      "send failed",
			"category": category,
			"error":    err.Error(),
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": "sent"})
}

// GetMailStatus godoc
// @Summary      邮件发送状态
// @Description  返回本副本最近一次发送成功/失败时间、失败分类与计数。内存态：重启归零，多副本各自统计。
// @Tags         系统管理
// @Produce      json
// @Success      200  {object}  map[string]interface{}  "发送状态（enabled/configured/last_success_at/last_failure_at/last_error/sent_total/failed_total）"
// @Security     Bearer
// @Router       /system/admin/mail/status [get]
func (h *SystemHandler) GetMailStatus(c *gin.Context) {
	if h.mailSvc == nil {
		c.JSON(http.StatusOK, gin.H{"available": false})
		return
	}
	c.JSON(http.StatusOK, h.mailSvc.Status())
}
