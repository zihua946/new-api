package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	mcpsvc "github.com/QuantumNous/new-api/service/mcp"
	"github.com/gin-gonic/gin"
)

func RequireMCPIntegration(c *gin.Context) {
	identity, err := mcpsvc.AuthenticateIntegration(c)
	if err != nil {
		mcpError(c, err)
		c.Abort()
		return
	}
	c.Set("id", identity.UserID)
	c.Set("mcp_identity", identity)
	c.Next()
}

func MCPIntegrationConnection(c *gin.Context) {
	userID := c.GetInt("id")
	server, err := model.GetMCPServerForUser(c.Param("id"), userID)
	if err != nil {
		mcpLookupError(c, err)
		return
	}
	status, err := mcpsvc.ConnectionStatus(userID, server)
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, status)
}

func MCPIssueEmbedTicket(c *gin.Context) {
	var input struct {
		mcpsvc.EmbedRequest
		ProviderID int    `json:"provider_id"`
		Issuer     string `json:"issuer"`
		Subject    string `json:"subject"`
	}
	if common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 4096), &input) != nil {
		c.AbortWithStatus(400)
		return
	}
	identity := c.MustGet("mcp_identity").(*mcpsvc.IntegrationIdentity)
	ticket, err := identity.IssueTicket(input.EmbedRequest, input.ProviderID, input.Issuer, input.Subject)
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"ticket": ticket})
}

func MCPVerifyEmbed(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	var input mcpsvc.EmbedRequest
	if !ok || common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 2048), &input) != nil {
		c.AbortWithStatus(400)
		return
	}
	proof, err := input.Verify(identity, c.GetHeader("X-MCP-Embed"))
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"proof": proof, "expires_in": int(mcpsvc.EmbedLifetime.Seconds())})
}
