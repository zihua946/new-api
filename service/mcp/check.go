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
func CheckConnection(ctx context.Context, serverID string, identity model.AuthSessionIdentity) (err error) {
	if _, _, err = service.ValidateLoginSession(identity); err != nil {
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
	defer func() {
		if identityErr := service.ValidateStepUpIdentity(identity); identityErr != nil {
			err = identityErr
			return
		}
		updates := map[string]any{"checked_at": time.Now().Unix(), "check_error": ""}
		if err != nil {
			updates["check_error"] = "MCP connection check failed."
			var failure *Failure
			if errors.As(err, &failure) && failure.challenge != nil && (server.AuthMode == "auto" || server.AuthMode == "oauth") {
				if challengeErr := recordAuthorizationChallenge(row, failure.challenge); challengeErr != nil {
					err = challengeErr
					return
				}
			}
		}
		if saveErr := model.UpdateMCPConnection(row, updates); saveErr != nil {
			err = saveErr
		}
	}()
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
	headers := make(http.Header)
	if server.HeadersCipher != "" {
		var saved map[string]string
		if err = open(server.HeadersCipher, "headers:"+server.ID, &saved); err != nil {
			return err
		}
		for name, value := range saved {
			headers.Set(name, value)
		}
	}
	if accessToken != "" {
		headers.Set("Authorization", "Bearer "+accessToken)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(server.Timeout)*time.Second)
	defer cancel()
	client := httpClient(time.Duration(server.Timeout) * time.Second)
	headers.Set("Mcp-Protocol-Version", "2025-11-25")
	responseHeaders, reply, err := probeCall(ctx, client, server.URL, headers, "initialize")
	var failure *Failure
	modern := errors.As(err, &failure) && (failure.Status == 400 || failure.Status == 404 || failure.Status == 405) || reply != nil && reply.Error != nil && reply.Error.Code == -32601
	if modern {
		headers.Set("Mcp-Protocol-Version", modernProtocolVersion)
		responseHeaders, reply, err = probeCall(ctx, client, server.URL, headers, "server/discover")
	}
	if err != nil {
		return err
	}
	if modern {
		hasTools, err := reply.discoveryHasTools()
		if err != nil || !hasTools {
			return err
		}
		return checkTools(ctx, client, server.URL, headers)
	}
	var initialized struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	if common.Unmarshal(reply.Result, &initialized) != nil || initialized.ServerInfo.Name == "" || initialized.Capabilities == nil {
		return fail(502, "Invalid MCP protocol response.")
	}
	if !slices.Contains([]string{"2025-03-26", "2025-06-18", "2025-11-25"}, initialized.ProtocolVersion) {
		return fail(422, "Unsupported MCP protocol version.")
	}
	headers.Set("Mcp-Protocol-Version", initialized.ProtocolVersion)
	if session := responseHeaders.Get("Mcp-Session-Id"); session != "" {
		if len(session) > 4096 {
			return fail(502, "Invalid MCP session response.")
		}
		headers.Set("Mcp-Session-Id", session)
		defer func() {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer stop()
			request, requestErr := http.NewRequestWithContext(cleanup, http.MethodDelete, server.URL, nil)
			if requestErr != nil {
				return
			}
			request.Header = headers.Clone()
			request.Header.Del("Mcp-Method")
			if response, requestErr := client.Do(request); requestErr == nil {
				response.Body.Close()
			}
		}()
	}
	_, _, err = probeCall(ctx, client, server.URL, headers, "notifications/initialized")
	if err != nil {
		return err
	}
	if _, hasTools := initialized.Capabilities["tools"]; hasTools {
		return checkTools(ctx, client, server.URL, headers)
	}
	return nil
}

func checkTools(ctx context.Context, client *http.Client, target string, headers http.Header) error {
	_, reply, err := probeCall(ctx, client, target, headers, "tools/list")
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
		return nil, nil, upstreamRequestError(err, "MCP connection check failed.")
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
