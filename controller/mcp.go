package controller

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	mcpsvc "github.com/QuantumNous/new-api/service/mcp"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func mcpError(c *gin.Context, err error) {
	status, message := 500, "MCP request failed."
	var failure *mcpsvc.Failure
	switch {
	case errors.As(err, &failure):
		status, message = failure.Status, failure.Message
		if failure.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
		}
		if status < 400 || status > 599 {
			status = 502
		}
	case errors.Is(err, service.ErrLoginSessionRevoked), errors.Is(err, service.ErrLoginSessionInvalid):
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	case errors.Is(err, model.ErrMCPConflict):
		status, message = 409, err.Error()
	case errors.Is(err, gorm.ErrRecordNotFound):
		status, message = 404, "MCP server is unavailable."
	}
	common.ApiErrorStatus(c, status, common.NewMessage(message), gin.H{"code": mcpsvc.ErrorCode(status, message)})
}

func mcpLookupError(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		mcpError(c, err)
		return
	}
	mcpError(c, mcpsvc.DatabaseUnavailable())
}

func MCPList(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	page = min(max(page, 1), 100000)
	search := c.Query("search")
	if len(search) > 200 {
		search = search[:200]
	}
	scope := "marketplace"
	if strings.HasSuffix(c.FullPath(), "/servers") {
		scope = "admin"
	}
	if strings.HasSuffix(c.FullPath(), "/connections") {
		scope = "mine"
	}
	result, err := mcpsvc.ListServers(c.GetInt("id"), scope, page, search)
	if err != nil {
		mcpError(c, err)
		return
	}
	if _, ok := c.Get(integrationIdentityKey); ok {
		for i := range result.Items {
			result.Items[i].URL = ""
		}
	}
	common.ApiSuccess(c, result)
}

func MCPWriteServer(c *gin.Context) {
	ownerID := 0
	scope := service.VerificationScopeMCPManage
	if strings.Contains(c.FullPath(), "/personal") {
		ownerID, scope = c.GetInt("id"), service.VerificationScopeMCPConnect
	}
	if c.Request.Method == http.MethodPost || c.Request.Method == http.MethodDelete {
		scope = ""
	}
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, mcpsvc.MaxBody))
	if err != nil {
		mcpError(c, &mcpsvc.Failure{Status: 413, Message: "MCP request is too large."})
		return
	}
	if scope != "" {
		// Bind verification to the exact body, method and path of the request.
		digest := sha256.Sum256(data)
		target := c.Request.Method + " " + c.Request.URL.Path
		context, err := common.Marshal(map[string]string{"target": target, "digest": fmt.Sprintf("%x", digest)})
		if err != nil {
			mcpError(c, err)
			return
		}
		if middleware.RequireSecurityProof(c, service.VerificationOperation{Scope: scope, Context: context}) == nil {
			return
		}
	}
	defer func() { mcpAudit(c, c.GetInt("id"), "mcp.server.manage", err == nil) }()
	if strings.HasSuffix(c.FullPath(), "/import") {
		var rows []*model.MCPServer
		rows, err = mcpsvc.ImportServers(data)
		if err == nil {
			for _, row := range rows {
				row.OwnerUserID = ownerID
			}
			err = mcpsvc.CreateServers(rows)
		}
		if err != nil {
			mcpError(c, err)
			return
		}
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		common.ApiSuccess(c, gin.H{"count": len(rows), "ids": ids})
		return
	}
	var input mcpsvc.ServerInput
	if err = common.Unmarshal(data, &input); err != nil {
		mcpError(c, &mcpsvc.Failure{Status: 400, Message: "Invalid MCP configuration."})
		return
	}
	var existing *model.MCPServer
	if c.Param("id") != "" {
		existing, err = model.GetMCPServer(c.Param("id"))
		if err != nil {
			mcpLookupError(c, err)
			return
		}
		if existing.OwnerUserID != ownerID {
			err = gorm.ErrRecordNotFound
			mcpError(c, err)
			return
		}
		if existing.ManagementRevision() != input.Revision {
			err = model.ErrMCPConflict
			mcpError(c, err)
			return
		}
	}
	if ownerID != 0 {
		input.AuthMode, input.Enabled, input.Client, input.Description = "auto", true, nil, ""
	}
	serverID := c.Param("id")
	if c.Request.Method == http.MethodDelete {
		err = model.DeleteMCPServer(existing.ID, input.Revision)
	} else {
		var server *model.MCPServer
		server, err = mcpsvc.NormalizeServer(input, existing)
		if err == nil {
			server.OwnerUserID = ownerID
			if existing == nil {
				err = mcpsvc.CreateServers([]*model.MCPServer{server})
			} else {
				err = model.UpdateMCPServer(server, input.Revision)
			}
			serverID = server.ID
		}
	}
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"id": serverID})
}

func MCPConnect(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	var err error
	defer func() { mcpAudit(c, c.GetInt("id"), "mcp.connection.change", err == nil) }()
	reset := strings.HasSuffix(c.FullPath(), "/reset")
	// Connect validates the session and server in the service. A direct
	// mutation (including the disconnect before reset) needs its own check.
	if reset || c.Request.Method != http.MethodPost {
		if _, _, err = service.ValidateLoginSession(identity); err != nil {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		if _, err = model.GetMCPServerForUser(c.Param("id"), identity.UserID); err != nil {
			mcpLookupError(c, err)
			return
		}
	}
	if reset {
		if err = model.DisconnectMCPConnection(identity.UserID, c.Param("id")); err != nil {
			mcpError(c, err)
			return
		}
	}
	if c.Request.Method == http.MethodPut || c.Request.Method == http.MethodDelete {
		err = changeMCPConnection(c, identity.UserID, c.Param("id"))
		if err != nil {
			mcpError(c, err)
			return
		}
		common.ApiSuccess(c, nil)
		return
	}
	result, err := mcpsvc.StartDashboardConnection(c.Request.Context(), c.Param("id"), identity)
	if err != nil {
		mcpError(c, err)
		return
	}
	sendMCPConnection(c, c.Param("id"), result)
}

// A switch can pause an existing grant. Enabling still requires the consent flow.
func changeMCPConnection(c *gin.Context, userID int, serverID string) error {
	if c.Request.Method == http.MethodDelete {
		return model.DisconnectMCPConnection(userID, serverID)
	}
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if c.Request.Method != http.MethodPut || common.DecodeJsonBody(http.MaxBytesReader(c.Writer, c.Request.Body, mcpsvc.MaxBody), &input) != nil || input.Enabled == nil || *input.Enabled {
		return &mcpsvc.Failure{Status: 400, Message: "Invalid MCP configuration."}
	}
	return model.PauseMCPConnection(userID, serverID)
}

func sendMCPConnection(c *gin.Context, serverID string, result *mcpsvc.ConnectResult) {
	if result.State != "" {
		base, _ := mcpsvc.PublicURL()
		http.SetCookie(c.Writer, &http.Cookie{Name: mcpsvc.CookieName(result.State), Value: result.Cookie,
			Path: "/api/mcp/oauth/callback/" + serverID, MaxAge: 600, HttpOnly: true, Secure: strings.HasPrefix(base, "https://"), SameSite: http.SameSiteLaxMode})
	}
	common.ApiSuccess(c, result)
}

func MCPOAuthCallback(c *gin.Context) {
	c.Header("Referrer-Policy", "no-referrer")
	query := c.Request.URL.Query()
	for _, key := range []string{"state", "code", "iss", "error"} {
		if len(query[key]) > 1 {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
	}
	state := query.Get("state")
	cookie, _ := c.Cookie(mcpsvc.CookieName(state))
	base, err := mcpsvc.PublicURL()
	if err != nil {
		mcpError(c, err)
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: mcpsvc.CookieName(state), Value: "", Path: "/api/mcp/oauth/callback/" + c.Param("id"),
		MaxAge: -1, HttpOnly: true, Secure: strings.HasPrefix(base, "https://"), SameSite: http.SameSiteLaxMode})
	completion, err := mcpsvc.CompleteConnection(c.Request.Context(), c.Param("id"), state, cookie, query.Get("code"), query.Get("iss"), query.Get("error"))
	if completion.Integration != nil {
		c.Set("mcp_app_id", mcpsvc.IntegrationApp)
	}
	mcpAudit(c, completion.UserID, "mcp.oauth.complete", err == nil)
	result := "success"
	if err != nil {
		result = "failed"
	}
	if completion.Integration != nil {
		if err != nil && query.Get("error") == "access_denied" {
			result = "cancelled"
		}
		if target, returnErr := completion.Integration.ResultURL(result); returnErr == nil {
			c.Redirect(http.StatusSeeOther, target)
			return
		}
	}
	c.Redirect(http.StatusSeeOther, base+"/mcp-marketplace?tab=mine&oauth="+result+"&server="+c.Param("id"))
}

func MCPServerDetails(c *gin.Context) {
	ownerID := 0
	if strings.Contains(c.FullPath(), "/personal/") {
		ownerID = c.GetInt("id")
	}
	view, err := mcpsvc.ServerDetails(c.Param("id"), ownerID)
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, view)
}

func MCPMembership(c *gin.Context) {
	server, err := model.GetMCPServerForUser(c.Param("id"), c.GetInt("id"))
	if err == nil && server.OwnerUserID != 0 {
		err = gorm.ErrRecordNotFound
	}
	if err == nil {
		if c.Request.Method == http.MethodDelete {
			err = model.RemoveMCPConnection(c.GetInt("id"), server.ID)
		} else {
			_, err = model.AddMCPConnection(c.GetInt("id"), server.ID)
		}
	}
	mcpAudit(c, c.GetInt("id"), "mcp.connection.change", err == nil)
	if err != nil {
		mcpLookupError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}

func MCPCheck(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	err := mcpsvc.CheckConnection(c.Request.Context(), c.Param("id"), identity)
	if err != nil {
		mcpError(c, err)
		return
	}
	common.ApiSuccess(c, nil)
}

func MCPClientMetadata(c *gin.Context) {
	server, err := model.GetMCPServer(c.Param("id"))
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		mcpError(c, mcpsvc.DatabaseUnavailable())
		return
	}
	if err != nil || !server.Enabled {
		c.AbortWithStatus(404)
		return
	}
	metadata, err := mcpsvc.ClientMetadata(server.ID)
	if err != nil {
		mcpError(c, err)
		return
	}
	c.JSON(http.StatusOK, metadata)
}

func mcpAudit(c *gin.Context, userID int, action string, success bool) {
	common.SetContextKey(c, constant.ContextKeyAuditLogged, true)
	role := c.GetInt("role")
	if role == 0 && userID > 0 {
		if user, err := model.GetUserById(userID, false); err == nil {
			role = user.Role
		}
	}
	serverID := c.Param("id")
	if serverID == "" {
		serverID = c.GetString("mcp_server_id")
	}
	fields := model.AuditFields{"server_id": serverID}
	method := "session"
	if strings.HasPrefix(c.FullPath(), "/api/integrations/mcp/") {
		method = "mcp_integration"
	}
	if app := c.GetString("mcp_app_id"); app != "" {
		fields["app_id"] = app
	}
	model.RecordAuditLog(c, model.AuditLog{UserId: userID, ActorRole: role, AuthMethod: method, Category: model.AuditCategorySecurity,
		Action: action, Success: success, Content: action,
		Other: model.AuditOther{Op: &model.AuditOperation{Action: action, Params: fields}}})
}
