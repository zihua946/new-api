package mcp

import (
	"errors"
	"net/http"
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
	// Count all bindings, including those whose provider is missing or disabled.
	var bindings []struct {
		model.UserOAuthBinding
		Enabled                              bool
		UserIdField, WellKnown, AccessPolicy string
	}
	err := model.DB.Model(&model.UserOAuthBinding{}).Table("user_oauth_bindings AS b").
		Select("b.id, b.provider_id, b.provider_user_id, p.enabled, p.user_id_field, p.well_known, p.access_policy").
		Joins("LEFT JOIN custom_oauth_providers AS p ON p.id = b.provider_id").
		Where("b.user_id = ? AND b.model_token_id = ?", user.Id, token.Id).
		Limit(2).Find(&bindings).Error
	if err != nil {
		return nil, DatabaseUnavailable()
	}
	if len(bindings) != 1 {
		return nil, denied
	}
	binding := bindings[0]
	if binding.ProviderUserId == "" || !binding.Enabled || binding.UserIdField != "sub" || binding.WellKnown == "" || binding.AccessPolicy != "" {
		return nil, denied
	}
	return &IntegrationIdentity{
		UserID: user.Id, AuthVersion: user.AuthVersion, TokenID: token.Id, KeyHash: model.AccessTokenFingerprint(token.Key),
		BindingID: binding.Id, ProviderID: binding.ProviderId, SubjectHash: model.AccessTokenFingerprint(binding.ProviderUserId),
		IssuerHash: model.AccessTokenFingerprint(binding.WellKnown),
	}, nil
}

// The gateway and host APIs accept backend credentials only. Browser metadata
// is an additional rejection signal, never a substitute for API key validation.
func IsBrowserRequest(r *http.Request) bool {
	return r.Header.Values("Origin") != nil || r.Header.Values("Sec-Fetch-Site") != nil || r.Header.Values("Sec-Fetch-Mode") != nil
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

func readEmbed(token string, match model.AuthFlowMatch) (*EmbedIdentity, error) {
	flow, err := model.GetAuthFlow(token, match)
	var entry EmbedIdentity
	if err != nil || open(flow.Payload, embedTicket, &entry) != nil || !slices.Contains(EmbedOrigins(), entry.Origin) {
		return nil, fail(403, "API key access is denied.")
	}
	return &entry, nil
}

func (req EmbedRequest) Lookup() (*EmbedIdentity, error) {
	entry, err := readEmbed(req.Ticket, model.AuthFlowMatch{Purpose: embedTicket})
	if err != nil || req.Nonce != entry.Nonce || req.Origin != entry.Origin {
		return nil, fail(403, "API key access is denied.")
	}
	_, err = entry.Identity.ValidatedUser()
	return entry, err
}

func (req EmbedRequest) Verify(session model.AuthSessionIdentity, proof string) (string, error) {
	entry, err := req.Lookup()
	if err != nil {
		return "", err
	}
	denied := fail(403, "API key access is denied.")
	if entry.Identity.UserID != session.UserID || entry.Identity.AuthVersion != session.UserAuthVersion {
		return "", denied
	}
	if proof != "" {
		current, err := readEmbed(proof, model.MCPEmbedMatch(session))
		if err != nil || current.Identity != entry.Identity || current.Origin != entry.Origin {
			return "", denied
		}
	}
	flow, err := model.ConsumeAuthFlow(req.Ticket, model.AuthFlowMatch{Purpose: embedTicket, UserId: session.UserID})
	if err != nil {
		return "", denied
	}
	expiry := time.Now().Add(EmbedLifetime)
	if proof != "" {
		// The pending OAuth callback is bound to the original proof.
		if err = model.RenewMCPEmbed(proof, session, expiry); err != nil {
			return "", denied
		}
		return proof, nil
	}
	proof, _, err = model.CreateAuthFlow(model.AuthFlowCreate{Purpose: model.MCPEmbedSession, UserId: session.UserID, SessionId: session.SessionID,
		Payload: flow.Payload, ExpiresAt: expiry})
	return proof, err
}

// A proof only narrows an existing login. Never accept it instead of the session.
func CheckEmbed(proof string, session model.AuthSessionIdentity) error {
	entry, err := readEmbed(proof, model.MCPEmbedMatch(session))
	if err != nil || entry.Identity.UserID != session.UserID || entry.Identity.AuthVersion != session.UserAuthVersion {
		return fail(403, "API key access is denied.")
	}
	_, err = entry.Identity.ValidatedUser()
	return err
}

func (identity IntegrationIdentity) ValidatedUser() (*model.User, error) {
	denied := fail(403, "API key access is denied.")
	user, key, err := model.GetMCPPrincipalByID(identity.TokenID, identity.UserID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if err != nil || !gatewayKeyActive(key) || user.Status != common.UserStatusEnabled {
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
