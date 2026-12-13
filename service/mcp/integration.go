package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const requestPurpose = "mcp_consent"

var appIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Select the registration from the key's server-side OAuth binding. Neither an
// application name supplied by the caller nor a user-editable key name is proof.
type integrationApp struct {
	ProviderID int `json:"provider_id"`
	id         string
	ReturnURL  string   `json:"return_url"`
	Scopes     []string `json:"scopes"`
	origin     string
}

func integrationApps() map[int]integrationApp {
	var apps map[string]integrationApp
	if common.UnmarshalJsonStr(os.Getenv("MCP_INTEGRATION_APPS"), &apps) != nil {
		return nil
	}
	byProvider := make(map[int]integrationApp, len(apps))
	for id, app := range apps {
		u, err := endpoint(app.ReturnURL)
		_, duplicate := byProvider[app.ProviderID]
		if !appIDPattern.MatchString(id) || app.ProviderID <= 0 || duplicate ||
			err != nil || u.Scheme != "https" || u.RawQuery != "" || u.ForceQuery ||
			strings.ContainsAny(app.ReturnURL, "#\\") || len(app.Scopes) == 0 {
			return nil
		}
		app.origin, err = common.NormalizeOrigin("https://" + u.Host)
		if err != nil || len(app.Scopes) > 4 {
			return nil
		}
		for _, scope := range app.Scopes {
			switch scope {
			case "read", "personal", "authorize", "disconnect":
			default:
				return nil
			}
		}
		app.id = id
		byProvider[app.ProviderID] = app
	}
	return byProvider
}

// Keep references and fingerprints in the sealed consent and OAuth flows.
// Never persist the user API key in either flow.
type IntegrationIdentity struct {
	AppID       string
	ConfigHash  string
	UserID      int
	AuthVersion int64
	TokenID     int
	KeyHash     string
}

func integrationForKey(user *model.User, token *model.Token, scope string) (*IntegrationIdentity, integrationApp, error) {
	denied := fail(403, "API key access is denied.")
	apps := integrationApps()
	if len(apps) == 0 {
		return nil, integrationApp{}, denied
	}
	var bindings []model.UserOAuthBinding
	err := model.DB.Where("user_id = ? AND model_token_id = ?", user.Id, token.Id).Limit(2).Find(&bindings).Error
	if err != nil || len(bindings) != 1 || bindings[0].ProviderUserId == "" {
		return nil, integrationApp{}, denied
	}
	binding := bindings[0]
	app, ok := apps[binding.ProviderId]
	if !ok || !slices.Contains(app.Scopes, scope) {
		return nil, integrationApp{}, denied
	}
	provider, err := model.GetCustomOAuthProviderById(binding.ProviderId)
	if err != nil || !provider.Enabled || provider.UserIdField != "sub" || provider.WellKnown == "" || provider.AccessPolicy != "" {
		return nil, integrationApp{}, denied
	}
	// Configuration changes, account rebinding and key rotation invalidate
	// outstanding confirmations even when the user and server IDs are unchanged.
	data, err := common.Marshal([]any{app, binding.Id, binding.ProviderUserId, provider.WellKnown})
	if err != nil {
		return nil, integrationApp{}, err
	}
	hash := sha256.Sum256(data)
	identity := &IntegrationIdentity{
		AppID: app.id, ConfigHash: hex.EncodeToString(hash[:]), UserID: user.Id,
		AuthVersion: user.AuthVersion, TokenID: token.Id, KeyHash: model.AccessTokenFingerprint(token.Key),
	}
	return identity, app, nil
}

func AuthenticateIntegration(c *gin.Context, scope string) (*IntegrationIdentity, error) {
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 515 {
		return nil, fail(401, "A valid API key is required.")
	}
	key, ok := strings.CutPrefix(parts[1], "sk-")
	if !ok || key == "" {
		return nil, fail(401, "A valid API key is required.")
	}
	user, token, err := gatewayPrincipal(c, key)
	if err != nil {
		return nil, err
	}
	identity, _, err := integrationForKey(user, token, scope)
	return identity, err
}

// The originating backend's IP restrictions are checked at the API boundary.
// Consent and OAuth callbacks arrive from the user's browser.
func (identity IntegrationIdentity) validateConsent() (integrationApp, error) {
	key, err := model.GetTokenByIds(identity.TokenID, identity.UserID)
	if err != nil || !gatewayKeyActive(key) {
		return integrationApp{}, fail(401, "A valid API key is required.")
	}
	user, err := model.GetUserById(identity.UserID, false)
	if err != nil || user.Status != common.UserStatusEnabled {
		return integrationApp{}, fail(403, "API key access is denied.")
	}
	current, app, err := integrationForKey(user, key, "authorize")
	if err != nil || *current != identity {
		return integrationApp{}, fail(403, "API key access is denied.")
	}
	return app, nil
}

type IntegrationRequest struct {
	Identity IntegrationIdentity
	ServerID string
	Revision string
	State    string
}

func (request *IntegrationRequest) ResultURL(result string) (string, error) {
	app, err := request.Identity.validateConsent()
	if err != nil {
		return "", err
	}
	q := url.Values{"server_id": {request.ServerID}, "result": {result}, "state": {request.State}}
	return app.ReturnURL + "?" + q.Encode(), nil
}

func NewIntegrationRequest(identity IntegrationIdentity, id, returnURL, state string) (string, error) {
	app, err := identity.validateConsent()
	if err != nil {
		return "", err
	}
	if (returnURL != "" && app.ReturnURL != returnURL) || strings.TrimSpace(state) == "" || len(state) > 256 || strings.ContainsAny(state, "\r\n\t") {
		return "", fail(400, "Invalid MCP configuration.")
	}
	base, err := PublicURL()
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(base, "https://") {
		return "", fail(503, "Configure the MCP public HTTPS origin.")
	}
	server, err := model.GetMCPServerForUser(id, identity.UserID)
	if err != nil || !server.Enabled {
		return "", fail(404, "MCP server is unavailable.")
	}
	req := IntegrationRequest{Identity: identity, ServerID: server.ID, Revision: server.Revision, State: state}
	payload, err := seal(req, requestPurpose)
	if err != nil {
		return "", err
	}
	ticket, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: requestPurpose, Provider: identity.AppID, UserId: identity.UserID, Payload: payload, ExpiresAt: time.Now().Add(5 * time.Minute)})
	if err != nil {
		return "", err
	}
	return base + "/mcp-marketplace?mcp_request=" + ticket, nil
}

type ConsentView struct {
	AppID    string `json:"app_id"`
	Origin   string `json:"origin"`
	ServerID string `json:"server_id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
}

func IntegrationConsent(ticket string, identity model.AuthSessionIdentity, consume bool) (*IntegrationRequest, *ConsentView, error) {
	invalid := fail(400, "MCP authorization expired or could not be verified.")
	if len(ticket) != 43 || identity.UserID <= 0 {
		return nil, nil, invalid
	}
	match := model.AuthFlowMatch{Purpose: requestPurpose, UserId: identity.UserID}
	flow, err := model.GetAuthFlow(ticket, match)
	var req IntegrationRequest
	if err != nil || open(flow.Payload, requestPurpose, &req) != nil || req.Identity.UserID != identity.UserID || req.Identity.AppID != flow.Provider {
		return nil, nil, invalid
	}
	app, err := req.Identity.validateConsent()
	if err != nil {
		return nil, nil, invalid
	}
	server, err := model.GetMCPServerForUser(req.ServerID, identity.UserID)
	if err != nil || !server.Enabled || server.Revision != req.Revision {
		return nil, nil, invalid
	}
	target, err := endpoint(server.URL)
	if err != nil {
		return nil, nil, invalid
	}
	if consume {
		match.Provider = flow.Provider
		_, err = model.ConsumeAuthFlowWithAction(ticket, match, func(tx *gorm.DB, _ *model.AuthFlow) error {
			return model.ValidateAuthSessionWithTx(tx, identity)
		})
		if err != nil {
			return nil, nil, invalid
		}
	}
	return &req, &ConsentView{AppID: flow.Provider, Origin: app.origin, ServerID: server.ID, Name: server.Name, Host: target.Host}, nil
}

func (request *IntegrationRequest) Connect(ctx context.Context, identity model.AuthSessionIdentity) (*ConnectResult, error) {
	return startConnection(ctx, request.ServerID, identity, request)
}
