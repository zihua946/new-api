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
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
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

// Only the initial connection negotiates protocol support. A legacy server
// may allocate a temporary session, which never becomes a gateway session.
func negotiate(ctx context.Context, server *model.MCPServer) (http.Header, error) {
	if _, err := endpoint(server.URL); err != nil {
		return nil, err
	}
	client := httpClient(time.Duration(server.Timeout) * time.Second)
	requestHeaders := make(http.Header)
	if server.HeadersCipher != "" {
		var saved map[string]string
		if err := open(server.HeadersCipher, "headers:"+server.ID, &saved); err != nil {
			return nil, err
		}
		for name, value := range saved {
			requestHeaders.Set(name, value)
		}
	}
	requestHeaders.Set("Mcp-Protocol-Version", modernProtocolVersion)
	headers, reply, err := probeCall(ctx, client, server.URL, requestHeaders, "server/discover")
	if err == nil {
		return headers, reply.validateDiscovery()
	}
	var failure *Failure
	legacy := errors.As(err, &failure) && (failure.Status == 400 || failure.Status == 404 || failure.Status == 405) ||
		reply != nil && reply.Error != nil && reply.Error.Code == -32601
	if !legacy {
		return headers, err
	}
	requestHeaders.Set("Mcp-Protocol-Version", "2025-11-25")
	headers, reply, err = probeCall(ctx, client, server.URL, requestHeaders, "initialize")
	if err != nil {
		return headers, err
	}
	if session := headers.Get("Mcp-Session-Id"); session != "" {
		if len(session) > 4096 {
			return nil, fail(502, "Invalid MCP session response.")
		}
		requestHeaders.Set("Mcp-Session-Id", session)
		defer closeProbeSession(ctx, client, server.URL, requestHeaders)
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
	requestHeaders.Set("Mcp-Protocol-Version", initialized.ProtocolVersion)
	return headers, nil
}

func closeProbeSession(ctx context.Context, client *http.Client, target string, headers http.Header) {
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	request, err := http.NewRequestWithContext(cleanup, http.MethodDelete, target, nil)
	if err != nil {
		return
	}
	request.Header = headers.Clone()
	if response, err := client.Do(request); err == nil {
		response.Body.Close()
	}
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
	} else {
		params = map[string]any{"protocolVersion": version, "clientInfo": clientInfo, "capabilities": map[string]any{}}
	}
	body, err := common.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "id": 1, "params": params})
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
	// Reserve HTTP 401 for the caller's own login. Discovery reads the upstream headers.
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return response.Header, nil, fail(http.StatusForbidden, "MCP upstream access denied.")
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
		return response.Header, nil, fail(response.StatusCode, "MCP upstream request failed.")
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
	if reply.Version != "2.0" || string(reply.ID) != "1" || len(reply.Result) == 0 || reply.Error != nil {
		return response.Header, &reply, fail(502, "Invalid MCP protocol response.")
	}
	return response.Header, &reply, nil
}
