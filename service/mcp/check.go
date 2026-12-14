package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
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
func (reply *probeReply) validateDiscovery() error {
	var result struct {
		SupportedVersions []string                   `json:"supportedVersions"`
		Capabilities      map[string]json.RawMessage `json:"capabilities"`
	}
	if common.Unmarshal(reply.Result, &result) != nil || len(result.SupportedVersions) == 0 || result.Capabilities == nil {
		return fail(502, "Invalid MCP protocol response.")
	}
	if !slices.Contains(result.SupportedVersions, modernProtocolVersion) {
		return fail(422, "Unsupported MCP protocol version.")
	}
	return nil
}

// CheckConnection performs protocol negotiation without calling any user tool.
// Results are bound to the exact configuration and connection generations checked.
func CheckConnection(ctx context.Context, serverID string, identity model.AuthSessionIdentity) (err error) {
	if _, _, err = service.ValidateLoginSession(identity); err != nil {
		return err
	}
	server, row, err := model.GetMCPGatewayConnection(ctx, identity.UserID, serverID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return fail(503, databaseError)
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
				err = requireReauthorization(row, failure.challenge)
				return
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
		return fail(503, databaseError)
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
	headers.Set("Mcp-Method", "initialize")
	responseHeaders, reply, err := probeCall(ctx, client, server.URL, headers,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"new-api","version":"1"}}}`)
	var failure *Failure
	modern := errors.As(err, &failure) && (failure.Status == 400 || failure.Status == 404 || failure.Status == 405) || reply != nil && reply.Error != nil && reply.Error.Code == -32601
	if modern {
		headers.Set("Mcp-Protocol-Version", modernProtocolVersion)
		headers.Set("Mcp-Method", "server/discover")
		responseHeaders, reply, err = probeCall(ctx, client, server.URL, headers,
			`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"new-api","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`)
	}
	if err != nil {
		return err
	}
	if modern {
		return reply.validateDiscovery()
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
	headers.Set("Mcp-Method", "notifications/initialized")
	_, _, err = probeCall(ctx, client, server.URL, headers, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if err != nil {
		return err
	}
	if _, hasTools := initialized.Capabilities["tools"]; hasTools {
		headers.Set("Mcp-Method", "tools/list")
		_, reply, err = probeCall(ctx, client, server.URL, headers, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		if err != nil {
			return err
		}
		var tools struct {
			Tools *[]json.RawMessage `json:"tools"`
		}
		if common.Unmarshal(reply.Result, &tools) != nil || tools.Tools == nil {
			return fail(502, "Invalid MCP protocol response.")
		}
	}
	return service.ValidateStepUpIdentity(identity)
}

// MCP replies may be JSON or an SSE stream containing notifications before the reply.
func probeCall(ctx context.Context, client *http.Client, target string, headers http.Header, body string) (http.Header, *probeReply, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	request.Header = headers.Clone()
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := client.Do(request)
	if err != nil {
		return nil, nil, fail(502, "MCP connection check failed.")
	}
	defer response.Body.Close()
	// Reserve HTTP 401 for the caller's own login. Preserve a Bearer challenge
	// for the connection owner without forwarding upstream credentials or text.
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return response.Header, nil, &Failure{Status: http.StatusForbidden, Message: "MCP upstream access denied.", challenge: authorizationChallenge(response.StatusCode, response.Header)}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return response.Header, nil, fail(response.StatusCode, "MCP connection check failed.")
	}
	if headers.Get("Mcp-Method") == "notifications/initialized" && response.StatusCode == http.StatusAccepted {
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
				if data.Len() > 0 && common.UnmarshalJsonStr(data.String(), &reply) == nil && string(reply.ID) == "1" {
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
	} else {
		data, readErr := io.ReadAll(reader)
		if readErr != nil || len(data) > MaxBody || common.Unmarshal(data, &reply) != nil {
			return nil, nil, fail(502, "Invalid MCP protocol response.")
		}
	}
	if reply.Version != "2.0" || string(reply.ID) != "1" || len(reply.Result) == 0 || reply.Error != nil {
		return response.Header, &reply, fail(502, "Invalid MCP protocol response.")
	}
	return response.Header, &reply, nil
}
