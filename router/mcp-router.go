package router

import (
	"net/http"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/authz"
	mcpsvc "github.com/QuantumNous/new-api/service/mcp"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

func SetMCPRouter(engine *gin.Engine) {
	gate := func(c *gin.Context) {
		if !mcpsvc.Enabled() {
			c.AbortWithStatus(404)
			return
		}
		c.Next()
	}
	api := engine.Group("/api/mcp", gate, middleware.RouteTag("api"), middleware.DisableCache(), middleware.GlobalAPIRateLimit())
	api.GET("/oauth/callback/:id", middleware.CriticalRateLimit(), controller.MCPOAuthCallback)
	api.GET("/oauth/client/:id", controller.MCPClientMetadata)
	session := api.Group("", middleware.UserAuth(), func(c *gin.Context) {
		if _, ok := middleware.GetSessionAuthIdentity(c); !ok {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if c.Request.Method != http.MethodGet && (c.GetHeader("X-MCP-Request") != "1" || c.GetHeader("Sec-Fetch-Site") == "cross-site" || !mcpsvc.AllowedOrigin(c.GetHeader("Origin"))) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	})
	session.POST("/integration/consent", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPIntegrationConsent)
	session.GET("/marketplace", controller.MCPList)
	session.GET("/connections", controller.MCPList)
	session.POST("/subscriptions/:id", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPMembership)
	session.DELETE("/subscriptions/:id", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPMembership)
	session.GET("/personal/:id", controller.MCPServerDetails)
	session.POST("/personal", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPWriteServer)
	session.POST("/personal/import", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPWriteServer)
	session.PUT("/personal/:id", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPWriteServer)
	session.DELETE("/personal/:id", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPWriteServer)
	session.POST("/connections/:id/reset", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPConnect)
	session.POST("/connections/:id/check", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPCheck)
	session.POST("/connections/:id", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPConnect)
	session.PUT("/connections/:id", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPConnect)
	session.DELETE("/connections/:id", middleware.UserCriticalRateLimit("mcp-connect"), controller.MCPConnect)
	admin := session.Group("", middleware.AdminAuth())
	admin.GET("/servers/:id", middleware.RequirePermission(authz.MCPManage), controller.MCPServerDetails)
	admin.GET("/servers", middleware.RequirePermission(authz.MCPRead), controller.MCPList)
	admin.POST("/servers", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	admin.POST("/servers/import", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	admin.PUT("/servers/:id", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	admin.DELETE("/servers/:id", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	// Separate scoped bearer routes never accept a dashboard session or PAT.
	integrations := engine.Group("/api/integrations/mcp", gate, middleware.RouteTag("api"), middleware.DisableCache(), middleware.GlobalAPIRateLimit())
	// Only the engine backend exchanges credentials and calls management APIs.
	// A registered return URL is a redirect destination, never a CORS grant.
	integrations.Use(func(c *gin.Context) {
		if c.GetHeader("Origin") != "" || c.GetHeader("Sec-Fetch-Site") != "" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	})
	integrations.POST("/token", controller.MCPIntegrationToken(middleware.CriticalRateLimit()))
	read := controller.RequireMCPIntegration("read")
	create := controller.RequireMCPIntegration("personal")
	writeLimit := middleware.UserCriticalRateLimit("mcp-connect")
	integrations.GET("/marketplace", read, controller.MCPList)
	integrations.GET("/connections", read, controller.MCPList)
	integrations.GET("/connections/:id", read, controller.MCPIntegrationConnection)
	integrations.POST("/personal", create, writeLimit, controller.MCPWriteServer)
	integrations.POST("/personal/import", create, writeLimit, controller.MCPWriteServer)
	integrations.POST("/subscriptions/:id", controller.RequireMCPIntegration("authorize"), writeLimit, controller.MCPMembership)
	integrations.POST("/connections/:id/authorize", controller.RequireMCPIntegration("authorize"), writeLimit, controller.MCPIntegrationAuthorize)
	integrations.DELETE("/connections/:id", controller.RequireMCPIntegration("disconnect"), writeLimit, controller.MCPIntegrationConnection)

	// Keep the data path outside dashboard gzip and model relay middleware.
	// Browser clients use explicit API keys, not dashboard cookies. Allow the
	// protocol's extensible Mcp-Param-* headers; Authorization needs an explicit
	// entry because CORS header wildcards never cover it.
	proxy := engine.Group("/mcp", gate, cors.New(cors.Config{
		AllowOriginFunc: mcpsvc.AllowedOrigin,
		AllowMethods:    []string{http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodOptions},
		AllowHeaders:    []string{"Authorization", "*"},
		ExposeHeaders:   []string{"Mcp-Session-Id", "Mcp-Protocol-Version", "WWW-Authenticate", "Retry-After"},
	}), middleware.RouteTag("mcp"), middleware.GlobalAPIRateLimit())
	proxy.OPTIONS("/*path", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	proxy.POST("/*path", mcpsvc.Gateway)
	proxy.GET("/*path", mcpsvc.Gateway)
	proxy.DELETE("/*path", mcpsvc.Gateway)
}
