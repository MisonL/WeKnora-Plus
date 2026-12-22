package router

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/logger"
)

// spaContentSecurityPolicy is the policy of the main SPA shell.
const spaContentSecurityPolicy = "script-src 'self' 'wasm-unsafe-eval'; frame-ancestors 'self'; object-src 'none'; base-uri 'self'"

// embedContentSecurityPolicy is the SPA policy with the channel's own
// frame-ancestors allowlist replacing the shell's. embed.html is served from
// the same assets directory and its inline theme script was externalised too,
// so it can share the script restriction. 'wasm-unsafe-eval' only allows
// WebAssembly compilation (pdf.js); inline and eval scripts stay blocked.
func embedContentSecurityPolicy(frameAncestors string) string {
	return "script-src 'self' 'wasm-unsafe-eval'; " + frameAncestors + "; object-src 'none'; base-uri 'self'"
}

// serveFrontendStatic registers a middleware that serves the frontend SPA
// from the ./web directory if it exists. Must be called BEFORE auth middleware
// so static files are served without authentication.
func serveFrontendStatic(r *gin.Engine) {
	webDir := os.Getenv("WEKNORA_WEB_DIR")
	if webDir == "" {
		webDir = "./web"
	}
	absDir, _ := filepath.Abs(webDir)
	indexPath := filepath.Join(absDir, "index.html")
	if _, err := os.Stat(indexPath); err != nil {
		return
	}

	logger.Infof(context.Background(), "[Router] Serving frontend static files from %s", absDir)

	fs := http.Dir(absDir)
	fileServer := http.FileServer(fs)

	r.Use(func(c *gin.Context) {
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.Next()
			return
		}
		// Gin resolves registered routes before middleware; preserve their auth and handlers.
		if c.FullPath() != "" {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		if strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/health") || strings.HasPrefix(path, "/swagger/") ||
			strings.HasPrefix(path, "/mcp/") || strings.HasPrefix(path, "/r/") || path == "/files" {
			c.Next()
			return
		}
		// Embed pages need the dedicated entry point and the channel CSP set by
		// embedFrameAncestorsMiddleware. Keep the main SPA same-origin only.
		if strings.HasPrefix(path, "/embed/") {
			c.File(filepath.Join(absDir, "embed.html"))
			c.Abort()
			return
		}
		// Match the container image's baseline security headers; embed pages
		// keep their per-channel CSP from embedFrameAncestorsMiddleware.
		// script-src 'self' is safe here because index.html has no inline
		// scripts (all externalised under public/); 'wasm-unsafe-eval' only
		// allows WebAssembly compilation (pdf.js).
		c.Header("X-Frame-Options", "SAMEORIGIN")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")
		c.Header("Content-Security-Policy", spaContentSecurityPolicy)
		fullPath := filepath.Join(absDir, path)
		if info, err := os.Stat(fullPath); err == nil && !info.IsDir() {
			setFrontendCacheHeaders(c.Writer, path)
			fileServer.ServeHTTP(c.Writer, c.Request)
			c.Abort()
			return
		}
		setFrontendCacheHeaders(c.Writer, "/index.html")
		c.File(indexPath)
		c.Abort()
	})
}

// setFrontendCacheHeaders sets Cache-Control headers for frontend static resources.
// Vite 构建产物中 /assets/* 的文件名带 hash，可长期缓存；其余（index.html、config.js、favicon 等）
// 每次都需 revalidate，避免前端升级后用户看到旧版本。
func setFrontendCacheHeaders(w http.ResponseWriter, path string) {
	if strings.HasPrefix(path, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		return
	}
	w.Header().Set("Cache-Control", "no-cache, must-revalidate")
}
