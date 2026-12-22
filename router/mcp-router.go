package router

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service/authz"
	mcpsvc "github.com/QuantumNous/new-api/service/mcp"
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
	ingress := middleware.MCPIngressRateLimit()
	api := engine.Group("/api/mcp", gate, middleware.RouteTag("api"), middleware.DisableCache(), ingress)
	api.GET("/oauth/callback/:id", middleware.CriticalRateLimit(), controller.MCPOAuthCallback)
	api.GET("/oauth/client/:id", controller.MCPClientMetadata)
	session := api.Group("", middleware.UserAuth(), func(c *gin.Context) {
		_, ok := middleware.GetSessionAuthIdentity(c)
		if !ok {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if c.Request.Method != http.MethodGet && (c.GetHeader("X-MCP-Request") != "1" || c.GetHeader("Sec-Fetch-Site") == "cross-site" || !mcpsvc.AllowedDashboardOrigin(c.GetHeader("Origin"))) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if values := c.Request.Header.Values("X-MCP-Embed"); len(values) > 0 {
			if len(values) != 1 || len(values[0]) != 43 || strings.HasPrefix(c.FullPath(), "/api/mcp/servers") {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
		}
		c.Next()
	})
	managementLimit := middleware.MCPManagementRateLimit()
	session.Use(managementLimit)
	session.POST("/embed/verify", controller.MCPVerifyEmbed)
	session.DELETE("/embed", func(c *gin.Context) {
		identity, _ := middleware.GetSessionAuthIdentity(c)
		if _, err := model.ConsumeAuthFlow(c.GetHeader("X-MCP-Embed"), model.MCPEmbedMatch(identity)); err != nil {
			c.AbortWithStatus(403)
			return
		}
		c.Status(204)
	})
	// Verification and revocation above validate the proof themselves.
	session.Use(func(c *gin.Context) {
		if proof := c.GetHeader("X-MCP-Embed"); proof != "" {
			identity, _ := middleware.GetSessionAuthIdentity(c)
			if mcpsvc.CheckEmbed(proof, identity) != nil {
				c.AbortWithStatus(http.StatusForbidden)
			}
		}
	})
	session.POST("/oauth/launch", controller.MCPBFFLaunch)
	session.GET("/marketplace", controller.MCPList)
	session.GET("/connections", controller.MCPList)
	session.DELETE("/subscriptions/:id", controller.MCPRemoveSubscription)
	session.GET("/personal/:id", controller.MCPServerDetails)
	session.POST("/personal", controller.MCPWriteServer)
	session.POST("/personal/import", controller.MCPWriteServer)
	session.PUT("/personal/:id", controller.MCPWriteServer)
	session.DELETE("/personal/:id", controller.MCPWriteServer)
	session.POST("/connections/:id", controller.MCPConnect)
	session.PUT("/connections/:id", controller.MCPConnect)
	session.DELETE("/connections/:id", controller.MCPConnect)
	admin := session.Group("", middleware.AdminAuth())
	admin.GET("/servers/:id", middleware.RequirePermission(authz.MCPManage), controller.MCPServerDetails)
	admin.GET("/servers", middleware.RequirePermission(authz.MCPRead), controller.MCPList)
	admin.POST("/servers", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	admin.POST("/servers/import", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	admin.PUT("/servers/:id", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	admin.DELETE("/servers/:id", middleware.RequirePermission(authz.MCPManage), controller.MCPWriteServer)
	// A bound model key can read connections and attest the expected iframe user.
	integrations := engine.Group("/api/integrations/mcp", gate, middleware.RouteTag("api"), middleware.DisableCache(), ingress)
	// Only the host backend uses these endpoints.
	integrations.Use(func(c *gin.Context) {
		if mcpsvc.IsBrowserRequest(c.Request) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	})
	integrations.Use(controller.RequireMCPIntegration, managementLimit)
	integrations.POST("/embed-ticket", controller.MCPIssueEmbedTicket)
	integrations.GET("/marketplace", controller.MCPList)
	integrations.GET("/connections", controller.MCPList)
	integrations.GET("/connections/:id", controller.MCPIntegrationConnection)
	if len(mcpsvc.BFFOrigins()) > 0 {
		bff := integrations.Group("", controller.RequireMCPBFF)
		bff.POST("/personal", controller.MCPWriteServer)
		bff.POST("/personal/import", controller.MCPWriteServer)
		bff.POST("/connections/:id/authorize", controller.MCPBFFConnect)
		bff.PUT("/connections/:id", controller.MCPChangeConnection)
		bff.DELETE("/connections/:id", controller.MCPChangeConnection)
	}

	// Deny preflights explicitly so unmatched OPTIONS cannot reach the relay's permissive CORS middleware.
	denyPreflight := func(c *gin.Context) { c.AbortWithStatus(http.StatusForbidden) }
	engine.OPTIONS("/api/integrations/mcp/*path", gate, denyPreflight)
	proxy := engine.Group("/mcp", gate, middleware.RouteTag("mcp"), ingress)
	proxy.OPTIONS("/*path", denyPreflight)
	gateway := mcpsvc.Gateway(middleware.MCPToolRateLimit())
	proxy.Match([]string{http.MethodGet, http.MethodPost, http.MethodDelete}, "/:id", gateway)
}
