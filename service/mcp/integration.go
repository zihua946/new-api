package mcp

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	embedTicket         = "mcp_embed_ticket"
	EmbedTicketLifetime = 90 * time.Second
	EmbedLifetime       = 10 * time.Minute
)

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

type EmbedRequest struct {
	Origin string `json:"origin"`
	Nonce  string `json:"nonce"`
	Ticket string `json:"ticket"`
}

type EmbedIdentity struct {
	Identity IntegrationIdentity
	Origin   string
	Nonce    string
}

func (identity IntegrationIdentity) IssueTicket(req EmbedRequest, providerID int, issuer, subject string) (string, error) {
	if !slices.Contains(EmbedOrigins(), req.Origin) || len(req.Nonce) < 22 || len(req.Nonce) > 64 ||
		providerID != identity.ProviderID || subject == "" || identity.SubjectHash != model.AccessTokenFingerprint(subject) ||
		identity.IssuerHash != model.AccessTokenFingerprint(strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration") {
		return "", fail(403, "API key access is denied.")
	}
	payload, err := seal(EmbedIdentity{identity, req.Origin, req.Nonce}, embedTicket)
	if err != nil {
		return "", err
	}
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: embedTicket, UserId: identity.UserID, Payload: payload, ExpiresAt: time.Now().Add(EmbedTicketLifetime)})
	return token, err
}

func (req EmbedRequest) Lookup() (*EmbedIdentity, error) {
	flow, err := model.GetAuthFlow(req.Ticket, model.AuthFlowMatch{Purpose: embedTicket})
	var entry EmbedIdentity
	if err != nil || open(flow.Payload, embedTicket, &entry) != nil || req.Nonce != entry.Nonce || req.Origin != entry.Origin || !slices.Contains(EmbedOrigins(), entry.Origin) {
		return nil, fail(403, "API key access is denied.")
	}
	_, err = entry.Identity.ValidatedUser()
	return &entry, err
}

func (req EmbedRequest) Verify(session model.AuthSessionIdentity) (string, error) {
	entry, err := req.Lookup()
	if err != nil {
		return "", err
	}
	if entry.Identity.UserID != session.UserID || entry.Identity.AuthVersion != session.UserAuthVersion {
		return "", fail(403, "API key access is denied.")
	}
	flow, err := model.ConsumeAuthFlow(req.Ticket, model.AuthFlowMatch{Purpose: embedTicket, UserId: session.UserID})
	if err != nil {
		return "", fail(403, "API key access is denied.")
	}
	proof, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: model.MCPEmbedSession, UserId: session.UserID, SessionId: session.SessionID,
		Payload: flow.Payload, ExpiresAt: time.Now().Add(EmbedLifetime)})
	return proof, err
}

// A proof only narrows an existing login. Never accept it instead of the session.
func CheckEmbed(proof string, session model.AuthSessionIdentity, revoke bool) error {
	match := model.AuthFlowMatch{Purpose: model.MCPEmbedSession, UserId: session.UserID, SessionId: session.SessionID}
	if revoke {
		_, err := model.ConsumeAuthFlow(proof, match)
		return err
	}
	flow, err := model.GetAuthFlow(proof, match)
	var entry EmbedIdentity
	if err != nil || open(flow.Payload, embedTicket, &entry) != nil || !slices.Contains(EmbedOrigins(), entry.Origin) ||
		entry.Identity.UserID != session.UserID || entry.Identity.AuthVersion != session.UserAuthVersion {
		return fail(403, "API key access is denied.")
	}
	_, err = entry.Identity.ValidatedUser()
	return err
}

func (identity IntegrationIdentity) ValidatedUser() (*model.User, error) {
	denied := fail(403, "API key access is denied.")
	key, err := model.GetTokenByIds(identity.TokenID, identity.UserID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if err != nil || !gatewayKeyActive(key) {
		return nil, denied
	}
	user, err := model.GetUserById(identity.UserID, false)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if err != nil || user.Status != common.UserStatusEnabled {
		return nil, denied
	}
	current, err := integrationForKey(user, key)
	if err != nil {
		return nil, err
	}
	if *current != identity {
		return nil, denied
	}
	return user, nil
}
