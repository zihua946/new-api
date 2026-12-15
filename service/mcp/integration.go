package mcp

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const requestPurpose = "mcp_consent"

// IntegrationApp labels the consent screen and audit records, never a credential.
const IntegrationApp = "known-engine"

// Only references and fingerprints are kept in sealed browser flows.
type IntegrationIdentity struct {
	UserID      int
	AuthVersion int64
	TokenID     int
	KeyHash     string
	BindingID   int
	ProviderID  int
	SubjectHash string
	IssuerHash  string
}

func integrationForKey(user *model.User, token *model.Token) (*IntegrationIdentity, error) {
	denied := fail(403, "API key access is denied.")
	var bindings []model.UserOAuthBinding
	err := model.DB.Where("user_id = ? AND model_token_id = ?", user.Id, token.Id).Limit(2).Find(&bindings).Error
	if err != nil {
		return nil, DatabaseUnavailable()
	}
	if len(bindings) != 1 || bindings[0].ProviderUserId == "" {
		return nil, denied
	}
	binding := bindings[0]
	provider, err := model.GetCustomOAuthProviderById(binding.ProviderId)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if err != nil || !provider.Enabled || provider.UserIdField != "sub" || provider.WellKnown == "" || provider.AccessPolicy != "" {
		return nil, denied
	}
	return &IntegrationIdentity{
		UserID: user.Id, AuthVersion: user.AuthVersion, TokenID: token.Id, KeyHash: model.AccessTokenFingerprint(token.Key),
		BindingID: binding.Id, ProviderID: binding.ProviderId, SubjectHash: model.AccessTokenFingerprint(binding.ProviderUserId),
		IssuerHash: model.AccessTokenFingerprint(provider.WellKnown),
	}, nil
}

func AuthenticateIntegration(c *gin.Context) (*IntegrationIdentity, error) {
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 515 {
		return nil, fail(401, "A valid API key is required.")
	}
	key, ok := strings.CutPrefix(parts[1], "sk-")
	if !ok || key == "" {
		return nil, fail(401, "A valid API key is required.")
	}
	user, token, err := gatewayPrincipal(c.Request.Context(), c.ClientIP(), key)
	if err != nil {
		return nil, err
	}
	return integrationForKey(user, token)
}

type AuthorizationInput struct {
	ProviderID int    `json:"provider_id"`
	Issuer     string `json:"issuer"`
	Subject    string `json:"subject"`
	ReturnURL  string `json:"return_url"`
	State      string `json:"state"`
}

type IntegrationRequest struct {
	Identity       IntegrationIdentity
	AdminID        int
	PATID          int
	LegacyAdminRef string `json:",omitempty"`
	Origin         string
	ServerID       string
	Revision       string
	State          string
}

// Only the backend holding the provisioning credential can choose the return origin.
// Bind it to this request. The browser and the upstream cannot supply it later.
func NewIntegrationRequest(c *gin.Context, input AuthorizationInput) (*IntegrationRequest, error) {
	denied := fail(403, "API key access is denied.")
	adminID, patID := c.GetInt("id"), c.GetInt("access_token_id")
	// RootAuth accepts a legacy token on this route only if its fingerprint
	// is pinned for model provisioning. A dashboard session has neither grant.
	var legacyRef string
	if c.GetBool("access_token_legacy") {
		legacyRef = c.GetString("access_token_ref")
	}
	if c.GetInt("role") != common.RoleRootUser || (patID <= 0 && legacyRef == "") {
		return nil, denied
	}
	invalid := fail(400, "Invalid MCP configuration.")
	u, err := endpoint(input.ReturnURL)
	if err != nil || u.Scheme != "https" || u.EscapedPath() != "/mcp" || strings.ContainsAny(input.ReturnURL, "?#\\%") ||
		strings.HasSuffix(u.Host, ":") || strings.TrimSpace(input.State) == "" || len(input.State) > 256 || strings.ContainsAny(input.State, "\r\n\t") {
		return nil, invalid
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, invalid
		}
	}
	origin, err := common.NormalizeOrigin("https://" + u.Host)
	if err != nil {
		return nil, invalid
	}

	token, err := model.ResolveIntegrationCredential(input.ProviderID, input.Issuer, input.Subject)
	if err != nil {
		if errors.Is(err, model.ErrIntegrationCredentialDenied) || errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, denied
		}
		return nil, DatabaseUnavailable()
	}
	user, key, err := gatewayPrincipal(c.Request.Context(), c.ClientIP(), token.Key)
	if err != nil {
		return nil, err
	}
	identity, err := integrationForKey(user, key)
	if err != nil {
		return nil, err
	}
	if identity.TokenID != token.Id || identity.ProviderID != input.ProviderID ||
		identity.SubjectHash != model.AccessTokenFingerprint(input.Subject) ||
		identity.IssuerHash != model.AccessTokenFingerprint(strings.TrimRight(input.Issuer, "/")+"/.well-known/openid-configuration") {
		return nil, denied
	}
	return &IntegrationRequest{
		Identity: *identity, AdminID: adminID, PATID: patID, LegacyAdminRef: legacyRef,
		Origin: origin, ServerID: c.Param("id"), State: input.State,
	}, nil
}

// The backend IP was checked when creating the request. Browser consent and
// callbacks must still honor a revoked admin credential, user key or SSO binding.
func (request *IntegrationRequest) validateConsent() error {
	denied := fail(403, "API key access is denied.")
	if request.PATID > 0 {
		pat, err := model.GetUserAccessToken(request.AdminID, request.PATID)
		if err != nil && !errors.Is(err, model.ErrAccessTokenNotFound) {
			return DatabaseUnavailable()
		}
		if err != nil || pat.Expired(common.GetTimestamp()) || !service.AccessTokenScopeGranted(pat.GetScopes(), service.ModelCredentialAccessTokenScope) {
			return denied
		}
		admin, err := model.GetUserById(request.AdminID, false)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return DatabaseUnavailable()
		}
		if err != nil || admin.Role != common.RoleRootUser || admin.Status != common.UserStatusEnabled {
			return denied
		}
	} else {
		active, err := model.MCPLegacyAdminCredentialActive(request.AdminID, request.LegacyAdminRef)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return DatabaseUnavailable()
		}
		if !active {
			return denied
		}
	}
	identity := request.Identity
	key, err := model.GetTokenByIds(identity.TokenID, identity.UserID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return DatabaseUnavailable()
	}
	if err != nil || !gatewayKeyActive(key) {
		return fail(401, "A valid API key is required.")
	}
	user, err := model.GetUserById(identity.UserID, false)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return DatabaseUnavailable()
	}
	if err != nil || user.Status != common.UserStatusEnabled {
		return denied
	}
	current, err := integrationForKey(user, key)
	if err != nil {
		return err
	}
	if *current != identity {
		return denied
	}
	return nil
}

func (request *IntegrationRequest) ResultURL(result string) (string, error) {
	if err := request.validateConsent(); err != nil {
		return "", err
	}
	q := url.Values{"server_id": {request.ServerID}, "result": {result}, "state": {request.State}}
	return request.Origin + "/mcp?" + q.Encode(), nil
}

func (request *IntegrationRequest) AuthorizationURL() (string, error) {
	base, err := PublicURL()
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(base, "https://") {
		return "", fail(503, "Configure the MCP public HTTPS origin.")
	}
	server, err := model.GetMCPServerForUser(request.ServerID, request.Identity.UserID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", DatabaseUnavailable()
	}
	if err != nil || !server.Enabled {
		return "", fail(404, "MCP server is unavailable.")
	}
	request.Revision = server.Revision
	payload, err := seal(request, requestPurpose)
	if err != nil {
		return "", err
	}
	ticket, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: requestPurpose, Provider: IntegrationApp, UserId: request.Identity.UserID, Payload: payload, ExpiresAt: time.Now().Add(5 * time.Minute)})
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
	if err != nil && !errors.Is(err, model.ErrAuthFlowInvalid) && !errors.Is(err, model.ErrAuthFlowConsumed) && !errors.Is(err, model.ErrAuthFlowExpired) {
		return nil, nil, DatabaseUnavailable()
	}
	if err != nil || open(flow.Payload, requestPurpose, &req) != nil || req.Identity.UserID != identity.UserID || flow.Provider != IntegrationApp {
		return nil, nil, invalid
	}
	err = req.validateConsent()
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) && failure.Status == 503 {
			return nil, nil, err
		}
		return nil, nil, invalid
	}
	server, err := model.GetMCPServerForUser(req.ServerID, identity.UserID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, DatabaseUnavailable()
	}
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
	return &req, &ConsentView{AppID: flow.Provider, Origin: req.Origin, ServerID: server.ID, Name: server.Name, Host: target.Host}, nil
}

func (request *IntegrationRequest) Connect(ctx context.Context, identity model.AuthSessionIdentity) (*ConnectResult, error) {
	return startConnection(ctx, request.ServerID, identity, request, false)
}
