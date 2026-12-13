package controller

import (
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	mcpsvc "github.com/QuantumNous/new-api/service/mcp"
	"github.com/gin-gonic/gin"
)

const integrationIdentityKey = "mcp_integration_identity"

// Only the registered backend holds both client credentials and the user's
// gateway key. Neither credential is ever returned to browser callers.
// Apply the shared IP login limit to failed exchanges. Authenticated backend
// requests share one egress IP and already pass the global and user limits.
func MCPIntegrationToken(limitFailure gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		appID, secret, ok := c.Request.BasicAuth()
		var input struct {
			Key    string   `json:"api_key"`
			Scopes []string `json:"scopes"`
		}
		var bearer string
		var identity *mcpsvc.IntegrationIdentity
		var err error = &mcpsvc.Failure{Status: 401, Message: "A valid API key is required."}
		if ok && common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 4096), &input) == nil {
			bearer, identity, err = mcpsvc.IssueIntegrationToken(c, appID, secret, input.Key, input.Scopes)
		}
		if err != nil {
			limitFailure(c)
			if c.IsAborted() {
				return
			}
			mcpError(c, err)
			mcpAudit(c, 0, "mcp.integration.token", false)
			return
		}
		c.Set("mcp_app_id", identity.AppID)
		mcpAudit(c, identity.UserID, "mcp.integration.token", true)
		common.ApiSuccess(c, gin.H{"access_token": bearer, "token_type": "Bearer", "expires_at": identity.ExpiresAt, "scopes": identity.Scopes})
	}
}

func RequireMCPIntegration(scope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		identity, err := mcpsvc.AuthenticateIntegration(c, scope)
		if err != nil {
			mcpError(c, err)
			c.Abort()
			return
		}
		c.Set(integrationIdentityKey, identity)
		c.Set("id", identity.UserID)
		c.Set("mcp_app_id", identity.AppID)
		c.Next()
	}
}

func MCPIntegrationConnection(c *gin.Context) {
	userID := c.GetInt("id")
	server, err := model.GetMCPServerForUser(c.Param("id"), userID)
	if err != nil {
		mcpError(c, err)
		return
	}
	if c.Request.Method == http.MethodDelete {
		err = model.DisconnectMCPConnection(userID, server.ID)
		mcpAudit(c, userID, "mcp.connection.change", err == nil)
		if err != nil {
			mcpError(c, err)
			return
		}
		common.ApiSuccess(c, nil)
		return
	}
	status, err := mcpsvc.ConnectionStatus(userID, server)
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, status)
}

func MCPIntegrationAuthorize(c *gin.Context) {
	identity := c.MustGet(integrationIdentityKey).(*mcpsvc.IntegrationIdentity)
	var input struct {
		ReturnURL string `json:"return_url"`
		State     string `json:"state"`
	}
	if common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 8192), &input) != nil {
		mcpError(c, &mcpsvc.Failure{Status: 400, Message: "Invalid MCP configuration."})
		return
	}
	target, err := mcpsvc.NewIntegrationRequest(*identity, c.Param("id"), input.ReturnURL, input.State)
	if err != nil {
		mcpError(c, err)
		mcpAudit(c, identity.UserID, "mcp.integration.request", false)
		return
	}
	mcpAudit(c, identity.UserID, "mcp.integration.request", true)
	common.ApiSuccess(c, gin.H{"authorize_url": target})
}

// Preview never initiates upstream traffic. Confirm and cancel atomically
// consume the same user-bound ticket before either can change a connection.
func MCPIntegrationConsent(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	var input struct {
		Ticket string `json:"ticket"`
		Action string `json:"action"`
	}
	if !ok || common.DecodeJson(http.MaxBytesReader(c.Writer, c.Request.Body, 1024), &input) != nil ||
		(input.Action != "preview" && input.Action != "confirm" && input.Action != "cancel") {
		mcpError(c, &mcpsvc.Failure{Status: 400, Message: "Invalid MCP configuration."})
		return
	}
	req, view, err := mcpsvc.IntegrationConsent(input.Ticket, identity, input.Action != "preview")
	if err != nil {
		mcpError(c, err)
		return
	}
	if input.Action == "preview" {
		common.ApiSuccess(c, view)
		return
	}
	c.Set("mcp_app_id", view.AppID)
	c.Set("mcp_server_id", view.ServerID)
	outcome := "cancelled"
	if input.Action == "confirm" {
		result, connectErr := req.Connect(c.Request.Context(), identity)
		mcpAudit(c, identity.UserID, "mcp.connection.change", connectErr == nil)
		if connectErr != nil {
			outcome = "failed"
		} else if result.URL != "" {
			sendMCPConnection(c, view.ServerID, result)
			return
		} else {
			outcome = "success"
		}
	} else {
		mcpAudit(c, identity.UserID, "mcp.integration.cancel", true)
	}
	target, err := req.ResultURL(outcome)
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"return_url": target})
}
