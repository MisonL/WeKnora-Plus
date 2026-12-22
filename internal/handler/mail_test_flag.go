package handler

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// isTestMailRequest reports whether the caller asked for an operator test
// mail. The subject is then prefixed so the recipient cannot mistake it for
// a real transactional message; the request itself stays ordinary. Shared
// by the password-reset and invitation paths.
func isTestMailRequest(c *gin.Context) bool {
	value := strings.TrimSpace(c.GetHeader("X-WeKnora-Mail-Test"))
	return strings.EqualFold(value, "1") || strings.EqualFold(value, "true")
}
