package router

import (
	"embed"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	mcpsvc "github.com/QuantumNous/new-api/service/mcp"
	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

// WebAssets holds the embedded dashboard frontend assets.
type WebAssets struct {
	BuildFS   embed.FS
	IndexPage []byte
}

func SetWebRouter(router *gin.Engine, assets WebAssets, pluginDispatcher gin.HandlerFunc) {
	frontendFS := common.EmbedFolder(assets.BuildFS, "web/dist")
	compress := gzip.Gzip(gzip.DefaultCompression)

	router.NoRoute(
		pluginDispatcher,
		middleware.RouteTag("web"),
		func(c *gin.Context) {
			// ServeFrontendFiles sends build files already compressed.
			if !frontendFS.Exists("/", c.Request.URL.Path) {
				compress(c)
			}
		},
		middleware.AccessTokenAudit(),
		middleware.GlobalWebRateLimit(frontendFS),
		middleware.Cache(),
		middleware.ServeFrontendFiles(frontendFS),
		func(c *gin.Context) {
			path := strings.TrimSuffix(c.Request.URL.Path, "/")
			if strings.HasPrefix(path, "/mcp/") || strings.HasPrefix(c.Request.RequestURI, "/v1") || strings.HasPrefix(c.Request.RequestURI, "/api") || strings.HasPrefix(c.Request.RequestURI, "/assets") {
				controller.RelayNotFound(c)
				return
			}
			query := c.Request.URL.Query()
			c.Header("Cache-Control", "no-cache")
			// Only the marketplace may receive an external framing grant. A
			// silent login returns an inert document inside the marketplace.
			if path == "/mcp-marketplace" || path == "/mcp" || path == "/oauth/casdoor" || query.Has("mcp_request") {
				c.Header("Referrer-Policy", "no-referrer")
				c.Header("Cache-Control", "no-store")
				policy := "frame-ancestors 'none'"
				origins := strings.Join(mcpsvc.EmbedOrigins(), " ")
				if query.Has("mcp_request") {
					c.Header("Content-Security-Policy", policy)
					c.AbortWithStatus(http.StatusGone)
					return
				}
				if path == "/oauth/casdoor" && strings.HasPrefix(query.Get("state"), "mcp.") {
					if origins != "" {
						policy = "default-src 'none'; frame-ancestors 'self' " + origins
					}
					c.Header("Content-Security-Policy", policy)
					c.Data(http.StatusOK, "text/html; charset=utf-8", []byte("<!doctype html>"))
					return
				}
				if path == "/mcp-marketplace" && origins != "" && len(query["embed"]) == 1 && query.Get("embed") == "true" && !query.Has("popup") && !query.Has("authorize") {
					policy = "frame-ancestors " + origins
				}
				c.Header("Content-Security-Policy", policy)
			}
			c.Data(http.StatusOK, "text/html; charset=utf-8", assets.IndexPage)
		},
	)
}
