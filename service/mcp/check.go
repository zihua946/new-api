package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"gorm.io/gorm"
)

const modernProtocolVersion = "2026-07-28"

type probeReply struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code int `json:"code"`
	} `json:"error"`
}

// server/discover reports supported versions. Its optional serverInfo lives
// in _meta and is not required for protocol negotiation.
func (reply *probeReply) discoveryHasTools() (bool, error) {
	var result struct {
		SupportedVersions []string                   `json:"supportedVersions"`
		Capabilities      map[string]json.RawMessage `json:"capabilities"`
	}
	if common.Unmarshal(reply.Result, &result) != nil || len(result.SupportedVersions) == 0 || result.Capabilities == nil {
		return false, fail(502, "Invalid MCP protocol response.")
	}
	if !slices.Contains(result.SupportedVersions, modernProtocolVersion) {
		return false, fail(422, "Unsupported MCP protocol version.")
	}
	_, hasTools := result.Capabilities["tools"]
	return hasTools, nil
}

// CheckConnection performs protocol negotiation without calling any user tool.
// Results are bound to the exact configuration and connection generations checked.
func CheckConnection(ctx context.Context, serverID string, identity model.AuthSessionIdentity) error {
	if _, _, err := service.ValidateLoginSession(identity); err != nil {
		return err
	}
	server, row, err := model.GetMCPGatewayConnection(ctx, identity.UserID, serverID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return DatabaseUnavailable()
	}
	if err != nil || !server.Enabled {
		return fail(404, "MCP server is unavailable.")
	}
	if row.ServerRevision != server.Revision {
		return fail(409, "Authorize this MCP server again.")
	}
	// Pausing preserves the grant. Reject before refresh or failure cleanup can
	// mistake this local access restriction for an upstream credential rejection.
	if !row.Enabled {
		return fail(http.StatusConflict, "MCP connection check failed.")
	}
	accessToken, _, err := connectionToken(ctx, row)
	if err != nil {
		return err
	}
	// Token refresh can outlive a logout, reset, removal or configuration edit.
	if err = service.ValidateStepUpIdentity(identity); err != nil {
		return err
	}
	currentServer, current, readErr := model.GetMCPGatewayConnection(ctx, identity.UserID, server.ID)
	if readErr != nil && !errors.Is(readErr, gorm.ErrRecordNotFound) {
		return DatabaseUnavailable()
	}
	if readErr != nil || !currentServer.Enabled || currentServer.Revision != server.Revision || !current.Enabled || current.ID != row.ID || current.Revision != row.Revision || current.GrantCipher != row.GrantCipher {
		return model.ErrMCPConflict
	}
	start := time.Now()
	probeCtx, cancel := context.WithTimeout(ctx, time.Duration(currentServer.Timeout)*time.Second)
	defer cancel()
	var probe protocolProbe
	defer probe.close(ctx)
	if _, err = probe.negotiate(probeCtx, currentServer, accessToken); err == nil {
		err = probe.check(probeCtx)
	}
	return recordCheck(ctx, identity, currentServer, row, start, err)
}

// A probe owns a single negotiation. Only legacy servers allocate a session.
// Nothing from the probe is shared with another user or a subsequent request.
type protocolProbe struct {
	client   *http.Client
	target   string
	headers  http.Header
	hasTools bool
}

func (p *protocolProbe) negotiate(ctx context.Context, server *model.MCPServer, token string) (http.Header, error) {
	if _, err := endpoint(server.URL); err != nil {
		return nil, err
	}
	p.client = httpClient(time.Duration(server.Timeout) * time.Second)
	p.target = server.URL
	p.headers = make(http.Header)
	if server.HeadersCipher != "" {
		var saved map[string]string
		if err := open(server.HeadersCipher, "headers:"+server.ID, &saved); err != nil {
			return nil, err
		}
		for name, value := range saved {
			p.headers.Set(name, value)
		}
	}
	if token != "" {
		p.headers.Set("Authorization", "Bearer "+token)
	}

	p.headers.Set("Mcp-Protocol-Version", modernProtocolVersion)
	headers, reply, err := probeCall(ctx, p.client, p.target, p.headers, "server/discover")
	if err == nil {
		p.hasTools, err = reply.discoveryHasTools()
		return headers, err
	}
	var failure *Failure
	legacy := errors.As(err, &failure) && (failure.Status == 400 || failure.Status == 404 || failure.Status == 405) ||
		reply != nil && reply.Error != nil && reply.Error.Code == -32601
	if !legacy {
		return headers, err
	}
	p.headers.Set("Mcp-Protocol-Version", "2025-11-25")
	headers, reply, err = probeCall(ctx, p.client, p.target, p.headers, "initialize")
	if err != nil {
		return headers, err
	}
	if session := headers.Get("Mcp-Session-Id"); session != "" {
		if len(session) > 4096 {
			return nil, fail(502, "Invalid MCP session response.")
		}
		p.headers.Set("Mcp-Session-Id", session)
	}
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	if common.Unmarshal(reply.Result, &initialized) != nil || initialized.ServerInfo.Name == "" || initialized.Capabilities == nil {
		return nil, fail(502, "Invalid MCP protocol response.")
	}
	if !slices.Contains([]string{"2025-03-26", "2025-06-18", "2025-11-25"}, initialized.ProtocolVersion) {
		return nil, fail(422, "Unsupported MCP protocol version.")
	}
	p.headers.Set("Mcp-Protocol-Version", initialized.ProtocolVersion)
	_, p.hasTools = initialized.Capabilities["tools"]
	return headers, nil
}

func (p *protocolProbe) close(ctx context.Context) {
	if p.headers.Get("Mcp-Session-Id") == "" {
		return
	}
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	request, err := http.NewRequestWithContext(cleanup, http.MethodDelete, p.target, nil)
	if err != nil {
		return
	}
	request.Header = p.headers.Clone()
	if response, err := p.client.Do(request); err == nil {
		response.Body.Close()
	}
}

func (p *protocolProbe) check(ctx context.Context) error {
	if p.headers.Get("Mcp-Protocol-Version") != modernProtocolVersion {
		if _, _, err := probeCall(ctx, p.client, p.target, p.headers, "notifications/initialized"); err != nil {
			return err
		}
	}
	if !p.hasTools {
		return nil
	}
	_, reply, err := probeCall(ctx, p.client, p.target, p.headers, "tools/list")
	if err != nil {
		return err
	}
	var tools struct {
		Tools *[]json.RawMessage `json:"tools"`
	}
	if common.Unmarshal(reply.Result, &tools) != nil || tools.Tools == nil {
		return fail(502, "Invalid MCP protocol response.")
	}
	return nil
}

// Persist a small, closed set of reasons. Never retain provider text, token
// responses or raw network errors in connection details.
func checkUpdates(start time.Time, err error) map[string]any {
	reason := ""
	if err != nil {
		reason = "failed"
		var failure *Failure
		if errors.As(err, &failure) {
			switch failure.Message {
			case "Unsupported MCP protocol version.":
				reason = "unsupported_version"
			case "Invalid MCP protocol response.", "Invalid MCP session response.":
				reason = "protocol"
			case "MCP upstream access denied.":
				reason = "access_denied"
			case "MCP upstream request timed out.":
				reason = "timeout"
			case "Too many requests":
				reason = "rate_limited"
			case "MCP upstream request failed.", "MCP network destination is unavailable.":
				reason = "upstream"
			}
		}
	}
	return map[string]any{"checked_at": time.Now().Unix(), "check_duration_ms": time.Since(start).Milliseconds(), "check_error": reason}
}

func recordCheck(ctx context.Context, identity model.AuthSessionIdentity, server *model.MCPServer, row *model.MCPUserConnection, start time.Time, err error) error {
	// A canceled browser request says nothing about upstream health.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if identityErr := service.ValidateStepUpIdentity(identity); identityErr != nil {
		return identityErr
	}
	var failure *Failure
	if errors.As(err, &failure) && failure.challenge != nil && (server.AuthMode == "auto" || server.AuthMode == "oauth") {
		durationMS := time.Since(start).Milliseconds()
		if challengeErr := recordAuthorizationChallenge(row, failure.challenge, &durationMS); challengeErr != nil {
			return challengeErr
		}
	}
	if saveErr := model.UpdateMCPConnection(row, checkUpdates(start, err)); saveErr != nil {
		return saveErr
	}
	return err
}

// MCP replies may be JSON or an SSE stream containing notifications before the reply.
func probeCall(ctx context.Context, client *http.Client, target string, headers http.Header, method string) (http.Header, *probeReply, error) {
	version := headers.Get("Mcp-Protocol-Version")
	clientInfo := map[string]string{"name": "new-api", "version": "1"}
	params := map[string]any{}
	if version == modernProtocolVersion {
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    version,
			"io.modelcontextprotocol/clientInfo":         clientInfo,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	} else if method == "initialize" {
		params = map[string]any{"protocolVersion": version, "clientInfo": clientInfo, "capabilities": map[string]any{}}
	}
	// initialize and tools/list belong to one legacy session. Use distinct
	// request IDs and match the actual request in both JSON and SSE replies.
	message := map[string]any{"jsonrpc": "2.0", "method": method}
	id := 1
	if method == "tools/list" {
		id = 2
	}
	if method != "notifications/initialized" {
		message["id"], message["params"] = id, params
	}
	expectedID := strconv.Itoa(id)
	body, err := common.Marshal(message)
	if err != nil {
		return nil, nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	request.Header = headers.Clone()
	request.Header.Set("Mcp-Method", method)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, upstreamRequestError(err, "MCP upstream request failed.")
	}
	defer response.Body.Close()
	if failure := upstreamFailure(response); failure != nil {
		return response.Header, nil, failure
	}
	// Reserve HTTP 401 for the caller's own login. Preserve a Bearer challenge
	// for the connection owner without forwarding upstream credentials or text.
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return response.Header, nil, &Failure{Status: http.StatusForbidden, Message: "MCP upstream access denied.", challenge: authorizationChallenge(response.StatusCode, response.Header)}
	}
	if version == modernProtocolVersion && (response.StatusCode == 400 || response.StatusCode == 404 || response.StatusCode == 405) {
		var reply probeReply
		data, readErr := io.ReadAll(io.LimitReader(response.Body, MaxBody+1))
		if readErr == nil && len(data) <= MaxBody && common.Unmarshal(data, &reply) == nil && reply.Version == "2.0" && reply.Error != nil {
			switch reply.Error.Code {
			case -32020, -32021: // HeaderMismatch, MissingRequiredClientCapability
				return response.Header, &reply, fail(502, "Invalid MCP protocol response.")
			case -32022:
				return response.Header, &reply, fail(422, "Unsupported MCP protocol version.")
			}
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return response.Header, nil, fail(response.StatusCode, "MCP connection check failed.")
	}
	if method == "notifications/initialized" && response.StatusCode == http.StatusAccepted {
		return response.Header, nil, nil
	}
	reader := io.LimitReader(response.Body, MaxBody+1)
	var reply probeReply
	if strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), MaxBody)
		var data strings.Builder
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				if data.Len() > 0 && common.UnmarshalJsonStr(data.String(), &reply) == nil && string(reply.ID) == expectedID {
					break
				}
				reply = probeReply{}
				data.Reset()
			} else if value, ok := strings.CutPrefix(line, "data:"); ok {
				value, _ = strings.CutPrefix(value, " ")
				data.WriteString(value)
				data.WriteByte('\n')
			}
		}
		if err := scanner.Err(); err != nil {
			return nil, nil, upstreamRequestError(err, "Invalid MCP protocol response.")
		}
	} else {
		data, readErr := io.ReadAll(reader)
		if readErr != nil {
			return nil, nil, upstreamRequestError(readErr, "Invalid MCP protocol response.")
		}
		if len(data) > MaxBody || common.Unmarshal(data, &reply) != nil {
			return nil, nil, fail(502, "Invalid MCP protocol response.")
		}
	}
	if reply.Version != "2.0" || string(reply.ID) != expectedID || len(reply.Result) == 0 || reply.Error != nil {
		return response.Header, &reply, fail(502, "Invalid MCP protocol response.")
	}
	return response.Header, &reply, nil
}
