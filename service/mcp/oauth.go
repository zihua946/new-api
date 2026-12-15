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

var ErrPartialScopeUpgrade = errors.New("MCP scope upgrade was only partially granted")

type OAuthGrant struct {
	AccessToken  string      `json:"access_token"`
	RefreshToken string      `json:"refresh_token"`
	ExpiresAt    int64       `json:"expires_at"`
	RefreshAt    int64       `json:"refresh_at,omitempty"`
	Scope        string      `json:"scope"`
	Meta         discovery   `json:"metadata"`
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
	Integration        *IntegrationRequest
	UpgradeHash        string `json:",omitempty"`
	ConnectionRevision string
	ServerRevision     string
	Authorization      model.AuthFlowAuthorization
	Meta               discovery
	Client             OAuthClient
	Verifier           string
	CookieHash         string
}

type ConnectResult struct {
	Checked bool   `json:"checked,omitempty"`
	URL     string `json:"authorization_url,omitempty"`
	State   string `json:"-"`
	Cookie  string `json:"-"`
}

func CookieName(state string) string {
	digest := sha256.Sum256([]byte(state))
	return "mcp_oauth_" + base64.RawURLEncoding.EncodeToString(digest[:12])
}

func StartConnection(ctx context.Context, serverID string, identity model.AuthSessionIdentity) (*ConnectResult, error) {
	return startConnection(ctx, serverID, identity, nil, false)
}

// StartDashboardConnection completes the dashboard's automatic check in the
// discovery session when possible. OAuth callbacks and resumes check separately.
func StartDashboardConnection(ctx context.Context, serverID string, identity model.AuthSessionIdentity) (*ConnectResult, error) {
	return startConnection(ctx, serverID, identity, nil, true)
}

func startConnection(ctx context.Context, serverID string, identity model.AuthSessionIdentity, integration *IntegrationRequest, check bool) (*ConnectResult, error) {
	if _, _, err := service.ValidateLoginSession(identity); err != nil {
		return nil, err
	}
	if _, err := encryption(); err != nil {
		return nil, err
	}
	server, err := model.GetMCPServerForUser(serverID, identity.UserID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if err != nil || !server.Enabled {
		return nil, fail(404, "MCP server is unavailable.")
	}
	if integration != nil && (integration.Identity.UserID != identity.UserID || integration.Revision != server.Revision) {
		return nil, model.ErrMCPConflict
	}
	membership, err := model.AddMCPConnection(identity.UserID, serverID)
	if err != nil {
		return nil, err
	}
	var challenge *oauthChallenge
	if membership.ServerRevision == server.Revision && membership.ChallengeCipher != "" && (server.AuthMode == "auto" || server.AuthMode == "oauth") {
		challenge = &oauthChallenge{}
		if err = open(membership.ChallengeCipher, "challenge:"+membership.ID, challenge); err != nil {
			return nil, err
		}
	}
	// Repeating connect on an active connection must not invalidate MCP sessions.
	// A pending scope challenge still needs a new consent flow.
	if membership.Enabled && membership.ServerRevision == server.Revision && challenge == nil && membership.GrantCipher == "" && server.AuthMode != "oauth" {
		return &ConnectResult{}, nil
	}
	// Resume an unchanged saved grant before discovery or client management.
	// Token refresh remains in connectionToken, shared by checks and gateway calls.
	if (challenge == nil || !membership.Enabled) && membership.ServerRevision == server.Revision && membership.GrantCipher != "" {
		var grant OAuthGrant
		if open(membership.GrantCipher, "grant:"+membership.ID, &grant) == nil && grant.state(time.Now()) != grantReauthorizationRequired {
			if err = service.ValidateStepUpIdentity(identity); err != nil {
				return nil, err
			}
			if !membership.Enabled {
				err = model.UpdateMCPConnection(membership, map[string]any{"enabled": true, "revision": uuid.NewString()})
			}
			return &ConnectResult{}, err
		}
	}
	var meta *discovery
	var probe protocolProbe
	start := time.Now()
	probeCtx, cancel := context.WithTimeout(ctx, time.Duration(server.Timeout)*time.Second)
	defer cancel()
	oauthRequired := server.AuthMode == "oauth"
	if server.AuthMode == "auto" || oauthRequired {
		defer probe.close(ctx)
		headers, probeErr := probe.negotiate(probeCtx, server, "")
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
			if ctx.Err() == nil && membership.ServerRevision == server.Revision {
				_ = model.UpdateMCPConnection(membership, checkUpdates(start, err))
			}
			return nil, err
		}
	}
	var client *OAuthClient
	previousServerRevision := server.Revision
	if oauthRequired {
		client, err = oauthClient(ctx, server, meta)
		if err != nil {
			return nil, err
		}
	}
	if err = service.ValidateStepUpIdentity(identity); err != nil {
		return nil, err
	}
	// Discovery and dynamic registration may outlast an application or key revocation.
	if integration != nil {
		if err = integration.validateConsent(); err != nil {
			return nil, err
		}
	}
	// Discovery may rotate the registered client and invalidate previous grants.
	// Reject attempts superseded by another connection change.
	current, loadErr := model.GetMCPConnection(identity.UserID, server.ID)
	if loadErr != nil && !errors.Is(loadErr, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if loadErr != nil || current.ID != membership.ID || server.Revision == previousServerRevision && current.Revision != membership.Revision {
		return nil, model.ErrMCPConflict
	}
	row := current
	row.ServerRevision = server.Revision
	if !oauthRequired {
		revision := uuid.NewString()
		updates := map[string]any{"server_revision": server.Revision, "revision": revision, "enabled": true,
			"grant_cipher": "", "refresh_claim": "", "refresh_until": 0, "auth_status": "none",
			"challenge_cipher": "", "checked_at": 0, "check_duration_ms": nil, "check_error": ""}
		if err = model.UpdateMCPConnection(row, updates); err != nil {
			return nil, err
		}
		if check && server.AuthMode == "auto" {
			row.Revision, row.GrantCipher, row.RefreshClaim = revision, "", ""
			err = recordCheck(identity, server, row, start, probe.check(probeCtx))
			return &ConnectResult{Checked: true}, err
		}
		return &ConnectResult{}, nil
	}
	upgradeHash := ""
	if challenge != nil && membership.GrantCipher != "" && server.Revision == previousServerRevision {
		if current.ChallengeCipher != membership.ChallengeCipher || current.GrantCipher == "" {
			return nil, model.ErrMCPConflict
		}
		// Resealing gives this attempt a unique identity without rotating the
		// connection revision or invalidating sessions using the old grant.
		pending, sealErr := seal(challenge, "challenge:"+row.ID)
		if sealErr != nil {
			return nil, sealErr
		}
		if err = model.UpdateMCPScopeUpgrade(row, map[string]any{"challenge_cipher": pending}); err != nil {
			return nil, err
		}
		upgradeHash = model.AccessTokenFingerprint(pending)
	} else {
		revision := uuid.NewString()
		challengeCipher := ""
		if challenge != nil {
			challengeCipher = membership.ChallengeCipher
		}
		if err = model.UpdateMCPConnection(row, map[string]any{"server_revision": server.Revision, "revision": revision, "enabled": false, "grant_cipher": "", "refresh_claim": "", "refresh_until": 0, "auth_status": "oauth", "challenge_cipher": challengeCipher, "checked_at": 0, "check_duration_ms": nil, "check_error": ""}); err != nil {
			return nil, err
		}
		row.Revision = revision
	}
	verifier := oauth2.GenerateVerifier()
	cookieBytes := make([]byte, 32)
	if _, err = rand.Read(cookieBytes); err != nil {
		return nil, err
	}
	cookie := base64.RawURLEncoding.EncodeToString(cookieBytes)
	hash := sha256.Sum256([]byte(cookie))
	flow := oauthFlow{Integration: integration, ConnectionRevision: row.Revision, ServerRevision: row.ServerRevision, Authorization: model.AuthFlowAuthorization{AuthSessionIdentity: identity}, Meta: *meta, Client: *client, Verifier: verifier, CookieHash: base64.RawURLEncoding.EncodeToString(hash[:])}
	flow.UpgradeHash = upgradeHash
	payload, err := seal(flow, "flow:"+server.ID)
	if err != nil {
		return nil, err
	}
	state, _, err := model.CreateAuthFlow(model.AuthFlowCreate{Purpose: flowPurpose, Provider: server.ID,
		UserId: identity.UserID, SessionId: identity.SessionID, Payload: payload, ExpiresAt: time.Now().Add(10 * time.Minute)})
	if err != nil {
		return nil, err
	}
	callback, err := CallbackURL(server.ID)
	if err != nil {
		return nil, err
	}
	return &ConnectResult{URL: authorizeURL(meta, client, state, oauth2.S256ChallengeFromVerifier(verifier), callback), State: state, Cookie: cookie}, nil
}

// Completion carries a verified return destination only after the browser
// binding, one-time state and originating login session have been checked.
type Completion struct {
	UserID      int
	Integration *IntegrationRequest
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
		return model.ValidateAuthSessionWithTx(tx, flow.Authorization.AuthSessionIdentity)
	})
	if err != nil {
		return result, fail(400, "MCP authorization expired or could not be verified.")
	}
	if req := flow.Integration; req != nil {
		if req.ServerID != serverID || req.Identity.UserID != stored.UserId || flow.Authorization.UserID != stored.UserId {
			return result, model.ErrAuthFlowInvalid
		}
		if err = req.validateConsent(); err != nil {
			return result, err
		}
		result.Integration = req
	}
	if issuer != "" && issuer != flow.Meta.Issuer || flow.Meta.ResponseIssuer && issuer == "" {
		return result, fail(400, "MCP authorization issuer did not match.")
	}
	if oauthError != "" || code == "" {
		return result, fail(400, "MCP authorization was not completed.")
	}
	server, err := model.GetMCPServerForUser(serverID, stored.UserId)
	if err != nil || !server.Enabled || server.Revision != flow.ServerRevision {
		return result, model.ErrMCPConflict
	}
	current, err := model.GetMCPConnection(stored.UserId, serverID)
	if err != nil || current.Revision != flow.ConnectionRevision {
		return result, model.ErrMCPConflict
	}
	if flow.UpgradeHash != "" && (current.GrantCipher == "" || model.AccessTokenFingerprint(current.ChallengeCipher) != flow.UpgradeHash) {
		return result, model.ErrMCPConflict
	}
	callback, err := CallbackURL(serverID)
	if err != nil {
		return result, err
	}
	grant := OAuthGrant{Client: flow.Client, Meta: flow.Meta}
	err = exchangeToken(ctx, &grant, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {callback}, "code_verifier": {flow.Verifier}})
	if err != nil {
		if _, repairErr := invalidateRejectedOAuthClient(ctx, server.ID, server.Revision, flow.Client, err); repairErr != nil {
			return result, repairErr
		}
		return result, err
	}
	if err = service.ValidateStepUpIdentity(flow.Authorization.AuthSessionIdentity); err != nil {
		return result, err
	}
	if result.Integration != nil {
		if err = result.Integration.validateConsent(); err != nil {
			return result, err
		}
	}
	// The issuer may grant fewer scopes than requested. Keep the current
	// grant, its sessions and the pending challenge until the full upgrade
	// succeeds. This callback has already consumed its one-time state.
	if flow.UpgradeHash != "" && !grant.coversScopes(flow.Meta.Scopes) {
		return result, ErrPartialScopeUpgrade
	}
	encrypted, err := seal(grant, "grant:"+current.ID)
	if err != nil {
		return result, err
	}
	updates := map[string]any{"enabled": true, "grant_cipher": encrypted, "challenge_cipher": "", "auth_status": "oauth", "checked_at": 0, "check_duration_ms": nil, "check_error": ""}
	if flow.UpgradeHash != "" {
		updates["revision"] = uuid.NewString()
		updates["refresh_claim"], updates["refresh_until"] = "", 0
		return result, model.UpdateMCPScopeUpgrade(current, updates)
	}
	err = model.UpdateMCPConnection(current, updates)
	return result, err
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
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		TokenType    string  `json:"token_type"`
		ExpiresIn    *int64  `json:"expires_in"`
		Scope        *string `json:"scope"`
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
	if token.Scope != nil {
		grant.Scope = *token.Scope
	} else if values.Get("grant_type") == "authorization_code" {
		// Omission means the requested scope was granted. A refresh without
		// scope retains the permissions of the previous access token.
		grant.Scope = grant.Meta.Scopes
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
		return grant.AccessToken, false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", true, err
	}
	// The issuer can consume a rotating token before the first caller leaves.
	// A caller owns only its wait, never the shared exchange or its commit.
	snapshot := *row
	done := refreshes.DoChan(row.ID+":"+row.Revision, func() (any, error) {
		return refreshGrant(snapshot)
	})
	select {
	case <-ctx.Done():
		return "", true, ctx.Err()
	case result := <-done:
		if result.Err != nil {
			return "", true, result.Err
		}
		refreshed := result.Val.(refreshedToken)
		row.GrantCipher, row.RefreshClaim = refreshed.grantCipher, ""
		return refreshed.accessToken, true, nil
	}
}

func activeRefreshConnection(ctx context.Context, row *model.MCPUserConnection) (*model.MCPUserConnection, error) {
	server, current, err := model.GetMCPGatewayConnection(ctx, row.UserID, row.ServerID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if err != nil || !server.Enabled || server.Revision != row.ServerRevision || !current.Enabled || current.GrantCipher == "" ||
		current.ID != row.ID || current.Revision != row.Revision || current.ServerRevision != server.Revision {
		return nil, fail(403, "Authorize this MCP server again.")
	}
	return current, nil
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
		current, err := activeRefreshConnection(ctx, row)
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

func refreshGrant(row model.MCPUserConnection) (any, error) {
	// Leave time for persistence after the token endpoint's 20s deadline and
	// finish before the 45s cross-instance claim expires.
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	current, err := activeRefreshConnection(ctx, &row)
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
		return refreshedToken{grant.AccessToken, current.GrantCipher}, nil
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
		invalidated, repairErr := invalidateRejectedOAuthClient(ctx, current.ServerID, current.ServerRevision, grant.Client, err)
		if repairErr != nil {
			return nil, repairErr
		}
		if invalidated {
			return nil, fail(403, "Authorize this MCP server again.")
		}
		var failure *Failure
		rejected := errors.As(err, &failure) && failure.oauthError == "invalid_grant"
		if saveErr := model.FinishMCPRefresh(ctx, current, current.GrantCipher, rejected); saveErr != nil {
			return nil, saveErr
		}
		if rejected {
			return nil, fail(403, "Authorize this MCP server again.")
		}
		if failure != nil && (failure.Status == 400 || failure.Status == 401) {
			return nil, &Failure{Status: 502, Message: "MCP authorization request was rejected.", oauthError: failure.oauthError}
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
