package mcp

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
)

type OAuthClient struct {
	ID                string `json:"client_id"`
	Secret            string `json:"client_secret,omitempty"`
	Issuer            string `json:"issuer"`
	Method            string `json:"token_endpoint_auth_method"`
	Registered        bool   `json:"registered,omitempty"`
	RegistrationURI   string `json:"registration_client_uri,omitempty"`
	RegistrationToken string `json:"registration_access_token,omitempty"`
	LifecycleVersion  int    `json:"lifecycle_version,omitempty"`
}

type OAuthMetadata struct {
	Issuer         string   `json:"issuer"`
	Authorization  string   `json:"authorization_endpoint"`
	Token          string   `json:"token_endpoint"`
	Registration   string   `json:"registration_endpoint"`
	CIMD           bool     `json:"client_id_metadata_document_supported"`
	PKCE           []string `json:"code_challenge_methods_supported"`
	Methods        []string `json:"token_endpoint_auth_methods_supported"`
	ResponseIssuer bool     `json:"authorization_response_iss_parameter_supported"`
}

type discovery struct {
	OAuthMetadata
	Resource string
	Scopes   string
}

// Split authentication challenges on commas outside quoted strings. Metadata
// from a different scheme must never be interpreted as Bearer parameters.
func bearerParameters(values []string) map[string]string {
	params := make(map[string]string)
	for _, value := range values {
		start, quoted, escaped, bearer := 0, false, false, false
		var parts []string
		for i, ch := range value {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' && quoted {
				escaped = true
				continue
			}
			if ch == '"' {
				quoted = !quoted
			}
			if ch == ',' && !quoted {
				parts = append(parts, value[start:i])
				start = i + 1
			}
		}
		if quoted || escaped {
			continue
		}
		parts = append(parts, value[start:])
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if before, after, ok := strings.Cut(part, " "); ok && !strings.Contains(before, "=") {
				bearer = strings.EqualFold(before, "Bearer")
				part = strings.TrimSpace(after)
			}
			if !bearer {
				continue
			}
			name, value, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			value = strings.TrimSpace(value)
			if strings.HasPrefix(value, "\"") {
				var err error
				value, err = strconv.Unquote(value)
				if err != nil {
					continue
				}
			}
			params[strings.ToLower(strings.TrimSpace(name))] = value
		}
	}
	return params
}

// Runtime challenges are kept per connection, not in the shared server config.
type oauthChallenge struct {
	Metadata     string
	Scope        string
	stepUp       bool
	invalidToken bool
	// Only carry previously requested scopes through re-discovery of the same
	// issuer and resource. The envelope is bound to one connection and revision.
	PreviousScopes string `json:",omitempty"`
	Issuer         string `json:",omitempty"`
	Resource       string `json:",omitempty"`
}

func authorizationChallenge(status int, headers http.Header) *oauthChallenge {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return nil
	}
	values := headers.Values("WWW-Authenticate")
	size := 0
	for _, value := range values {
		size += len(value)
	}
	if size > 16384 {
		return nil
	}
	params := bearerParameters(values)
	// An HTTP denial alone is not evidence that a saved OAuth grant was rejected.
	stepUp := params["error"] == "insufficient_scope"
	invalidToken := status == http.StatusUnauthorized && params["error"] == "invalid_token"
	initial := status == http.StatusUnauthorized && params["error"] == "" && (params["resource_metadata"] != "" || params["scope"] != "")
	if !stepUp && !invalidToken && !initial {
		return nil
	}
	if len(params["resource_metadata"]) > 4096 || len(params["scope"]) > 8192 || strings.ContainsAny(params["scope"], "\r\n\t") {
		return nil
	}
	return &oauthChallenge{Metadata: params["resource_metadata"], Scope: params["scope"], stepUp: stepUp, invalidToken: invalidToken}
}

func scopeUnion(previous, required string) string {
	seen := make(map[string]bool)
	var scopes []string
	for scope := range strings.FieldsSeq(previous + " " + required) {
		if !seen[scope] {
			seen[scope] = true
			scopes = append(scopes, scope)
		}
	}
	slices.Sort(scopes)
	return strings.Join(scopes, " ")
}

func (grant *OAuthGrant) coversScopes(required string) bool {
	return scopeUnion(grant.Scope, required) == scopeUnion(grant.Scope, "")
}

// A nil result leaves the original access denial and the saved grant intact.
func recordAuthorizationChallenge(row *model.MCPUserConnection, challenge *oauthChallenge) error {
	upgrade := challenge.stepUp && row.GrantCipher != ""
	if row.GrantCipher != "" && !upgrade && !challenge.invalidToken {
		return nil
	}
	if upgrade {
		var grant OAuthGrant
		if err := open(row.GrantCipher, "grant:"+row.ID, &grant); err != nil {
			return err
		}
		// Keep previously requested scopes in the next request, but only
		// the issued scope can establish that a permission was granted.
		previous := scopeUnion(grant.Meta.Scopes, grant.Scope)
		union := scopeUnion(previous, challenge.Scope)
		if len(union) > 8192 || grant.coversScopes(challenge.Scope) {
			return nil
		}
		challenge.PreviousScopes = previous
		challenge.Issuer, challenge.Resource = grant.Meta.Issuer, grant.Meta.Resource
		// Only read the pending challenge on step-up. A retried tool call must
		// not replace the encrypted challenge bound to an open browser flow.
		current, err := model.GetMCPConnection(row.UserID, row.ServerID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return DatabaseUnavailable()
		}
		if err != nil || current.ID != row.ID || current.Revision != row.Revision || current.GrantCipher != row.GrantCipher {
			return model.ErrMCPConflict
		}
		if current.ChallengeCipher != "" {
			var pending oauthChallenge
			if err := open(current.ChallengeCipher, "challenge:"+row.ID, &pending); err != nil {
				return err
			}
			if pending.Metadata == challenge.Metadata && pending.Issuer == challenge.Issuer && pending.Resource == challenge.Resource && scopeUnion(previous, pending.Scope) == union {
				return fail(http.StatusForbidden, "Authorize this MCP server again.")
			}
		}
		row = current
	}
	encrypted, err := seal(challenge, "challenge:"+row.ID)
	if err != nil {
		return err
	}
	if err = model.RecordMCPAuthorizationChallenge(row, encrypted, upgrade); err != nil {
		return err
	}
	return fail(http.StatusForbidden, "Authorize this MCP server again.")
}

func discoveryUnavailable(err error) bool {
	var failure *Failure
	return errors.As(err, &failure) && (failure.Status == http.StatusTooManyRequests || failure.Status >= 500)
}

func discover(ctx context.Context, server *model.MCPServer, challenge *oauthChallenge) (*discovery, bool, error) {
	u, err := endpoint(server.URL)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(server.Timeout)*time.Second)
	defer cancel()
	headers := make(http.Header)
	if server.HeadersCipher != "" {
		var saved map[string]string
		if err = open(server.HeadersCipher, "headers:"+server.ID, &saved); err != nil {
			return nil, false, err
		}
		for name, value := range saved {
			headers.Set(name, value)
		}
	}
	headers.Set("Mcp-Protocol-Version", modernProtocolVersion)
	client := httpClient(time.Duration(server.Timeout) * time.Second)
	responseHeaders, reply, probeErr := probeCall(ctx, client, server.URL, headers, "server/discover")
	var failure *Failure
	legacy := errors.As(probeErr, &failure) && (failure.Status == 400 || failure.Status == 404 || failure.Status == 405) ||
		reply != nil && reply.Error != nil && reply.Error.Code == -32601
	if !legacy && probeErr != nil && reply != nil {
		// A recognized modern error is a protocol failure, not a request
		// for OAuth discovery or a reason to send a legacy initialize.
		return nil, false, probeErr
	}
	if legacy {
		headers.Set("Mcp-Protocol-Version", "2025-11-25")
		responseHeaders, _, probeErr = probeCall(ctx, client, server.URL, headers, "initialize")
		if session := responseHeaders.Get("Mcp-Session-Id"); probeErr == nil && session != "" && len(session) <= 4096 {
			request, requestErr := http.NewRequestWithContext(ctx, http.MethodDelete, server.URL, nil)
			if requestErr == nil {
				request.Header = headers.Clone()
				request.Header.Del("Mcp-Method")
				request.Header.Set("Mcp-Session-Id", session)
				if response, requestErr := client.Do(request); requestErr == nil {
					response.Body.Close()
				}
			}
		}
	}
	if discoveryUnavailable(probeErr) {
		return nil, false, probeErr
	}
	if probeErr == nil && server.AuthMode == "auto" && challenge == nil {
		if !legacy {
			_, err = reply.discoveryHasTools()
			return nil, false, err
		}
		return nil, false, nil
	}
	params := bearerParameters(responseHeaders.Values("WWW-Authenticate"))
	if challenge != nil {
		// A successful anonymous handshake must not erase a tool's challenge.
		params = map[string]string{"resource_metadata": challenge.Metadata, "scope": challenge.Scope}
	}
	// A 400 from a legacy server does not prove that it is public. Only a
	// successful probe, or an explicitly selected mode, may enable without OAuth.
	origin := u.Scheme + "://" + u.Host
	locations := []string{origin + "/.well-known/oauth-protected-resource" + u.EscapedPath(), origin + "/.well-known/oauth-protected-resource"}
	if params["resource_metadata"] != "" {
		locations = []string{params["resource_metadata"]}
	}
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
		Scopes   []string `json:"scopes_supported"`
	}
	for _, location := range locations {
		err = requestJSON(ctx, http.MethodGet, location, nil, nil, &resource)
		if discoveryUnavailable(err) {
			return nil, false, err
		}
		if err == nil {
			break
		}
	}
	// Compare serialized URLs so Unicode paths and their percent-encoded form
	// identify the same resource, without decoding reserved path separators.
	resourceURL, resourceErr := endpoint(resource.Resource)
	if err != nil || resourceErr != nil || resourceURL.String() != u.String() || len(resource.Servers) == 0 || len(resource.Servers) > 16 {
		return nil, false, fail(422, "MCP OAuth discovery is unavailable. Check the authentication mode.")
	}
	issuer := resource.Servers[0]
	if server.ClientCipher != "" {
		var stored OAuthClient
		if err = open(server.ClientCipher, "client:"+server.ID, &stored); err != nil {
			return nil, false, err
		}
		if slices.Contains(resource.Servers, stored.Issuer) {
			issuer = stored.Issuer
		} else if !stored.Registered {
			return nil, false, fail(422, "The MCP OAuth issuer no longer matches the configured client.")
		}
	}
	i, err := endpoint(issuer)
	if err != nil || i.RawQuery != "" {
		return nil, false, fail(422, "Invalid MCP OAuth issuer.")
	}
	authOrigin := i.Scheme + "://" + i.Host
	locations = []string{authOrigin + "/.well-known/oauth-authorization-server" + i.EscapedPath(), authOrigin + "/.well-known/openid-configuration" + i.EscapedPath()}
	if i.Path != "" {
		locations = append(locations, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration")
	}
	var meta OAuthMetadata
	for _, location := range locations {
		err = requestJSON(ctx, http.MethodGet, location, nil, nil, &meta)
		if discoveryUnavailable(err) {
			return nil, false, err
		}
		if err == nil {
			break
		}
	}
	if err != nil || meta.Issuer != issuer || !slices.Contains(meta.PKCE, "S256") {
		return nil, false, fail(422, "MCP OAuth metadata must declare a matching issuer and PKCE S256.")
	}
	for _, target := range []string{meta.Authorization, meta.Token} {
		if _, err = endpoint(target); err != nil {
			return nil, false, err
		}
	}
	scopes := params["scope"]
	if challenge != nil && challenge.Issuer == issuer && challenge.Resource == resource.Resource {
		scopes = scopeUnion(challenge.PreviousScopes, scopes)
	}
	if scopes == "" {
		scopes = strings.Join(resource.Scopes, " ")
	}
	return &discovery{OAuthMetadata: meta, Resource: resource.Resource, Scopes: scopes}, true, nil
}

func CallbackURL(serverID string) (string, error) {
	base, err := PublicURL()
	return base + "/api/mcp/oauth/callback/" + serverID, err
}

func ClientMetadata(serverID string) (map[string]any, error) {
	base, err := PublicURL()
	if err != nil {
		return nil, err
	}
	callback, err := CallbackURL(serverID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"client_id": base + "/api/mcp/oauth/client/" + serverID, "client_name": "new-api MCP gateway",
		"redirect_uris": []string{callback}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none"}, nil
}

var registrations singleflight.Group

// Client management credentials must only be sent to the registration origin.
func validateClientManagement(client *OAuthClient, registration string) error {
	if client.RegistrationURI == "" && client.RegistrationToken == "" {
		return nil
	}

	origin, originErr := endpoint(registration)
	target, err := url.Parse(client.RegistrationURI)
	if err != nil || originErr != nil {
		return fail(502, "Invalid MCP OAuth registration response.")
	}
	// Some authorization servers sit behind TLS termination and advertise their
	// internal scheme. Upgrade only the exact registration authority; never send
	// a management token over HTTP or rely on an HTTP redirect in production.
	if target.Scheme == "http" && origin.Scheme == "https" && strings.EqualFold(target.Host, origin.Host) {
		target.Scheme = "https"
	}
	target, err = endpoint(target.String())
	if err != nil || target.Scheme != origin.Scheme || !strings.EqualFold(target.Host, origin.Host) ||
		client.RegistrationToken == "" || len(client.RegistrationToken) > 8192 || strings.ContainsAny(client.RegistrationToken, " \r\n\t") {
		return fail(502, "Invalid MCP OAuth registration response.")
	}
	client.RegistrationURI = target.String()
	return nil
}

// Invalidate only gateway-managed clients explicitly rejected by the token
// endpoint. The revision and identity checks protect a replacement registration
// from late failures. Manual client credentials require administrator repair.
func invalidateRejectedOAuthClient(ctx context.Context, serverID, revision string, rejected OAuthClient, cause error) (bool, error) {
	var failure *Failure
	if !errors.As(cause, &failure) || failure.oauthError != "invalid_client" {
		return false, nil
	}
	invalidated := false
	_, err := model.WithMCPClientRegistration(ctx, serverID, revision, func(server *model.MCPServer) (string, error) {
		if server.ClientCipher == "" {
			return "", nil
		}
		var stored OAuthClient
		if err := open(server.ClientCipher, "client:"+serverID, &stored); err != nil {
			return "", err
		}
		if !stored.Registered || stored.ID != rejected.ID || stored.Issuer != rejected.Issuer || stored.Secret != rejected.Secret || stored.Method != rejected.Method {
			return server.ClientCipher, nil
		}
		invalidated = true
		return "", nil
	})
	return invalidated, err
}

type oauthClientRegistration struct {
	Client   *OAuthClient
	Revision string
}

// Existing registrations normally require no write or registration claim.
// Check again inside the claim in case another replica just registered one.
func savedOAuthClient(server *model.MCPServer, issuer string) (*OAuthClient, error) {
	if server.ClientCipher == "" {
		return nil, nil
	}
	var stored OAuthClient
	if err := open(server.ClientCipher, "client:"+server.ID, &stored); err != nil {
		return nil, err
	}
	if stored.Issuer == issuer && stored.ID != "" && len(stored.ID) <= 4096 && len(stored.Secret) <= 8192 &&
		slices.Contains([]string{"none", "client_secret_basic", "client_secret_post"}, stored.Method) && (stored.Method == "none" || stored.Secret != "") {
		stored.RegistrationURI, stored.RegistrationToken = "", ""
		return &stored, nil
	}
	if !stored.Registered {
		return nil, fail(422, "The MCP OAuth issuer no longer matches the configured client.")
	}
	return nil, nil
}

func oauthClient(ctx context.Context, server *model.MCPServer, meta *discovery) (*OAuthClient, error) {
	if stored, err := savedOAuthClient(server, meta.Issuer); err != nil || stored != nil {
		return stored, err
	}
	result, err, _ := registrations.Do(server.ID+":"+server.Revision, func() (any, error) {
		ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		var client *OAuthClient
		current, err := model.WithMCPClientRegistration(ctx, server.ID, server.Revision, func(current *model.MCPServer) (string, error) {
			stored, err := savedOAuthClient(current, meta.Issuer)
			if err != nil {
				return "", err
			}
			if stored != nil {
				client = stored
				return current.ClientCipher, nil
			}
			metadata, err := ClientMetadata(server.ID)
			if err != nil {
				return "", err
			}
			if meta.CIMD {
				if !strings.HasPrefix(metadata["client_id"].(string), "https://") {
					return "", fail(422, "MCP client metadata requires a public HTTPS URL.")
				}
				client = &OAuthClient{ID: metadata["client_id"].(string), Issuer: meta.Issuer, Method: "none"}
				return seal(client, "client:"+server.ID)
			}
			if meta.Registration == "" {
				return "", fail(422, "Configure an OAuth client for this MCP server.")
			}
			method := "client_secret_basic"
			if len(meta.Methods) > 0 {
				method = ""
				for _, candidate := range []string{"client_secret_basic", "client_secret_post", "none"} {
					if slices.Contains(meta.Methods, candidate) {
						method = candidate
						break
					}
				}
			}
			if method == "" {
				return "", fail(422, "Unsupported MCP OAuth client authentication method.")
			}
			delete(metadata, "client_id")
			metadata["token_endpoint_auth_method"], metadata["application_type"] = method, "web"
			if meta.Scopes != "" {
				metadata["scope"] = meta.Scopes
			}
			data, err := common.Marshal(metadata)
			if err != nil {
				return "", err
			}
			var registered OAuthClient
			err = requestJSON(ctx, http.MethodPost, meta.Registration, bytes.NewReader(data), http.Header{"Content-Type": {"application/json"}}, &registered)
			if err != nil {
				var failure *Failure
				if errors.As(err, &failure) && failure.Status == http.StatusUnauthorized {
					return "", fail(http.StatusForbidden, failure.Message)
				}
				return "", err
			}
			if registered.ID == "" || len(registered.ID) > 4096 || len(registered.Secret) > 8192 || method != "none" && registered.Secret == "" || registered.Method != "" && registered.Method != method {
				return "", fail(502, "Invalid MCP OAuth registration response.")
			}
			registered.Issuer, registered.Method, registered.Registered = meta.Issuer, method, true

			registered.LifecycleVersion = 1
			if err := validateClientManagement(&registered, meta.Registration); err != nil {
				return "", err
			}
			client = &registered
			return seal(client, "client:"+server.ID)
		})
		if err != nil {
			return nil, err
		}
		return oauthClientRegistration{Client: client, Revision: current.Revision}, nil
	})
	if err != nil {
		return nil, err
	}
	registered := result.(oauthClientRegistration)
	if registered.Client.Issuer != meta.Issuer {
		return nil, model.ErrMCPConflict
	}
	server.Revision = registered.Revision
	// Management credentials belong only to the server registration, not user grants.
	client := *registered.Client
	client.RegistrationURI, client.RegistrationToken = "", ""
	return &client, nil
}

func authorizeURL(meta *discovery, client *OAuthClient, state, verifier, callback string) string {
	u, _ := url.Parse(meta.Authorization)
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", client.ID)
	q.Set("redirect_uri", callback)
	q.Set("state", state)
	q.Set("code_challenge", verifier)
	q.Set("code_challenge_method", "S256")
	q.Set("resource", meta.Resource)
	if meta.Scopes != "" {
		q.Set("scope", meta.Scopes)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
