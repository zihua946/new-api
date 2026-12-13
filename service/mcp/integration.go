package mcp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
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

const (
	integrationAudience = "mcp-integration-v1"
	requestPurpose      = "mcp_consent"
)

var appIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// One client registration owns one exact return address. Neither a browser nor
// an OAuth provider can supply a replacement URL during the flow.
type integrationApp struct {
	SecretHash string   `json:"secret_sha256"`
	ReturnURL  string   `json:"return_url"`
	Scopes     []string `json:"scopes"`
	origin     string
}

func integrationApps() map[string]integrationApp {
	var apps map[string]integrationApp
	if common.UnmarshalJsonStr(os.Getenv("MCP_INTEGRATION_APPS"), &apps) != nil {
		return nil
	}
	for id, app := range apps {
		u, err := endpoint(app.ReturnURL)
		key, keyErr := hex.DecodeString(app.SecretHash)
		if !appIDPattern.MatchString(id) || keyErr != nil || len(key) != sha256.Size ||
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
		apps[id] = app
	}
	return apps
}

func IntegrationOrigin(origin string) bool {
	for _, app := range integrationApps() {
		if origin == app.origin {
			return true
		}
	}
	return false
}

// A management token is not a dashboard session or an MCP invocation key.
// Keep only references and fingerprints so it cannot recover either secret.
type IntegrationIdentity struct {
	AppID       string
	ConfigHash  string
	UserID      int
	AuthVersion int64
	Scopes      []string
	TokenID     int
	KeyHash     string
	ExpiresAt   int64
}

func (app integrationApp) fingerprint() string {
	data, _ := common.Marshal(app)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func IssueIntegrationToken(c *gin.Context, appID, secret, apiKey string, scopes []string) (string, *IntegrationIdentity, error) {
	app, ok := integrationApps()[appID]
	digest := sha256.Sum256([]byte(secret))
	if !ok || len(secret) < 32 || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(digest[:])), []byte(app.SecretHash)) != 1 {
		return "", nil, fail(401, "A valid API key is required.")
	}
	if scopes == nil {
		scopes = app.Scopes
	}
	if len(scopes) == 0 || len(scopes) > len(app.Scopes) {
		return "", nil, fail(403, "API key access is denied.")
	}
	for _, scope := range scopes {
		if !slices.Contains(app.Scopes, scope) {
			return "", nil, fail(403, "API key access is denied.")
		}
	}
	key, ok := strings.CutPrefix(apiKey, "sk-")
	if !ok || key == "" || len(key) > 512 {
		return "", nil, fail(401, "A valid API key is required.")
	}
	user, token, err := gatewayPrincipal(c, key)
	if err != nil {
		return "", nil, err
	}
	identity := &IntegrationIdentity{
		AppID: appID, Scopes: scopes, ConfigHash: app.fingerprint(), UserID: user.Id, AuthVersion: user.AuthVersion,
		TokenID: token.Id, KeyHash: model.AccessTokenFingerprint(key), ExpiresAt: time.Now().Add(5 * time.Minute).Unix(),
	}
	bearer, err := seal(identity, integrationAudience)
	return bearer, identity, err
}

// The backend key's IP restrictions apply to the exchange and each delegated
// request. Browser consent uses its own authenticated dashboard session.
func (identity IntegrationIdentity) validate(scope string, c *gin.Context) (integrationApp, error) {
	app, ok := integrationApps()[identity.AppID]
	if !ok || identity.ConfigHash != app.fingerprint() {
		return app, fail(401, "A valid API key is required.")
	}
	if !slices.Contains(identity.Scopes, scope) || c != nil && c.GetHeader("Origin") != "" && c.GetHeader("Origin") != app.origin {
		return app, fail(403, "API key access is denied.")
	}
	key, err := model.GetTokenByIds(identity.TokenID, identity.UserID)
	if err != nil || model.AccessTokenFingerprint(key.Key) != identity.KeyHash || !gatewayKeyActive(key) {
		return app, fail(401, "A valid API key is required.")
	}
	if c != nil && !gatewayIPAllowed(c, key) {
		return app, fail(403, "API key access is denied.")
	}
	user, err := model.GetUserById(identity.UserID, false)
	if err != nil || user.Status != common.UserStatusEnabled || user.AuthVersion != identity.AuthVersion {
		return app, fail(403, "API key access is denied.")
	}
	return app, nil
}

func AuthenticateIntegration(c *gin.Context, scope string) (*IntegrationIdentity, error) {
	parts := strings.Fields(c.GetHeader("Authorization"))
	var identity IntegrationIdentity
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 2048 ||
		open(parts[1], integrationAudience, &identity) != nil || identity.ExpiresAt <= time.Now().Unix() {
		return nil, fail(401, "A valid API key is required.")
	}
	if _, err := identity.validate(scope, c); err != nil {
		return nil, err
	}
	return &identity, nil
}

// IntegrationRequest is sealed into both the consent ticket and OAuth state.
// The short management credential may expire while the user is signing in.
type IntegrationRequest struct {
	Identity IntegrationIdentity
	ServerID string
	Revision string
	State    string
}

func (request *IntegrationRequest) ResultURL(result string) (string, error) {
	app, err := request.Identity.validate("authorize", nil)
	if err != nil {
		return "", err
	}
	q := url.Values{"server_id": {request.ServerID}, "result": {result}, "state": {request.State}}
	return app.ReturnURL + "?" + q.Encode(), nil
}

func NewIntegrationRequest(identity IntegrationIdentity, id, returnURL, state string) (string, error) {
	app := integrationApps()[identity.AppID]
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
	app, err := req.Identity.validate("authorize", nil)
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
