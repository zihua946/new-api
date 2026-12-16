package mcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type sessionHandle struct {
	Upstream string
	Expires  int64
}

func Gateway(limit gin.HandlerFunc) gin.HandlerFunc {
	streams := newStreamLimits()
	return func(c *gin.Context) {
		call := gatewayCall{RequestID: c.GetString(common.RequestIdKey), Method: c.Request.Method}
		defer call.log(c, time.Now())
		call.serve(c, limit, streams)
	}
}

func (call *gatewayCall) serve(c *gin.Context, limit gin.HandlerFunc, streams *streamLimits) {
	// A gateway URL selects a configured server; clients cannot supply a target.
	if !AllowedOrigin(c.GetHeader("Origin")) {
		GatewayError(c, fail(403, i18n.MsgMCPOriginDenied))
		return
	}
	if c.Request.URL.RawQuery != "" {
		GatewayError(c, fail(400, i18n.MsgMCPInvalidRequest))
		return
	}
	parts := strings.Fields(c.GetHeader("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) > 512 {
		GatewayError(c, fail(401, "A valid API key is required."))
		return
	}
	key := strings.TrimPrefix(parts[1], "sk-")
	user, token, err := gatewayPrincipal(c.Request.Context(), c.ClientIP(), key)
	if err != nil {
		GatewayError(c, err)
		return
	}
	call.UserID, call.TokenID = user.Id, token.Id
	c.Set("id", user.Id)
	limit(c)
	if c.IsAborted() {
		if c.Writer.Status() == http.StatusTooManyRequests {
			GatewayError(c, fail(http.StatusTooManyRequests, i18n.MsgMCPRateLimited))
		}
		return
	}
	requestPath := c.Request.URL.EscapedPath()
	id := requestPath[strings.LastIndex(requestPath, "/")+1:]
	if !validServerID(id) {
		GatewayError(c, fail(404, "MCP server is unavailable."))
		return
	}
	call.ServerID = id
	method := ""
	if c.Request.Method == http.MethodPost && c.Request.ContentLength != 0 {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, MaxBody))
		if err != nil {
			GatewayError(c, fail(413, "MCP request is too large."))
			return
		}
		var envelope struct {
			Version string            `json:"jsonrpc"`
			ID      common.RawMessage `json:"id"`
			Method  string            `json:"method"`
			Params  struct {
				Meta map[string]any    `json:"_meta"`
				Name common.RawMessage `json:"name"`
			} `json:"params"`
		}
		if common.Unmarshal(body, &envelope) != nil || envelope.Version != "2.0" {
			GatewayError(c, fail(400, i18n.MsgMCPInvalidRequest))
			return
		}
		method = envelope.Method
		call.Method = logLabel(method)
		if method == "tools/call" {
			var name string
			if common.Unmarshal(envelope.Params.Name, &name) == nil {
				call.ToolName = logLabel(name)
			}
		}
		if len(envelope.ID) > 0 {
			c.Set("mcp_rpc_id", envelope.ID)
		}
		if c.GetHeader("Mcp-Protocol-Version") == modernProtocolVersion && (envelope.Params.Meta["io.modelcontextprotocol/protocolVersion"] != modernProtocolVersion || c.GetHeader("Mcp-Method") != method) {
			GatewayError(c, fail(400, i18n.MsgMCPMetadataMismatch))
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
	}
	server, row, err := activeConnection(c.Request.Context(), user.Id, id, requestPath, nil)
	if err != nil {
		GatewayError(c, err)
		return
	}
	if c.Request.Method == http.MethodPost && c.Request.ContentLength == 0 {
		GatewayError(c, fail(400, i18n.MsgMCPInvalidRequest))
		return
	}
	accessToken, refresh, err := connectionToken(c.Request.Context(), row)
	if err != nil {
		GatewayError(c, err)
		return
	}
	access := gatewayAccess{key: key, clientIP: c.ClientIP(), tokenID: token.Id, connection: row}
	if refresh {
		server, err = access.revalidate(c.Request.Context(), true)
		if err != nil {
			GatewayError(c, err)
			return
		}
	}
	target, err := endpoint(server.URL)
	if err != nil {
		GatewayError(c, err)
		return
	}
	headers := make(map[string]string)
	if server.HeadersCipher != "" {
		if err = open(server.HeadersCipher, "headers:"+server.ID, &headers); err != nil {
			GatewayError(c, err)
			return
		}
	}
	if accessToken != "" {
		headers["Authorization"] = "Bearer " + accessToken
	}
	purpose := "session:" + server.ID + ":" + server.Revision + ":" + row.ID + ":" + row.Revision + ":" + model.AccessTokenFingerprint(key)
	upstreamSession := ""
	streamExpires := token.ExpiredTime
	if raw := c.GetHeader("Mcp-Session-Id"); raw != "" {
		var handle sessionHandle
		if len(raw) > 16384 || open(raw, purpose, &handle) != nil || handle.Expires <= time.Now().Unix() {
			GatewayError(c, fail(404, i18n.MsgMCPSessionExpired))
			return
		}
		upstreamSession = handle.Upstream
		if streamExpires == -1 || handle.Expires < streamExpires {
			streamExpires = handle.Expires
		}
	}
	if c.GetHeader("Last-Event-ID") != "" && upstreamSession == "" {
		GatewayError(c, fail(400, i18n.MsgMCPSessionRequired))
		return
	}
	client := httpClient(time.Duration(server.Timeout) * time.Second)
	ctx := c.Request.Context()
	var idleTimer *time.Timer
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodPost && method == "subscriptions/listen" {
		if !streams.acquire(user.Id, server.ID) {
			GatewayError(c, &Failure{Status: 429, Message: i18n.MsgMCPRateLimited, RetryAfter: 2})
			return
		}
		defer streams.release(user.Id, server.ID)
		if streamExpires > 0 {
			var stop context.CancelFunc
			ctx, stop = context.WithDeadline(ctx, time.Unix(streamExpires, 0))
			defer stop()
		}
		var cancel context.CancelCauseFunc
		ctx, cancel = context.WithCancelCause(ctx)
		idleTimer = time.AfterFunc(streams.idle, func() { cancel(context.DeadlineExceeded) })
		done := make(chan struct{})
		go access.watch(ctx, cancel, streams.recheck, done)
		defer func() {
			idleTimer.Stop()
			cancel(nil)
			<-done
			_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})
			if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
				c.Set("mcp_error_code", "MCP_STREAM_TIMEOUT")
			} else if failure, ok := context.Cause(ctx).(*Failure); ok {
				c.Set("mcp_error_code", ErrorCode(failure.Status, failure.Message))
			}
		}()
	} else {
		// DELETE and regular POST requests must complete within the server budget.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(server.Timeout)*time.Second)
		defer cancel()
	}
	proxy := &httputil.ReverseProxy{
		Transport: client.Transport, FlushInterval: -1,
		Rewrite: func(request *httputil.ProxyRequest) {
			request.Out.URL.Scheme, request.Out.URL.Host, request.Out.URL.Path, request.Out.URL.RawPath = target.Scheme, target.Host, target.Path, target.RawPath
			request.Out.URL.RawQuery, request.Out.Host = target.RawQuery, target.Host
			// Explicit protocol allowlist: never forward dashboard cookies, API
			// keys, X-Forwarded-* or arbitrary client-supplied upstream credentials.
			out := make(http.Header)
			for name, values := range request.In.Header {
				if name == "Content-Type" || name == "Accept" || name == "Mcp-Protocol-Version" || name == "Mcp-Method" || name == "Mcp-Name" || name == "Last-Event-Id" || strings.HasPrefix(name, "Mcp-Param-") {
					out[name] = append([]string(nil), values...)
				}
			}
			if upstreamSession != "" {
				out.Set("Mcp-Session-Id", upstreamSession)
			}
			for name, value := range headers {
				out.Set(name, value)
			}
			request.Out.Header = out
		},
		ModifyResponse: func(response *http.Response) error {
			call.UpstreamStatus = response.StatusCode
			response.Header.Del("Set-Cookie")
			response.Header.Del("Access-Control-Allow-Origin")
			response.Header.Del("Access-Control-Allow-Credentials")
			// Upstream OAuth belongs to the gateway, not the API-key caller.
			if response.StatusCode == 401 || response.StatusCode == 403 {
				response.Body.Close()
				challenge := authorizationChallenge(response.StatusCode, response.Header)
				if challenge != nil && (server.AuthMode == "auto" || server.AuthMode == "oauth") {
					renewed, err := handleAuthorizationChallenge(ctx, row, challenge, refresh)
					if err != nil {
						return err
					}
					if renewed.accessToken != "" {
						// A proxied request may have side effects. Report recovery
						// without resending it or exposing the new credentials.
						if _, err = access.revalidate(ctx, false); err != nil {
							return err
						}
						return fail(http.StatusConflict, i18n.MsgMCPTokenRefreshed)
					}
				}
				return fail(403, "MCP upstream access denied.")
			}
			if response.StatusCode >= 300 && response.StatusCode < 400 {
				response.Body.Close()
				return fail(502, i18n.MsgMCPRedirectDenied)
			}
			response.Header.Del("WWW-Authenticate")
			response.Header.Del("Location")
			if raw := response.Header.Get("Mcp-Session-Id"); raw != "" {
				if len(raw) > 4096 {
					response.Body.Close()
					return fail(502, "Invalid MCP session response.")
				}
				handle, err := seal(sessionHandle{Upstream: raw, Expires: time.Now().Add(24 * time.Hour).Unix()}, purpose)
				if err != nil {
					response.Body.Close()
					return err
				}
				response.Header.Set("Mcp-Session-Id", handle)
			}
			response.Header.Set("Cache-Control", "no-store")
			response.Header.Set("X-Accel-Buffering", "no")
			if idleTimer != nil {
				response.Body = &streamBody{ReadCloser: response.Body, timer: idleTimer, idle: streams.idle, writer: http.NewResponseController(c.Writer)}
			}
			return nil
		},
		ErrorHandler: func(_ http.ResponseWriter, _ *http.Request, err error) {
			var failure *Failure
			if errors.As(err, &failure) || errors.Is(err, model.ErrMCPConflict) {
				GatewayError(c, err)
				return
			}
			if errors.As(context.Cause(ctx), &failure) {
				GatewayError(c, failure)
				return
			}
			if errors.Is(context.Cause(ctx), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
				GatewayError(c, fail(504, "MCP upstream request timed out."))
				return
			}
			GatewayError(c, fail(502, "MCP upstream request failed."))
		},
	}
	// Once streaming has started, the proxy signals a broken copy by panicking.
	// Do not let Gin append a JSON error or log the request headers on shutdown.
	defer func() {
		if recovered := recover(); recovered != nil {
			if recovered != http.ErrAbortHandler {
				panic(recovered)
			}
			c.Set("mcp_error_code", "MCP_STREAM_INTERRUPTED")
			c.Abort()
		}
	}()
	proxy.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
}

// The gateway requires the entire public path. A dashboard check addresses
// the server by ID and reports a connection state conflict instead of a 403.
func activeConnection(ctx context.Context, userID int, serverID, gatewayPath string, previous *model.MCPUserConnection) (*model.MCPServer, *model.MCPUserConnection, error) {
	server, row, err := model.GetMCPGatewayConnection(ctx, userID, serverID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, DatabaseUnavailable()
	}
	if err != nil || !server.Enabled || gatewayPath != "" && gatewayPath != "/mcp"+server.GatewayPath+"/"+server.ID {
		if previous != nil {
			return nil, nil, fail(http.StatusForbidden, "MCP server is unavailable.")
		}
		return nil, nil, fail(http.StatusNotFound, "MCP server is unavailable.")
	}
	denied := http.StatusForbidden
	if gatewayPath == "" && previous == nil {
		denied = http.StatusConflict
	}
	// The token path decrypts live grants once and handles expiry and refresh.
	if !row.Enabled || row.ServerRevision != server.Revision || row.GrantCipher == "" || row.AuthStatus == "reauthorize" {
		switch connectionAuthorization(server, row) {
		case "authorized", "not_required":
			if !row.Enabled {
				return nil, nil, fail(denied, "MCP connection is paused.")
			}
		case "reauthorize":
			return nil, nil, fail(denied, "Authorize this MCP server again.")
		default:
			return nil, nil, fail(denied, "Authorize this MCP server in the marketplace first.")
		}
	}
	if previous != nil && (row.ID != previous.ID || row.Revision != previous.Revision || server.Revision != previous.ServerRevision) {
		return nil, nil, fail(http.StatusForbidden, model.ErrMCPConflict.Error())
	}
	return server, row, nil
}

// A refresh can rotate credentials without changing the connection revision.
// Only callers about to send a particular token need an exact grant match.
func revalidateConnection(ctx context.Context, row *model.MCPUserConnection, matchGrant bool) (*model.MCPServer, *model.MCPUserConnection, error) {
	server, current, err := activeConnection(ctx, row.UserID, row.ServerID, "", row)
	if err != nil {
		return nil, nil, err
	}
	if current.GrantCipher != row.GrantCipher && (matchGrant || current.GrantCipher == "") {
		return nil, nil, model.ErrMCPConflict
	}
	return server, current, nil
}

func gatewayPrincipal(ctx context.Context, clientIP, key string) (*model.User, *model.Token, error) {
	user, token, err := model.GetMCPPrincipal(ctx, key)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, DatabaseUnavailable()
	}
	if err != nil || !gatewayKeyActive(token) || model.AccessTokenFingerprint(key) != model.AccessTokenFingerprint(token.Key) {
		return nil, nil, fail(401, "A valid API key is required.")
	}
	if user.Id <= 0 || user.Status != common.UserStatusEnabled || !gatewayIPAllowed(clientIP, token) {
		return nil, nil, fail(403, "API key access is denied.")
	}
	return user, token, nil
}

func gatewayKeyActive(token *model.Token) bool {
	return token.Status == common.TokenStatusEnabled && (token.ExpiredTime == -1 || token.ExpiredTime > time.Now().Unix())
}

func gatewayIPAllowed(clientIP string, token *model.Token) bool {
	allowed := token.GetIpLimits()
	if len(allowed) == 0 {
		return true
	}
	ip := net.ParseIP(clientIP)
	return ip != nil && common.IsIpInCIDRList(ip, allowed)
}

// Shared failures carry the English source text expected by the web console.
// Translate them only when returning a JSON-RPC error to an MCP client.
var gatewayMessageKeys = map[string]string{
	databaseError:                                         i18n.MsgDatabaseError,
	"A valid API key is required.":                        i18n.MsgMCPKeyRequired,
	"API key access is denied.":                           i18n.MsgMCPKeyDenied,
	"Authorize this MCP server again.":                    i18n.MsgMCPReauthorize,
	"Authorize this MCP server in the marketplace first.": i18n.MsgMCPAuthorize,
	"Configure a stable 32-byte MCP encryption key.":      i18n.MsgMCPEncryptionKeyRequired,
	"Invalid MCP endpoint.":                               i18n.MsgMCPInvalidEndpoint,
	"Invalid MCP session response.":                       i18n.MsgMCPInvalidSession,
	"MCP authorization is refreshing. Retry shortly.":     i18n.MsgMCPRefreshPending,
	"MCP authorization request was rejected.":             i18n.MsgMCPAuthorizationRejected,
	model.ErrMCPConflict.Error():                          i18n.MsgMCPConfigChanged,
	"MCP connection is paused.":                           i18n.MsgMCPPaused,
	"MCP endpoints must use HTTPS.":                       i18n.MsgMCPHTTPSRequired,
	"MCP network destination is blocked.":                 i18n.MsgMCPDestinationBlocked,
	"MCP network destination is unavailable.":             i18n.MsgMCPDestinationUnavailable,
	"MCP request is too large.":                           i18n.MsgMCPRequestTooLarge,
	"MCP server is unavailable.":                          i18n.MsgMCPUnavailable,
	"MCP upstream access denied.":                         i18n.MsgMCPUpstreamDenied,
	"MCP upstream request failed.":                        i18n.MsgMCPUpstreamFailed,
	"MCP upstream request timed out.":                     i18n.MsgMCPUpstreamTimeout,
}

func GatewayError(c *gin.Context, err error) {
	status, message := http.StatusInternalServerError, i18n.MsgMCPGatewayFailed
	var failure *Failure
	if errors.As(err, &failure) {
		status, message = failure.Status, failure.Message
	} else if errors.Is(err, model.ErrMCPConflict) {
		status, message = http.StatusConflict, model.ErrMCPConflict.Error()
	}
	if status == 401 {
		c.Header("WWW-Authenticate", `Bearer realm="new-api-mcp"`)
	}
	if failure != nil && failure.RetryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
	} else if status == 503 {
		c.Header("Retry-After", "2")
	}
	c.Header("Cache-Control", "no-store")
	id, _ := c.Get("mcp_rpc_id")
	code := ErrorCode(status, message)
	c.Set("mcp_error_code", code)
	if key, ok := gatewayMessageKeys[message]; ok {
		message = key
	}
	c.AbortWithStatusJSON(status, gin.H{"jsonrpc": "2.0", "id": id, "error": gin.H{"code": -32000, "message": i18n.T(c, message), "data": gin.H{"code": code}}})
}
