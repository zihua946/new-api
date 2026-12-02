package mcp

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"golang.org/x/sync/singleflight"
)

type OAuthClient struct {
	ID         string `json:"client_id"`
	Secret     string `json:"client_secret,omitempty"`
	Issuer     string `json:"issuer"`
	Method     string `json:"token_endpoint_auth_method"`
	Registered bool   `json:"registered,omitempty"`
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

func discover(ctx context.Context, server *model.MCPServer) (*discovery, bool, error) {
	u, err := endpoint(server.URL)
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	body := `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"new-api","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	if server.HeadersCipher != "" {
		var headers map[string]string
		if err = open(server.HeadersCipher, "headers:"+server.ID, &headers); err != nil {
			return nil, false, err
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "server/discover")
	client := httpClient(15 * time.Second)
	defer client.CloseIdleConnections()
	response, err := client.Do(req)
	if err != nil {
		return nil, false, fail(502, "MCP server discovery failed.")
	}
	response.Body.Close()
	if response.StatusCode >= 200 && response.StatusCode < 300 && server.AuthMode == "auto" {
		return nil, false, nil
	}
	params := bearerParameters(response.Header.Values("WWW-Authenticate"))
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

func oauthClient(ctx context.Context, server *model.MCPServer, meta *discovery) (*OAuthClient, error) {
	result, err, _ := registrations.Do(server.ID+":"+server.Revision, func() (any, error) {
		current, err := model.GetMCPServer(server.ID)
		if err != nil {
			return nil, err
		}
		if current.Revision != server.Revision || !current.Enabled {
			return nil, model.ErrMCPConflict
		}
		if current.ClientCipher != "" {
			var stored OAuthClient
			if err = open(current.ClientCipher, "client:"+current.ID, &stored); err != nil {
				return nil, err
			}
			if stored.Issuer == meta.Issuer {
				return &stored, nil
			}
			if !stored.Registered {
				return nil, fail(422, "The MCP OAuth issuer no longer matches the configured client.")
			}
		}
		metadata, err := ClientMetadata(server.ID)
		if err != nil {
			return nil, err
		}
		if meta.CIMD {
			if !strings.HasPrefix(metadata["client_id"].(string), "https://") {
				return nil, fail(422, "MCP client metadata requires a public HTTPS URL.")
			}
			return &OAuthClient{ID: metadata["client_id"].(string), Issuer: meta.Issuer, Method: "none"}, nil
		}
		if meta.Registration == "" {
			return nil, fail(422, "Configure an OAuth client for this MCP server.")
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
			return nil, fail(422, "Unsupported MCP OAuth client authentication method.")
		}
		delete(metadata, "client_id")
		metadata["token_endpoint_auth_method"], metadata["application_type"] = method, "web"
		if meta.Scopes != "" {
			metadata["scope"] = meta.Scopes
		}
		data, err := common.Marshal(metadata)
		if err != nil {
			return nil, err
		}
		var registered OAuthClient
		err = requestJSON(ctx, http.MethodPost, meta.Registration, bytes.NewReader(data), http.Header{"Content-Type": {"application/json"}}, &registered)
		if err != nil {
			return nil, err
		}
		if registered.ID == "" || len(registered.ID) > 4096 || len(registered.Secret) > 8192 || method != "none" && registered.Secret == "" || registered.Method != "" && registered.Method != method {
			return nil, fail(502, "Invalid MCP OAuth registration response.")
		}
		registered.Issuer, registered.Method, registered.Registered = meta.Issuer, method, true
		sealed, err := seal(registered, "client:"+server.ID)
		if err != nil {
			return nil, err
		}
		// Cross-replica first-registration races reuse the winner, without
		// replacing a client that may already have issued user grants.
		write := model.DB.Model(&model.MCPServer{}).Where("id = ? AND revision = ? AND client_cipher = ?", current.ID, current.Revision, current.ClientCipher).Update("client_cipher", sealed)
		if write.Error != nil {
			return nil, write.Error
		}
		if write.RowsAffected == 1 {
			return &registered, nil
		}
		current, err = model.GetMCPServer(server.ID)
		if err != nil || current.Revision != server.Revision {
			return nil, model.ErrMCPConflict
		}
		if err = open(current.ClientCipher, "client:"+server.ID, &registered); err != nil {
			return nil, err
		}
		if registered.Issuer != meta.Issuer {
			return nil, model.ErrMCPConflict
		}
		return &registered, nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*OAuthClient), nil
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
