// Package handler — auth_cas_exchange.go implements the CAS JWT exchange: an
// external single-sign-on (CAS 5.3+ JWT tickets, or any trusted issuer with
// the same shape) authenticates the user outside WeKnora and hands us a
// short-lived signed ticket. The exchange verifies the signature and standard
// claims here, then completes the login through the same identity-first
// account binding the OIDC callback uses.
//
// Configuration is environment-only — this integration is deployment-specific
// and its secret must never live in the workspace-editable settings table:
//
//	CAS_JWT_SECRET      shared HS256 secret
//	CAS_JWT_PUBLIC_KEY  RS256 public key (PEM, optionally base64-encoded)
//	CAS_JWT_ISSUER      optional: required `iss` value
//	CAS_JWT_AUDIENCE    optional: required audience entry
//	CAS_JWT_LEEWAY_SECONDS  optional clock skew allowance (default 60)
//
// Setting neither a secret nor a key leaves the endpoint disabled (403).
// The verified ticket counts as proof of mailbox ownership: the configured
// signing key is the authority, so no verification mail round-trip happens.
package handler

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/sessioncookie"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"

	"github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/handler/dto"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	// EnvCASJWTSecret carries the shared HS256 signing secret.
	EnvCASJWTSecret = "CAS_JWT_SECRET"
	// EnvCASJWTPublicKey carries the RS256 public key (PEM or its base64).
	EnvCASJWTPublicKey = "CAS_JWT_PUBLIC_KEY"
	// EnvCASJWTIssuer is the environment variable naming the required `iss`
	// claim; empty means the claim is not checked.
	EnvCASJWTIssuer = "CAS_JWT_ISSUER"
	// EnvCASJWTAudience is the environment variable naming an audience that
	// must appear in the `aud` claim; empty means audiences are not checked.
	EnvCASJWTAudience = "CAS_JWT_AUDIENCE"
	// EnvCASJWTLeewaySeconds bounds the tolerated clock skew, in seconds.
	EnvCASJWTLeewaySeconds = "CAS_JWT_LEEWAY_SECONDS"

	defaultCASJWTLeeway = 60 * time.Second
	// casJWTIssuerPrefix namespaces the identity binding stored in the users
	// table so a CAS subject can never collide with a real OIDC issuer.
	casJWTIssuerPrefix = "cas-jwt"
)

// casJWTConfig is the parsed environment configuration. A nil config means
// the exchange is disabled.
type casJWTConfig struct {
	secret    []byte
	publicKey *rsa.PublicKey
	issuer    string
	audience  string
	leeway    time.Duration
}

// loadCASJWTConfig reads and parses the environment knobs. It returns
// (nil, nil) when neither credential is configured.
func loadCASJWTConfig() (*casJWTConfig, error) {
	rawSecret := strings.TrimSpace(os.Getenv(EnvCASJWTSecret))
	rawKey := strings.TrimSpace(os.Getenv(EnvCASJWTPublicKey))
	if rawSecret == "" && rawKey == "" {
		return nil, nil
	}
	cfg := &casJWTConfig{
		issuer:   strings.TrimSpace(os.Getenv(EnvCASJWTIssuer)),
		audience: strings.TrimSpace(os.Getenv(EnvCASJWTAudience)),
		leeway:   defaultCASJWTLeeway,
	}
	if rawLeeway := strings.TrimSpace(os.Getenv(EnvCASJWTLeewaySeconds)); rawLeeway != "" {
		if seconds, err := strconv.Atoi(rawLeeway); err == nil && seconds >= 0 {
			cfg.leeway = time.Duration(seconds) * time.Second
		} else {
			logger.Warnf(context.Background(), "[cas-jwt] %s=%q is not a non-negative integer; using %s",
				EnvCASJWTLeewaySeconds, rawLeeway, defaultCASJWTLeeway)
		}
	}
	if rawSecret != "" {
		cfg.secret = []byte(rawSecret)
	}
	if rawKey != "" {
		key, err := parseCASRSAPublicKey(decodePEMish(rawKey))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvCASJWTPublicKey, err)
		}
		cfg.publicKey = key
	}
	return cfg, nil
}

// decodePEMish accepts a literal PEM block or its base64 encoding, because
// multi-line values are awkward to carry through every env plumbing layer.
func decodePEMish(raw string) []byte {
	if strings.Contains(raw, "-----BEGIN") {
		return []byte(raw)
	}
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil &&
		bytes.Contains(decoded, []byte("-----BEGIN")) {
		return decoded
	}
	return []byte(raw)
}

func parseCASRSAPublicKey(pemBytes []byte) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("value is not a PEM block")
	}
	if parsed, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		if key, ok := parsed.(*rsa.PublicKey); ok {
			return key, nil
		}
		return nil, errors.New("PEM block is not an RSA public key")
	}
	return x509.ParsePKCS1PublicKey(block.Bytes)
}

// verify parses and validates one ticket, returning the identity claims in
// the shape the account-binding policy consumes.
func (c *casJWTConfig) verify(raw string) (*types.OIDCUserInfo, error) {
	methods := make([]string, 0, 2)
	if c.secret != nil {
		methods = append(methods, "HS256")
	}
	if c.publicKey != nil {
		methods = append(methods, "RS256")
	}
	opts := []jwt.ParserOption{
		jwt.WithValidMethods(methods),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(c.leeway),
	}
	if c.issuer != "" {
		opts = append(opts, jwt.WithIssuer(c.issuer))
	}
	if c.audience != "" {
		opts = append(opts, jwt.WithAudience(c.audience))
	}

	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(raw, claims, func(token *jwt.Token) (interface{}, error) {
		switch token.Method.Alg() {
		case "HS256":
			if c.secret == nil {
				return nil, errors.New("HS256 tickets are not configured")
			}
			return c.secret, nil
		case "RS256":
			if c.publicKey == nil {
				return nil, errors.New("RS256 tickets are not configured")
			}
			return c.publicKey, nil
		default:
			return nil, fmt.Errorf("unexpected signing method %q", token.Method.Alg())
		}
	}, opts...)
	if err != nil {
		return nil, err
	}

	subject := strings.TrimSpace(casClaimString(claims, "sub"))
	if subject == "" {
		return nil, errors.New("ticket has no sub claim")
	}
	email := strings.TrimSpace(casClaimString(claims, "email"))
	if email == "" {
		return nil, errors.New("ticket has no email claim")
	}
	issuer := casJWTIssuerPrefix
	if claimedIssuer := strings.TrimSpace(casClaimString(claims, "iss")); claimedIssuer != "" {
		issuer += ":" + claimedIssuer
	}
	username := strings.TrimSpace(casClaimString(claims, "preferred_username"))
	if username == "" {
		username = strings.TrimSpace(casClaimString(claims, "name"))
	}
	if username == "" {
		if at := strings.IndexByte(email, '@'); at > 0 {
			username = email[:at]
		}
	}
	return &types.OIDCUserInfo{
		Subject: subject,
		Issuer:  issuer,
		// The holder of the configured signing key speaks for the mailbox:
		// the ticket is the proof of ownership, like an OIDC email_verified.
		EmailVerified: true,
		Username:      username,
		Email:         email,
		Claims:        map[string]interface{}(claims),
	}, nil
}

func casClaimString(claims jwt.MapClaims, key string) string {
	if v, ok := claims[key].(string); ok {
		return v
	}
	return ""
}

// casReplayGuard marks a verified ticket hash until the ticket expires so a
// captured ticket cannot be exchanged twice. Redis shares the marks between
// replicas; deployments without it (Lite, tests) use a bounded process-local
// map. A cache failure degrades to the local guard instead of failing the
// exchange: availability of SSO must not depend on the cache.
type casReplayGuard struct {
	redis *redis.Client
	mu    sync.Mutex
	seen  map[string]time.Time
}

func newCASReplayGuard(client *redis.Client) *casReplayGuard {
	return &casReplayGuard{redis: client, seen: make(map[string]time.Time)}
}

// consume claims the ticket and reports whether it was still fresh. Only the
// consume claims the ticket and reports whether it was still fresh. The mark
// is keyed on the JWS signature segment when the ticket is a compact JWS —
// an alternative encoding of the header/payload cannot keep the same
// signature, so normalization variants cannot sidestep the mark. Redis is
// the shared store; when it is configured but unavailable the guard fails
// closed (the exchange answers 401) rather than silently accepting a
// replayable ticket. Without Redis (Lite) a bounded process-local map is
// authoritative, and a full map refuses new tickets instead of dropping
// marks that are still live.
func (g *casReplayGuard) consume(ctx context.Context, ticket string, ttl time.Duration) bool {
	if g == nil {
		return true
	}
	if ttl <= 0 {
		ttl = time.Second
	}
	key := "cas-jwt:replay:" + casTicketReplayKey(ticket)
	if g.redis != nil {
		ok, err := g.redis.SetNX(ctx, key, "1", ttl).Result()
		if err == nil {
			return ok
		}
		logger.Errorf(ctx, "[cas-jwt] replay store unavailable (%v); rejecting the exchange", err)
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	if exp, ok := g.seen[key]; ok && now.Before(exp) {
		return false
	}
	if len(g.seen) >= 8192 {
		for k, exp := range g.seen {
			if now.After(exp) {
				delete(g.seen, k)
			}
		}
		if len(g.seen) >= 8192 {
			// Refusing is safe; clearing would forget live marks.
			logger.Warnf(ctx, "[cas-jwt] replay guard capacity reached; rejecting new tickets")
			return false
		}
	}
	g.seen[key] = now.Add(ttl)
	return true
}

// casTicketReplayKey prefers the compact-JWS signature segment: it uniquely
// identifies the signed ticket and is invariant across encodings of the
// header and payload that share the signature. Trailing base64 padding is
// stripped for the same reason.
func casTicketReplayKey(ticket string) string {
	parts := strings.Split(ticket, ".")
	if len(parts) == 3 && parts[2] != "" {
		sum := sha256.Sum256([]byte(strings.TrimRight(parts[2], "=")))
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256([]byte(ticket))
	return hex.EncodeToString(sum[:])
}

// casJWSSegmentPattern is the RFC 7515 compact serialization alphabet.
// jwt/v5's decoder ignores embedded CR/LF in base64 segments, so two spellings
// of one ticket would otherwise both verify while hashing to different replay
// keys — a captured ticket could be replayed by inserting a newline.
var casJWSSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+={0,2}$`)

// looksLikeCompactJWS rejects anything outside the compact-JWS alphabet so a
// ticket has exactly one spelling (and therefore one replay key).
func looksLikeCompactJWS(ticket string) bool {
	parts := strings.Split(ticket, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if !casJWSSegmentPattern.MatchString(part) {
			return false
		}
	}
	return true
}

// casTicketTTL is the remaining validity of a verified ticket, used as the
// replay mark's lifetime. Verification tolerates clock skew (leeway), so the
// mark must outlive exp by the same margin or a ticket could be replayed in
// the leeway tail after its mark expired.
func casTicketTTL(claims map[string]interface{}, leeway time.Duration) time.Duration {
	raw, ok := claims["exp"]
	if !ok {
		return time.Minute
	}
	var exp float64
	switch v := raw.(type) {
	case float64:
		exp = v
	case int64:
		exp = float64(v)
	}
	if exp == 0 {
		return time.Minute
	}
	ttl := time.Until(time.Unix(int64(exp), 0)) + leeway
	if ttl < time.Second {
		ttl = time.Second
	}
	return ttl
}

// casExchangeRequest is the body for POST /auth/cas/exchange.
type casExchangeRequest struct {
	JWT string `json:"jwt" binding:"required"`
}

// ExchangeCASJWT godoc
// @Summary      CAS JWT 换票登录
// @Description  使用外部单点登录签发的 JWT 票据换取本系统会话。需部署方配置 CAS_JWT_SECRET 或 CAS_JWT_PUBLIC_KEY；
// @Description  未配置时接口返回 403。票据必须包含 sub 与 email，并带未过期的 exp；iss/aud 按部署配置校验。
// @Description  票据通过校验即视为邮箱已验证，账号按 OIDC 同款规则绑定或自动开通。
// @Tags         认证
// @Accept       json
// @Produce      json
// @Param        request  body      handler.casExchangeRequest  true  "CAS JWT"
// @Success      200      {object}  dto.AuthOIDCCallbackResponse  "登录成功"
// @Failure      401      {object}  apperrors.AppError  "票据无效或已过期"
// @Failure      403      {object}  apperrors.AppError  "未启用或账号冲突"
// @Router       /auth/cas/exchange [post]
func (h *AuthHandler) ExchangeCASJWT(c *gin.Context) {
	ctx := c.Request.Context()

	if !requireBrowserOrigin(c) {
		return
	}

	cfg, err := loadCASJWTConfig()
	if err != nil {
		logger.Errorf(ctx, "[cas-jwt] exchange is misconfigured: %v", err)
		_ = c.Error(apperrors.NewInternalServerError("CAS JWT exchange is misconfigured"))
		return
	}
	if cfg == nil {
		_ = c.Error(apperrors.NewForbiddenError("CAS JWT exchange is not enabled"))
		return
	}

	var req casExchangeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		_ = c.Error(apperrors.NewValidationError("Invalid request parameters").WithDetails(err.Error()))
		return
	}
	// Verify and mark the trimmed value: the parser tolerates surrounding
	// whitespace, and keying the replay mark on the raw string would let the
	// same ticket be replayed with different padding. The compact-JWS shape
	// check also rejects embedded CR/LF, which the base64 decoder ignores.
	ticket := strings.TrimSpace(req.JWT)
	if ticket == "" {
		_ = c.Error(apperrors.NewValidationError("jwt is required"))
		return
	}
	if !looksLikeCompactJWS(ticket) {
		logger.Warnf(ctx, "[cas-jwt] ticket is not a compact JWS")
		_ = c.Error(apperrors.NewUnauthorizedError("CAS JWT is invalid or expired"))
		return
	}

	info, err := cfg.verify(ticket)
	if err != nil {
		// Never echo the ticket: its payload is a bearer credential.
		logger.Warnf(ctx, "[cas-jwt] ticket rejected: %v", err)
		_ = c.Error(apperrors.NewUnauthorizedError("CAS JWT is invalid or expired"))
		return
	}

	// A ticket is a bearer credential; exchange it once. The mark lives for
	// the ticket's remaining validity, so an expired ticket needs no mark.
	if !h.casReplay.consume(ctx, ticket, casTicketTTL(info.Claims, cfg.leeway)) {
		logger.Warnf(ctx, "[cas-jwt] ticket replayed")
		_ = c.Error(apperrors.NewUnauthorizedError("CAS JWT has already been used"))
		return
	}

	if sessioncookie.WantsSessionTakeover(c.Request) {
		ctx = types.WithSessionTakeover(ctx)
	}

	resp, err := h.userService.LoginWithOIDCUserInfo(ctx, info, h.resolveDefaultTenantMode(ctx))
	if err != nil {
		switch {
		case errors.Is(err, service.ErrOIDCIdentityConflict),
			errors.Is(err, service.ErrOIDCEmailNotVerified):
			_ = c.Error(apperrors.NewForbiddenError(err.Error()))
		default:
			logger.Errorf(ctx, "[cas-jwt] login failed for subject %s: %v", info.Subject, err)
			_ = c.Error(apperrors.NewInternalServerError("CAS JWT login failed"))
		}
		return
	}
	if resp == nil {
		_ = c.Error(apperrors.NewInternalServerError("CAS JWT login failed"))
		return
	}
	status := http.StatusOK
	if !resp.Success {
		status = http.StatusForbidden
	}
	out := dto.NewAuthOIDCCallbackResponse(resp)
	if sessionPairInBody(c) {
		if resp.Success {
			sessioncookie.Set(c, resp.Token, resp.RefreshToken)
		}
	} else {
		// Browser caller — a spoofed bearer header included — gets the pair
		// only through HttpOnly cookies: the ticket was readable from the URL
		// fragment, so script on the page must not be able to receive a
		// session for it in the response body.
		if resp.Success {
			sessioncookie.SetForced(c, resp.Token, resp.RefreshToken)
		}
		out.Token = ""
		out.RefreshToken = ""
	}
	c.JSON(status, out)
}
