package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

const bffTicket = "mcp_bff_ticket"

// Only explicitly configured first-party backends may manage connections.
// Knowing a model key alone never grants write access.
func bffSecrets() map[string]string {
	var secrets map[string]string
	if !Enabled() || common.UnmarshalJsonStr(os.Getenv("MCP_BFF_SECRETS"), &secrets) != nil {
		return nil
	}
	for host, secret := range secrets {
		origin, err := common.NormalizeOrigin(host)
		if err != nil || host != origin || !strings.HasPrefix(origin, "https://") || len(secret) < 32 ||
			strings.IndexFunc(secret, func(c rune) bool { return c < 33 || c > 126 }) >= 0 {
			delete(secrets, host)
		}
	}
	return secrets
}

func BFFOrigins() []string {
	return slices.Sorted(maps.Keys(bffSecrets()))
}

type BFFIdentity struct {
	Identity   IntegrationIdentity
	Origin     string
	SecretHash string
}

func (identity IntegrationIdentity) AuthenticateBFF(headers http.Header) (*BFFIdentity, error) {
	origin := headers.Get("X-MCP-BFF-Origin")
	secret := bffSecrets()[origin]
	if len(headers.Values("X-MCP-BFF-Origin")) != 1 || len(headers.Values("X-MCP-BFF-Secret")) != 1 || secret == "" ||
		subtle.ConstantTimeCompare([]byte(secret), []byte(headers.Get("X-MCP-BFF-Secret"))) != 1 {
		return nil, fail(403, "API key access is denied.")
	}
	return &BFFIdentity{Identity: identity, Origin: origin, SecretHash: model.AccessTokenFingerprint(secret)}, nil
}

func (host BFFIdentity) validate(userID int) error {
	if host.Identity.UserID != userID || host.SecretHash == "" || model.AccessTokenFingerprint(bffSecrets()[host.Origin]) != host.SecretHash {
		return fail(403, "API key access is denied.")
	}
	_, err := host.Identity.ValidatedUser()
	return err
}

type bffLaunch struct {
	Host    BFFIdentity
	Pending pendingAuthorization
}

type BFFConnection struct {
	Connected bool   `json:"connected"`
	URL       string `json:"authorize_url,omitempty"`
	Ticket    string `json:"ticket,omitempty"`
}

func (host BFFIdentity) Connect(ctx context.Context, serverID string) (*BFFConnection, error) {
	base, err := PublicURL()
	if err != nil {
		return nil, err
	}
	pending, err := prepareConnection(ctx, serverID, host.Identity.UserID, func() error { return host.validate(host.Identity.UserID) })
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return &BFFConnection{Connected: true}, nil
	}
	payload, err := seal(bffLaunch{Host: host, Pending: *pending}, bffTicket)
	if err != nil {
		return nil, err
	}
	token, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: bffTicket, Provider: pending.ServerID,
		UserId: host.Identity.UserID, Payload: payload, ExpiresAt: time.Now().Add(90 * time.Second)})
	if err != nil {
		return nil, err
	}
	return &BFFConnection{URL: base + "/mcp-marketplace?authorize=true&origin=" + url.QueryEscape(host.Origin), Ticket: token}, nil
}

// The ticket travels in a targeted postMessage and a same-origin POST. Never
// put it in a navigation URL or let a different dashboard account use it.
func LaunchBFFAuthorization(ctx context.Context, session model.AuthSessionIdentity, origin, ticket string) (string, *ConnectResult, error) {
	denied := fail(403, "MCP authorization expired or could not be verified.")
	if len(ticket) != 43 || origin == "" {
		return "", nil, denied
	}
	var launch bffLaunch
	_, err := model.ConsumeAuthFlowWithAction(ticket, model.AuthFlowMatch{Purpose: bffTicket, UserId: session.UserID}, func(tx *gorm.DB, flow *model.AuthFlow) error {
		if open(flow.Payload, bffTicket, &launch) != nil || launch.Host.Origin != origin || launch.Pending.ServerID != flow.Provider ||
			launch.Host.Identity.UserID != session.UserID || launch.Host.Identity.AuthVersion != session.UserAuthVersion {
			return denied
		}
		return model.ValidateAuthSessionWithTx(tx, session)
	})
	if err != nil {
		return "", nil, denied
	}
	pending := launch.Pending
	if err = launch.Host.validate(session.UserID); err != nil {
		return pending.ServerID, nil, err
	}
	server, row, err := model.GetMCPGatewayConnection(ctx, session.UserID, pending.ServerID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return pending.ServerID, nil, DatabaseUnavailable()
	}
	if err != nil || !server.Enabled || server.Revision != pending.ServerRevision || row.ServerRevision != server.Revision ||
		row.Revision != pending.ConnectionRevision || !awaitingOAuthGrant(row) {
		return pending.ServerID, nil, denied
	}
	result, err := pending.startOAuth(session, "", &launch.Host)
	return pending.ServerID, result, err
}
