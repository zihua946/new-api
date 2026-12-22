package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

const (
	flowPurpose        = "mcp_oauth"
	oauthRefreshWindow = 30 * time.Second
)

// Keep the original JSON keys so pending callbacks and saved grants survive
// upgrades. Discovery and scope selection finish before the browser redirect.
type tokenTarget struct {
	Token    string `json:"token_endpoint"`
	Resource string
}

type callbackMetadata struct {
	tokenTarget
	Issuer         string `json:"issuer"`
	ResponseIssuer bool   `json:"authorization_response_iss_parameter_supported"`
}

type OAuthGrant struct {
	AccessToken  string      `json:"access_token"`
	RefreshToken string      `json:"refresh_token"`
	ExpiresAt    int64       `json:"expires_at"`
	RefreshAt    int64       `json:"refresh_at,omitempty"`
	Meta         tokenTarget `json:"metadata"`
	Client       OAuthClient `json:"client"`
}

type oauthGrantState uint8

const (
	grantReauthorizationRequired oauthGrantState = iota
	grantValid
	grantRefreshRequired
)

func (grant *OAuthGrant) state(now time.Time) oauthGrantState {
	if grant.AccessToken == "" {
		return grantReauthorizationRequired
	}
	if grant.ExpiresAt == 0 {
		return grantValid
	}
	// The early refresh window only applies when the issuer provided a refresh token.
	refreshAt := grant.RefreshAt
	if refreshAt == 0 {
		// Already saved grants lack the original lifetime.
		refreshAt = grant.ExpiresAt - int64(oauthRefreshWindow/time.Second)
	}
	if grant.RefreshToken != "" && now.Unix() >= refreshAt {
		return grantRefreshRequired
	}
	if grant.ExpiresAt <= now.Unix() {
		return grantReauthorizationRequired
	}
	return grantValid
}

type oauthFlow struct {
	Integration        *struct{}    `json:",omitempty"` // Reject outstanding legacy consent callbacks.
	Embed              string       `json:",omitempty"`
	BFF                *BFFIdentity `json:",omitempty"`
	ConnectionRevision string
	ServerRevision     string
	Authorization      model.AuthSessionIdentity
	Meta               callbackMetadata
	Client             OAuthClient
	Verifier           string
	CookieHash         string
}

type ConnectResult struct {
	URL    string `json:"authorization_url,omitempty"`
	State  string `json:"-"`
	Cookie string `json:"-"`
}

func CookieName(state string) string {
	digest := sha256.Sum256([]byte(state))
	return "mcp_oauth_" + base64.RawURLEncoding.EncodeToString(digest[:12])
}

// A disabled membership may be paused, awaiting consent, or disconnected.
// Inspect credentials without refreshing them, even for a paused connection.
func connectionAuthorization(server *model.MCPServer, row *model.MCPUserConnection) string {
	if row.ServerRevision != server.Revision {
		if row.Enabled || row.AuthStatus != "" || row.GrantCipher != "" {
			return "reauthorize"
		}
		return "unauthorized"
	}
	if row.AuthStatus == "reauthorize" {
		return "reauthorize"
	}
	if row.GrantCipher != "" {
		var grant OAuthGrant
		if open(row.GrantCipher, "grant:"+row.ID, &grant) != nil || grant.state(time.Now()) == grantReauthorizationRequired {
			return "reauthorize"
		}
		return "authorized"
	}
	// Legacy active connections without OAuth may lack an explicit auth status.
	if server.AuthMode != "oauth" && (row.AuthStatus == "none" || row.AuthStatus == "" && row.Enabled) {
		return "not_required"
	}
	return "unauthorized"
}

// A pending OAuth login has no usable grant. A paused connection may still
// hold credentials, and a revoked grant must go through discovery again.
func awaitingOAuthGrant(row *model.MCPUserConnection) bool {
	return !row.Enabled && row.AuthStatus == "oauth" && row.GrantCipher == ""
}

func validateConnectionOwner(identity model.AuthSessionIdentity, proof string) error {
	if err := service.ValidateStepUpIdentity(identity); err != nil {
		return err
	}
	if proof != "" {
		return CheckEmbed(proof, identity)
	}
	return nil
}

// ResumeConnection only restores access already approved by this user. It never
// creates a membership, initiates discovery, or starts a browser authorization.
func ResumeConnection(userID int, server *model.MCPServer) error {
	if !server.Enabled {
		return fail(http.StatusNotFound, "MCP server is unavailable.")
	}
	row, err := model.GetMCPConnection(userID, server.ID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return fail(http.StatusConflict, "Authorize this MCP server in the marketplace first.")
	}
	if err != nil {
		return DatabaseUnavailable()
	}
	switch connectionAuthorization(server, row) {
	case "authorized", "not_required":
		return enableApprovedConnection(row)
	case "reauthorize":
		return fail(http.StatusConflict, "Authorize this MCP server again.")
	default:
		return fail(http.StatusConflict, "Authorize this MCP server in the marketplace first.")
	}
}

func enableApprovedConnection(row *model.MCPUserConnection) error {
	if row.Enabled {
		return nil
	}
	return model.UpdateMCPConnection(row, map[string]any{"enabled": true, "revision": uuid.NewString()})
}

// StartDashboardConnection discovers the required authorization without listing tools.
func StartDashboardConnection(ctx context.Context, serverID string, identity model.AuthSessionIdentity, proof string) (*ConnectResult, error) {
	if _, _, err := service.ValidateLoginSession(identity); err != nil {
		return nil, err
	}
	pending, err := prepareConnection(ctx, serverID, identity.UserID, func() error {
		return validateConnectionOwner(identity, proof)
	})
	if err != nil {
		return nil, err
	}
	if pending == nil {
		return &ConnectResult{}, nil
	}
	return pending.startOAuth(identity, proof, nil)
}

// Discovery runs once, before deciding whether to open a browser tab. Only
// the authenticated browser can turn a pending connection into an OAuth flow.
type pendingAuthorization struct {
	ServerID           string
	ServerRevision     string
	ConnectionRevision string
	Meta               discovery
	Client             OAuthClient
}

func prepareConnection(ctx context.Context, serverID string, userID int, validateOwner func() error) (*pendingAuthorization, error) {
	if _, err := encryption(); err != nil {
		return nil, err
	}
	server, membership, err := model.EnsureMCPConnection(userID, serverID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fail(404, "MCP server is unavailable.")
	}
	if errors.Is(err, model.ErrMCPConflict) {
		return nil, err
	}
	if err != nil {
		return nil, DatabaseUnavailable()
	}
	// Repeated connects retain active MCP sessions. A paused auto-detected
	// service without a grant still needs discovery before it can be enabled.
	auth := connectionAuthorization(server, membership)
	if auth == "authorized" || auth == "not_required" && membership.Enabled {
		if err = validateOwner(); err != nil {
			return nil, err
		}
		return nil, enableApprovedConnection(membership)
	}
	// A rejected grant stays blocked until its owner explicitly removes it.
	if membership.GrantCipher != "" {
		return nil, fail(http.StatusConflict, "Authorize this MCP server again.")
	}
	// Only a connection awaiting authorization can supply a tool challenge.
	// Ignore stale challenges after revocation or a configuration change.
	var challenge *oauthChallenge
	if membership.ServerRevision == server.Revision && awaitingOAuthGrant(membership) && membership.ChallengeCipher != "" {
		challenge = &oauthChallenge{}
		if err = open(membership.ChallengeCipher, "challenge:"+membership.ID, challenge); err != nil {
			return nil, err
		}
	}
	var meta *discovery
	probeCtx, cancel := context.WithTimeout(ctx, time.Duration(server.Timeout)*time.Second)
	defer cancel()
	oauthRequired := server.AuthMode == "oauth"
	if server.AuthMode == "auto" || oauthRequired {
		headers, probeErr := negotiate(probeCtx, server)
		// Only ordinary HTTP denials or an explicitly required OAuth flow
		// warrant metadata discovery. Preserve protocol and transport errors.
		var failure *Failure
		if probeErr != nil && (!errors.As(probeErr, &failure) || !slices.Contains([]int{400, 403, 404, 405}, failure.Status) || headers == nil) {
			err = probeErr
		} else if probeErr != nil || oauthRequired || challenge != nil {
			oauthRequired = true
			meta, err = discoverOAuth(probeCtx, server, challenge, headers)
		}
		if err != nil {
			return nil, err
		}
	}
	var client *OAuthClient
	if oauthRequired {
		client, err = oauthClient(ctx, server, meta)
		if err != nil {
			return nil, err
		}
	}
	if err = validateOwner(); err != nil {
		return nil, err
	}
	// Registration can change the server revision. Keep the original
	// membership revision so a concurrent pause, deletion or callback wins.
	row := membership
	row.ServerRevision = server.Revision
	revision := uuid.NewString()
	authStatus := "none"
	if oauthRequired {
		authStatus = "oauth"
	}
	challengeCipher := ""
	if challenge != nil {
		challengeCipher = membership.ChallengeCipher
	}
	updates := map[string]any{
		"server_revision": server.Revision, "revision": revision, "enabled": !oauthRequired,
		"auth_status":      authStatus,
		"challenge_cipher": challengeCipher,
	}
	if err = model.UpdateMCPConnection(row, updates); err != nil {
		return nil, err
	}
	if !oauthRequired {
		return nil, nil
	}
	return &pendingAuthorization{ServerID: server.ID, ServerRevision: server.Revision, ConnectionRevision: revision, Meta: *meta, Client: *client}, nil
}

func (pending *pendingAuthorization) startOAuth(identity model.AuthSessionIdentity, proof string, bff *BFFIdentity) (*ConnectResult, error) {
	meta := pending.Meta
	verifier := oauth2.GenerateVerifier()
	cookieBytes := make([]byte, 32)
	if _, err := rand.Read(cookieBytes); err != nil {
		return nil, err
	}
	cookie := base64.RawURLEncoding.EncodeToString(cookieBytes)
	hash := sha256.Sum256([]byte(cookie))
	flow := oauthFlow{
		Embed: proof, BFF: bff, ConnectionRevision: pending.ConnectionRevision, ServerRevision: pending.ServerRevision,
		Authorization: identity, Client: pending.Client, Verifier: verifier, CookieHash: base64.RawURLEncoding.EncodeToString(hash[:]),
		Meta: callbackMetadata{
			tokenTarget: tokenTarget{Token: meta.Token, Resource: meta.Resource},
			Issuer:      meta.Issuer, ResponseIssuer: meta.ResponseIssuer,
		},
	}
	payload, err := seal(flow, "flow:"+pending.ServerID)
	if err != nil {
		return nil, err
	}
	state, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: flowPurpose, Provider: pending.ServerID,
		UserId: identity.UserID, SessionId: identity.SessionID, Payload: payload, ExpiresAt: time.Now().Add(10 * time.Minute)})
	if err != nil {
		return nil, err
	}
	callback, err := CallbackURL(pending.ServerID)
	if err != nil {
		return nil, err
	}
	return &ConnectResult{URL: authorizeURL(&meta, &pending.Client, state, oauth2.S256ChallengeFromVerifier(verifier), callback), State: state, Cookie: cookie}, nil
}

// Completion carries a verified return destination only after the browser
// binding, one-time state and originating login session have been checked.
type Completion struct {
	UserID int
	Popup  bool
}

func CompleteConnection(ctx context.Context, serverID, state, cookie, code, issuer, oauthError string) (Completion, error) {
	var result Completion
	if len(state) > 256 || len(code) > 8192 || cookie == "" {
		return result, fail(400, "MCP authorization expired or could not be verified.")
	}
	match := model.AuthFlowMatch{Purpose: flowPurpose, Provider: serverID}
	stored, err := model.GetAuthFlow(state, match)
	if err != nil {
		return result, fail(400, "MCP authorization expired or could not be verified.")
	}
	var flow oauthFlow
	if err = open(stored.Payload, "flow:"+serverID, &flow); err != nil {
		return result, err
	}
	hash := sha256.Sum256([]byte(cookie))
	if subtle.ConstantTimeCompare([]byte(flow.CookieHash), []byte(base64.RawURLEncoding.EncodeToString(hash[:]))) != 1 {
		return result, fail(400, "MCP authorization expired or could not be verified.")
	}
	result.UserID = stored.UserId
	// Consume before any network request. Failure never makes a code reusable.
	_, err = model.ConsumeAuthFlowWithAction(state, match, func(tx *gorm.DB, _ *model.AuthFlow) error {
		return model.ValidateAuthSessionWithTx(tx, flow.Authorization)
	})
	if err != nil {
		return result, fail(400, "MCP authorization expired or could not be verified.")
	}
	if flow.Integration != nil || stored.UserId != flow.Authorization.UserID {
		return result, model.ErrAuthFlowInvalid
	}
	result.Popup = flow.Embed != "" || flow.BFF != nil
	if flow.BFF != nil {
		if err = flow.BFF.validate(flow.Authorization.UserID); err != nil {
			return result, err
		}
	}
	if flow.Embed != "" {
		if err = CheckEmbed(flow.Embed, flow.Authorization); err != nil {
			return result, err
		}
	}
	if issuer != "" && issuer != flow.Meta.Issuer || flow.Meta.ResponseIssuer && issuer == "" {
		return result, fail(400, "MCP authorization issuer did not match.")
	}
	if oauthError != "" || code == "" {
		return result, fail(400, "MCP authorization was not completed.")
	}
	// Only a pending authorization may exchange a code. A callback must
	// never overwrite an active grant, even during a refresh.
	server, current, err := model.GetMCPGatewayConnection(ctx, stored.UserId, serverID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return result, DatabaseUnavailable()
	}
	if err != nil || !server.Enabled || server.Revision != flow.ServerRevision || current.ServerRevision != server.Revision ||
		current.Revision != flow.ConnectionRevision || !awaitingOAuthGrant(current) {
		return result, model.ErrMCPConflict
	}
	callback, err := CallbackURL(serverID)
	if err != nil {
		return result, err
	}
	grant := OAuthGrant{Client: flow.Client, Meta: flow.Meta.tokenTarget}
	err = exchangeToken(ctx, &grant, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {callback}, "code_verifier": {flow.Verifier}})
	if err != nil {
		if repairErr := invalidateRejectedOAuthClient(ctx, server.ID, server.Revision, flow.Client, err); repairErr != nil {
			return result, repairErr
		}
		return result, err
	}
	if err = validateConnectionOwner(flow.Authorization, flow.Embed); err != nil {
		return result, err
	}
	if flow.BFF != nil {
		if err = flow.BFF.validate(flow.Authorization.UserID); err != nil {
			return result, err
		}
	}
	encrypted, err := seal(grant, "grant:"+current.ID)
	if err != nil {
		return result, err
	}
	return result, model.SaveMCPGrant(current, flow.Authorization, flow.Embed, encrypted)
}

func exchangeToken(ctx context.Context, grant *OAuthGrant, values url.Values) error {
	values.Set("client_id", grant.Client.ID)
	values.Set("resource", grant.Meta.Resource)
	headers := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	switch grant.Client.Method {
	case "client_secret_post":
		values.Set("client_secret", grant.Client.Secret)
	case "client_secret_basic":
		credentials := url.QueryEscape(grant.Client.ID) + ":" + url.QueryEscape(grant.Client.Secret)
		headers.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(credentials)))
	case "none":
	default:
		return fail(422, "Unsupported MCP OAuth client authentication method.")
	}
	var token struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    *int64 `json:"expires_in"`
	}
	if err := requestJSON(ctx, http.MethodPost, grant.Meta.Token, strings.NewReader(values.Encode()), headers, &token); err != nil {
		return err
	}
	if token.AccessToken == "" || len(token.AccessToken) > 32768 || len(token.RefreshToken) > 32768 || !strings.EqualFold(token.TokenType, "Bearer") || strings.ContainsAny(token.AccessToken, " \r\n\t") || token.ExpiresIn != nil && (*token.ExpiresIn <= 0 || *token.ExpiresIn > 10*365*86400) {
		return fail(502, "Invalid MCP OAuth token response.")
	}
	grant.AccessToken, grant.ExpiresAt, grant.RefreshAt = token.AccessToken, 0, 0
	if token.ExpiresIn != nil {
		grant.ExpiresAt = time.Now().Unix() + *token.ExpiresIn
		grant.RefreshAt = grant.ExpiresAt - min(int64(oauthRefreshWindow/time.Second), max(1, *token.ExpiresIn/10))
	}
	if token.RefreshToken != "" {
		grant.RefreshToken = token.RefreshToken
	}
	return nil
}

var refreshes singleflight.Group

// Every waiter must associate an upstream rejection with the exact grant sent.
// A later database read could already see the next rotation.
type refreshedToken struct {
	accessToken string
	grantCipher string
}

// The second return value indicates that we entered or waited for a refresh.
// Callers must revalidate live permissions after that potentially slow step.
func connectionToken(ctx context.Context, row *model.MCPUserConnection) (string, bool, error) {
	if row.GrantCipher == "" {
		return "", false, nil
	}
	var grant OAuthGrant
	if err := open(row.GrantCipher, "grant:"+row.ID, &grant); err != nil {
		return "", false, err
	}
	switch grant.state(time.Now()) {
	case grantReauthorizationRequired:
		return "", false, fail(403, "Authorize this MCP server again.")
	case grantValid:
		if row.RefreshClaim == "" || grant.RefreshToken == "" {
			return grant.AccessToken, false, nil
		}
	}
	refreshed, err := refreshConnectionToken(ctx, *row, false)
	if err != nil {
		return "", true, err
	}
	row.GrantCipher, row.RefreshClaim = refreshed.grantCipher, ""
	return refreshed.accessToken, true, nil
}

// Share an exchange only among callers that observed the same credentials.
// A delayed invalid_token response must never force a newer grant to rotate.
func refreshConnectionToken(ctx context.Context, row model.MCPUserConnection, force bool) (refreshedToken, error) {
	if err := ctx.Err(); err != nil {
		return refreshedToken{}, err
	}
	// The issuer can consume a rotating token before the first caller leaves.
	// A caller owns only its wait, never the shared exchange or its commit.
	key := row.ID + ":" + row.Revision + ":" + model.AccessTokenFingerprint(row.GrantCipher)
	done := refreshes.DoChan(key, func() (any, error) {
		return refreshGrant(row, force)
	})
	select {
	case <-ctx.Done():
		return refreshedToken{}, ctx.Err()
	case result := <-done:
		if result.Err != nil {
			return refreshedToken{}, result.Err
		}
		return result.Val.(refreshedToken), nil
	}
}

// The peer owns the rotating refresh token. Wait only for its committed result,
// never exchange the same token here or replay an upstream tool request.
func waitForRefresh(ctx context.Context, row *model.MCPUserConnection) (refreshedToken, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	pending := &Failure{Status: 503, Message: "MCP authorization is refreshing. Retry shortly.", RetryAfter: 2}
	for delay := 50 * time.Millisecond; ; delay = min(delay*2, 400*time.Millisecond) {
		select {
		case <-ctx.Done():
			return refreshedToken{}, pending
		case <-time.After(delay):
		}
		_, current, err := revalidateConnection(ctx, row, false)
		if ctx.Err() != nil {
			return refreshedToken{}, pending
		}
		if err != nil {
			return refreshedToken{}, err
		}
		if current.RefreshClaim != "" {
			continue
		}
		if current.GrantCipher == row.GrantCipher {
			// A transient failure released the claim without rotating credentials.
			return refreshedToken{}, pending
		}
		var grant OAuthGrant
		if err := open(current.GrantCipher, "grant:"+row.ID, &grant); err != nil {
			return refreshedToken{}, err
		}
		if grant.AccessToken == "" || grant.ExpiresAt != 0 && grant.ExpiresAt <= time.Now().Unix() {
			return refreshedToken{}, pending
		}
		return refreshedToken{grant.AccessToken, current.GrantCipher}, nil
	}
}

func refreshGrant(row model.MCPUserConnection, force bool) (any, error) {
	// Leave time for persistence after the token endpoint's 20s deadline and
	// finish before the 45s cross-instance claim expires.
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	_, current, err := revalidateConnection(ctx, &row, force)
	if err != nil {
		return nil, err
	}
	var grant OAuthGrant
	if err = open(current.GrantCipher, "grant:"+row.ID, &grant); err != nil {
		return nil, err
	}
	switch grant.state(time.Now()) {
	case grantReauthorizationRequired:
		return nil, fail(403, "Authorize this MCP server again.")
	case grantValid:
		if !force && current.RefreshClaim == "" {
			return refreshedToken{grant.AccessToken, current.GrantCipher}, nil
		}
	}
	claim := uuid.NewString()
	write := model.DB.WithContext(ctx).Model(&model.MCPUserConnection{}).Where("id = ? AND revision = ? AND grant_cipher = ? AND enabled = ?", current.ID, current.Revision, current.GrantCipher, true).
		Where("refresh_claim = ? OR refresh_claim IS NULL OR refresh_until < ?", "", time.Now().Unix()).Updates(map[string]any{"refresh_claim": claim, "refresh_until": time.Now().Add(45 * time.Second).Unix()})
	if write.Error != nil {
		return nil, DatabaseUnavailable()
	}
	if write.RowsAffected != 1 {
		return waitForRefresh(ctx, current)
	}
	current.RefreshClaim = claim
	err = exchangeToken(ctx, &grant, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {grant.RefreshToken}})
	if err != nil {
		var failure *Failure
		rejected := errors.As(err, &failure) && failure.oauthError == "invalid_grant"
		saved := current.GrantCipher
		if !rejected && grant.state(time.Now()) == grantValid {
			// Do not send a known-invalid token on the next request, even if
			// the issuer omitted expires_in. Keep its refresh token for retry.
			grant.ExpiresAt, grant.RefreshAt = time.Now().Unix(), 0
			saved, err = seal(grant, "grant:"+current.ID)
			if err != nil {
				return nil, err
			}
		}
		if saveErr := model.FinishMCPRefresh(ctx, current, saved, rejected); saveErr != nil {
			return nil, saveErr
		}
		if rejected {
			return nil, fail(403, "Authorize this MCP server again.")
		}
		if failure != nil && failure.oauthError == "invalid_client" {
			if repairErr := invalidateRejectedOAuthClient(ctx, current.ServerID, current.ServerRevision, grant.Client, failure); repairErr != nil {
				return nil, repairErr
			}
		}
		if failure != nil && (failure.Status == 400 || failure.Status == 401 || failure.Status == 403) {
			return nil, fail(http.StatusBadGateway, "MCP authorization request was rejected.")
		}
		transient := &Failure{Status: 503, Message: "MCP upstream request failed."}
		if failure != nil {
			transient.RetryAfter = failure.RetryAfter
		}
		return nil, transient
	}
	encrypted, err := seal(grant, "grant:"+current.ID)
	if err != nil {
		return nil, err
	}
	if err = model.FinishMCPRefresh(ctx, current, encrypted, false); err != nil {
		return nil, err
	}
	return refreshedToken{grant.AccessToken, encrypted}, nil
}
