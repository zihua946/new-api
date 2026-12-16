package mcp_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/router"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	mcp "github.com/QuantumNous/new-api/service/mcp"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/go-redis/redis/v8"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// The in-memory limiter outlives each temporary database. Give each fixture
// its own user IDs, including room for additional accounts.
var mcpTestUserIDs atomic.Int32

func fixture(t *testing.T) (*model.User, *model.AuthFlowAuthorization) {
	t.Helper()
	require.NoError(t, i18n.Init())
	previousDB, previousLog, previousRedis := model.DB, model.LOG_DB, common.RedisEnabled
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	var dialector gorm.Dialector = sqlite.Open(filepath.Join(t.TempDir(), "mcp.db") + "?_pragma=busy_timeout%3d5000")
	dialect := os.Getenv("MCP_TEST_DIALECT")
	switch dialect {
	case "mysql":
		dsn := os.Getenv("TEST_MYSQL_DSN")
		require.Contains(t, dsn, "mcp_test")
		dialector = mysql.Open(dsn)
	case "postgres":
		dsn := os.Getenv("TEST_POSTGRES_DSN")
		require.Contains(t, dsn, "mcp_test")
		dialector = postgres.Open(dsn)
	default:
		dialect = "sqlite"
	}
	db, err := gorm.Open(dialector, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	model.DB, model.LOG_DB, common.RedisEnabled = db, nil, false
	common.SetDatabaseTypes(common.DatabaseType(dialect), common.DatabaseType(dialect))
	t.Cleanup(func() {
		model.DB, model.LOG_DB, common.RedisEnabled = previousDB, previousLog, previousRedis
		common.SetDatabaseTypes(previousType, previousLogType)
		sqlDB.Close()
	})
	t.Setenv("MCP_ENABLED", "true")
	t.Setenv("MCP_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	t.Setenv("MCP_PUBLIC_BASE_URL", "https://gateway.example")
	t.Setenv("MCP_ALLOW_HTTP", "true")
	t.Setenv("MCP_ALLOWED_PRIVATE_HOSTS", "127.0.0.1")
	t.Setenv("MCP_ALLOWED_ORIGINS", "")
	tables := []any{&model.MCPServer{}, &model.MCPUserConnection{}, &model.AuthFlow{}, &model.UserSession{}, &model.User{}, &model.Token{}, &model.AuditLog{}}
	for _, table := range tables {
		require.NoError(t, db.Migrator().DropTable(table))
	}
	require.NoError(t, db.AutoMigrate(tables...))
	user := &model.User{Id: int(mcpTestUserIDs.Add(10)), Username: "alice", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, db.Create(user).Error)
	session := &model.UserSession{SID: uuid.NewString(), UserID: user.Id, UserAuthVersion: 1, Version: 1,
		Status: model.UserSessionStatusActive, ExpiresAt: time.Now().Add(time.Hour).Unix(), LoginMethod: "password", RefreshHash: strings.Repeat("a", 64)}
	require.NoError(t, db.Create(session).Error)
	return user, &model.AuthFlowAuthorization{AuthSessionIdentity: model.AuthSessionIdentity{UserID: user.Id, UserAuthVersion: 1, SessionVersion: 1, SessionID: session.SID}, ProofID: 1}
}

type upstream struct {
	AnonymousHandshake    bool
	PublicToolList        bool
	LegacyHandshake       bool
	ToolAuthStatus        int
	ToolChallenge         string
	ToolRequests          atomic.Int32
	URL                   string
	Resource              string
	Registration          atomic.Int32
	Exchanges             atomic.Int32
	Refreshes             atomic.Int32
	RotateRefresh         bool
	OmitRefreshToken      bool
	Calls                 atomic.Int32
	Expires               atomic.Int64
	TokenFailure          atomic.Int32
	TokenError            string
	ExchangeFailure       int
	ExchangeError         string
	GrantedScope          string
	ResourceScopes        []string
	RejectAccess          atomic.Bool
	RejectInitialAccess   bool
	ClientReads           atomic.Int32
	ManagementStatus      int
	ManagementError       string
	ManagementDescription string
	ManagementURI         string
	ManagementClientID    string
	OmitManagement        bool
	RegistrationStatus    int
	mu                    sync.Mutex
	challenge             string
	callback              string
	refreshToken          string
	refreshStarted        chan struct{}
	refreshContinue       chan struct{}
	probeStarted          chan struct{}
	probeContinue         chan struct{}
}

func mockUpstream(t *testing.T) *upstream {
	t.Helper()
	up := &upstream{ResourceScopes: []string{"user"}}
	up.Expires.Store(3600)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp", "/mcp/资本市场争议", "/mcp/a/b":
			if up.probeStarted != nil {
				close(up.probeStarted)
				<-up.probeContinue
			}
			if up.AnonymousHandshake {
				switch r.Header.Get("Mcp-Method") {
				case "server/discover":
					if up.LegacyHandshake {
						writeJSON(t, w, map[string]any{"jsonrpc": "2.0", "id": 1, "error": map[string]any{"code": -32601}})
						return
					}
					writeJSON(t, w, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"supportedVersions": []string{"2026-07-28"}, "capabilities": map[string]any{"tools": map[string]any{}}}})
					return
				case "initialize":
					writeJSON(t, w, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"protocolVersion": "2025-11-25", "serverInfo": map[string]string{"name": "public-handshake"}, "capabilities": map[string]any{"tools": map[string]any{}}}})
					return
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
					return
				case "tools/call", "tools/list":
					if up.PublicToolList && r.Header.Get("Mcp-Method") == "tools/list" && r.Header.Get("Authorization") == "" {
						writeJSON(t, w, map[string]any{"jsonrpc": "2.0", "id": 2, "result": map[string]any{"tools": []any{}}})
						return
					}
					up.ToolRequests.Add(1)
				}
			}
			if up.RejectInitialAccess && r.Header.Get("Authorization") == "Bearer upstream-access" {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", scope="extra", resource_metadata="https://unused.invalid/metadata"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if up.RejectAccess.Load() || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer upstream-") {
				w.Header().Set("WWW-Authenticate", `Basic realm="unused", Bearer realm="mcp", resource_metadata="`+up.URL+`/.well-known/oauth-protected-resource/mcp", scope="user"`)
				status := http.StatusUnauthorized
				if up.RejectAccess.Load() {
					w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token", scope="user"`)
				}
				if up.AnonymousHandshake {
					status = up.ToolAuthStatus
					w.Header().Set("WWW-Authenticate", up.ToolChallenge)
				}
				w.WriteHeader(status)
				return
			}
			up.Calls.Add(1)
			assert.Empty(t, r.Header.Get("Cookie"))
			assert.Empty(t, r.Header.Get("X-Api-Key"))
			assert.Empty(t, r.Header.Get("X-Forwarded-For"))
			if r.Header.Get("Mcp-Method") == "initialize" {
				w.Header().Set("Mcp-Session-Id", "upstream-session")
			}
			if r.Header.Get("Mcp-Session-Id") != "" {
				assert.Equal(t, "upstream-session", r.Header.Get("Mcp-Session-Id"))
			}
			if up.AnonymousHandshake && r.Header.Get("Mcp-Method") == "tools/list" {
				var request struct{ ID common.RawMessage }
				require.NoError(t, common.DecodeJson(r.Body, &request))
				writeJSON(t, w, map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": map[string]any{"tools": []any{}}})
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Set-Cookie", "upstream-secret=never-forward")
			fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[]}}\n\n")
		case "/.well-known/oauth-protected-resource/mcp", "/protected-tools":
			if up.AnonymousHandshake && r.URL.Path != "/protected-tools" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			writeJSON(t, w, map[string]any{"resource": up.Resource, "authorization_servers": []string{up.URL}, "scopes_supported": up.ResourceScopes})
		case "/.well-known/oauth-authorization-server":
			writeJSON(t, w, map[string]any{"issuer": up.URL, "authorization_endpoint": up.URL + "/authorize", "token_endpoint": up.URL + "/token",
				"registration_endpoint": up.URL + "/register", "code_challenge_methods_supported": []string{"S256"}, "token_endpoint_auth_methods_supported": []string{"client_secret_post"}, "authorization_response_iss_parameter_supported": true})
		case "/register":
			count := up.Registration.Add(1)
			if up.RegistrationStatus != 0 {
				w.WriteHeader(up.RegistrationStatus)
				return
			}
			var data map[string]any
			require.NoError(t, common.DecodeJson(r.Body, &data))
			assert.Equal(t, "web", data["application_type"])
			reply := map[string]any{"client_id": fmt.Sprintf("gateway-client-%d", count), "client_secret": "client-secret", "token_endpoint_auth_method": "client_secret_post"}
			if !up.OmitManagement {
				target := up.URL + "/registration"
				if up.ManagementURI != "" {
					target = up.ManagementURI
				}
				reply["registration_client_uri"], reply["registration_access_token"] = target, "management-secret"
			}
			writeJSON(t, w, reply)
		case "/registration":
			up.ClientReads.Add(1)
			assert.Equal(t, "Bearer management-secret", r.Header.Get("Authorization"))
			if up.ManagementStatus != 0 {
				if up.ManagementStatus == 302 {
					w.Header().Set("Location", up.ManagementURI)
				}
				w.WriteHeader(up.ManagementStatus)
				writeJSON(t, w, map[string]any{"error": up.ManagementError, "error_description": up.ManagementDescription})
				return
			}
			id := fmt.Sprintf("gateway-client-%d", up.Registration.Load())
			if up.ManagementClientID != "" {
				id = up.ManagementClientID
			}
			writeJSON(t, w, map[string]any{"client_id": id})
		case "/token":
			require.NoError(t, r.ParseForm())
			assert.Equal(t, fmt.Sprintf("gateway-client-%d", up.Registration.Load()), r.Form.Get("client_id"))
			assert.Equal(t, "client-secret", r.Form.Get("client_secret"))
			assert.Equal(t, up.URL+"/mcp", r.Form.Get("resource"))
			access := "upstream-access"
			refreshToken := "upstream-refresh"
			if r.Form.Get("grant_type") == "authorization_code" {
				up.Exchanges.Add(1)
				if up.ExchangeFailure != 0 {
					w.WriteHeader(up.ExchangeFailure)
					writeJSON(t, w, map[string]any{"error": up.ExchangeError})
					return
				}
				up.mu.Lock()
				challenge, callback := up.challenge, up.callback
				up.mu.Unlock()
				assert.Equal(t, challenge, oauth2.S256ChallengeFromVerifier(r.Form.Get("code_verifier")))
				assert.Equal(t, callback, r.Form.Get("redirect_uri"))
			} else {
				refreshCount := up.Refreshes.Add(1)
				assert.False(t, r.Form.Has("scope"))
				if status := up.TokenFailure.Load(); status != 0 {
					if status == 429 {
						w.Header().Set("Retry-After", "23")
					}
					w.WriteHeader(int(status))
					writeJSON(t, w, map[string]any{"error": up.TokenError})
					return
				}
				if up.RotateRefresh {
					up.mu.Lock()
					expected := up.refreshToken
					if expected == "" {
						expected = "upstream-refresh"
					}
					valid := r.Form.Get("refresh_token") == expected
					if valid {
						refreshToken = fmt.Sprintf("rotated-refresh-%d", refreshCount)
						up.refreshToken = refreshToken
					}
					up.mu.Unlock()
					if !valid {
						w.WriteHeader(http.StatusBadRequest)
						writeJSON(t, w, map[string]any{"error": "invalid_grant"})
						return
					}
				} else {
					assert.Equal(t, "upstream-refresh", r.Form.Get("refresh_token"))
				}
				if up.refreshStarted != nil && refreshCount == 1 {
					close(up.refreshStarted)
					<-up.refreshContinue
				}
				access = fmt.Sprintf("upstream-refreshed-%d", refreshCount)
			}
			reply := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": up.Expires.Load()}
			if up.GrantedScope != "" {
				reply["scope"] = up.GrantedScope
			}
			if !up.OmitRefreshToken {
				reply["refresh_token"] = refreshToken
			}
			writeJSON(t, w, reply)
		default:
			w.WriteHeader(404)
		}
	}))
	up.URL = server.URL
	up.Resource = server.URL + "/mcp"
	t.Cleanup(server.Close)
	return up
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	encoded, err := common.Marshal(value)
	require.NoError(t, err)
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(encoded)
	require.NoError(t, err)
}

func addServer(t *testing.T, target, mode string) *model.MCPServer {
	t.Helper()
	server, err := mcp.NormalizeServer(mcp.ServerInput{Name: "信用查询", URL: target, AuthMode: mode, Enabled: true}, nil)
	require.NoError(t, err)
	require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
	return server
}

func addConnection(t *testing.T, userID int, server *model.MCPServer) *model.MCPUserConnection {
	t.Helper()
	row := &model.MCPUserConnection{ID: uuid.NewString(), UserID: userID, ServerID: server.ID,
		ServerRevision: server.Revision, Revision: uuid.NewString()}
	require.NoError(t, model.DB.Create(row).Error)
	return row
}

func start(t *testing.T, server *model.MCPServer, proof *model.AuthFlowAuthorization, up *upstream) *mcp.ConnectResult {
	t.Helper()
	flow, err := mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
	require.NoError(t, err)
	u, err := url.Parse(flow.URL)
	require.NoError(t, err)
	assert.Equal(t, up.URL+"/mcp", u.Query().Get("resource"))
	assert.Equal(t, "S256", u.Query().Get("code_challenge_method"))
	up.mu.Lock()
	up.challenge, up.callback = u.Query().Get("code_challenge"), u.Query().Get("redirect_uri")
	up.mu.Unlock()
	return flow
}

func complete(t *testing.T, server *model.MCPServer, flow *mcp.ConnectResult, up *upstream) {
	t.Helper()
	_, err := mcp.CompleteConnection(context.Background(), server.ID, flow.State, flow.Cookie, "authorization-code", up.URL, "")
	require.NoError(t, err)
}

func gateway(t *testing.T, userID int) (*gin.Engine, string) {
	t.Helper()
	key := strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, model.DB.Create(&model.Token{UserId: userID, Key: key, Name: "mcp-key", Status: common.TokenStatusEnabled, ExpiredTime: -1, UnlimitedQuota: true}).Error)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Any("/mcp/*path", mcp.Gateway(middleware.MCPToolRateLimit()))
	return engine, "sk-" + key
}

func invoke(engine http.Handler, id, key, method, session string) *httptest.ResponseRecorder {
	path := "/mcp/" + id
	if server, err := model.GetMCPServer(id); err == nil {
		path = "/mcp" + server.GatewayPath + "/" + id
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"`+method+`"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Method", method)
	req.Header.Set("Mcp-Session-Id", session)
	req.Header.Set("Cookie", "dashboard=secret")
	req.Header.Set("X-Api-Key", "must-not-forward")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func TestMCPAuthorizationAndGatewayIsolation(t *testing.T) {
	user, proof := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.URL+"/mcp", "oauth")
	flow := start(t, server, proof, up)
	_, err := mcp.CompleteConnection(context.Background(), server.ID, flow.State, "wrong-browser", "code", up.URL, "")
	require.Error(t, err)
	assert.EqualValues(t, 0, up.Exchanges.Load())
	complete(t, server, flow, up)
	_, err = mcp.CompleteConnection(context.Background(), server.ID, flow.State, flow.Cookie, "code", up.URL, "")
	require.Error(t, err)
	assert.EqualValues(t, 1, up.Exchanges.Load())
	row, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	assert.NotContains(t, row.GrantCipher, "upstream-access")
	page, err := mcp.ListServers(user.Id, "marketplace", 1, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "connected", page.Items[0].Status)
	assert.Empty(t, page.Items[0].URL)
	engine, key := gateway(t, user.Id)
	w := invoke(engine, server.ID, key, "initialize", "")
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "event: message")
	assert.Empty(t, w.Header().Get("Set-Cookie"))
	session := w.Header().Get("Mcp-Session-Id")
	require.NotEmpty(t, session)
	assert.NotEqual(t, "upstream-session", session)
	w = invoke(engine, server.ID, key, "tools/list", session)
	assert.Equal(t, 200, w.Code)
	other := model.User{Username: "bob", AffCode: "bob", Status: common.UserStatusEnabled, Role: common.RoleCommonUser, AuthVersion: 1}
	require.NoError(t, model.DB.Create(&other).Error)
	_, otherKey := gateway(t, other.Id)
	w = invoke(engine, server.ID, otherKey, "tools/list", session)
	assert.Equal(t, 403, w.Code)
	assert.EqualValues(t, 2, up.Calls.Load())
	require.NoError(t, model.DisconnectMCPConnection(user.Id, server.ID))
	w = invoke(engine, server.ID, key, "tools/list", session)
	assert.Equal(t, 403, w.Code)
	flow = start(t, server, proof, up)
	complete(t, server, flow, up)
	assert.EqualValues(t, 1, up.Registration.Load(), "all users and reconnections reuse the client registration")
	w = invoke(engine, server.ID, key, "tools/list", session)
	assert.Equal(t, 404, w.Code, "a new grant invalidates earlier MCP session handles")
}

func TestMCPReadableGatewayAddresses(t *testing.T) {
	fixture(t)
	for _, tc := range []struct{ upstream, prefix string }{
		{"https://agent.example/mcp/regulation/stream", "/mcp/regulation/stream/"},
		{"https://agent.example/mcp/regulation/stream/?token=upstream-secret", "/mcp/regulation/stream/"},
		{"https://agent.example/api/mcp/search", "/mcp/api/mcp/search/"},
		{"https://agent.example/mcp/mcp/search", "/mcp/mcp/search/"},
		{"https://agent.example/mcp", "/mcp/"},
		{"https://agent.example/", "/mcp/"},
		{"https://agent.example/mcp/%E6%B3%95%E5%BE%8B", "/mcp/%E6%B3%95%E5%BE%8B/"},
		{"https://agent.example/mcp/a%2Fb", "/mcp/a%2Fb/"},
		{"https://agent.example/mcp/a/%2e%2e/b", "/mcp/"},
	} {
		t.Run(tc.upstream, func(t *testing.T) {
			server := addServer(t, tc.upstream, "none")
			assert.Regexp(t, `^[a-z0-9]{8}$`, server.ID)
			details, err := mcp.ServerDetails(server.ID, 0)
			require.NoError(t, err)
			assert.Equal(t, "https://gateway.example"+tc.prefix+server.ID, details.GatewayURL)
			assert.NotContains(t, details.GatewayURL, "upstream-secret")
			updated, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Renamed", URL: "https://other.example/changed", Enabled: true}, server)
			require.NoError(t, err)
			require.NoError(t, model.UpdateMCPServer(updated, server.Revision))
			after, err := mcp.ServerDetails(server.ID, 0)
			require.NoError(t, err)
			assert.Equal(t, details.GatewayURL, after.GatewayURL, "published addresses survive upstream and name changes")
		})
	}
}

func TestMCPOperationalEditsPreserveConnectionsAndRejectStaleWrites(t *testing.T) {
	for _, mode := range []string{"oauth", "headers"} {
		t.Run(mode, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			headers := map[string]string{"X-Tenant": "team"}
			if mode == "headers" {
				headers["Authorization"] = "Bearer upstream-header"
			}
			input := mcp.ServerInput{Name: "Original", URL: up.Resource, AuthMode: mode, Headers: &headers, Enabled: true, Timeout: 60}
			server, err := mcp.NormalizeServer(input, nil)
			require.NoError(t, err)
			require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
			flow, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			if mode == "oauth" {
				u, err := url.Parse(flow.URL)
				require.NoError(t, err)
				up.challenge, up.callback = u.Query().Get("code_challenge"), u.Query().Get("redirect_uri")
				// A display edit must also preserve an authorization already in progress.
				current, err := model.GetMCPServer(server.ID)
				require.NoError(t, err)
				input.Description = "Updated during authorization"
				updated, err := mcp.NormalizeServer(input, current)
				require.NoError(t, err)
				require.NoError(t, model.UpdateMCPServer(updated, current.ManagementRevision()))
				complete(t, server, flow, up)
			}
			connection, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			engine, key := gateway(t, user.Id)
			response := invoke(engine, server.ID, key, "initialize", "")
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			session := response.Header().Get("Mcp-Session-Id")
			require.NotEmpty(t, session)
			repeated, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			assert.Empty(t, repeated.URL)
			assert.Equal(t, 200, invoke(engine, server.ID, key, "tools/list", session).Code)
			// The editor resubmits headers; normalization must compare their values.
			delete(headers, "X-Tenant")
			headers["x-tenant"] = "team"
			for _, field := range []string{"name", "description", "timeout", "disable", "enable"} {
				before, err := mcp.ServerDetails(server.ID, 0)
				require.NoError(t, err)
				current, err := model.GetMCPServer(server.ID)
				require.NoError(t, err)
				switch field {
				case "name":
					input.Name = "Renamed"
				case "description":
					input.Description = "New description"
				case "timeout":
					input.Timeout++
				case "disable":
					input.Enabled = false
				case "enable":
					input.Enabled = true
				}
				updated, err := mcp.NormalizeServer(input, current)
				require.NoError(t, err)
				require.NoError(t, model.UpdateMCPServer(updated, before.Revision))
				after, err := mcp.ServerDetails(server.ID, 0)
				require.NoError(t, err)
				assert.Equal(t, input.Name, after.Name)
				assert.Equal(t, input.Description, after.Description)
				assert.NotEqual(t, before.Revision, after.Revision)
				assert.Equal(t, server.Revision, updated.Revision)
				page, err := mcp.ListServers(user.Id, "admin", 1, "")
				require.NoError(t, err)
				require.Len(t, page.Items, 1)
				assert.Equal(t, after.Revision, page.Items[0].Revision)
				loaded, err := model.GetMCPConnection(user.Id, server.ID)
				require.NoError(t, err)
				assert.Equal(t, connection, loaded)
				response = invoke(engine, server.ID, key, "tools/list", session)
				if input.Enabled {
					assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
				} else {
					assert.Equal(t, http.StatusNotFound, response.Code)
				}
				require.ErrorIs(t, model.UpdateMCPServer(current, before.Revision), model.ErrMCPConflict)
				require.ErrorIs(t, model.DeleteMCPServer(server.ID, before.Revision), model.ErrMCPConflict)
			}
			details, err := mcp.ServerDetails(server.ID, 0)
			require.NoError(t, err)
			model.LOG_DB = model.DB
			engine.DELETE("/api/mcp/servers/:id", controller.MCPWriteServer)
			for _, revision := range []string{server.Revision, details.Revision} {
				body, err := common.Marshal(mcp.ServerInput{Revision: revision})
				require.NoError(t, err)
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/api/mcp/servers/"+server.ID, strings.NewReader(string(body))))
				status := http.StatusConflict
				if revision == details.Revision {
					status = http.StatusOK
				}
				assert.Equal(t, status, response.Code, response.Body.String())
			}
		})
	}
}

func TestMCPConfigurationEditsStillInvalidateConnections(t *testing.T) {
	for _, field := range []string{"url", "auth mode", "headers", "clear headers", "client", "clear client", "same client"} {
		t.Run(field, func(t *testing.T) {
			user, _ := fixture(t)
			up := mockUpstream(t)
			headers := map[string]string{"Authorization": "Bearer upstream-header"}
			client := &mcp.OAuthClient{ID: "manual-client", Issuer: up.URL, Method: "none"}
			input := mcp.ServerInput{Name: "Configured", URL: up.Resource, AuthMode: "headers", Headers: &headers, Client: client, Timeout: 60, Enabled: true}
			server, err := mcp.NormalizeServer(input, nil)
			require.NoError(t, err)
			require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
			row := addConnection(t, user.Id, server)
			require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}))
			engine, key := gateway(t, user.Id)
			require.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
			switch field {
			case "url":
				input.URL += "/changed"
			case "auth mode":
				input.AuthMode = "auto"
			case "headers":
				headers["Authorization"] = "Bearer upstream-replaced"
			case "clear headers":
				clear(headers)
			case "client":
				client.ID = "replacement-client"
			case "clear client":
				client.ID = ""
			}
			updated, err := mcp.NormalizeServer(input, server)
			require.NoError(t, err)
			require.NoError(t, model.UpdateMCPServer(updated, server.ManagementRevision()))
			if field == "same client" {
				assert.Equal(t, server.Revision, updated.Revision)
				assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
			} else {
				assert.NotEqual(t, server.Revision, updated.Revision)
				assert.NotEqual(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
				require.ErrorIs(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}), model.ErrMCPConflict)
			}
		})
	}
}

func TestMCPGatewayValidatesTheWholeReadablePath(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	headers := map[string]string{"Authorization": "Bearer upstream-header"}
	server, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Tools", URL: up.URL + "/mcp/a/b", AuthMode: "headers", Headers: &headers, Enabled: true}, nil)
	require.NoError(t, err)
	require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
	_, err = mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	_, key := gateway(t, user.Id)
	engine := gin.New()
	router.SetMCPRouter(engine)
	gatewayHTTP := httptest.NewServer(engine)
	t.Cleanup(gatewayHTTP.Close)
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		request, err := http.NewRequest(method, gatewayHTTP.URL+"/mcp/a/b/"+server.ID, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+key)
		response, err := gatewayHTTP.Client().Do(request)
		require.NoError(t, err)
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, response.StatusCode, string(body))
	}
	for _, path := range []string{"/mcp/" + server.ID, "/mcp/forged/" + server.ID, "/mcp/a/b/" + uuid.NewString(), "/mcp/a/b/A2345678"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+key)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		assert.Equal(t, http.StatusNotFound, response.Code, path)
	}
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/mcp/a/b/"+server.ID, nil))
	assert.Equal(t, http.StatusUnauthorized, response.Code)
	require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
	assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/list", "").Code)
	assert.EqualValues(t, 3, up.Calls.Load(), "invalid routes and disabled connections never reach the upstream")
}

func TestMCPServerIDCollisionsRetryWithoutLosingCredentials(t *testing.T) {
	user, _ := fixture(t)
	headers := map[string]string{"Authorization": "Bearer saved-header"}
	server, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Original", URL: "https://example.com/mcp/regulation/stream", Headers: &headers, Enabled: true}, nil)
	require.NoError(t, err)
	require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
	first, second := *server, *server
	first.Name, first.OwnerUserID = "First copy", user.Id
	second.Name, second.OwnerUserID = "Second copy", user.Id
	require.NoError(t, mcp.CreateServers([]*model.MCPServer{&first, &second}))
	assert.NotEqual(t, first.ID, second.ID)
	for _, copy := range []*model.MCPServer{&first, &second} {
		assert.NotEqual(t, server.ID, copy.ID)
		assert.Regexp(t, `^[a-z0-9]{8}$`, copy.ID)
		details, err := mcp.ServerDetails(copy.ID, user.Id)
		require.NoError(t, err)
		assert.Equal(t, headers, details.Headers)
		assert.Equal(t, "https://gateway.example/mcp/regulation/stream/"+copy.ID, details.GatewayURL)
		_, err = model.GetMCPConnection(user.Id, copy.ID)
		require.NoError(t, err)
	}
	original, err := mcp.ServerDetails(server.ID, 0)
	require.NoError(t, err)
	assert.Equal(t, "Original", original.Name)
	assert.Equal(t, headers, original.Headers)
}

func TestMCPAddressMigrationPreservesHeaderConnectionsAndSchema(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	headers := map[string]string{"Authorization": "Bearer upstream-header"}
	legacy, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Legacy", URL: up.URL + "/mcp/a/b", AuthMode: "headers", Headers: &headers, Enabled: true}, &model.MCPServer{ID: uuid.NewString()})
	require.NoError(t, err)
	require.NoError(t, model.DB.Create(legacy).Error)
	_, err = mcp.StartDashboardConnection(context.Background(), legacy.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	connection, err := model.GetMCPConnection(user.Id, legacy.ID)
	require.NoError(t, err)
	// The previously deployed schema has no stored public path.
	require.NoError(t, model.DB.Migrator().DropColumn(&model.MCPServer{}, "gateway_path"))
	// Startup uses a fresh connection pool. Discard prepared SELECT * plans
	// from the old-schema process before applying the new schema.
	sqlDB, err := model.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxIdleConns(0)
	sqlDB.SetMaxIdleConns(1)
	var migrated model.MCPServer
	for range 2 {
		require.NoError(t, model.DB.AutoMigrate(&model.MCPServer{}, &model.MCPUserConnection{}))
		require.NoError(t, mcp.MigrateServerAddresses())
		var servers []model.MCPServer
		require.NoError(t, model.DB.Find(&servers).Error)
		require.Len(t, servers, 1)
		if migrated.ID != "" {
			assert.Equal(t, migrated.ID, servers[0].ID, "restarting must not regenerate short IDs")
		}
		migrated = servers[0]
		assert.Regexp(t, `^[a-z0-9]{8}$`, migrated.ID)
		details, err := mcp.ServerDetails(migrated.ID, 0)
		require.NoError(t, err)
		assert.Equal(t, headers, details.Headers)
		assert.Equal(t, "https://gateway.example/mcp/a/b/"+migrated.ID, details.GatewayURL)
		loaded, err := model.GetMCPConnection(user.Id, migrated.ID)
		require.NoError(t, err)
		assert.Equal(t, connection.ID, loaded.ID)
		assert.True(t, loaded.Enabled)
		duplicate := *loaded
		duplicate.ID = uuid.NewString()
		require.Error(t, model.DB.Create(&duplicate).Error)
	}
	_, err = model.GetMCPServer(legacy.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = model.GetMCPServerForUser(migrated.ID, user.Id)
	require.NoError(t, err)
	engine, key := gateway(t, user.Id)
	assert.Equal(t, http.StatusOK, invoke(engine, migrated.ID, key, "tools/list", "").Code)
	assert.Equal(t, http.StatusNotFound, invoke(engine, legacy.ID, key, "tools/list", "").Code)
}

func TestMCPAddressMigrationInvalidatesOldOAuthCallbacks(t *testing.T) {
	for _, authorized := range []bool{false, true} {
		t.Run(fmt.Sprint(authorized), func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			legacy, err := mcp.NormalizeServer(mcp.ServerInput{Name: "OAuth", URL: up.URL + "/mcp", AuthMode: "oauth", Enabled: true}, &model.MCPServer{ID: uuid.NewString()})
			require.NoError(t, err)
			require.NoError(t, model.DB.Create(legacy).Error)
			flow := start(t, legacy, identity, up)
			if authorized {
				complete(t, legacy, flow, up)
			}
			require.NoError(t, mcp.MigrateServerAddresses())
			_, err = mcp.CompleteConnection(context.Background(), legacy.ID, flow.State, flow.Cookie, "authorization-code", up.URL, "")
			require.Error(t, err)
			var migrated model.MCPServer
			require.NoError(t, model.DB.First(&migrated).Error)
			assert.Empty(t, migrated.ClientCipher)
			connection, err := model.GetMCPConnection(user.Id, migrated.ID)
			require.NoError(t, err)
			assert.False(t, connection.Enabled)
			assert.Empty(t, connection.GrantCipher)
			fresh := start(t, &migrated, identity, up)
			complete(t, &migrated, fresh, up)
			engine, key := gateway(t, user.Id)
			assert.Equal(t, http.StatusOK, invoke(engine, migrated.ID, key, "tools/list", "").Code)
		})
	}
}

func TestMCPOAuthRejectsExpiredRevokedAndMixedUpFlows(t *testing.T) {
	for _, failure := range []string{"expired", "issuer", "disconnect", "configuration", "session"} {
		t.Run(failure, func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			server := addServer(t, up.URL+"/mcp", "oauth")
			flow := start(t, server, proof, up)
			issuer := up.URL
			switch failure {
			case "expired":
				require.NoError(t, model.DB.Model(&model.AuthFlow{}).Where("purpose = ?", "mcp_oauth").Update("expires_at", time.Now().Add(-time.Minute)).Error)
			case "issuer":
				issuer = "https://wrong-issuer.example"
			case "disconnect":
				require.NoError(t, model.DisconnectMCPConnection(user.Id, server.ID))
			case "configuration":
				require.NoError(t, model.DB.Model(server).Update("revision", uuid.NewString()).Error)
			case "session":
				require.NoError(t, model.DB.Model(&model.UserSession{}).Where("sid = ?", proof.SessionID).Update("status", model.UserSessionStatusRevoked).Error)
			}
			_, err := mcp.CompleteConnection(context.Background(), server.ID, flow.State, flow.Cookie, "code", issuer, "")
			require.Error(t, err)
			assert.EqualValues(t, 0, up.Exchanges.Load())
			connection, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			assert.False(t, connection.Enabled)
		})
	}
}

func TestMCPRefreshDoesNotRestoreInvalidatedGrant(t *testing.T) {
	for _, change := range []string{"disconnect", "remove", "configuration"} {
		t.Run(change, func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			up.Expires.Store(1)
			up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
			server := addServer(t, up.Resource, "oauth")
			complete(t, server, start(t, server, proof, up), up)
			engine, key := gateway(t, user.Id)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- invoke(engine, server.ID, key, "tools/list", "") }()
			<-up.refreshStarted
			var err error
			switch change {
			case "disconnect":
				err = model.DisconnectMCPConnection(user.Id, server.ID)
			case "remove":
				err = model.RemoveMCPConnection(user.Id, server.ID)
			case "configuration":
				err = model.DB.Model(&model.MCPServer{}).Where("id = ?", server.ID).Update("revision", uuid.NewString()).Error
			}
			close(up.refreshContinue)
			response := <-done
			require.NoError(t, err)
			assert.NotEqual(t, http.StatusOK, response.Code)
			assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/list", "").Code)
			assert.Zero(t, up.Calls.Load())
			row, err := model.GetMCPConnection(user.Id, server.ID)
			if change == "remove" {
				require.ErrorIs(t, err, gorm.ErrRecordNotFound)
				return
			}
			require.NoError(t, err)
			if change == "disconnect" {
				assert.False(t, row.Enabled)
				assert.Empty(t, row.GrantCipher)
			}
		})
	}
}

func TestMCPCallbackCannotReplaceActiveGrantDuringRefresh(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	up.Expires.Store(1)
	server := addServer(t, up.Resource, "oauth")
	flow := start(t, server, identity, up)
	// Simulate a second pending callback bound to the same connection revision.
	stored, err := model.GetAuthFlow(flow.State, model.AuthFlowMatch{Purpose: "mcp_oauth", Provider: server.ID})
	require.NoError(t, err)
	state, _, err := model.CreateAuthFlow(model.AuthFlowCreate{
		Purpose: stored.Purpose, Provider: stored.Provider, UserId: stored.UserId, SessionId: stored.SessionId,
		Payload: stored.Payload, ExpiresAt: stored.ExpiresAt,
	})
	require.NoError(t, err)
	complete(t, server, flow, up)

	engine, key := gateway(t, user.Id)
	up.Expires.Store(3600)
	up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- invoke(engine, server.ID, key, "tools/list", "") }()
	select {
	case <-up.refreshStarted:
	case early := <-done:
		t.Fatalf("request ended before refresh with HTTP %d", early.Code)
	}
	_, err = mcp.CompleteConnection(t.Context(), server.ID, state, flow.Cookie, "code", up.URL, "")
	close(up.refreshContinue)
	response := <-done
	require.ErrorIs(t, err, model.ErrMCPConflict)
	assert.Equal(t, http.StatusOK, response.Code)
	_, err = mcp.CompleteConnection(t.Context(), server.ID, state, flow.Cookie, "code", up.URL, "")
	require.Error(t, err)
	assert.EqualValues(t, 1, up.Exchanges.Load())
	assert.EqualValues(t, 1, up.Refreshes.Load())
	require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
	resumed, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	assert.Empty(t, resumed.URL)
	assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
}

func TestMCPConnectionReportsHealthIndependentlyOfAuthorization(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.Resource, "oauth")
	complete(t, server, start(t, server, identity, up), up)
	row, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	require.NoError(t, model.UpdateMCPConnection(row, map[string]any{
		"check_error": "authorization", "checked_at": 1700000000,
	}))

	view, err := mcp.ConnectionStatus(user.Id, server)
	require.NoError(t, err)
	assert.Equal(t, "connected", view.Status)
	assert.Equal(t, "authorized", view.AuthorizationStatus)
	assert.Equal(t, "error", view.CheckStatus)
	assert.Equal(t, "authorization", view.CheckError)
	assert.EqualValues(t, 1700000000, view.CheckedAt)
}

func TestMCPRefreshRotationSurvivesPause(t *testing.T) {
	for _, resumeEarly := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume_before_refresh_completes=%t", resumeEarly), func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			up.RotateRefresh = true
			up.Expires.Store(1)
			up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
			server := addServer(t, up.Resource, "oauth")
			complete(t, server, start(t, server, proof, up), up)
			engine, key := gateway(t, user.Id)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- invoke(engine, server.ID, key, "tools/list", "") }()
			<-up.refreshStarted
			pauseErr := model.PauseMCPConnection(user.Id, server.ID)
			var resumeErr error
			var concurrent *httptest.ResponseRecorder
			if resumeEarly {
				_, resumeErr = mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
				concurrent = invoke(engine, server.ID, key, "tools/list", "")
			}
			close(up.refreshContinue)
			response := <-done
			require.NoError(t, pauseErr)
			require.NoError(t, resumeErr)
			if resumeEarly {
				assert.Equal(t, http.StatusServiceUnavailable, concurrent.Code, "resuming must preserve the existing refresh claim")
			}
			assert.NotEqual(t, http.StatusOK, response.Code, "pausing invalidates the in-flight gateway request")
			assert.Zero(t, up.Calls.Load(), "a completed refresh must not restore access for an older connection revision")
			if !resumeEarly {
				assert.Contains(t, response.Body.String(), "MCP_CONNECTION_PAUSED")
				assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/list", "").Code)
			}
			// The first refresh returned another short-lived access token. Resuming
			// must use its rotated refresh token, never replay the consumed token.
			up.Expires.Store(3600)
			resumed, err := mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
			require.NoError(t, err)
			assert.Empty(t, resumed.URL, "pause/resume must not require new consent")
			response = invoke(engine, server.ID, key, "tools/list", "")
			assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.EqualValues(t, 2, up.Refreshes.Load())
			assert.EqualValues(t, 1, up.Exchanges.Load())
		})
	}
}

func TestMCPRefreshRotationSurvivesAdminDisable(t *testing.T) {
	user, proof := fixture(t)
	up := mockUpstream(t)
	up.Expires.Store(1)
	up.RotateRefresh = true
	up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
	server := addServer(t, up.Resource, "oauth")
	complete(t, server, start(t, server, proof, up), up)
	server, err := model.GetMCPServer(server.ID)
	require.NoError(t, err)
	engine, key := gateway(t, user.Id)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- invoke(engine, server.ID, key, "tools/list", "") }()
	<-up.refreshStarted
	server.Enabled = false
	err = model.UpdateMCPServer(server, server.ManagementRevision())
	close(up.refreshContinue)
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, (<-done).Code)
	assert.Zero(t, up.Calls.Load())
	server.Enabled = true
	require.NoError(t, model.UpdateMCPServer(server, server.ManagementRevision()))
	require.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
	assert.EqualValues(t, 2, up.Refreshes.Load())
	assert.EqualValues(t, 1, up.Exchanges.Load())
}

func TestMCPRefreshRechecksAPIKeyAndUserBeforeForwarding(t *testing.T) {
	for _, revoked := range []string{"key", "user"} {
		t.Run(revoked, func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			up.Expires.Store(1)
			up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
			server := addServer(t, up.URL+"/mcp", "oauth")
			complete(t, server, start(t, server, proof, up), up)
			engine, key := gateway(t, user.Id)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- invoke(engine, server.ID, key, "tools/list", "") }()
			<-up.refreshStarted
			var err error
			if revoked == "key" {
				err = model.DB.Model(&model.Token{}).Where("user_id = ?", user.Id).Update("status", common.TokenStatusDisabled).Error
			} else {
				err = model.DB.Model(user).Update("status", common.UserStatusDisabled).Error
			}
			close(up.refreshContinue)
			response := <-done
			require.NoError(t, err)
			assert.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, response.Code)
			assert.Zero(t, up.Calls.Load(), "revocation during refresh must prevent forwarding")
		})
	}
}

func TestMCPRefreshAndConfigurationValidation(t *testing.T) {
	user, proof := fixture(t)
	up := mockUpstream(t)
	up.Expires.Store(1)
	server := addServer(t, up.URL+"/mcp", "oauth")
	flow := start(t, server, proof, up)
	complete(t, server, flow, up)
	up.Expires.Store(3600)
	engine, key := gateway(t, user.Id)
	assert.Equal(t, 200, invoke(engine, server.ID, key, "tools/list", "").Code)
	assert.Equal(t, 200, invoke(engine, server.ID, key, "tools/list", "").Code)
	assert.EqualValues(t, 1, up.Refreshes.Load())
	for _, data := range []string{`{"mcpServers":{"local":{"command":"npx","url":"https://example.com"}}}`, `{"mcpServers":{}}`, `{"mcpServers":{"bad":{"url":"file:///secret"}}}`} {
		_, err := mcp.ImportServers([]byte(data))
		require.Error(t, err)
	}
	headers := map[string]string{"Host": "evil.example"}
	_, err := mcp.NormalizeServer(mcp.ServerInput{Name: "bad", URL: up.URL, Headers: &headers}, nil)
	require.Error(t, err)
	rows, err := mcp.ImportServers([]byte(`{"mcpServers":{"服务A":{"type":"streamable-http","url":"https://example.com/mcp"},"服务B":{"url":"https://example.com/mcp2","headers":{"Authorization":"Bearer secret"}}}}`))
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.NoError(t, mcp.CreateServers(rows))
	for _, row := range rows {
		assert.NotContains(t, row.HeadersCipher, "Bearer secret")
	}
	assert.False(t, mcp.AllowedOrigin("https://attacker.example"))
}

func TestMCPSchemaIdempotenceAndUniqueConnections(t *testing.T) {
	user, _ := fixture(t)
	versionQuery := "SELECT version()"
	if common.MainDatabaseType() == common.DatabaseTypeSQLite {
		versionQuery = "SELECT sqlite_version()"
	}
	var version string
	require.NoError(t, model.DB.Raw(versionQuery).Scan(&version).Error)
	t.Logf("Database %s: %s", common.MainDatabaseType(), version)
	server := addServer(t, "https://example.com/mcp", "none")
	row := addConnection(t, user.Id, server)
	require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}))
	for range 2 {
		require.NoError(t, model.DB.AutoMigrate(&model.MCPServer{}, &model.MCPUserConnection{}))
	}
	loaded, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	assert.True(t, loaded.Enabled)
	duplicate := *row
	duplicate.ID = uuid.NewString()
	require.Error(t, model.DB.Create(&duplicate).Error)
	server.Revision = uuid.NewString()
	require.ErrorIs(t, model.UpdateMCPServer(server, "stale"), model.ErrMCPConflict)
	stored, err := model.GetMCPServer(server.ID)
	require.NoError(t, err)
	require.NoError(t, model.DeleteMCPServer(stored.ID, stored.Revision))
	_, err = model.GetMCPConnection(user.Id, server.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestMCPRouteGatesAndProofBinding(t *testing.T) {
	_, _ = fixture(t)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	router.SetMCPRouter(engine)
	for _, path := range []string{"/api/mcp/servers", "/api/mcp/marketplace"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		assert.NotEqual(t, 200, response.Code)
	}
	t.Setenv("MCP_ENABLED", "false")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/mcp/service", strings.NewReader("{}")))
	assert.Equal(t, 404, response.Code)
	for _, scope := range []string{service.VerificationScopeMCPManage, service.VerificationScopeMCPConnect} {
		binding, err := service.BindVerificationOperation(service.VerificationOperation{Scope: scope, Context: []byte(`{"target":"POST /api/mcp/servers","digest":"` + strings.Repeat("a", 64) + `"}`)})
		require.NoError(t, err)
		changed, err := service.BindVerificationOperation(service.VerificationOperation{Scope: scope, Context: []byte(`{"target":"DELETE /api/mcp/servers/other","digest":"` + strings.Repeat("a", 64) + `"}`)})
		require.NoError(t, err)
		assert.NotEqual(t, binding.ContextHash, changed.ContextHash)
	}
}

func TestMCPBlocksPrivateDiscoveryAndCredentialRedirects(t *testing.T) {
	_, proof := fixture(t)
	var leaked atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1); w.WriteHeader(200) }))
	defer destination.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, 307) }))
	defer source.Close()
	server := addServer(t, source.URL, "auto")
	_, err := mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
	require.Error(t, err)
	assert.EqualValues(t, 0, leaked.Load())
	t.Setenv("MCP_ALLOWED_PRIVATE_HOSTS", "")
	_, err = mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
	require.Error(t, err)
	assert.EqualValues(t, 0, leaked.Load())
}

func TestMCPModernProtocolAndCredentialRestrictions(t *testing.T) {
	user, proof := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.URL+"/mcp", "oauth")
	complete(t, server, start(t, server, proof, up), up)
	engine, key := gateway(t, user.Id)
	body := `{"jsonrpc":"2.0","id":"discover-1","method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"demo","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`
	for _, tc := range []struct {
		name, method, origin, key string
		status                    int
	}{
		{"modern request", "server/discover", "", key, 200},
		{"mismatched header", "tools/call", "", key, 400},
		{"cross origin", "server/discover", "https://evil.example", key, 403},
		{"invalid key", "server/discover", "", "incorrect", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/mcp/"+server.ID, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+tc.key)
			req.Header.Set("Mcp-Method", tc.method)
			req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			res := httptest.NewRecorder()
			engine.ServeHTTP(res, req)
			assert.Equal(t, tc.status, res.Code, res.Body.String())
			if tc.status == 400 {
				assert.Contains(t, res.Body.String(), `"id":"discover-1"`)
			}
		})
	}
	require.NoError(t, model.DB.Model(&model.Token{}).Where(map[string]any{"key": strings.TrimPrefix(key, "sk-")}).Update("expired_time", time.Now().Unix()-1).Error)
	assert.Equal(t, 401, invoke(engine, server.ID, key, "tools/list", "").Code)
	assert.EqualValues(t, 1, up.Calls.Load())
}

func TestMCPManagementCreateAndDeleteUseAuthorizedSession(t *testing.T) {
	_, ordinary := fixture(t)
	require.NoError(t, model.DB.AutoMigrate(&model.AuditLog{}))
	model.LOG_DB = model.DB
	previous := common.SessionSecret
	common.SessionSecret = "mcp-management-test-secret"
	t.Cleanup(func() { common.SessionSecret = previous })
	ordinaryToken, _, err := service.IssueAccessToken(ordinary.AuthSessionIdentity)
	require.NoError(t, err)
	admin := &model.User{Username: "root", AffCode: "root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, AuthVersion: 1}
	require.NoError(t, model.DB.Create(admin).Error)
	session := &model.UserSession{
		SID: uuid.NewString(), UserID: admin.Id, UserAuthVersion: 1, Version: 1,
		Status: model.UserSessionStatusActive, ExpiresAt: time.Now().Add(time.Hour).Unix(),
		LoginMethod: "password", RefreshHash: strings.Repeat("b", 64),
	}
	require.NoError(t, model.DB.Create(session).Error)
	adminToken, _, err := service.IssueAccessToken(service.AuthIdentity{
		UserID: admin.Id, SessionID: session.SID, UserAuthVersion: 1, SessionVersion: 1,
	})
	require.NoError(t, err)
	engine := gin.New()
	router.SetMCPRouter(engine)
	send := func(method, path, body, token, origin, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Origin", origin)
		req.Header.Set("X-MCP-Request", csrf)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		return response
	}
	const origin = "https://gateway.example"
	const createPath = "/api/mcp/servers"
	const body = `{"name":"Tools","url":"https://example.com/mcp","headers":{"Authorization":"Bearer private-upstream-key"}}`

	assert.Equal(t, http.StatusUnauthorized, send(http.MethodPost, createPath, body, "", origin, "1").Code)
	assert.Equal(t, http.StatusForbidden, send(http.MethodPost, createPath, body, ordinaryToken, origin, "1").Code)
	assert.Equal(t, http.StatusForbidden, send(http.MethodPost, createPath, body, adminToken, "https://elsewhere.example", "1").Code)
	assert.Equal(t, http.StatusForbidden, send(http.MethodPost, createPath, body, adminToken, origin, "").Code)
	assert.Equal(t, http.StatusForbidden, send(http.MethodPost, "/api/mcp/personal", body, ordinaryToken, origin, "").Code)

	response := send(http.MethodPost, createPath, body, adminToken, origin, "1")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	importBody := `{"mcpServers":{"Imported":{"url":"https://example.com/imported"}}}`
	response = send(http.MethodPost, createPath+"/import", importBody, adminToken, origin, "1")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	var stored model.MCPServer
	require.NoError(t, model.DB.Where("name = ?", "Tools").First(&stored).Error)
	assert.Zero(t, stored.OwnerUserID)
	path := createPath + "/" + stored.ID
	detail := send(http.MethodGet, path, "", adminToken, origin, "")
	require.Equal(t, http.StatusOK, detail.Code)
	assert.Contains(t, detail.Body.String(), "Bearer private-upstream-key")
	assert.Contains(t, detail.Header().Get("Cache-Control"), "no-store")
	assert.Equal(t, http.StatusForbidden, send(http.MethodGet, path, "", ordinaryToken, origin, "").Code)
	listing := send(http.MethodGet, createPath, "", adminToken, origin, "")
	require.Equal(t, http.StatusOK, listing.Code)
	assert.NotContains(t, listing.Body.String(), "private-upstream-key")
	deleteBody := fmt.Sprintf(`{"revision":%q}`, stored.Revision)
	assert.Equal(t, http.StatusForbidden, send(http.MethodDelete, path, deleteBody, ordinaryToken, origin, "1").Code)
	assert.Equal(t, http.StatusForbidden, send(http.MethodPut, path, body, adminToken, origin, "1").Code)
	assert.Equal(t, http.StatusConflict, send(http.MethodDelete, path, `{"revision":"stale"}`, adminToken, origin, "1").Code)
	response = send(http.MethodDelete, path, deleteBody, adminToken, origin, "1")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	_, err = model.GetMCPServer(stored.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)

	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ? AND success = ?", "mcp.server.manage", true).Find(&audits).Error)
	require.Len(t, audits, 3)
	for _, audit := range audits {
		assert.Equal(t, admin.Id, audit.UserId)
		encoded, err := common.Marshal(audit)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), "private-upstream-key")
		assert.NotContains(t, string(encoded), adminToken)
	}
	revoked, err := model.RevokeUserSession(admin.Id, session.SID, "test")
	require.NoError(t, err)
	require.True(t, revoked)
	assert.Equal(t, http.StatusUnauthorized, send(http.MethodPost, createPath, body, adminToken, origin, "1").Code)
}

func TestMCPManagementEditProofRejectsChangedBodyAndReplay(t *testing.T) {
	user, authorization := fixture(t)
	require.NoError(t, model.DB.AutoMigrate(&model.TwoFA{}, &model.PasskeyCredential{}, &model.UserOAuthBinding{}))
	var logDialect gorm.Dialector = sqlite.Open(":memory:")
	switch common.MainDatabaseType() {
	case common.DatabaseTypeMySQL:
		dsn := os.Getenv("MCP_TEST_LOG_DSN")
		require.Contains(t, dsn, "mcp_test")
		logDialect = mysql.Open(dsn)
	case common.DatabaseTypePostgreSQL:
		dsn := os.Getenv("MCP_TEST_LOG_DSN")
		require.Contains(t, dsn, "mcp_test")
		logDialect = postgres.Open(dsn)
	}
	logs, err := gorm.Open(logDialect, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	logSQL, err := logs.DB()
	require.NoError(t, err)
	logSQL.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = logSQL.Close() })
	require.NoError(t, logs.Migrator().DropTable(&model.AuditLog{}))
	require.NoError(t, logs.AutoMigrate(&model.AuditLog{}))
	model.LOG_DB = logs
	require.NoError(t, model.DB.Model(user).Updates(map[string]any{"role": common.RoleAdminUser, "password": "test-password-hash"}).Error)
	server := addServer(t, "https://example.com/mcp", "none")
	path := "/api/mcp/servers/" + server.ID
	body := fmt.Sprintf(`{"name":"Credit","url":"https://example.com/mcp","auth_mode":"headers","headers":{"Authorization":"Bearer private-upstream-key"},"enabled":true,"revision":%q}`, server.Revision)
	digest := sha256.Sum256([]byte(body))
	contextBytes, err := common.Marshal(map[string]string{"target": "PUT " + path, "digest": fmt.Sprintf("%x", digest)})
	require.NoError(t, err)
	binding, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeMCPManage, Context: contextBytes})
	require.NoError(t, err)
	identity := service.AuthIdentity{UserID: user.Id, SessionID: authorization.SessionID, UserAuthVersion: 1, SessionVersion: 1}
	proof, _, err := service.IssueSecurityProof(identity, service.VerificationMethodPassword, binding)
	require.NoError(t, err)
	for _, tc := range []struct {
		body    string
		success bool
	}{{body + " ", false}, {body, true}, {body, false}} {
		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Request = httptest.NewRequest(http.MethodPut, path, strings.NewReader(tc.body))
		c.Params = gin.Params{{Key: "id", Value: server.ID}}
		c.Request.Header.Set("X-Security-Proof", proof)
		c.Set("id", user.Id)
		c.Set("role", common.RoleAdminUser)
		c.Set("session_id", identity.SessionID)
		c.Set("auth_version", int64(1))
		c.Set("session_version", int64(1))
		controller.MCPWriteServer(c)
		var result struct {
			Success bool `json:"success"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		assert.Equal(t, tc.success, result.Success, response.Body.String())
	}
	updated, err := model.GetMCPServer(server.ID)
	require.NoError(t, err)
	assert.Equal(t, "Credit", updated.Name)
	var audit model.AuditLog
	require.NoError(t, logs.Where("action = ?", "mcp.server.manage").First(&audit).Error)
	assert.True(t, audit.Success)
	assert.Equal(t, user.Id, audit.UserId)
	encoded, err := common.Marshal(audit)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "private-upstream-key")
	assert.NotContains(t, string(encoded), proof)
}

func TestMCPRefreshRejectionRevokesGrantButTransientFailureAllowsRetry(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   int
	}{
		{400, "invalid_grant", 403},
		{400, "invalid_request", 502},
		{400, "invalid_scope", 502},
		{401, "", 502},
		{403, "access_denied", 502},
		{429, "invalid_grant", 503},
		{503, "invalid_grant", 503},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.status, tc.code), func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			up.Expires.Store(1)
			server := addServer(t, up.URL+"/mcp", "oauth")
			complete(t, server, start(t, server, proof, up), up)
			engine, key := gateway(t, user.Id)
			up.TokenError = tc.code
			up.TokenFailure.Store(int32(tc.status))
			response := invoke(engine, server.ID, key, "tools/call", "")
			assert.Equal(t, tc.want, response.Code)
			if tc.want == 502 {
				assert.Contains(t, response.Body.String(), "MCP_UPSTREAM_FORBIDDEN")
			}
			if tc.status == 429 {
				assert.Equal(t, "23", response.Header().Get("Retry-After"))
			}
			assert.EqualValues(t, 0, up.Calls.Load())
			row, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			assert.Empty(t, row.RefreshClaim)
			if tc.want == 403 {
				assert.Contains(t, response.Body.String(), "MCP_AUTHORIZATION_REQUIRED")
				assert.False(t, row.Enabled)
				assert.Empty(t, row.GrantCipher)
				view, err := mcp.ConnectionStatus(user.Id, server)
				require.NoError(t, err)
				assert.Equal(t, "reauthorize", view.AuthorizationStatus)
			} else {
				assert.True(t, row.Enabled)
				assert.NotEmpty(t, row.GrantCipher)
				up.TokenFailure.Store(0)
				up.Expires.Store(3600)
				assert.Equal(t, 200, invoke(engine, server.ID, key, "tools/list", "").Code)
				assert.EqualValues(t, 1, up.Calls.Load())
			}
		})
	}
}

func TestMCPUnicodeResourceDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, path, resource string
		success              bool
	}{
		{"encoded Chinese path", "/mcp/%E8%B5%84%E6%9C%AC%E5%B8%82%E5%9C%BA%E4%BA%89%E8%AE%AE", "/mcp/资本市场争议", true},
		{"different resource", "/mcp", "/different", false},
		{"encoded slash is distinct", "/mcp/a%2Fb", "/mcp/a/b", false},
		{"different query", "/mcp?tenant=one", "/mcp?tenant=two", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, identity := fixture(t)
			up := mockUpstream(t)
			up.Resource = up.URL + tc.resource
			server := addServer(t, up.URL+tc.path, "auto")
			flow, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			if !tc.success {
				require.Error(t, err)
				assert.Zero(t, up.Registration.Load())
				return
			}
			require.NoError(t, err)
			target, err := url.Parse(flow.URL)
			require.NoError(t, err)
			assert.Equal(t, up.Resource, target.Query().Get("resource"))
			assert.Equal(t, "S256", target.Query().Get("code_challenge_method"))
		})
	}
}

func TestMCPPauseResumeAndDeleteAuthorization(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.URL+"/mcp", "auto")
	flow := start(t, server, identity, up)
	complete(t, server, flow, up)
	before, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	engine, key := gateway(t, user.Id)
	require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
	paused, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	assert.False(t, paused.Enabled)
	assert.Equal(t, before.GrantCipher, paused.GrantCipher)
	assert.NotEqual(t, before.Revision, paused.Revision)
	assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/list", "").Code)
	page, err := mcp.ListServers(user.Id, "marketplace", 1, "")
	require.NoError(t, err)
	assert.Equal(t, "paused", page.Items[0].Status)
	assert.True(t, page.Items[0].HasConnection)
	resumed, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	assert.Empty(t, resumed.URL)
	assert.EqualValues(t, 1, up.Exchanges.Load())
	assert.EqualValues(t, 1, up.Registration.Load())
	assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
	require.NoError(t, model.DisconnectMCPConnection(user.Id, server.ID))
	deleted, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	assert.Empty(t, deleted.GrantCipher)
	assert.False(t, deleted.Enabled)
	flow = start(t, server, identity, up)
	require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
	_, err = mcp.CompleteConnection(context.Background(), server.ID, flow.State, flow.Cookie, "code", up.URL, "")
	require.Error(t, err)
	assert.EqualValues(t, 1, up.Exchanges.Load())
}

func TestMCPResumeSkipsClientManagement(t *testing.T) {
	for _, tc := range []struct {
		name             string
		expires          int64
		refreshFailure   int32
		omitRefreshToken bool
		wantRefreshes    int32
	}{
		{name: "valid grant", expires: 3600},
		{name: "expiring grant without a refresh token", expires: 30, omitRefreshToken: true},
		{name: "expiring grant refreshes", expires: 1, wantRefreshes: 1},
		{name: "rejected refresh requires authorization", expires: 1, refreshFailure: 400, wantRefreshes: 1},
		{name: "temporary refresh failure preserves grant", expires: 1, refreshFailure: 503, wantRefreshes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.OmitRefreshToken = tc.omitRefreshToken
			up.Expires.Store(tc.expires)
			server := addServer(t, up.URL+"/mcp", "auto")
			complete(t, server, start(t, server, identity, up), up)
			require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
			before, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			up.ManagementStatus, up.ManagementError = 401, "invalid_token"
			if tc.refreshFailure == 400 {
				up.TokenError = "invalid_grant"
			}
			up.TokenFailure.Store(tc.refreshFailure)
			up.Expires.Store(3600)
			resumed, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			require.Empty(t, resumed.URL)
			page, err := mcp.ListServers(user.Id, "mine", 1, "")
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			assert.Equal(t, "connected", page.Items[0].Status)
			assert.Equal(t, "authorized", page.Items[0].AuthorizationStatus)
			assert.Zero(t, up.Refreshes.Load(), "resuming and listing must not refresh")
			assert.Zero(t, up.ClientReads.Load())
			assert.EqualValues(t, 1, up.Registration.Load())
			var checkErr error
			if tc.refreshFailure == 0 {
				engine, key := gateway(t, user.Id)
				response := invoke(engine, server.ID, key, "tools/list", "")
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			} else {
				checkErr = mcp.CheckConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			}
			after, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			if tc.refreshFailure == 0 {
				require.NoError(t, checkErr)
				assert.True(t, after.Enabled)
				assert.EqualValues(t, 1, up.Calls.Load())
			} else {
				require.Error(t, checkErr)
				assert.Zero(t, up.Calls.Load())
			}
			assert.Equal(t, tc.wantRefreshes, up.Refreshes.Load())
			if tc.wantRefreshes == 0 {
				assert.Equal(t, before.GrantCipher, after.GrantCipher)
			}
			if tc.refreshFailure == 400 {
				assert.False(t, after.Enabled)
				assert.Empty(t, after.GrantCipher)
				up.ManagementStatus = 0
				flow, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
				require.NoError(t, err)
				assert.NotEmpty(t, flow.URL)
				assert.Zero(t, up.ClientReads.Load())
			} else if tc.refreshFailure != 0 {
				assert.Equal(t, before.GrantCipher, after.GrantCipher)
			}
		})
	}
}

func TestMCPConnectionUsesSessionWithoutPasswordProof(t *testing.T) {
	user, identity := fixture(t)
	require.NoError(t, model.DB.AutoMigrate(&model.AuditLog{}))
	model.LOG_DB = model.DB
	server := addServer(t, "https://example.com/mcp", "none")
	for _, tc := range []struct {
		name, method, body string
		live               bool
		status             int
	}{
		{"connect", "POST", "{}", true, 200},
		{"pause", "PUT", `{"enabled":false}`, true, 200},
		{"resume previously approved public server", "PUT", `{"enabled":true}`, true, 200},
		{"delete authorization", "DELETE", "{}", true, 200},
		{"no approval after deletion", "PUT", `{"enabled":true}`, true, 409},
		{"missing session", "POST", "{}", false, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(response)
			c.Request = httptest.NewRequest(tc.method, "/api/mcp/connections/"+server.ID, strings.NewReader(tc.body))
			c.Params = gin.Params{{Key: "id", Value: server.ID}}
			c.Set("id", user.Id)
			if tc.live {
				c.Set("session_id", identity.SessionID)
				c.Set("auth_version", int64(1))
				c.Set("session_version", int64(1))
			}
			controller.MCPConnect(c)
			assert.Equal(t, tc.status, response.Code, response.Body.String())
		})
	}
	require.NoError(t, model.DB.Model(&model.UserSession{}).Where("sid = ?", identity.SessionID).Update("status", model.UserSessionStatusRevoked).Error)
	_, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
	require.Error(t, err)
}

func TestMCPConnectionRouteRequiresSessionAndCSRF(t *testing.T) {
	_, identity := fixture(t)
	require.NoError(t, model.DB.AutoMigrate(&model.AuditLog{}))
	model.LOG_DB = model.DB
	previous := common.SessionSecret
	common.SessionSecret = "mcp-test-session-secret"
	t.Cleanup(func() { common.SessionSecret = previous })
	token, _, err := service.IssueAccessToken(identity.AuthSessionIdentity)
	require.NoError(t, err)
	server := addServer(t, "https://example.com/mcp", "none")
	engine := gin.New()
	router.SetMCPRouter(engine)
	for _, tc := range []struct {
		name, origin, fetch, header, token string
		status                             int
	}{
		{"same origin session", "https://gateway.example", "same-origin", "1", token, 200},
		{"missing custom header", "https://gateway.example", "same-origin", "", token, 403},
		{"cross origin", "https://evil.example", "cross-site", "1", token, 403},
		{"missing session", "https://gateway.example", "same-origin", "1", "", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/mcp/connections/"+server.ID, strings.NewReader("{}"))
			r.Header.Set("Authorization", "Bearer "+tc.token)
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Sec-Fetch-Site", tc.fetch)
			r.Header.Set("X-MCP-Request", tc.header)
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, r)
			assert.Equal(t, tc.status, w.Code, w.Body.String())
		})
	}
}

func TestMCPGatewayCORS(t *testing.T) {
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previousRedis })
	require.NoError(t, i18n.Init())
	t.Setenv("MCP_ENABLED", "true")
	t.Setenv("MCP_PUBLIC_BASE_URL", "https://gateway.example")
	t.Setenv("MCP_ALLOWED_ORIGINS", "https://knownyet.com")
	engine := gin.New()
	router.SetMCPRouter(engine)
	for _, tc := range []struct {
		name, method, origin string
		status               int
		allowed              bool
	}{
		{"allowed preflight", http.MethodOptions, "https://knownyet.com", http.StatusNoContent, true},
		{"public origin preflight", http.MethodOptions, "https://gateway.example", http.StatusNoContent, true},
		{"allowed origin still needs API key", http.MethodPost, "https://knownyet.com", http.StatusUnauthorized, true},
		{"unlisted origin preflight", http.MethodOptions, "https://evil.example", http.StatusForbidden, false},
		{"suffix is not allowed", http.MethodOptions, "https://knownyet.com.evil.example", http.StatusForbidden, false},
		{"subdomain is not implicitly allowed", http.MethodOptions, "https://www.knownyet.com", http.StatusForbidden, false},
		{"unlisted origin request", http.MethodPost, "https://evil.example", http.StatusForbidden, false},
		{"server request without Origin still needs API key", http.MethodPost, "", http.StatusUnauthorized, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, "/mcp/ab12cd34", nil)
			request.Header.Set("Origin", tc.origin)
			if tc.method == http.MethodOptions {
				request.Header.Set("Access-Control-Request-Method", "POST")
				request.Header.Set("Access-Control-Request-Headers", "authorization,content-type,mcp-session-id,mcp-protocol-version,mcp-param-region")
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			assert.Equal(t, tc.status, response.Code)
			assert.Empty(t, response.Header().Get("Access-Control-Allow-Credentials"))
			if !tc.allowed {
				assert.Empty(t, response.Header().Get("Access-Control-Allow-Origin"))
				return
			}
			assert.Equal(t, tc.origin, response.Header().Get("Access-Control-Allow-Origin"))
			assert.Contains(t, response.Header().Values("Vary"), "Origin")
			if tc.method == http.MethodOptions {
				assert.Contains(t, response.Header().Get("Access-Control-Allow-Methods"), "POST")
				assert.Contains(t, response.Header().Get("Access-Control-Allow-Methods"), "DELETE")
				assert.Contains(t, response.Header().Get("Access-Control-Allow-Headers"), "Authorization")
				assert.Contains(t, response.Header().Get("Access-Control-Allow-Headers"), "*")
			} else {
				assert.Contains(t, response.Header().Get("Access-Control-Expose-Headers"), "Mcp-Session-Id")
				assert.Contains(t, response.Header().Get("Access-Control-Expose-Headers"), "Www-Authenticate")
			}
		})
	}
	t.Setenv("MCP_ENABLED", "false")
	request := httptest.NewRequest(http.MethodOptions, "/mcp/ab12cd34", nil)
	request.Header.Set("Origin", "https://knownyet.com")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusNotFound, response.Code)
	assert.Empty(t, response.Header().Get("Access-Control-Allow-Origin"))
}

func TestMCPGatewayCORSExposesProxiedSessionAndPreservesRevocation(t *testing.T) {
	user, identity := fixture(t)
	t.Setenv("MCP_ALLOWED_ORIGINS", "https://knownyet.com")
	up := mockUpstream(t)
	server := addServer(t, up.URL+"/mcp", "oauth")
	flow := start(t, server, identity, up)
	complete(t, server, flow, up)
	_, key := gateway(t, user.Id)
	engine := gin.New()
	router.SetMCPRouter(engine)
	request := httptest.NewRequest(http.MethodPost, "/mcp/"+server.ID,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Origin", "https://knownyet.com")
	request.Header.Set("Mcp-Method", "initialize")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.Equal(t, "https://knownyet.com", response.Header().Get("Access-Control-Allow-Origin"))
	assert.Contains(t, response.Header().Get("Access-Control-Expose-Headers"), "Mcp-Session-Id")
	assert.NotEmpty(t, response.Header().Get("Mcp-Session-Id"))
	assert.Empty(t, response.Header().Get("Set-Cookie"))

	require.NoError(t, model.DisconnectMCPConnection(user.Id, server.ID))
	request = httptest.NewRequest(http.MethodPost, "/mcp/"+server.ID, nil)
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Origin", "https://knownyet.com")
	response = httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.Equal(t, "https://knownyet.com", response.Header().Get("Access-Control-Allow-Origin"))
	assert.EqualValues(t, 1, up.Calls.Load())
}

func TestMCPLiveDiscovery(t *testing.T) {
	target := os.Getenv("MCP_TEST_LIVE_URL")
	if target == "" {
		t.Skip("MCP_TEST_LIVE_URL is not configured")
	}
	_, identity := fixture(t)
	t.Setenv("MCP_PUBLIC_BASE_URL", "https://api-test2.knowyet.com")
	server := addServer(t, target, "auto")
	result, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	require.NotEmpty(t, result.URL)
	targetURL, err := url.Parse(result.URL)
	require.NoError(t, err)
	assert.Equal(t, "https", targetURL.Scheme)
	assert.Equal(t, "S256", targetURL.Query().Get("code_challenge_method"))
}

// Seed historical encrypted records through the real persistence format.
func sealMCPFixture(t *testing.T, purpose string, value any) string {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(os.Getenv("MCP_ENCRYPTION_KEY"))
	require.NoError(t, err)
	block, err := aes.NewCipher(key)
	require.NoError(t, err)
	box, err := cipher.NewGCMWithRandomNonce(block)
	require.NoError(t, err)
	data, err := common.Marshal(value)
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(box.Seal(nil, nil, data, []byte(purpose)))
}

func storeOAuthClient(t *testing.T, server *model.MCPServer, client mcp.OAuthClient) {
	t.Helper()
	encrypted := sealMCPFixture(t, "client:"+server.ID, client)
	require.NoError(t, model.DB.Model(server).Update("client_cipher", encrypted).Error)
}

func TestMCPRejectedClientRegistrationRecovery(t *testing.T) {
	for _, phase := range []string{"code exchange", "refresh"} {
		for _, status := range []int{400, 401} {
			t.Run(fmt.Sprintf("%s/%d", phase, status), func(t *testing.T) {
				user, identity := fixture(t)
				up := mockUpstream(t)
				up.Expires.Store(1)
				server := addServer(t, up.URL+"/mcp", "auto")
				flow := start(t, server, identity, up)
				before, err := model.GetMCPServer(server.ID)
				require.NoError(t, err)
				other := addConnection(t, user.Id+100, server)
				require.NoError(t, model.UpdateMCPConnection(other, map[string]any{"enabled": true, "grant_cipher": "opaque old grant"}))
				if phase == "code exchange" {
					up.ExchangeFailure, up.ExchangeError = status, "invalid_client"
					_, err = mcp.CompleteConnection(context.Background(), server.ID, flow.State, flow.Cookie, "code", up.URL, "")
					require.Error(t, err)
					up.ExchangeFailure = 0
				} else {
					complete(t, server, flow, up)
					up.TokenFailure.Store(int32(status))
					up.TokenError = "invalid_client"
					engine, key := gateway(t, user.Id)
					assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/list", "").Code)
					up.TokenFailure.Store(0)
				}
				rejected, err := model.GetMCPServer(server.ID)
				require.NoError(t, err)
				assert.Empty(t, rejected.ClientCipher)
				assert.NotEqual(t, before.Revision, rejected.Revision)
				otherAfter, err := model.GetMCPConnection(other.UserID, server.ID)
				require.NoError(t, err)
				assert.False(t, otherAfter.Enabled)
				assert.Empty(t, otherAfter.GrantCipher)
				require.ErrorIs(t, model.UpdateMCPConnection(other, map[string]any{"enabled": true}), model.ErrMCPConflict)
				replacement := start(t, server, identity, up)
				parsed, err := url.Parse(replacement.URL)
				require.NoError(t, err)
				assert.Equal(t, "gateway-client-2", parsed.Query().Get("client_id"))
				assert.EqualValues(t, 2, up.Registration.Load())
				assert.Zero(t, up.ClientReads.Load())
				_, err = mcp.CompleteConnection(context.Background(), server.ID, flow.State, flow.Cookie, "code", up.URL, "")
				require.Error(t, err)
				complete(t, server, replacement, up)
			})
		}
	}
}

func TestMCPReauthorizationSkipsClientManagement(t *testing.T) {
	for _, tc := range []struct {
		name              string
		status            int
		code, description string
	}{
		{"Casdoor error envelope", 200, "", "Access token does not exist"},
		{"invalid management token", 401, "invalid_token", "invalid registration access token"},
		{"ambiguous unauthorized", 401, "invalid_token", ""},
		{"forbidden", 403, "access_denied", ""},
		{"unrecognized not found", 404, "", ""},
		{"upstream unavailable", 503, "server_error", ""},
		{"redirect", 302, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, identity := fixture(t)
			up := mockUpstream(t)
			server := addServer(t, up.URL+"/mcp", "auto")
			original := start(t, server, identity, up)
			before, err := model.GetMCPServer(server.ID)
			require.NoError(t, err)
			up.ManagementStatus, up.ManagementError, up.ManagementDescription = tc.status, tc.code, tc.description
			var redirected atomic.Int32
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1); w.WriteHeader(200) }))
			t.Cleanup(sink.Close)
			up.ManagementURI = sink.URL
			next := start(t, server, identity, up)
			require.NotEmpty(t, next.URL)
			assert.Zero(t, up.ClientReads.Load())
			assert.Zero(t, redirected.Load())
			after, err := model.GetMCPServer(server.ID)
			require.NoError(t, err)
			assert.Equal(t, before.ClientCipher, after.ClientCipher)
			assert.Equal(t, before.Revision, after.Revision)
			assert.EqualValues(t, 1, up.Registration.Load())
			_, err = mcp.CompleteConnection(context.Background(), server.ID, original.State, original.Cookie, "code", up.URL, "")
			require.Error(t, err)
			complete(t, server, next, up)
		})
	}
}

func TestMCPSavedClientReuseAndPendingFlowInvalidation(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprint(legacy), func(t *testing.T) {
			_, identity := fixture(t)
			up := mockUpstream(t)
			server := addServer(t, up.URL+"/mcp", "auto")
			original := start(t, server, identity, up)
			if legacy {
				storeOAuthClient(t, server, mcp.OAuthClient{ID: "gateway-client-1", Secret: "client-secret", Issuer: up.URL, Method: "client_secret_post", Registered: true})
			} else {
				up.ManagementStatus, up.ManagementError, up.ManagementDescription = 401, "invalid_token", "client not found"
			}
			next := start(t, server, identity, up)
			_, err := mcp.CompleteConnection(context.Background(), server.ID, original.State, original.Cookie, "authorization-code", up.URL, "")
			require.Error(t, err)
			assert.Zero(t, up.Exchanges.Load())
			complete(t, server, next, up)
			_, err = mcp.CompleteConnection(context.Background(), server.ID, next.State, next.Cookie, "authorization-code", up.URL, "")
			require.Error(t, err)
			up.ManagementStatus = 0
			_, err = mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			assert.EqualValues(t, 1, up.Registration.Load())
		})
	}
}

func TestMCPClientRegistrationCompatibilityAndValidation(t *testing.T) {
	for _, kind := range []string{"unsupported management", "manual client", "cross origin management", "mismatched client"} {
		t.Run(kind, func(t *testing.T) {
			_, identity := fixture(t)
			up := mockUpstream(t)
			server := addServer(t, up.URL+"/mcp", "auto")
			if kind == "unsupported management" {
				up.OmitManagement = true
			}
			if kind == "manual client" {
				storeOAuthClient(t, server, mcp.OAuthClient{ID: "manual", Secret: "manual-secret", Issuer: up.URL, Method: "client_secret_post"})
			}
			if kind == "cross origin management" {
				up.ManagementURI = "https://example.com/registration"
			}
			first, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			if kind == "cross origin management" {
				require.Error(t, err)
				stored, err := model.GetMCPServer(server.ID)
				require.NoError(t, err)
				assert.Empty(t, stored.ClientCipher)
				return
			}
			require.NoError(t, err)
			require.NotEmpty(t, first.URL)
			before, err := model.GetMCPServer(server.ID)
			require.NoError(t, err)
			if kind == "mismatched client" {
				up.ManagementClientID = "unrelated-client"
			}
			_, err = mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			assert.Zero(t, up.ClientReads.Load())
			after, err := model.GetMCPServer(server.ID)
			require.NoError(t, err)
			assert.Equal(t, before.ClientCipher, after.ClientCipher)
			assert.Equal(t, before.Revision, after.Revision)
			if kind == "manual client" {
				assert.Zero(t, up.Registration.Load())
				assert.Zero(t, up.ClientReads.Load())
			}
			if kind == "unsupported management" {
				assert.EqualValues(t, 1, up.Registration.Load())
			}
		})
	}
}

func TestMCPAuthorizationFailuresPreserveClientRegistration(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		code     string
		callback bool
		manual   bool
	}{
		{"expired authorization code", 400, "invalid_grant", false, false},
		{"bare unauthorized", 401, "", false, false},
		{"server failure", 503, "invalid_client", false, false},
		{"redirect", 302, "invalid_client", false, false},
		{"success envelope with error", 200, "invalid_client", false, false},
		{"user denied", 0, "access_denied", true, false},
		{"untrusted callback error", 0, "invalid_client", true, false},
		{"manual client requires repair", 401, "invalid_client", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, identity := fixture(t)
			up := mockUpstream(t)
			server := addServer(t, up.URL+"/mcp", "auto")
			flow := start(t, server, identity, up)
			if tc.manual {
				storeOAuthClient(t, server, mcp.OAuthClient{ID: "gateway-client-1", Secret: "client-secret", Issuer: up.URL, Method: "client_secret_post"})
				flow = start(t, server, identity, up)
			}
			before, err := model.GetMCPServer(server.ID)
			require.NoError(t, err)
			up.ExchangeFailure, up.ExchangeError = tc.status, tc.code
			callbackError := ""
			if tc.callback {
				callbackError = tc.code
			}
			_, err = mcp.CompleteConnection(context.Background(), server.ID, flow.State, flow.Cookie, "code", up.URL, callbackError)
			require.Error(t, err)
			after, err := model.GetMCPServer(server.ID)
			require.NoError(t, err)
			assert.Equal(t, before.ClientCipher, after.ClientCipher)
			assert.Equal(t, before.Revision, after.Revision)
			_, err = mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			assert.EqualValues(t, 1, up.Registration.Load())
			assert.Zero(t, up.ClientReads.Load())
		})
	}
}

func TestMCPConcurrentClientRegistration(t *testing.T) {
	_, identity := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.URL+"/mcp", "auto")
	var workers sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		workers.Go(func() {
			result, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			if err == nil {
				parsed, parseErr := url.Parse(result.URL)
				err = parseErr
				if err == nil && parsed.Query().Get("client_id") != "gateway-client-1" {
					err = fmt.Errorf("unexpected client identity")
				}
			}
			errs <- err
		})
	}
	workers.Wait()
	close(errs)
	successes := 0
	for err := range errs {
		if err == nil {
			successes++
		} else {
			require.True(t, errors.Is(err, model.ErrMCPConflict), "unexpected error: %v", err)
		}
	}
	assert.Positive(t, successes)
	assert.EqualValues(t, 1, up.Registration.Load())
}

func TestMCPRegistrationTransactionSerializesReplicas(t *testing.T) {
	_, _ = fixture(t)
	server := addServer(t, "https://example.com/mcp", "auto")
	// Separate callers bypass the in-process singleflight; the database must
	// serialize the conditional registration even when replicas do not share RAM.
	if os.Getenv("MCP_TEST_DIALECT") != "" {
		db, err := model.DB.DB()
		require.NoError(t, err)
		db.SetMaxOpenConns(4)
	}
	var registrations atomic.Int32
	var workers sync.WaitGroup
	results := make(chan error, 4)
	for range 4 {
		workers.Go(func() {
			_, err := model.WithMCPClientRegistration(context.Background(), server.ID, server.Revision, func(current *model.MCPServer) (string, error) {
				if current.ClientCipher != "" {
					return current.ClientCipher, nil
				}
				registrations.Add(1)
				return "encrypted registration fixture", nil
			})
			results <- err
		})
	}
	workers.Wait()
	close(results)
	for err := range results {
		require.NoError(t, err)
	}
	assert.EqualValues(t, 1, registrations.Load())
	current, err := model.GetMCPServer(server.ID)
	require.NoError(t, err)
	assert.Equal(t, server.Revision, current.Revision, "initial registration preserves pending authorizations")
	require.ErrorIs(t, model.UpdateMCPServer(server, server.ManagementRevision()), model.ErrMCPConflict, "a stale editor must not erase a concurrent client registration")
}

func TestMCPRegistrationAllowsConcurrentEditAndRejectsStaleResult(t *testing.T) {
	fixture(t)
	server := addServer(t, "https://example.com/mcp", "auto")
	// The fixture has one SQL connection. An edit inside the registration
	// callback can only succeed if no transaction is held across the exchange.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := model.WithMCPClientRegistration(ctx, server.ID, server.Revision, func(*model.MCPServer) (string, error) {
		server.Name = "Updated while registering"
		if err := model.UpdateMCPServer(server, server.ManagementRevision()); err != nil {
			return "", err
		}
		return "stale registration", nil
	})
	require.ErrorIs(t, err, model.ErrMCPConflict)
	current, err := model.GetMCPServer(server.ID)
	require.NoError(t, err)
	assert.Empty(t, current.ClientCipher)
	assert.Equal(t, server.Name, current.Name)
	// A rejected result must immediately release its claim for another replica.
	next, err := model.WithMCPClientRegistration(ctx, server.ID, server.Revision, func(*model.MCPServer) (string, error) {
		return "new registration", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "new registration", next.ClientCipher)
}

func TestMCPMembershipSurvivesFailedDiscoveryAndCancelledAuthorization(t *testing.T) {
	user, proof := fixture(t)
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	t.Cleanup(unavailable.Close)
	server := addServer(t, unavailable.URL, "auto")
	_, err := mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
	require.Error(t, err)
	page, err := mcp.ListServers(user.Id, "mine", 1, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.True(t, page.Items[0].HasConnection)
	assert.Equal(t, "unauthorized", page.Items[0].AuthorizationStatus)
	assert.Equal(t, "error", page.Items[0].CheckStatus)
	first, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	_, again, err := model.EnsureMCPConnection(user.Id, server.ID, "")
	require.NoError(t, err)
	assert.Equal(t, first.ID, again.ID)
	assert.Equal(t, first.Revision, again.Revision)
	filtered, err := mcp.ListServers(user.Id, "mine", 1, "no-match")
	require.NoError(t, err)
	assert.Empty(t, filtered.Items)
	assert.EqualValues(t, 1, filtered.MineTotal)
	require.NoError(t, model.RemoveMCPConnection(user.Id, server.ID))

	up := mockUpstream(t)
	oauthServer := addServer(t, up.URL+"/mcp", "oauth")
	flow := start(t, oauthServer, proof, up)
	_, err = mcp.CompleteConnection(context.Background(), oauthServer.ID, flow.State, flow.Cookie, "", up.URL, "access_denied")
	require.Error(t, err)
	page, err = mcp.ListServers(user.Id, "mine", 1, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "unauthorized", page.Items[0].AuthorizationStatus)
	flow = start(t, oauthServer, proof, up)
	require.NoError(t, model.RemoveMCPConnection(user.Id, oauthServer.ID))
	_, err = mcp.CompleteConnection(context.Background(), oauthServer.ID, flow.State, flow.Cookie, "code", up.URL, "")
	require.Error(t, err)
	_, err = model.GetMCPConnection(user.Id, oauthServer.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestMCPDiscoveryPreservesTransientFailures(t *testing.T) {
	for _, tc := range []struct {
		stage         string
		status, calls int
	}{
		{"server/discover", 429, 1},
		{"server/discover", 503, 1},
		{"initialize", 502, 2},
		{"resource", 429, 2},
		{"issuer", 503, 3},
	} {
		t.Run(tc.stage+"/"+strconv.Itoa(tc.status), func(t *testing.T) {
			p := partner(t)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				origin := "http://" + r.Host
				stage := r.Header.Get("Mcp-Method")
				switch r.URL.Path {
				case "/.well-known/oauth-protected-resource/mcp":
					stage = "resource"
				case "/.well-known/oauth-authorization-server":
					stage = "issuer"
				}
				if tc.stage == stage {
					w.Header().Set("Retry-After", "17")
					w.WriteHeader(tc.status)
					return
				}
				if stage == "server/discover" && tc.stage != "initialize" {
					w.Header().Set("WWW-Authenticate", `Bearer scope="read"`)
					w.WriteHeader(401)
					return
				}
				if stage == "resource" {
					writeJSON(t, w, map[string]any{"resource": origin + "/mcp", "authorization_servers": []string{origin}})
					return
				}
				w.WriteHeader(404)
			}))
			t.Cleanup(up.Close)
			server := addServer(t, up.URL+"/mcp", "auto")
			response := p.request("POST", "/api/mcp/connections/"+server.ID, p.session, "{}", tc.status)
			assert.EqualValues(t, tc.calls, calls.Load())
			assert.NotContains(t, response.Body.String(), "Check the authentication mode")
			if tc.status == 429 || tc.status == 503 {
				assert.Equal(t, "17", response.Header().Get("Retry-After"))
			}
		})
	}
}

func TestMCPDiscoveryDeadlineIsNotAnOAuthConfigurationError(t *testing.T) {
	_, identity := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.Resource, "auto")
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	_, err := mcp.StartDashboardConnection(ctx, server.ID, identity.AuthSessionIdentity)
	var failure *mcp.Failure
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, http.StatusGatewayTimeout, failure.Status)
	assert.Equal(t, "MCP upstream request timed out.", failure.Message)
}

type countQueryLogger struct {
	logger.Interface
	counts int
}

func (l *countQueryLogger) Trace(_ context.Context, _ time.Time, query func() (string, int64), _ error) {
	sql, _ := query()
	if strings.HasPrefix(strings.ToLower(sql), "select count(") {
		l.counts++
	}
}

func TestMCPListTotalsReuseOnlyEquivalentCounts(t *testing.T) {
	user, _ := fixture(t)
	for _, entry := range []struct {
		name    string
		owner   int
		enabled bool
	}{
		{"Alpha shared", 0, true},
		{"Beta disabled", 0, false},
		{"Alpha personal", user.Id, true},
		{"Alpha other owner", user.Id + 1, true},
	} {
		server, err := mcp.NormalizeServer(mcp.ServerInput{Name: entry.name, URL: "https://example.com/mcp", Enabled: entry.enabled}, nil)
		require.NoError(t, err)
		server.OwnerUserID = entry.owner
		require.NoError(t, model.DB.Create(server).Error)
		addConnection(t, user.Id, server)
	}
	for _, tc := range []struct {
		scope, search      string
		page, total, items int
		counts             int
	}{
		{"mine", "", 1, 3, 3, 1},
		{"mine", "", 2, 3, 0, 1},
		{"mine", "Alpha", 1, 2, 2, 2},
		{"mine", "missing", 1, 0, 0, 2},
		{"admin", "", 1, 2, 2, 2},
		{"marketplace", "", 1, 1, 1, 2},
	} {
		t.Run(fmt.Sprintf("%s/%s/page%d", tc.scope, tc.search, tc.page), func(t *testing.T) {
			original := model.DB
			log := &countQueryLogger{Interface: logger.Default.LogMode(logger.Silent)}
			model.DB = model.DB.Session(&gorm.Session{Logger: log})
			t.Cleanup(func() { model.DB = original })
			page, err := mcp.ListServers(user.Id, tc.scope, tc.page, tc.search)
			require.NoError(t, err)
			assert.EqualValues(t, 3, page.MineTotal)
			assert.EqualValues(t, tc.total, page.Total)
			assert.Len(t, page.Items, tc.items)
			assert.Equal(t, tc.counts, log.counts)
		})
	}
}

func TestMCPPersonalServersArePrivateIncludingGatewayAndDetails(t *testing.T) {
	user, _ := fixture(t)
	headers := map[string]string{"Authorization": "Bearer private-key"}
	server, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Private", URL: "https://example.com/mcp", Headers: &headers, Enabled: true}, nil)
	require.NoError(t, err)
	server.OwnerUserID = user.Id
	require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
	bob := &model.User{Username: "bob", AffCode: "bob", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Group: "default", AuthVersion: 1}
	require.NoError(t, model.DB.Create(bob).Error)
	for _, scope := range []string{"admin", "marketplace"} {
		page, err := mcp.ListServers(user.Id, scope, 1, "")
		require.NoError(t, err)
		assert.Empty(t, page.Items)
	}
	page, err := mcp.ListServers(bob.Id, "mine", 1, "")
	require.NoError(t, err)
	assert.Empty(t, page.Items)
	own, err := mcp.ListServers(user.Id, "mine", 1, "")
	require.NoError(t, err)
	require.Len(t, own.Items, 1)
	assert.Equal(t, "personal", own.Items[0].Source)
	detail, err := mcp.ServerDetails(server.ID, user.Id)
	require.NoError(t, err)
	assert.Equal(t, server.URL, detail.URL)
	assert.Equal(t, []string{"Authorization"}, detail.HeaderNames)
	encoded, err := common.Marshal(detail)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), "Bearer private-key")
	encoded, err = common.Marshal(own)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "private-key")
	for _, ownerID := range []int{0, bob.Id} {
		_, err := mcp.ServerDetails(server.ID, ownerID)
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	}
	_, _, err = model.EnsureMCPConnection(bob.Id, server.ID, "")
	require.Error(t, err)
	// Even a forged/stale membership must not grant access to another user's server.
	forged := addConnection(t, bob.Id, server)
	require.NoError(t, model.UpdateMCPConnection(forged, map[string]any{"enabled": true}))
	engine, key := gateway(t, bob.Id)
	assert.Equal(t, http.StatusNotFound, invoke(engine, server.ID, key, "tools/list", "").Code)
	require.NoError(t, model.DeleteMCPServer(server.ID, server.Revision))
	_, err = model.GetMCPConnection(user.Id, server.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestMCPPersonalWritesBindProofAndRejectOtherOwners(t *testing.T) {
	user, authorization := fixture(t)
	require.NoError(t, model.DB.AutoMigrate(&model.TwoFA{}, &model.PasskeyCredential{}, &model.UserOAuthBinding{}, &model.AuditLog{}))
	model.LOG_DB = model.DB
	require.NoError(t, model.DB.Model(user).Update("password", "test-password-hash").Error)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("id", user.Id)
		c.Set("role", common.RoleCommonUser)
		c.Set("session_id", authorization.SessionID)
		c.Set("auth_version", int64(1))
		c.Set("session_version", int64(1))
	})
	engine.POST("/api/mcp/personal", controller.MCPWriteServer)
	engine.PUT("/api/mcp/personal/:id", controller.MCPWriteServer)
	engine.DELETE("/api/mcp/personal/:id", controller.MCPWriteServer)
	body := `{"name":"Personal","url":"https://example.com/mcp","headers":{"Authorization":"Bearer my-secret"},"owner_user_id":999}`
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/mcp/personal", strings.NewReader(body)))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var stored model.MCPServer
	require.NoError(t, model.DB.Where("name = ?", "Personal").First(&stored).Error)
	path := "/api/mcp/personal/" + stored.ID
	body = fmt.Sprintf(`{"name":"Personal","url":"https://example.com/mcp","revision":%q}`, stored.Revision)
	digest := sha256.Sum256([]byte(body))
	contextBytes, err := common.Marshal(map[string]string{"target": "PUT " + path, "digest": fmt.Sprintf("%x", digest)})
	require.NoError(t, err)
	binding, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeMCPConnect, Context: contextBytes})
	require.NoError(t, err)
	identity := service.AuthIdentity{UserID: user.Id, SessionID: authorization.SessionID, UserAuthVersion: 1, SessionVersion: 1}
	proof, _, err := service.IssueSecurityProof(identity, service.VerificationMethodPassword, binding)
	require.NoError(t, err)
	for _, tc := range []struct {
		body, proof string
		success     bool
	}{{body, "", false}, {body + " ", proof, false}, {body, proof, true}, {body, proof, false}} {
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(tc.body))
		req.Header.Set("X-Security-Proof", tc.proof)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		var result struct {
			Success bool `json:"success"`
		}
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
		assert.Equal(t, tc.success, result.Success, response.Body.String())
	}
	require.NoError(t, model.DB.Where("name = ?", "Personal").First(&stored).Error)
	assert.Equal(t, user.Id, stored.OwnerUserID)
	assert.NotContains(t, stored.HeadersCipher, "my-secret")
	_, err = model.GetMCPConnection(user.Id, stored.ID)
	require.NoError(t, err)
	require.NoError(t, model.DB.Model(&stored).Update("owner_user_id", user.Id+1).Error)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		body, err := common.Marshal(map[string]any{"revision": stored.Revision, "name": "Stolen", "url": stored.URL})
		require.NoError(t, err)
		path := "/api/mcp/personal/" + stored.ID
		digest := sha256.Sum256(body)
		contextBytes, err := common.Marshal(map[string]string{"target": method + " " + path, "digest": fmt.Sprintf("%x", digest)})
		require.NoError(t, err)
		binding, err := service.BindVerificationOperation(service.VerificationOperation{Scope: service.VerificationScopeMCPConnect, Context: contextBytes})
		require.NoError(t, err)
		proof, _, err := service.IssueSecurityProof(identity, service.VerificationMethodPassword, binding)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, strings.NewReader(string(body)))
		req.Header.Set("X-Security-Proof", proof)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		assert.Equal(t, http.StatusNotFound, response.Code)
	}
	unchanged, err := model.GetMCPServer(stored.ID)
	require.NoError(t, err)
	assert.Equal(t, "Personal", unchanged.Name)
}

func TestMCPCheckNegotiatesJSONAndSSEAndRejectsInvalidResponses(t *testing.T) {
	for _, format := range []string{"json", "sse", "html", "wrong-id"} {
		t.Run(format, func(t *testing.T) {
			user, proof := fixture(t)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Empty(t, r.Header.Get("Cookie"))
				if r.Method == http.MethodGet {
					assert.Empty(t, r.Header.Get("Authorization"), "OAuth metadata discovery must not receive server headers")
					w.WriteHeader(http.StatusNotFound)
					return
				}
				assert.Equal(t, "Bearer header-secret", r.Header.Get("Authorization"))
				if r.Method == http.MethodDelete {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				var request struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
					Params struct {
						Name string `json:"name"`
					} `json:"params"`
				}
				require.NoError(t, common.DecodeJson(r.Body, &request))
				w.Header().Set("Content-Type", "application/json")
				switch request.Method {
				case "server/discover":
					fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Unsupported"}}`)
				case "initialize":
					if format == "html" {
						fmt.Fprint(w, "<html>not MCP</html>")
						return
					}
					id := request.ID
					if format == "wrong-id" {
						id = 2
					}
					body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":"2025-11-25","serverInfo":{"name":"fixture","version":"1"},"capabilities":{"tools":{}}}}`, id)
					w.Header().Set("Mcp-Session-Id", "probe-session")
					if format == "sse" {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\nevent: message\ndata: "+body+"\n\n")
						return
					}
					fmt.Fprint(w, body)
				case "notifications/initialized":
					assert.Equal(t, "probe-session", r.Header.Get("Mcp-Session-Id"))
					w.WriteHeader(http.StatusAccepted)
				case "tools/call":
					assert.Equal(t, "probe-session", r.Header.Get("Mcp-Session-Id"))
					assert.Equal(t, "echo", request.Params.Name)
					fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"tool-result"}]}}`)
				case "tools/list":
					assert.Equal(t, "probe-session", r.Header.Get("Mcp-Session-Id"))
					if r.Header.Get("Mcp-Protocol-Version") != "" {
						assert.NotEqual(t, 1, request.ID, "the session already used 1 for initialize")
					}
					body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, request.ID)
					if format == "sse" {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprintf(w, "data: %s\n\n", body)
						return
					}
					fmt.Fprint(w, body)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(upstream.Close)
			headers := map[string]string{"Authorization": "Bearer header-secret"}
			server, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Probe", URL: upstream.URL, Headers: &headers, Enabled: true}, nil)
			require.NoError(t, err)
			server.OwnerUserID = user.Id
			require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
			_, startErr := mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
			checkErr := mcp.CheckConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
			page, err := mcp.ListServers(user.Id, "mine", 1, "")
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			if format == "json" || format == "sse" {
				require.NoError(t, startErr)
				require.NoError(t, checkErr)
				assert.Equal(t, "ok", page.Items[0].CheckStatus)
				assert.Equal(t, "not_required", page.Items[0].AuthorizationStatus)
				engine, key := gateway(t, user.Id)
				initialized := invoke(engine, server.ID, key, "initialize", "")
				require.Equal(t, http.StatusOK, initialized.Code, initialized.Body.String())
				session := initialized.Header().Get("Mcp-Session-Id")
				require.NotEmpty(t, session)
				assert.NotEqual(t, "probe-session", session)
				assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", session).Code)
				call := httptest.NewRequest(http.MethodPost, "/mcp/"+server.ID, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{}}}`))
				call.Header.Set("Authorization", "Bearer "+key)
				call.Header.Set("Mcp-Session-Id", session)
				call.Header.Set("Content-Type", "application/json")
				call.Header.Set("Accept", "application/json, text/event-stream")
				called := httptest.NewRecorder()
				engine.ServeHTTP(called, call)
				require.Equal(t, http.StatusOK, called.Code, called.Body.String())
				assert.Contains(t, called.Body.String(), "tool-result")
				assert.Equal(t, http.StatusUnauthorized, invoke(engine, server.ID, "invalid", "tools/list", session).Code)
				require.NoError(t, model.DB.Model(&model.Token{}).Where("user_id = ?", user.Id).Update("status", common.TokenStatusDisabled).Error)
				assert.Equal(t, http.StatusUnauthorized, invoke(engine, server.ID, key, "tools/list", session).Code)
			} else {
				require.Error(t, startErr)
				require.Error(t, checkErr)
				assert.Equal(t, "error", page.Items[0].CheckStatus)
			}
		})
	}
}

func TestMCPModernDiscoveryCheck(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		status       int
	}{
		{"metadata", `{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"example","version":"1"}}}`, 200},
		{"protected tools", `{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`, 403},
		{"optional metadata", `{"supportedVersions":["2026-07-28"],"capabilities":{}}`, 200},
		{"unsupported version", `{"supportedVersions":["2025-11-25"],"capabilities":{}}`, 422},
		{"missing versions", `{"serverInfo":{"name":"legacy"},"capabilities":{}}`, 502},
		{"missing capabilities", `{"supportedVersions":["2026-07-28"]}`, 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, identity := fixture(t)
			var lists atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Header.Get("Mcp-Method") {
				case "initialize":
					w.WriteHeader(http.StatusNotFound)
				case "server/discover":
					assert.Equal(t, "2026-07-28", r.Header.Get("Mcp-Protocol-Version"))
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":%s}`, tc.result)
				case "tools/list":
					lists.Add(1)
					assert.Equal(t, "2026-07-28", r.Header.Get("Mcp-Protocol-Version"))
					var request struct {
						ID     int
						Method string
						Params struct {
							Meta map[string]any `json:"_meta"`
						}
					}
					if !assert.NoError(t, common.DecodeJson(r.Body, &request)) {
						return
					}
					assert.Equal(t, "tools/list", request.Method)
					assert.Equal(t, "2026-07-28", request.Params.Meta["io.modelcontextprotocol/protocolVersion"])
					if tc.status == 403 {
						w.Header().Set("WWW-Authenticate", `Bearer scope="tools:read"`)
						w.WriteHeader(401)
						return
					}
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, request.ID)
				default:
					t.Errorf("unexpected probe %s", r.Header.Get("Mcp-Method"))
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(up.Close)
			server := addServer(t, up.URL, "auto")
			row := addConnection(t, user.Id, server)
			require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true, "auth_status": "none"}))
			err := mcp.CheckConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
			view, readErr := mcp.ConnectionStatus(user.Id, server)
			require.NoError(t, readErr)
			if strings.Contains(tc.result, `"tools"`) {
				assert.EqualValues(t, 1, lists.Load())
			} else {
				assert.Zero(t, lists.Load())
			}
			if tc.status == 403 {
				assert.Equal(t, "unauthorized", view.AuthorizationStatus)
			}
			if tc.status == http.StatusOK {
				require.NoError(t, err)
				assert.Equal(t, "ok", view.CheckStatus)
				return
			}
			var failure *mcp.Failure
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, tc.status, failure.Status)
			assert.Equal(t, "error", view.CheckStatus)
		})
	}
}

func TestMCPReconnectDoesNotUndoPauseAfterConfigurationChanged(t *testing.T) {
	user, proof := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.Resource, "oauth")
	complete(t, server, start(t, server, proof, up), up)
	current, err := model.GetMCPServer(server.ID)
	require.NoError(t, err)
	updated, err := mcp.NormalizeServer(mcp.ServerInput{Name: current.Name, URL: current.URL, AuthMode: current.AuthMode, Headers: &map[string]string{"X-Tenant": "changed"}, Enabled: true}, current)
	require.NoError(t, err)
	require.NoError(t, model.UpdateMCPServer(updated, current.ManagementRevision()))
	up.probeStarted, up.probeContinue = make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := mcp.StartDashboardConnection(context.Background(), server.ID, proof.AuthSessionIdentity)
		done <- err
	}()
	<-up.probeStarted
	err = model.PauseMCPConnection(user.Id, server.ID)
	close(up.probeContinue)
	require.NoError(t, err)
	require.ErrorIs(t, <-done, model.ErrMCPConflict)
	row, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	assert.False(t, row.Enabled)
	view, err := mcp.ConnectionStatus(user.Id, updated)
	require.NoError(t, err)
	assert.Equal(t, "reauthorize", view.Status)
	require.Error(t, mcp.ResumeConnection(user.Id, updated))
	require.NoError(t, model.DisconnectMCPConnection(user.Id, server.ID))
	page, err := mcp.ListServers(user.Id, "mine", 1, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.True(t, page.Items[0].HasConnection)
	assert.Equal(t, "disconnected", page.Items[0].Status)
	assert.Equal(t, "unauthorized", page.Items[0].AuthorizationStatus)
	assert.Equal(t, "unknown", page.Items[0].CheckStatus)
}

func TestMCPConnectionErrorsMatchAccessState(t *testing.T) {
	p := partner(t)
	up := mockUpstream(t)
	up.AnonymousHandshake, up.ToolAuthStatus = true, http.StatusForbidden
	for _, tc := range []struct {
		name, mode, auth, code string
		stale, enabled         bool
	}{
		{"subscription only", "none", "", "MCP_AUTHORIZATION_REQUIRED", false, false},
		{"pending OAuth", "oauth", "oauth", "MCP_AUTHORIZATION_REQUIRED", false, false},
		{"missing OAuth grant", "oauth", "oauth", "MCP_AUTHORIZATION_REQUIRED", false, true},
		{"revoked", "auto", "reauthorize", "MCP_AUTHORIZATION_REQUIRED", false, false},
		{"configuration changed", "auto", "none", "MCP_AUTHORIZATION_REQUIRED", true, false},
		{"paused public service", "none", "none", "MCP_CONNECTION_PAUSED", false, false},
		{"paused shared headers", "headers", "none", "MCP_CONNECTION_PAUSED", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := addServer(t, up.Resource, tc.mode)
			row := addConnection(t, p.user.Id, server)
			require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": tc.enabled, "auth_status": tc.auth}))
			if tc.stale {
				previous := server.Revision
				server.Revision = uuid.NewString()
				require.NoError(t, model.UpdateMCPServer(server, previous))
			}
			res := invoke(p.engine, server.ID, p.key, "tools/call", "")
			assert.Equal(t, http.StatusForbidden, res.Code)
			assert.Contains(t, res.Body.String(), tc.code)
			check := p.request("POST", "/api/mcp/connections/"+server.ID+"/check", p.session, "{}", http.StatusConflict)
			assert.Contains(t, check.Body.String(), tc.code)
			assert.Zero(t, up.Refreshes.Load())
			assert.Zero(t, up.ToolRequests.Load())
		})
	}
}

func TestMCPLegacyGrantRemainsRefreshable(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.Resource, "oauth")
	start(t, server, identity, up)
	row, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	grant := sealMCPFixture(t, "grant:"+row.ID, map[string]any{
		"access_token": "expired", "refresh_token": "upstream-refresh", "expires_at": 1, "scope": "read",
		"metadata": map[string]string{"Resource": up.Resource, "Scopes": "read write", "issuer": up.URL, "token_endpoint": up.URL + "/token"},
		"client": map[string]any{"client_id": "gateway-client-1", "client_secret": "client-secret", "issuer": up.URL,
			"token_endpoint_auth_method": "client_secret_post", "registered": true, "lifecycle_version": 1},
	})
	require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"grant_cipher": grant, "enabled": true}))
	engine, key := gateway(t, user.Id)
	require.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
	assert.EqualValues(t, 1, up.Refreshes.Load())
	assert.Zero(t, up.Exchanges.Load())
}

func TestMCPCheckPausedConnectionPreservesGrant(t *testing.T) {
	for _, tc := range []struct {
		name      string
		expires   int64
		refreshes int32
	}{
		{"valid access token", 3600, 0},
		{"access token needs refresh", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.Expires.Store(tc.expires)
			server := addServer(t, up.Resource, "oauth")
			complete(t, server, start(t, server, identity, up), up)
			require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
			paused, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)

			err = mcp.CheckConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			var failure *mcp.Failure
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, http.StatusConflict, failure.Status)
			assert.Equal(t, "MCP_CONNECTION_PAUSED", mcp.ErrorCode(failure.Status, failure.Message))
			after, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			assert.Equal(t, paused, after, "a paused check must not change saved authorization or check state")
			assert.Zero(t, up.Refreshes.Load())
			assert.Zero(t, up.Calls.Load())

			resumed, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			assert.Empty(t, resumed.URL, "resuming must reuse the saved grant without new consent")
			up.Expires.Store(3600)
			engine, key := gateway(t, user.Id)
			response := invoke(engine, server.ID, key, "tools/list", "")
			assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Equal(t, tc.refreshes, up.Refreshes.Load())
			assert.EqualValues(t, 1, up.Exchanges.Load())
		})
	}
}

func dashboardCheckRequest(t *testing.T, identity model.AuthSessionIdentity, serverID string) *http.Request {
	t.Helper()
	previousSecret := common.SessionSecret
	common.SessionSecret = "mcp-check-test-session"
	t.Cleanup(func() { common.SessionSecret = previousSecret })
	token, _, err := service.IssueAccessToken(identity)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/api/mcp/connections/"+serverID+"/check", strings.NewReader("{}"))
	request.Header.Set("Origin", "https://gateway.example")
	request.Header.Set("X-MCP-Request", "1")
	request.Header.Set("Authorization", "Bearer "+token)
	return request
}

func TestMCPInvalidTokenRefreshDoesNotReplayTool(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tokenStatus int32
		wantStatus  int
		wantCode    string
	}{
		{"rotated", 0, 409, "MCP_TOKEN_REFRESHED"},
		{"temporarily unavailable", 503, 503, "MCP_REQUEST_FAILED"},
		{"revoked", 400, 403, "MCP_AUTHORIZATION_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			up.RotateRefresh = true
			server := addServer(t, up.Resource, "auto")
			complete(t, server, start(t, server, proof, up), up)
			engine, key := gateway(t, user.Id)
			session := invoke(engine, server.ID, key, "initialize", "").Header().Get("Mcp-Session-Id")
			require.NotEmpty(t, session)
			up.AnonymousHandshake, up.RejectInitialAccess = true, true
			up.TokenFailure.Store(tc.tokenStatus)
			up.TokenError = "invalid_grant"
			res := invoke(engine, server.ID, key, "tools/call", session)
			require.Equal(t, tc.wantStatus, res.Code, res.Body.String())
			assert.Contains(t, res.Body.String(), tc.wantCode)
			assert.NotContains(t, res.Body.String(), "upstream-")
			assert.Empty(t, res.Header().Get("WWW-Authenticate"))
			assert.EqualValues(t, 1, up.ToolRequests.Load())
			assert.EqualValues(t, 1, up.Refreshes.Load())
			view, err := mcp.ConnectionStatus(user.Id, server)
			require.NoError(t, err)
			if tc.tokenStatus == 400 {
				assert.Equal(t, "reauthorize", view.AuthorizationStatus)
				assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/list", session).Code)
				assert.EqualValues(t, 1, up.Refreshes.Load())
				return
			}
			assert.Equal(t, "authorized", view.AuthorizationStatus)
			assert.Equal(t, "connected", view.Status)
			up.TokenFailure.Store(0)
			next := invoke(engine, server.ID, key, "tools/list", session)
			require.Equal(t, http.StatusOK, next.Code, next.Body.String())
			assert.EqualValues(t, 2, up.ToolRequests.Load())
			assert.EqualValues(t, 1, up.Exchanges.Load())
			if tc.tokenStatus == 503 {
				assert.EqualValues(t, 2, up.Refreshes.Load())
				return
			}
			assert.EqualValues(t, 1, up.Refreshes.Load())
			// The issuer accepts only the latest rotating refresh token.
			up.RejectAccess.Store(true)
			up.ToolAuthStatus, up.ToolChallenge = 401, `Bearer error="invalid_token"`
			assert.Contains(t, invoke(engine, server.ID, key, "tools/call", session).Body.String(), "MCP_TOKEN_REFRESHED")
			assert.EqualValues(t, 2, up.Refreshes.Load())
		})
	}
}

func TestMCPCheckRetriesInvalidTokenOnce(t *testing.T) {
	for _, rejectFresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject_fresh=%t", rejectFresh), func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			server := addServer(t, up.Resource, "oauth")
			complete(t, server, start(t, server, proof, up), up)
			up.AnonymousHandshake, up.RejectInitialAccess = true, true
			up.RejectAccess.Store(rejectFresh)
			up.ToolAuthStatus, up.ToolChallenge = 401, `Bearer error="invalid_token"`
			engine := gin.New()
			router.SetMCPRouter(engine)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, dashboardCheckRequest(t, proof.AuthSessionIdentity, server.ID))
			view, err := mcp.ConnectionStatus(user.Id, server)
			require.NoError(t, err)
			assert.Equal(t, "authorized", view.AuthorizationStatus)
			assert.Equal(t, "connected", view.Status)
			assert.EqualValues(t, 1, up.Refreshes.Load())
			assert.EqualValues(t, 2, up.ToolRequests.Load())
			assert.EqualValues(t, 1, up.Exchanges.Load())
			if rejectFresh {
				assert.Equal(t, http.StatusForbidden, response.Code)
				assert.Contains(t, response.Body.String(), "MCP_UPSTREAM_FORBIDDEN")
				assert.Equal(t, "access_denied", view.CheckError)
				return
			}
			assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
			assert.Equal(t, "ok", view.CheckStatus)
		})
	}
}

func TestMCPCheckRejectedTokenWithoutRefreshRequiresAuthorization(t *testing.T) {
	user, proof := fixture(t)
	up := mockUpstream(t)
	up.OmitRefreshToken = true
	server := addServer(t, up.Resource, "oauth")
	flow := start(t, server, proof, up)
	complete(t, server, flow, up)
	previous, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	up.RejectAccess.Store(true)
	engine := gin.New()
	router.SetMCPRouter(engine)
	request := dashboardCheckRequest(t, proof.AuthSessionIdentity, server.ID)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusForbidden, response.Code)
	assert.Contains(t, response.Body.String(), `"code":"MCP_AUTHORIZATION_REQUIRED"`)
	assert.Zero(t, up.Refreshes.Load())
	anonymous := httptest.NewRecorder()
	engine.ServeHTTP(anonymous, httptest.NewRequest(http.MethodPost, request.URL.Path, nil))
	assert.Equal(t, http.StatusUnauthorized, anonymous.Code)
	row, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	assert.Empty(t, row.GrantCipher)
	assert.False(t, row.Enabled)
	assert.NotEqual(t, previous.Revision, row.Revision)
	page, err := mcp.ListServers(user.Id, "mine", 1, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "unauthorized", page.Items[0].AuthorizationStatus)
	assert.Equal(t, "authorization", page.Items[0].CheckError)
	assert.NotNil(t, page.Items[0].CheckDurationMS)
	flow = start(t, server, proof, up)
	assert.NotEmpty(t, flow.URL)
}

func TestMCPRegistrationDenialDoesNotExpireLogin(t *testing.T) {
	p := partner(t)
	up := mockUpstream(t)
	up.RegistrationStatus = http.StatusUnauthorized
	server := addServer(t, up.Resource, "oauth")
	response := p.request("POST", "/api/mcp/connections/"+server.ID, p.session, "{}", http.StatusForbidden)
	assert.Contains(t, response.Body.String(), "MCP authorization request was rejected.")
	assert.Contains(t, response.Body.String(), "MCP_UPSTREAM_FORBIDDEN")
	assert.EqualValues(t, 1, up.Registration.Load())
}

func TestMCPCheckDoesNotProbeAfterSessionRevokedDuringRefresh(t *testing.T) {
	_, proof := fixture(t)
	up := mockUpstream(t)
	up.Expires.Store(1)
	up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
	server := addServer(t, up.Resource, "oauth")
	flow := start(t, server, proof, up)
	complete(t, server, flow, up)
	done := make(chan error, 1)
	go func() { done <- mcp.CheckConnection(context.Background(), server.ID, proof.AuthSessionIdentity) }()
	<-up.refreshStarted
	err := model.DB.Model(&model.UserSession{}).Where("sid = ?", proof.SessionID).Update("status", model.UserSessionStatusRevoked).Error
	close(up.refreshContinue)
	require.NoError(t, err)
	require.Error(t, <-done)
	assert.Zero(t, up.Calls.Load())
}

func TestMCPOwnershipMigrationPreservesExistingCatalogAndMembership(t *testing.T) {
	user, _ := fixture(t)
	server := addServer(t, "https://example.com/mcp", "none")
	row := addConnection(t, user.Id, server)
	require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}))
	// Recreate the previous MCP schema with real data before applying the migration.
	require.NoError(t, model.DB.Migrator().DropIndex(&model.MCPServer{}, "idx_mcp_servers_owner_user_id"))
	for _, column := range []string{"owner_user_id", "description", "edit_revision"} {
		require.NoError(t, model.DB.Migrator().DropColumn(&model.MCPServer{}, column))
	}
	for _, column := range []string{"auth_status", "checked_at", "check_duration_ms", "check_error", "challenge_cipher"} {
		require.NoError(t, model.DB.Migrator().DropColumn(&model.MCPUserConnection{}, column))
	}
	for range 2 {
		require.NoError(t, model.DB.AutoMigrate(&model.MCPServer{}, &model.MCPUserConnection{}))
	}
	loaded, err := model.GetMCPServer(server.ID)
	require.NoError(t, err)
	assert.Zero(t, loaded.OwnerUserID)
	assert.Equal(t, server.Revision, loaded.Revision)
	assert.Equal(t, server.Revision, loaded.ManagementRevision())
	page, err := mcp.ListServers(user.Id, "mine", 1, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, "connected", page.Items[0].Status)
	assert.Equal(t, "marketplace", page.Items[0].Source)
	duplicate := *row
	duplicate.ID = uuid.NewString()
	require.Error(t, model.DB.Create(&duplicate).Error)
	updated, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Renamed after upgrade", URL: loaded.URL, AuthMode: loaded.AuthMode, Timeout: loaded.Timeout, Enabled: true}, loaded)
	require.NoError(t, err)
	require.NoError(t, model.UpdateMCPServer(updated, loaded.ManagementRevision()))
	assert.Equal(t, server.Revision, updated.Revision)
	require.ErrorIs(t, model.DeleteMCPServer(server.ID, loaded.ManagementRevision()), model.ErrMCPConflict)
}

func TestMCPPersonalCreationRequiresSessionAndCSRFWithoutProof(t *testing.T) {
	user, identity := fixture(t)
	require.NoError(t, model.DB.AutoMigrate(&model.AuditLog{}))
	model.LOG_DB = model.DB
	previous := common.SessionSecret
	common.SessionSecret = "mcp-personal-test-secret"
	t.Cleanup(func() { common.SessionSecret = previous })
	token, _, err := service.IssueAccessToken(identity.AuthSessionIdentity)
	require.NoError(t, err)
	engine := gin.New()
	router.SetMCPRouter(engine)
	for _, tc := range []struct{ path, body string }{
		{"/api/mcp/personal", `{"name":"Manual","url":"https://example.com/mcp","headers":{"Authorization":"Bearer personal-secret"}}`},
		{"/api/mcp/personal/import", `{"mcpServers":{"Imported":{"url":"https://example.com/mcp","headers":{"Authorization":"Bearer personal-secret"}}}}`},
	} {
		for _, gate := range []struct {
			token, origin, csrf, site string
			status                    int
		}{
			{"", "https://gateway.example", "1", "same-origin", http.StatusUnauthorized},
			{token, "https://attacker.example", "1", "same-origin", http.StatusForbidden},
			{token, "https://gateway.example", "", "same-origin", http.StatusForbidden},
			{token, "https://gateway.example", "1", "cross-site", http.StatusForbidden},
			{token, "https://gateway.example", "1", "same-origin", http.StatusOK},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+gate.token)
			req.Header.Set("Origin", gate.origin)
			req.Header.Set("X-MCP-Request", gate.csrf)
			req.Header.Set("Sec-Fetch-Site", gate.site)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, req)
			require.Equal(t, gate.status, response.Code, response.Body.String())
		}
	}
	var servers []model.MCPServer
	require.NoError(t, model.DB.Find(&servers).Error)
	require.Len(t, servers, 2)
	for _, server := range servers {
		assert.Equal(t, user.Id, server.OwnerUserID)
		assert.NotContains(t, server.HeadersCipher, "personal-secret")
		req := httptest.NewRequest(http.MethodGet, "/api/mcp/personal/"+server.ID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, req)
		require.Equal(t, http.StatusOK, response.Code)
		assert.Contains(t, response.Body.String(), "Bearer personal-secret")
		assert.Contains(t, response.Header().Get("Cache-Control"), "no-store")
	}
	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Find(&audits).Error)
	require.Len(t, audits, 2)
	encoded, err := common.Marshal(audits)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "personal-secret")
	assert.NotContains(t, string(encoded), token)
	revoked, err := model.RevokeUserSession(user.Id, identity.SessionID, "test")
	require.NoError(t, err)
	require.True(t, revoked)
	req := httptest.NewRequest(http.MethodGet, "/api/mcp/personal/"+servers[0].ID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, req)
	assert.Equal(t, http.StatusUnauthorized, response.Code)
	assert.NotContains(t, response.Body.String(), "personal-secret")
}

func TestMCPPersonalDeletionRequiresOwnerSessionAndCSRFWithoutProof(t *testing.T) {
	user, identity := fixture(t)
	model.LOG_DB = model.DB
	previous := common.SessionSecret
	common.SessionSecret = "mcp-personal-delete-test-secret"
	t.Cleanup(func() { common.SessionSecret = previous })
	token, _, err := service.IssueAccessToken(identity.AuthSessionIdentity)
	require.NoError(t, err)
	server, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Personal", URL: "https://example.com/mcp"}, nil)
	require.NoError(t, err)
	server.OwnerUserID = user.Id
	require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
	engine := gin.New()
	router.SetMCPRouter(engine)
	path := "/api/mcp/personal/" + server.ID
	body := fmt.Sprintf(`{"revision":%q}`, server.Revision)
	for _, tc := range []struct {
		name, token, origin, csrf, site, body string
		status                                int
	}{
		{"anonymous", "", "https://gateway.example", "1", "same-origin", body, http.StatusUnauthorized},
		{"foreign origin", token, "https://attacker.example", "1", "same-origin", body, http.StatusForbidden},
		{"missing csrf header", token, "https://gateway.example", "", "same-origin", body, http.StatusForbidden},
		{"cross site", token, "https://gateway.example", "1", "cross-site", body, http.StatusForbidden},
		{"stale revision", token, "https://gateway.example", "1", "same-origin", `{"revision":"stale"}`, http.StatusConflict},
		{"other owner", token, "https://gateway.example", "1", "same-origin", body, http.StatusNotFound},
		{"owner without proof", token, "https://gateway.example", "1", "same-origin", body, http.StatusOK},
		{"repeated delete", token, "https://gateway.example", "1", "same-origin", body, http.StatusNotFound},
		{"revoked session", token, "https://gateway.example", "1", "same-origin", body, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "other owner" {
				require.NoError(t, model.DB.Model(server).Update("owner_user_id", user.Id+1).Error)
				defer func() { require.NoError(t, model.DB.Model(server).Update("owner_user_id", user.Id).Error) }()
			}
			if tc.name == "revoked session" {
				revoked, err := model.RevokeUserSession(user.Id, identity.SessionID, "test")
				require.NoError(t, err)
				require.True(t, revoked)
			}
			req := httptest.NewRequest(http.MethodDelete, path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+tc.token)
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("X-MCP-Request", tc.csrf)
			req.Header.Set("Sec-Fetch-Site", tc.site)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, req)
			require.Equal(t, tc.status, response.Code, response.Body.String())
		})
	}
	_, err = model.GetMCPServer(server.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = model.GetMCPConnection(user.Id, server.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestMCPSharedHeadersRequireManagePermission(t *testing.T) {
	user, identity := fixture(t)
	require.NoError(t, model.DB.Migrator().DropTable(&model.CasbinRule{}, &model.AuthzRole{}))
	require.NoError(t, model.DB.AutoMigrate(&model.CasbinRule{}, &model.AuthzRole{}))
	previousMaster, previousSecret := common.IsMasterNode, common.SessionSecret
	common.IsMasterNode, common.SessionSecret = true, "mcp-permission-test-secret"
	t.Cleanup(func() {
		common.IsMasterNode, common.SessionSecret = previousMaster, previousSecret
	})
	require.NoError(t, authz.Init(model.DB))
	t.Cleanup(func() { require.NoError(t, authz.ClearUserAuthorization(user.Id)) })
	require.NoError(t, model.DB.Model(user).Update("role", common.RoleAdminUser).Error)
	token, _, err := service.IssueAccessToken(identity.AuthSessionIdentity)
	require.NoError(t, err)
	headers := map[string]string{"Authorization": "Bearer shared-secret"}
	server, err := mcp.NormalizeServer(mcp.ServerInput{Name: "Shared", URL: "https://example.com/mcp", Headers: &headers, Enabled: true}, nil)
	require.NoError(t, err)
	require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
	engine := gin.New()
	router.SetMCPRouter(engine)
	for _, manage := range []bool{false, true, false} {
		require.NoError(t, authz.SetUserPermissions(user.Id, authz.PermissionsMap{"mcp": {
			authz.ActionRead: true, authz.ActionSensitiveWrite: manage,
		}}))
		for _, path := range []string{"/api/mcp/servers", "/api/mcp/servers/" + server.ID} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, req)
			if path == "/api/mcp/servers" {
				assert.Equal(t, http.StatusOK, response.Code)
				assert.NotContains(t, response.Body.String(), "shared-secret")
			} else if manage {
				assert.Equal(t, http.StatusOK, response.Code)
				assert.Contains(t, response.Body.String(), "Bearer shared-secret")
			} else {
				assert.Equal(t, http.StatusForbidden, response.Code)
				assert.NotContains(t, response.Body.String(), "shared-secret")
			}
		}
	}
}

func TestMCPAnonymousHandshakeChallengesEnterOAuth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		check  bool
	}{
		{"gateway unauthorized", 401, false}, {"gateway insufficient scope", 403, false}, {"connection check", 401, true}, {"check insufficient scope", 403, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.AnonymousHandshake, up.LegacyHandshake, up.ToolAuthStatus = true, tc.check, tc.status
			up.ToolChallenge = `Bearer error="insufficient_scope", resource_metadata="` + up.URL + `/protected-tools", scope="tools:read"`
			server := addServer(t, up.Resource, "auto")
			up.PublicToolList = true
			initial, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			assert.Empty(t, initial.URL)
			addConnection(t, user.Id+100, server)
			other, err := model.GetMCPConnection(user.Id+100, server.ID)
			require.NoError(t, err)
			engine, key := gateway(t, user.Id)
			if tc.check {
				up.PublicToolList = false
				require.Error(t, mcp.CheckConnection(t.Context(), server.ID, identity.AuthSessionIdentity))
			} else {
				response := invoke(engine, server.ID, key, "tools/call", "")
				assert.Equal(t, http.StatusForbidden, response.Code)
				assert.NotContains(t, response.Body.String(), up.URL)
				assert.Empty(t, response.Header().Get("WWW-Authenticate"))
			}
			assert.EqualValues(t, 1, up.ToolRequests.Load(), "tools must not be replayed automatically")
			row, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			assert.False(t, row.Enabled)
			assert.Equal(t, "oauth", row.AuthStatus)
			unchanged, err := model.GetMCPConnection(other.UserID, server.ID)
			require.NoError(t, err)
			assert.Equal(t, other, unchanged)
			flow := start(t, server, identity, up)
			require.NotEmpty(t, flow.URL)
			authorize, err := url.Parse(flow.URL)
			require.NoError(t, err)
			assert.Equal(t, "tools:read", authorize.Query().Get("scope"))
			complete(t, server, flow, up)
			row, err = model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			assert.Empty(t, row.ChallengeCipher)
			assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/call", "").Code)
			assert.EqualValues(t, 2, up.ToolRequests.Load())
		})
	}
}

func TestMCPRuntimeChallengePreservesExplicitModesAndBusinessDenials(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		status    int
		challenge string
	}{
		{"none", 401, `Bearer scope="tools:read"`},
		{"headers", 401, `Bearer scope="tools:read"`},
		{"auto", 403, `Basic realm="business"`},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.PublicToolList = true
			up.AnonymousHandshake, up.ToolAuthStatus, up.ToolChallenge = true, tc.status, tc.challenge
			server := addServer(t, up.Resource, tc.mode)
			_, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			before, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			engine, key := gateway(t, user.Id)
			assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/call", "").Code)
			after, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}

func TestMCPLateRejectionPreservesRefreshedGrant(t *testing.T) {
	for _, source := range []string{"gateway", "check"} {
		t.Run(source, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.RotateRefresh = true
			up.Expires.Store(1)
			server := addServer(t, up.Resource, "oauth")
			complete(t, server, start(t, server, identity, up), up)
			_, key := gateway(t, user.Id)
			engine := gin.New()
			router.SetMCPRouter(engine)
			check := dashboardCheckRequest(t, identity.AuthSessionIdentity, server.ID)
			// Hold a request using a short-lived token while another rotates it.
			up.probeStarted, up.probeContinue = make(chan struct{}), make(chan struct{})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				if source == "gateway" {
					done <- invoke(engine, server.ID, key, "tools/call", "")
					return
				}
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, check)
				done <- response
			}()
			select {
			case <-up.probeStarted:
			case early := <-done:
				t.Fatalf("request ended before reaching upstream with HTTP %d", early.Code)
			}
			up.probeStarted = nil
			up.Expires.Store(3600)
			next := invoke(engine, server.ID, key, "tools/list", "")
			up.RejectAccess.Store(true)
			close(up.probeContinue)
			late := <-done
			up.RejectAccess.Store(false)
			require.Equal(t, http.StatusOK, next.Code)
			assert.Equal(t, http.StatusConflict, late.Code)
			assert.Contains(t, late.Body.String(), `"code":"MCP_CONFLICT"`)
			assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
			assert.EqualValues(t, 2, up.Refreshes.Load())
			assert.EqualValues(t, 2, up.Calls.Load())
		})
	}
}

func TestMCPLateAuthorizationChallengeCannotOverwriteConnectionChanges(t *testing.T) {
	for _, change := range []string{"pause", "delete authorization", "remove", "configuration"} {
		t.Run(change, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.PublicToolList = true
			up.AnonymousHandshake, up.ToolAuthStatus = true, 401
			up.ToolChallenge = `Bearer scope="tools:read"`
			server := addServer(t, up.Resource, "auto")
			_, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			engine, key := gateway(t, user.Id)
			up.probeStarted, up.probeContinue = make(chan struct{}), make(chan struct{})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- invoke(engine, server.ID, key, "tools/call", "") }()
			<-up.probeStarted
			switch change {
			case "pause":
				err = model.PauseMCPConnection(user.Id, server.ID)
			case "delete authorization":
				err = model.DisconnectMCPConnection(user.Id, server.ID)
			case "remove":
				err = model.RemoveMCPConnection(user.Id, server.ID)
			case "configuration":
				previous := server.Revision
				server.Revision = uuid.NewString()
				err = model.UpdateMCPServer(server, previous)
			}
			before, loadErr := model.GetMCPConnection(user.Id, server.ID)
			close(up.probeContinue)
			response := <-done
			require.NoError(t, err)
			assert.NotEqual(t, http.StatusOK, response.Code)
			after, afterErr := model.GetMCPConnection(user.Id, server.ID)
			if change == "remove" {
				require.ErrorIs(t, afterErr, gorm.ErrRecordNotFound)
			} else {
				require.NoError(t, loadErr)
				require.NoError(t, afterErr)
				assert.Equal(t, before, after)
			}
		})
	}
}

func TestMCPAuthorizationChallengeIsClearedOrBoundToConfiguration(t *testing.T) {
	for _, change := range []string{"delete authorization", "configuration", "blocked metadata"} {
		t.Run(change, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.PublicToolList = true
			up.AnonymousHandshake, up.ToolAuthStatus = true, 401
			up.ToolChallenge = `Bearer resource_metadata="http://localhost/private", scope="tools:read"`
			server := addServer(t, up.Resource, "auto")
			_, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			engine, key := gateway(t, user.Id)
			assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/call", "").Code)
			row, err := model.GetMCPConnection(user.Id, server.ID)
			require.NoError(t, err)
			assert.NotEmpty(t, row.ChallengeCipher)
			assert.NotContains(t, row.ChallengeCipher, "localhost")
			if change == "delete authorization" {
				require.NoError(t, model.DisconnectMCPConnection(user.Id, server.ID))
			} else if change == "configuration" {
				previous := server.Revision
				server.Revision = uuid.NewString()
				require.NoError(t, model.UpdateMCPServer(server, previous))
			}
			flow, err := mcp.StartDashboardConnection(context.Background(), server.ID, identity.AuthSessionIdentity)
			if change == "blocked metadata" {
				require.Error(t, err)
				assert.Zero(t, up.Registration.Load())
			} else {
				require.NoError(t, err)
				assert.Empty(t, flow.URL)
				row, err = model.GetMCPConnection(user.Id, server.ID)
				require.NoError(t, err)
				assert.Empty(t, row.ChallengeCipher)
			}
		})
	}
}

// Exercises the real integration routes with a separate browser login and
// backend key, without relying on a live identity provider.
type partnerFixture struct {
	t                   *testing.T
	engine              *gin.Engine
	user                *model.User
	key, session, admin string
	rootID              int
}

const partnerBase = "/api/integrations/mcp"
const consentPath = "/api/mcp/integration/consent"
const partnerAuthorization = `{"provider_id":1,"issuer":"https://login.example","subject":"external-alice","return_url":"https://partner.example/mcp","state":"app-state&check"}`

func partner(t *testing.T) *partnerFixture {
	t.Helper()
	user, auth := fixture(t)
	model.LOG_DB = model.DB
	previous := common.SessionSecret
	common.SessionSecret = "mcp-integration-test-session"
	t.Cleanup(func() { common.SessionSecret = previous })
	session, _, err := service.IssueAccessToken(auth.AuthSessionIdentity)
	require.NoError(t, err)
	for _, table := range []any{&model.UserOAuthBinding{}, &model.CustomOAuthProvider{}, &model.UserAccessToken{}} {
		require.NoError(t, model.DB.Migrator().DropTable(table))
		require.NoError(t, model.DB.AutoMigrate(table))
	}
	provider := model.CustomOAuthProvider{Id: 1, Slug: "casdoor", Name: "Casdoor", Enabled: true,
		WellKnown: "https://login.example/.well-known/openid-configuration", UserIdField: "sub"}
	require.NoError(t, model.DB.Create(&provider).Error)
	require.NoError(t, model.CreateUserOAuthBinding(&model.UserOAuthBinding{UserId: user.Id, ProviderId: 1, ProviderUserId: "external-alice"}))
	token, err := model.ResolveIntegrationCredential(1, "https://login.example", "external-alice")
	require.NoError(t, err)
	// PostgreSQL restarts the sequence at 1 on each new table, even after
	// inserting Alice with an explicit ID. Keep both users in the fixture's range.
	root := model.User{Id: user.Id + 1, Username: "integration-root", Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1, AffCode: "itroot"}
	require.NoError(t, model.DB.Create(&root).Error)
	admin := model.AccessTokenPrefix + "integration-admin-test"
	grant := model.UserAccessToken{UserId: root.Id, TokenHash: model.AccessTokenFingerprint(admin), ExpiresAt: common.GetTimestamp() + 3600}
	require.NoError(t, grant.SetScopes([]string{service.ModelCredentialAccessTokenScope}))
	require.NoError(t, model.DB.Create(&grant).Error)
	engine := gin.New()
	router.SetMCPRouter(engine)
	return &partnerFixture{t: t, user: user, session: session, key: "sk-" + token.Key, engine: engine, admin: admin, rootID: root.Id}
}

func (p *partnerFixture) request(method, path, bearer, body string, status int) *httptest.ResponseRecorder {
	p.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	if strings.HasPrefix(path, "/api/mcp/") {
		req.Header.Set("Origin", "https://gateway.example")
		req.Header.Set("X-MCP-Request", "1")
	}
	w := httptest.NewRecorder()
	p.engine.ServeHTTP(w, req)
	require.Equal(p.t, status, w.Code, "%s %s", method, path)
	return w
}

func (p *partnerFixture) ticket(id string) string {
	p.t.Helper()
	w := p.request("POST", partnerBase+"/connections/"+id+"/authorize", p.admin, partnerAuthorization, 200)
	var response struct {
		Data struct {
			URL string `json:"authorize_url"`
		}
	}
	require.NoError(p.t, common.Unmarshal(w.Body.Bytes(), &response))
	u, err := url.Parse(response.Data.URL)
	require.NoError(p.t, err)
	require.Equal(p.t, "https://gateway.example/mcp-marketplace", u.Scheme+"://"+u.Host+u.Path)
	ticket := u.Query().Get("mcp_request")
	require.NotEmpty(p.t, ticket)
	return ticket
}

func (p *partnerFixture) consent(ticket, action string, status int) *httptest.ResponseRecorder {
	p.t.Helper()
	return p.request("POST", consentPath, p.session, fmt.Sprintf(`{"ticket":%q,"action":%q}`, ticket, action), status)
}

const legacyAdminPin = "MODEL_CREDENTIALS_LEGACY_TOKEN_SHA256"

func (p *partnerFixture) useLegacyAdmin() {
	p.t.Helper()
	p.admin = "legacy-engine-integration-root"
	require.NoError(p.t, model.DB.Model(&model.User{}).Where("id = ?", p.rootID).Update("access_token", p.admin).Error)
	p.t.Setenv(legacyAdminPin, model.AccessTokenFingerprint(p.admin))
}

func TestMCPPartnerLegacyModelCredential(t *testing.T) {
	p := partner(t)
	p.useLegacyAdmin()
	router.SetApiRouter(p.engine)
	server := addServer(t, "https://shared.example/mcp", "none")
	authorize := partnerBase + "/connections/" + server.ID + "/authorize"
	const provisioningPath = "/api/integrations/model-credentials"
	const identity = `{"provider_id":1,"issuer":"https://login.example","subject":"external-alice"}`
	// A legacy backend can keep resolving the same model key across consent.
	before := p.request("POST", provisioningPath, p.admin, identity, 200)
	ticket := p.ticket(server.ID)
	p.consent(ticket, "preview", 200)
	confirmed := p.consent(ticket, "confirm", 200)
	assert.Contains(t, confirmed.Body.String(), "https://partner.example/mcp?result=success")
	p.consent(ticket, "confirm", 400)
	after := p.request("POST", provisioningPath, p.admin, identity, 200)
	for _, response := range []*httptest.ResponseRecorder{before, after} {
		var credential struct{ Data struct{ Key string } }
		require.NoError(t, common.Unmarshal(response.Body.Bytes(), &credential))
		require.True(t, credential.Data.Key == p.key, "model key changed during consent")
	}
	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("category = ? AND token_ref = ?", model.AuditCategoryAccessToken, model.AccessTokenFingerprint(p.admin)).Find(&audits).Error)
	require.NotEmpty(t, audits)
	logged, err := common.Marshal(audits)
	require.NoError(t, err)
	assert.NotContains(t, string(logged), p.admin)
	assert.NotContains(t, string(logged), ticket)

	ticket = p.ticket(server.ID)
	t.Setenv(legacyAdminPin, "")
	p.consent(ticket, "confirm", 400)
	p.request("POST", authorize, p.admin, partnerAuthorization, 401)
	t.Setenv(legacyAdminPin, model.AccessTokenFingerprint(p.admin))
	p.request("POST", authorize, strings.ToUpper(p.admin), partnerAuthorization, 401)
	root := model.DB.Model(&model.User{}).Where("id = ?", p.rootID)
	ticket = p.ticket(server.ID)
	require.NoError(t, root.Update("role", common.RoleAdminUser).Error)
	p.request("POST", authorize, p.admin, partnerAuthorization, 403)
	p.consent(ticket, "confirm", 400)
	require.NoError(t, root.Update("role", common.RoleRootUser).Error)
	ticket = p.ticket(server.ID)
	require.NoError(t, root.Update("access_token", strings.ToUpper(p.admin)).Error)
	p.consent(ticket, "confirm", 400)
	p.request("POST", authorize, p.admin, partnerAuthorization, 401)
}

func TestMCPManagementSharedUserLimit(t *testing.T) {
	previousEnabled, previousNum, previousWindow := common.GlobalApiRateLimitEnable, common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration
	common.GlobalApiRateLimitEnable, common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration = true, 1, 60
	t.Cleanup(func() {
		common.GlobalApiRateLimitEnable, common.GlobalApiRateLimitNum, common.GlobalApiRateLimitDuration = previousEnabled, previousNum, previousWindow
	})
	t.Setenv("MCP_READ_RATE_LIMIT", "3")
	t.Setenv("MCP_TOOL_RATE_LIMIT", "1")
	for _, backend := range []string{"memory", "redis"} {
		t.Run(backend, func(t *testing.T) {
			p := partner(t)
			server := addServer(t, "https://shared.example/mcp", "none")
			var store *miniredis.Miniredis
			if backend == "redis" {
				store = miniredis.RunT(t)
				client := redis.NewClient(&redis.Options{Addr: store.Addr()})
				previousClient, previousEnabled := common.RDB, common.RedisEnabled
				common.RDB, common.RedisEnabled = client, true
				t.Cleanup(func() {
					common.RDB, common.RedisEnabled = previousClient, previousEnabled
					_ = client.Close()
				})
				// Mount the routes with the isolated clock so expiry needs no sleep.
				p.engine = gin.New()
				router.SetMCPRouter(p.engine)
			}
			other, err := service.CreateLoginSession(p.rootID, "password", "127.0.0.1", "test")
			require.NoError(t, err)
			subscribe := "/subscriptions/" + server.ID
			path := "/api/mcp/connections/" + server.ID
			// The remaining three slots cover authorization, preview and pause.
			for range 57 {
				p.request("POST", partnerBase+subscribe, p.key, "{}", 200)
			}
			p.request("GET", "/api/mcp/connections", p.session, "", 200)
			p.request("GET", partnerBase+"/marketplace", p.key, "", 200)
			ticket := p.ticket(server.ID)
			p.consent(ticket, "preview", 200)
			p.request("PUT", path, p.session, `{"enabled":false}`, 200)
			limited := p.request("POST", path, p.session, "{}", 429)
			assert.Equal(t, "60", limited.Header().Get("Retry-After"))
			assert.Contains(t, limited.Body.String(), "Too many requests")
			p.request("POST", path+"/check", p.session, "{}", 429)
			p.request("POST", partnerBase+subscribe, p.key, "{}", 429)
			p.request("GET", "/api/mcp/connections", p.session, "", 200)
			p.request("POST", "/api/mcp"+subscribe, other.AccessToken, "{}", 200)
			p.request("GET", partnerBase+"/connections", p.key, "", 429)
			p.request("GET", "/api/mcp/connections", other.AccessToken, "", 200)

			// The same egress IP and separate API keys must not pool users' tool budgets.
			up := mockUpstream(t)
			headers := map[string]string{"Authorization": "Bearer upstream-header"}
			tool, err := mcp.NormalizeServer(mcp.ServerInput{Name: "shared", URL: up.Resource, Enabled: true, Headers: &headers, AuthMode: "headers"}, nil)
			require.NoError(t, err)
			require.NoError(t, mcp.CreateServers([]*model.MCPServer{tool}))
			for _, uid := range []int{p.user.Id, p.rootID} {
				row := addConnection(t, uid, tool)
				require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}))
			}
			_, secondKey := gateway(t, p.user.Id)
			_, otherKey := gateway(t, p.rootID)
			require.Equal(t, 200, invoke(p.engine, tool.ID, p.key, "tools/list", "").Code)
			over := invoke(p.engine, tool.ID, secondKey, "tools/call", "")
			assert.Equal(t, 429, over.Code)
			assert.Equal(t, "60", over.Header().Get("Retry-After"))
			assert.Contains(t, over.Body.String(), "MCP_RATE_LIMITED")
			require.Equal(t, 200, invoke(p.engine, tool.ID, otherKey, "tools/list", "").Code)
			assert.EqualValues(t, 2, up.Calls.Load())

			if store != nil {
				store.FastForward(time.Minute)
				p.request("POST", path, p.session, "{}", 200)
				p.request("GET", partnerBase+"/connections", p.key, "", 200)
				assert.Equal(t, 200, invoke(p.engine, tool.ID, p.key, "tools/list", "").Code)
				t.Setenv("MCP_IP_RATE_LIMIT", "1")
				engine := gin.New()
				router.SetMCPRouter(engine)
				store.FastForward(time.Minute)
				assert.Equal(t, 401, invoke(engine, tool.ID, "sk-unknown", "tools/list", "").Code)
				assert.Equal(t, 429, invoke(engine, tool.ID, "sk-unknown", "tools/list", "").Code)
			}
		})
	}
}

func TestMCPPartnerConsentDoesNotProbeProtectedTools(t *testing.T) {
	p := partner(t)
	up := mockUpstream(t)
	up.AnonymousHandshake, up.ToolAuthStatus = true, http.StatusUnauthorized
	up.ToolChallenge = `Bearer scope="tools:read"`
	server := addServer(t, up.Resource, "auto")

	confirmed := p.consent(p.ticket(server.ID), "confirm", http.StatusOK)
	require.Contains(t, confirmed.Body.String(), "https://partner.example/mcp?result=success")
	assert.Zero(t, up.ToolRequests.Load())
}

func TestMCPPartnerRoundTrip(t *testing.T) {
	p := partner(t)
	shared := addServer(t, "https://shared.example/mcp", "none")
	catalog := p.request("GET", partnerBase+"/marketplace", p.key, "", 200)
	assert.Contains(t, catalog.Body.String(), shared.ID)
	p.request("POST", partnerBase+"/subscriptions/"+shared.ID, p.key, "{}", 200)
	res := p.consent(p.ticket(shared.ID), "confirm", 200)
	assert.Contains(t, res.Body.String(), "result=success")
	assert.Contains(t, res.Body.String(), "https://partner.example/mcp")
	up := mockUpstream(t)
	w := p.request("POST", partnerBase+"/personal", p.key, fmt.Sprintf(`{"name":"My server","url":%q,"headers":{"X-Demo":"private-value"}}`, up.Resource), 200)
	var created struct{ Data struct{ ID string } }
	require.NoError(t, common.Unmarshal(w.Body.Bytes(), &created))
	id := created.Data.ID
	require.NotEmpty(t, id)
	mine := p.request("GET", partnerBase+"/connections", p.key, "", 200)
	assert.Contains(t, mine.Body.String(), id)
	assert.NotContains(t, mine.Body.String(), up.URL)
	assert.NotContains(t, mine.Body.String(), "private-value")
	ticket := p.ticket(id)
	preview := p.consent(ticket, "preview", 200)
	assert.Contains(t, preview.Body.String(), "My server")
	assert.Contains(t, preview.Body.String(), "https://partner.example")
	assert.Zero(t, up.Registration.Load())
	started := p.consent(ticket, "confirm", 200)
	p.consent(ticket, "confirm", 400)
	var auth struct{ Data mcp.ConnectResult }
	require.NoError(t, common.Unmarshal(started.Body.Bytes(), &auth))
	target, err := url.Parse(auth.Data.URL)
	require.NoError(t, err)
	q := target.Query()
	require.Equal(t, "https://gateway.example/api/mcp/oauth/callback/"+id, q.Get("redirect_uri"))
	require.NotEmpty(t, q.Get("state"))
	assert.NotEqual(t, "app-state&check", q.Get("state"))
	up.mu.Lock()
	up.challenge, up.callback = q.Get("code_challenge"), q.Get("redirect_uri")
	up.mu.Unlock()
	cookies := started.Result().Cookies()
	require.Len(t, cookies, 1)
	assert.True(t, cookies[0].HttpOnly && cookies[0].Secure)
	callback := func(cookie bool) string {
		req := httptest.NewRequest("GET", q.Get("redirect_uri")+"?"+url.Values{"state": {q.Get("state")}, "code": {"test-code"}, "iss": {up.URL}, "return_url": {"https://wrong.example/"}}.Encode(), nil)
		if cookie {
			req.AddCookie(cookies[0])
		}
		rec := httptest.NewRecorder()
		p.engine.ServeHTTP(rec, req)
		require.Equal(t, 303, rec.Code)
		return rec.Header().Get("Location")
	}
	assert.Contains(t, callback(false), "https://gateway.example/mcp-marketplace?tab=mine&oauth=failed")
	assert.Equal(t, "https://partner.example/mcp?result=success&server_id="+id+"&state=app-state%26check", callback(true))
	assert.Contains(t, callback(true), "https://gateway.example/mcp-marketplace?tab=mine&oauth=failed")
	assert.EqualValues(t, 1, up.Exchanges.Load())
	row, err := model.GetMCPConnection(p.user.Id, id)
	require.NoError(t, err)
	require.True(t, row.Enabled)
	require.NotEmpty(t, row.GrantCipher)
	assert.NotContains(t, row.GrantCipher, "upstream-access")
	status := p.request("GET", partnerBase+"/connections/"+id, p.key, "", 200)
	assert.Contains(t, status.Body.String(), `"authorization_status":"authorized"`)
	assert.NotContains(t, status.Body.String(), up.URL)
	assert.NotContains(t, status.Body.String(), "upstream-access")
	assert.Equal(t, 200, invoke(p.engine, id, p.key, "tools/call", "").Code)
	path := partnerBase + "/connections/" + id
	p.request("PUT", path, p.key, `{"enabled":false}`, 200)
	paused, err := model.GetMCPConnection(p.user.Id, id)
	require.NoError(t, err)
	assert.Equal(t, row.GrantCipher, paused.GrantCipher)
	assert.False(t, paused.Enabled)
	assert.Contains(t, p.request("GET", path, p.key, "", 200).Body.String(), `"status":"paused"`)
	denied := invoke(p.engine, id, p.key, "tools/call", "")
	assert.Equal(t, http.StatusForbidden, denied.Code)
	assert.Contains(t, denied.Body.String(), "MCP_CONNECTION_PAUSED")
	for _, body := range []string{`{}`, `{"enabled":null}`, `{"enabled":"true"}`, `{"enabled":false}{}`} {
		p.request("PUT", path, p.key, body, 400)
	}
	p.request("PUT", path, p.key, `{"enabled":true}`, 200)
	resumed, err := model.GetMCPConnection(p.user.Id, id)
	require.NoError(t, err)
	assert.True(t, resumed.Enabled)
	assert.Equal(t, row.GrantCipher, resumed.GrantCipher)
	assert.NotEqual(t, paused.Revision, resumed.Revision)
	p.request("PUT", path, p.key, `{"enabled":true}`, 200)
	again, err := model.GetMCPConnection(p.user.Id, id)
	require.NoError(t, err)
	assert.Equal(t, resumed.Revision, again.Revision)
	assert.Equal(t, 200, invoke(p.engine, id, p.key, "tools/call", "").Code)
	assert.EqualValues(t, 1, up.Exchanges.Load())
	p.request("DELETE", path, p.key, "", 200)
	disconnected, err := model.GetMCPConnection(p.user.Id, id)
	require.NoError(t, err)
	assert.Empty(t, disconnected.GrantCipher)
	assert.Contains(t, p.request("PUT", path, p.key, `{"enabled":true}`, 409).Body.String(), "MCP_AUTHORIZATION_REQUIRED")
	assert.Contains(t, p.request("GET", path, p.key, "", 200).Body.String(), `"has_connection":true`)
	denied = invoke(p.engine, id, p.key, "tools/call", "")
	assert.Equal(t, 403, denied.Code)
	assert.Contains(t, denied.Body.String(), "MCP_AUTHORIZATION_REQUIRED")
}

func TestMCPResumeRequiresExistingApproval(t *testing.T) {
	p := partner(t)
	up := mockUpstream(t)
	server := addServer(t, up.Resource, "oauth")
	path := "/api/mcp/connections/" + server.ID
	partnerPath := partnerBase + "/connections/" + server.ID
	const enable = `{"enabled":true}`
	p.request("PUT", partnerPath, p.key, enable, 409)
	p.request("POST", "/api/mcp/subscriptions/"+server.ID, p.session, "{}", 200)
	p.request("PUT", path, p.session, enable, 409)
	p.request("POST", path, p.session, "{}", 200)
	p.request("PUT", partnerPath, p.key, enable, 409)
	p.request("POST", path+"/reset", p.session, "{}", 404)
	p.request("DELETE", path, p.session, "", 200)
	p.request("PUT", path, p.session, enable, 409)
	assert.Zero(t, up.Exchanges.Load())
	assert.Zero(t, up.Refreshes.Load())
}

func TestMCPPartnerOAuthFailureReturns(t *testing.T) {
	p := partner(t)
	up := mockUpstream(t)
	server := addServer(t, up.Resource, "oauth")
	for _, test := range []struct {
		issue    string
		expected string
	}{
		{"access_denied", "https://partner.example/mcp?result=cancelled"},
		{"server_error", "https://partner.example/mcp?result=failed"},
		{"revoked", "https://gateway.example/mcp-marketplace?tab=mine&oauth=failed"},
		{"legacy_revoked", "https://gateway.example/mcp-marketplace?tab=mine&oauth=failed"},
	} {
		t.Run(test.issue, func(t *testing.T) {
			client := *p
			client.t = t
			if test.issue == "legacy_revoked" {
				client.useLegacyAdmin()
			}
			started := client.consent(client.ticket(server.ID), "confirm", 200)
			var response struct{ Data mcp.ConnectResult }
			require.NoError(t, common.Unmarshal(started.Body.Bytes(), &response))
			target, err := url.Parse(response.Data.URL)
			require.NoError(t, err)
			query := target.Query()
			params := url.Values{"state": {query.Get("state")}, "iss": {up.URL}}
			switch test.issue {
			case "revoked":
				require.NoError(t, model.DB.Where("user_id = ?", p.rootID).Delete(&model.UserAccessToken{}).Error)
				params.Set("code", "test-code")
			case "legacy_revoked":
				_, err := model.RevokeUserAccessToken(p.rootID)
				require.NoError(t, err)
				params.Set("code", "test-code")
			default:
				params.Set("error", test.issue)
			}
			req := httptest.NewRequest("GET", query.Get("redirect_uri")+"?"+params.Encode(), nil)
			cookies := started.Result().Cookies()
			require.Len(t, cookies, 1)
			req.AddCookie(cookies[0])
			w := httptest.NewRecorder()
			p.engine.ServeHTTP(w, req)
			require.Equal(t, http.StatusSeeOther, w.Code)
			assert.True(t, strings.HasPrefix(w.Header().Get("Location"), test.expected))
			assert.Zero(t, up.Exchanges.Load())
			row, err := model.GetMCPConnection(p.user.Id, server.ID)
			require.NoError(t, err)
			assert.Empty(t, row.GrantCipher)
			assert.False(t, row.Enabled)
		})
	}
}

func TestMCPPartnerAccessBoundaries(t *testing.T) {
	p := partner(t)
	s := addServer(t, "https://shared.example/mcp", "none")
	// The engine key works directly. Neither an arbitrary key with a matching
	// display name nor a dashboard session grants integration privileges.
	_, ordinary := gateway(t, p.user.Id)
	require.NoError(t, model.DB.Model(&model.Token{}).Where("name = ?", "mcp-key").Update("name", "known-engine").Error)
	p.request("GET", partnerBase+"/connections", ordinary, "", 403)
	p.request("POST", partnerBase+"/personal", ordinary, "{}", 403)
	p.request("GET", partnerBase+"/connections", p.session, "", 401)
	p.request("GET", partnerBase+"/connections", strings.TrimPrefix(p.key, "sk-"), "", 401)
	p.request("GET", partnerBase+"/connections", "sk-unknown", "", 401)
	p.request("POST", partnerBase+"/token", p.key, "{}", 404)
	authorize := partnerBase + "/connections/" + s.ID + "/authorize"
	p.request("POST", authorize, p.key, partnerAuthorization, 401)
	p.request("POST", authorize, p.session, partnerAuthorization, 403)
	p.request("POST", authorize, p.admin, `{}`, 400)
	p.request("POST", authorize, p.admin, strings.Replace(partnerAuthorization, "login.example", "other.example", 1), 403)
	for _, target := range []string{"http://partner.example/mcp", "https://user@partner.example/mcp", "https://partner.example/mcp?next=evil", "https://partner.example/mcp#fragment", "https://partner.example/other", "https://partner.example:99999/mcp", "https://partner.example/%6dcp"} {
		p.request("POST", authorize, p.admin, strings.Replace(partnerAuthorization, "https://partner.example/mcp", target, 1), 400)
	}
	foreign := addServer(t, "https://private.example/mcp", "none")
	require.NoError(t, model.DB.Model(foreign).Update("owner_user_id", p.user.Id+1).Error)
	p.request("GET", partnerBase+"/connections/"+foreign.ID, p.key, "", 404)
	p.request("POST", partnerBase+"/connections/"+foreign.ID+"/authorize", p.admin, partnerAuthorization, 404)
	p.request("DELETE", partnerBase+"/connections/"+foreign.ID, p.key, "", 404)
	p.request("PUT", partnerBase+"/connections/"+foreign.ID, p.key, `{"enabled":false}`, 404)
	p.request("PUT", partnerBase+"/connections/"+s.ID, ordinary, `{"enabled":false}`, 403)
	p.request("PUT", partnerBase+"/connections/"+s.ID, ordinary, `{"enabled":true}`, 403)
	p.request("PUT", partnerBase+"/connections/"+foreign.ID, p.key, `{"enabled":true}`, 404)
	for _, tc := range []struct {
		method, path, header, value string
		status                      int
	}{
		{"OPTIONS", "/marketplace", "Origin", "https://partner.example", 404},
		{"GET", "/marketplace", "Origin", "https://partner.example", 403},
		{"GET", "/connections", "Sec-Fetch-Site", "same-origin", 403},
		{"PUT", "/connections/" + s.ID, "Origin", "https://partner.example", 403},
		{"POST", "/personal", "Origin", "https://partner.example", 403},
	} {
		req := httptest.NewRequest(tc.method, partnerBase+tc.path, nil)
		req.Header.Set(tc.header, tc.value)
		req.Header.Set("Authorization", "Bearer "+p.key)
		rec := httptest.NewRecorder()
		p.engine.ServeHTTP(rec, req)
		require.Equal(t, tc.status, rec.Code)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	}
	ticket := p.ticket(s.ID)
	require.NoError(t, model.DB.Model(&model.Token{}).Where("user_id = ?", p.user.Id).Update("status", common.TokenStatusDisabled).Error)
	p.request("GET", partnerBase+"/marketplace", p.key, "", 401)
	p.consent(ticket, "confirm", 400)
}

func TestMCPPartnerCachedKey(t *testing.T) {
	p := partner(t)
	router.SetApiRouter(p.engine)
	const identity = `{"provider_id":1,"issuer":"https://login.example/","subject":"external-alice"}`
	res := p.request("POST", "/api/integrations/model-credentials", p.admin, identity, 200)
	var credential struct{ Data map[string]any }
	require.NoError(t, common.Unmarshal(res.Body.Bytes(), &credential))
	require.Equal(t, 3, len(credential.Data))
	assert.EqualValues(t, p.user.Id, credential.Data["user_id"])
	assert.NotEmpty(t, credential.Data["token_id"])
	key, ok := credential.Data["key"].(string)
	require.True(t, ok && key == p.key)
	p.request("GET", partnerBase+"/marketplace", key, "", 200)
	p.request("GET", partnerBase+"/connections", key, "", 200)
	require.NoError(t, model.DB.Where("user_id = ?", p.user.Id).Delete(&model.Token{}).Error)
	p.request("GET", partnerBase+"/marketplace", key, "", 401)
	p.request("POST", "/api/integrations/model-credentials", p.admin, identity, 409)
}

func TestMCPPartnerBindingAndIssuer(t *testing.T) {
	p := partner(t)
	server := addServer(t, "https://shared.example/mcp", "none")
	ticket := p.ticket(server.ID)
	// A trusted admin credential is required for the redirect. The user key remains
	// sufficient for management even if the PAT is subsequently revoked.
	authorize := partnerBase + "/connections/" + server.ID + "/authorize"
	session, err := service.CreateLoginSession(p.rootID, "password", "127.0.0.1", "test")
	require.NoError(t, err)
	p.request("POST", authorize, session.AccessToken, partnerAuthorization, 403)
	other := model.AccessTokenPrefix + "test-other-scope"
	token := model.UserAccessToken{UserId: p.rootID, TokenHash: model.AccessTokenFingerprint(other)}
	require.NoError(t, token.SetScopes([]string{"user:write"}))
	require.NoError(t, model.DB.Create(&token).Error)
	p.request("POST", authorize, other, partnerAuthorization, 403)
	pat := model.DB.Model(&model.UserAccessToken{}).Where("token_hash = ?", model.AccessTokenFingerprint(p.admin))
	require.NoError(t, pat.Update("expires_at", common.GetTimestamp()-1).Error)
	p.request("POST", authorize, p.admin, partnerAuthorization, 401)
	p.consent(ticket, "confirm", 400)
	p.request("GET", partnerBase+"/marketplace", p.key, "", 200)
	require.NoError(t, pat.Update("expires_at", common.GetTimestamp()+3600).Error)
	key := model.DB.Model(&model.Token{}).Where("user_id = ?", p.user.Id)
	require.NoError(t, key.Update("allow_ips", "10.0.0.0/8").Error)
	p.request("GET", partnerBase+"/marketplace", p.key, "", 403)
	p.request("POST", authorize, p.admin, partnerAuthorization, 403)
	require.NoError(t, key.Updates(map[string]any{"allow_ips": "", "expired_time": time.Now().Unix() - 1}).Error)
	p.request("GET", partnerBase+"/marketplace", p.key, "", 401)
	require.NoError(t, key.Update("expired_time", -1).Error)
	ticket = p.ticket(server.ID)
	require.NoError(t, model.UpdateUserOAuthBinding(p.user.Id, 1, "another-subject"))
	p.consent(ticket, "confirm", 400)
	require.NoError(t, model.DB.Where("user_id = ?", p.user.Id).Delete(&model.UserOAuthBinding{}).Error)
	p.request("GET", partnerBase+"/marketplace", p.key, "", 403)
}

func TestMCPPartnerConsentGuards(t *testing.T) {
	p := partner(t)
	s := addServer(t, "https://shared.example/mcp", "none")
	ticket := p.ticket(s.ID)
	body := fmt.Sprintf(`{"ticket":%q,"action":"confirm"}`, ticket)
	req := httptest.NewRequest("POST", consentPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+p.session)
	rec := httptest.NewRecorder()
	p.engine.ServeHTTP(rec, req)
	require.Equal(t, 403, rec.Code)
	other := &model.User{Username: "other", Status: common.UserStatusEnabled, Role: common.RoleCommonUser, AuthVersion: 1, AffCode: "other"}
	require.NoError(t, model.DB.Create(other).Error)
	session, err := service.CreateLoginSession(other.Id, "password", "127.0.0.1", "test")
	require.NoError(t, err)
	p.request("POST", consentPath, session.AccessToken, body, 400)
	denied := p.consent(ticket, "cancel", 200)
	assert.Contains(t, denied.Body.String(), "https://partner.example/mcp?result=cancelled")
	p.consent(ticket, "confirm", 400)
	_, err = model.GetMCPConnection(p.user.Id, s.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	ticket = p.ticket(s.ID)
	require.NoError(t, model.DB.Model(&model.AuthFlow{}).Where("user_id = ?", p.user.Id).Update("expires_at", time.Now().Add(-time.Hour)).Error)
	p.consent(ticket, "confirm", 400)
	ticket = p.ticket(s.ID)
	require.NoError(t, model.DB.Model(&model.CustomOAuthProvider{}).Where("id = ?", 1).Update("enabled", false).Error)
	p.consent(ticket, "confirm", 400)
	p.request("GET", partnerBase+"/marketplace", p.key, "", 403)
}

func TestMCPBusinessDenialPreservesGrantDuringCheck(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	s := addServer(t, up.Resource, "oauth")
	flow := start(t, s, identity, up)
	complete(t, s, flow, up)
	before, err := model.GetMCPConnection(user.Id, s.ID)
	require.NoError(t, err)
	up.AnonymousHandshake = true

	up.RejectAccess.Store(true)
	engine, key := gateway(t, user.Id)
	for _, tc := range []struct {
		status    int
		challenge string
	}{
		{403, ""}, {401, ""}, {401, `Basic realm="maintenance"`}, {401, `Bearer realm="mcp", scope="user"`}, {403, `Bearer error="insufficient_scope"`},
		{403, `Bearer error="insufficient_scope", scope="files:write"`},
	} {
		up.ToolAuthStatus, up.ToolChallenge = tc.status, tc.challenge
		resp := invoke(engine, s.ID, key, "tools/list", "")
		require.Equal(t, 403, resp.Code)
		assert.Contains(t, resp.Body.String(), "MCP_UPSTREAM_FORBIDDEN")
		var failure *mcp.Failure
		require.ErrorAs(t, mcp.CheckConnection(t.Context(), s.ID, identity.AuthSessionIdentity), &failure)
		assert.Equal(t, "MCP_UPSTREAM_FORBIDDEN", mcp.ErrorCode(failure.Status, failure.Message))
		after, err := model.GetMCPConnection(user.Id, s.ID)
		require.NoError(t, err)
		assert.True(t, after.Enabled)
		assert.Equal(t, "access_denied", after.CheckError)
		assert.Empty(t, after.ChallengeCipher)
		assert.Equal(t, before.GrantCipher, after.GrantCipher)
	}
}

func TestMCPGatewayConnectionReuseAndCallLogs(t *testing.T) {
	user, _ := fixture(t)
	var addresses []string
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		addresses = append(addresses, r.RemoteAddr)
		mu.Unlock()
		assert.Empty(t, r.Header.Get("Cookie"))
		assert.Equal(t, "Bearer "+strings.TrimPrefix(r.URL.Path, "/"), r.Header.Get("Authorization"))
		if r.URL.Path == "/oversized" {
			w.Header().Set("Content-Type", "application/json")
			w.(http.Flusher).Flush()
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":5,"result":{"content":["sensitive-result%s"]}}`, strings.Repeat("a", 70<<10))
			return
		}
		if r.URL.Path == "/ok" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":5,"result":{"content":["sensitive-result"]}}`)
			return
		}
		if r.URL.Path == "/tenant2" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":5,\"error\":{\"code\":-32602,\"message\":\"sensitive-result\"}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":5,"result":{"isError":true,"content":["sensitive-result"]}}`)
	}))
	defer up.Close()
	engine, key := gateway(t, user.Id)
	var logs bytes.Buffer
	original := gin.DefaultWriter
	gin.DefaultWriter = &logs
	t.Cleanup(func() { gin.DefaultWriter = original })
	var queries atomic.Int32
	require.NoError(t, model.DB.Callback().Query().After("gorm:query").Register("count_mcp_reads", func(db *gorm.DB) {
		// GORM runs query callbacks in dry-run mode to build each JOIN subquery.
		if !db.DryRun {
			queries.Add(1)
		}
	}))
	for _, tc := range []struct{ tenant, outcome string }{
		{"tenant1", "tool_error"}, {"tenant2", "rpc_error"}, {"ok", "success"}, {"oversized", "unknown"},
	} {
		headers := map[string]string{"Authorization": "Bearer " + tc.tenant}
		server, err := mcp.NormalizeServer(mcp.ServerInput{Name: tc.tenant, URL: up.URL + "/" + tc.tenant, Enabled: true, AuthMode: "headers", Headers: &headers}, nil)
		require.NoError(t, err)
		require.NoError(t, mcp.CreateServers([]*model.MCPServer{server}))
		row := addConnection(t, user.Id, server)
		require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}))
		req := httptest.NewRequest("POST", "/mcp"+server.GatewayPath+"/"+server.ID, strings.NewReader(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"lookup","arguments":{"q":"sensitive-input"}}}`))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		logs.Reset()
		queries.Store(0)
		engine.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code)
		assert.EqualValues(t, 2, queries.Load(), "each call reads live credentials and live server access")
		assert.Contains(t, rec.Body.String(), "sensitive-result")
		logged := logs.String()
		assert.Contains(t, logged, `"tool_outcome":"`+tc.outcome+`"`)
		assert.Contains(t, logged, `"tool":"lookup"`)
		assert.Contains(t, logged, `"method":"tools/call"`)
		assert.Contains(t, logged, `"server_id":"`+server.ID+`"`)
		assert.Contains(t, logged, `"token_id":`)
		assert.NotContains(t, logged, "sensitive-")
		assert.NotContains(t, logged, "Bearer "+tc.tenant)
		assert.NotContains(t, logged, key)
	}
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, addresses, 4)
	assert.Equal(t, addresses[0], addresses[1], "requests to one origin should reuse TCP without sharing credentials")
}

func TestMCPRefreshSurvivesCallerCancellation(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	up.RotateRefresh = true
	up.Expires.Store(1)
	up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
	server := addServer(t, up.Resource, "oauth")
	complete(t, server, start(t, server, identity, up), up)
	up.Expires.Store(30)
	engine, key := gateway(t, user.Id)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/"+server.ID,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}`))
	req.Header.Set("Authorization", "Bearer "+key)
	done := make(chan struct{})
	go func() {
		defer close(done)
		engine.ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-up.refreshStarted:
	case <-done:
		t.Fatal("request returned before token rotation")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("canceled caller still waiting for the issuer")
	}
	close(up.refreshContinue)
	// Join the pending exchange or read its committed grant. A new token
	// with a 30s lifetime must not be refreshed immediately.
	for range 2 {
		res := invoke(engine, server.ID, key, "tools/list", "")
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	}
	assert.EqualValues(t, 1, up.Refreshes.Load())
	assert.EqualValues(t, 2, up.Calls.Load(), "the canceled call must never reach the tool")
}

func TestMCPInitialScopeSelection(t *testing.T) {
	for _, tc := range []struct {
		name, challenge, want string
		advertised            []string
	}{
		{"challenge wins", `scope="files:read files:list"`, "files:read files:list", []string{"files:read", "admin"}},
		{"resource fallback", "", "files:read files:list", []string{"files:read", "files:list"}},
		{"issuer default", "", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, identity := fixture(t)
			up := mockUpstream(t)
			up.PublicToolList = true
			up.ResourceScopes = tc.advertised
			up.AnonymousHandshake, up.ToolAuthStatus = true, http.StatusUnauthorized
			up.ToolChallenge = `Bearer resource_metadata="` + up.URL + `/protected-tools"`
			if tc.challenge != "" {
				up.ToolChallenge += ", " + tc.challenge
			}
			server := addServer(t, up.Resource, "auto")
			_, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
			require.NoError(t, err)
			engine, key := gateway(t, user.Id)
			res := invoke(engine, server.ID, key, "tools/call", "")
			require.Contains(t, res.Body.String(), "MCP_AUTHORIZATION_REQUIRED")
			flow := start(t, server, identity, up)
			u, err := url.Parse(flow.URL)
			require.NoError(t, err)
			assert.Equal(t, tc.want != "", u.Query().Has("scope"))
			assert.Equal(t, tc.want, u.Query().Get("scope"))
			complete(t, server, flow, up)
			assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", "").Code)
		})
	}
}

func TestMCPGatewayLookupFailures(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	server := addServer(t, up.Resource, "none")
	_, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	engine, key := gateway(t, user.Id)
	var failRead int
	require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register("simulate_gateway_outage", func(db *gorm.DB) {
		switch db.Statement.Model.(type) {
		case *model.Token:
			if failRead == 1 {
				db.AddError(errors.New("token lookup failure"))
			}
		case *model.MCPServer:
			if failRead == 2 {
				db.AddError(errors.New("server lookup failure"))
			}
		}
	}))
	for _, read := range []int{1, 2} {
		failRead = read
		req := httptest.NewRequest(http.MethodGet, "/mcp/"+server.ID, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Contains(t, rec.Body.String(), "MCP_DATABASE_UNAVAILABLE")
		assert.NotContains(t, rec.Body.String(), "lookup failure")
	}
	failRead = 0
	require.NoError(t, model.DB.Delete(user).Error)
	assert.Equal(t, http.StatusForbidden, invoke(engine, server.ID, key, "tools/list", "").Code)
	require.NoError(t, model.DB.Where("user_id = ?", user.Id).Delete(&model.Token{}).Error)
	assert.Equal(t, http.StatusUnauthorized, invoke(engine, server.ID, key, "tools/list", "").Code)
	assert.Zero(t, up.Calls.Load())
}

func TestMCPStreamLimitsAndRevocation(t *testing.T) {
	user, _ := fixture(t)
	t.Setenv("MCP_MAX_STREAMS_PER_USER", "1")
	t.Setenv("MCP_MAX_STREAMS_PER_SERVER", "1")
	t.Setenv("MCP_STREAM_RECHECK_INTERVAL", "1")
	t.Setenv("MCP_STREAM_IDLE_TIMEOUT", "60")
	var opened atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		opened.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": ready\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(up.Close)
	server := addServer(t, up.URL, "none")
	other := addServer(t, up.URL, "none")
	bob := &model.User{Username: "bob", AffCode: "bob", Status: common.UserStatusEnabled}
	require.NoError(t, model.DB.Create(bob).Error)
	for _, row := range []*model.MCPUserConnection{addConnection(t, user.Id, server), addConnection(t, user.Id, other), addConnection(t, bob.Id, server)} {
		require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}))
	}
	engine, key := gateway(t, user.Id)
	_, secondKey := gateway(t, user.Id)
	_, bobKey := gateway(t, bob.Id)
	gw := httptest.NewServer(engine)
	t.Cleanup(gw.Close)
	client := gw.Client()
	client.Timeout = 8 * time.Second
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, gw.URL+"/mcp/"+server.ID, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := client.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, 200, res.StatusCode)
	for _, tc := range []struct{ id, key string }{{other.ID, secondKey}, {server.ID, bobKey}} {
		denied := invoke(engine, tc.id, tc.key, "subscriptions/listen", "")
		assert.Equal(t, http.StatusTooManyRequests, denied.Code)
		assert.NotEmpty(t, denied.Header().Get("Retry-After"))
	}
	assert.Equal(t, http.StatusAccepted, invoke(engine, server.ID, key, "tools/list", "").Code)
	require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	assert.Equal(t, ": ready\n\n", string(body), "shutdown must not append a JSON error to an SSE response")
	assert.EqualValues(t, 1, opened.Load())
	assert.Equal(t, http.StatusAccepted, invoke(engine, server.ID, bobKey, "subscriptions/listen", "").Code)
	assert.Equal(t, http.StatusAccepted, invoke(engine, other.ID, secondKey, "subscriptions/listen", "").Code)
}

func TestMCPStreamIdleTimeoutAndSessionDelete(t *testing.T) {
	user, _ := fixture(t)
	t.Setenv("MCP_STREAM_IDLE_TIMEOUT", "1")
	t.Setenv("MCP_MAX_STREAMS_PER_USER", "1")
	t.Setenv("MCP_STREAM_RECHECK_INTERVAL", "60")
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 2 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, ": ready\n\n")
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
	}))
	t.Cleanup(up.Close)
	server := addServer(t, up.URL, "none")
	row := addConnection(t, user.Id, server)
	require.NoError(t, model.UpdateMCPConnection(row, map[string]any{"enabled": true}))
	engine, key := gateway(t, user.Id)
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		var body io.Reader
		if method == http.MethodDelete {
			server.Timeout = 1
			require.NoError(t, model.UpdateMCPServer(server, server.ManagementRevision()))
		} else {
			body = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"subscriptions/listen"}`)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		req := httptest.NewRequestWithContext(ctx, method, "/mcp/"+server.ID, body)
		req.Header.Set("Authorization", "Bearer "+key)
		res := httptest.NewRecorder()
		engine.ServeHTTP(res, req)
		require.NoError(t, ctx.Err())
		cancel()
		if method == http.MethodPost {
			assert.Equal(t, ": ready\n\n", res.Body.String())
		} else {
			assert.Equal(t, http.StatusGatewayTimeout, res.Code)
		}
	}
	assert.Equal(t, http.StatusAccepted, invoke(engine, server.ID, key, "subscriptions/listen", "").Code)
}

func TestMCPModernErrorsDoNotStartLegacyOrOAuthDiscovery(t *testing.T) {
	for _, tc := range []struct{ code, status int }{
		{-32020, 502}, {-32021, 502}, {-32022, 422},
	} {
		t.Run(strconv.Itoa(tc.code), func(t *testing.T) {
			_, identity := fixture(t)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "server/discover", r.Header.Get("Mcp-Method"))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"error":{"code":%d,"message":"upstream detail"}}`, tc.code)
			}))
			t.Cleanup(up.Close)
			server := addServer(t, up.URL, "auto")
			_, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
			var failure *mcp.Failure
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, tc.status, failure.Status)
			assert.NotContains(t, failure.Message, "upstream detail")
		})
	}
}

func TestMCPToolScopeDenialKeepsSessionAndHealth(t *testing.T) {
	user, identity := fixture(t)
	up := mockUpstream(t)
	up.PublicToolList = true
	up.AnonymousHandshake, up.ToolAuthStatus = true, http.StatusForbidden
	up.ToolChallenge = `Bearer error="insufficient_scope", resource_metadata="` + up.URL + `/protected-tools", scope="read write"`
	server := addServer(t, up.Resource, "auto")
	_, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	engine, key := gateway(t, user.Id)
	first := invoke(engine, server.ID, key, "tools/call", "")
	require.Contains(t, first.Body.String(), "MCP_AUTHORIZATION_REQUIRED")
	up.GrantedScope = "read"
	complete(t, server, start(t, server, identity, up), up)
	up.AnonymousHandshake = false
	session := invoke(engine, server.ID, key, "initialize", "").Header().Get("Mcp-Session-Id")
	require.NotEmpty(t, session)
	before, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	require.NoError(t, model.UpdateMCPConnection(before, map[string]any{"checked_at": 1700000000, "check_duration_ms": 12}))

	up.AnonymousHandshake = true
	up.RejectAccess.Store(true)
	up.ToolChallenge = `Bearer error="insufficient_scope", scope="write"`
	calls := up.ToolRequests.Load()
	denied := invoke(engine, server.ID, key, "tools/call", session)
	require.Equal(t, http.StatusForbidden, denied.Code)
	assert.Contains(t, denied.Body.String(), "MCP_UPSTREAM_FORBIDDEN")
	assert.Empty(t, denied.Header().Get("WWW-Authenticate"))
	assert.Equal(t, calls+1, up.ToolRequests.Load(), "the gateway must not replay the request")
	view, err := mcp.ConnectionStatus(user.Id, server)
	require.NoError(t, err)
	assert.Equal(t, "connected", view.Status)
	assert.Equal(t, "authorized", view.AuthorizationStatus)
	assert.Equal(t, "ok", view.CheckStatus)
	assert.EqualValues(t, 1700000000, view.CheckedAt)
	result, err := mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	assert.Empty(t, result.URL)
	up.RejectAccess.Store(false)
	assert.Equal(t, http.StatusOK, invoke(engine, server.ID, key, "tools/list", session).Code)
	assert.EqualValues(t, 1, up.Exchanges.Load())
	require.NoError(t, model.RemoveMCPConnection(user.Id, server.ID))
	_, err = mcp.StartDashboardConnection(t.Context(), server.ID, identity.AuthSessionIdentity)
	require.NoError(t, err)
	up.ToolChallenge = `Bearer error="insufficient_scope", resource_metadata="` + up.URL + `/protected-tools", scope="new:read"`
	response := invoke(engine, server.ID, key, "tools/call", "")
	require.Contains(t, response.Body.String(), "MCP_AUTHORIZATION_REQUIRED")
	u, err := url.Parse(start(t, server, identity, up).URL)
	require.NoError(t, err)
	assert.Equal(t, "new:read", u.Query().Get("scope"))
}

func TestMCPManagementReadOutage(t *testing.T) {
	p := partner(t)
	server := addServer(t, "https://example.org/mcp", "none")
	path := partnerBase + "/connections/" + server.ID
	p.request("GET", path, p.key, "", 200)
	var blocked reflect.Type
	require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register("management_read_failure", func(db *gorm.DB) {
		if db.Statement.Schema != nil && db.Statement.Schema.ModelType == blocked {
			db.AddError(errors.New("temporary database read failure"))
		}
	}))
	for _, table := range []reflect.Type{
		reflect.TypeFor[model.Token](), reflect.TypeFor[model.UserOAuthBinding](),
		reflect.TypeFor[model.CustomOAuthProvider](), reflect.TypeFor[model.MCPServer](),
		reflect.TypeFor[model.MCPUserConnection](),
	} {
		blocked = table
		resp := p.request("GET", path, p.key, "", 503)
		assert.Contains(t, resp.Body.String(), "MCP_DATABASE_UNAVAILABLE", table.Name())
		assert.NotContains(t, resp.Body.String(), "temporary database read failure")
		assert.Equal(t, "2", resp.Header().Get("Retry-After"))
	}
	blocked = reflect.TypeFor[model.CustomOAuthProvider]()
	p.request("POST", path+"/authorize", p.admin, partnerAuthorization, 503)
	blocked = nil
	p.request("GET", path, p.key, "", 200)
	p.request("GET", partnerBase+"/connections/missing1", p.key, "", 404)
	require.NoError(t, model.DB.Where("user_id = ?", p.user.Id).Delete(&model.UserOAuthBinding{}).Error)
	p.request("GET", path, p.key, "", 403)
}

func TestMCPDashboardConnectUsesOneNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		want          []string
		status        int
		reason        string
	}{
		{"modern", "", []string{"server/discover", "tools/list"}, 200, ""},
		{"legacy", "2025-06-18", []string{"server/discover", "initialize", "notifications/initialized", "tools/list", "DELETE"}, 200, ""},
		{"unsupported", "2024-11-05", []string{"server/discover", "initialize", "DELETE"}, 422, "unsupported_version"},
		{"overloaded", "", []string{"server/discover", "tools/list"}, 429, "rate_limited"},
		{"timeout", "", []string{"server/discover", "tools/list"}, 504, "timeout"},
		{"unavailable", "", []string{"server/discover", "tools/list"}, 503, "upstream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := partner(t)
			var mu sync.Mutex
			var calls []string
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				method := r.Header.Get("Mcp-Method")
				if r.Method == http.MethodDelete {
					method = "DELETE"
				}
				calls = append(calls, method)
				if tc.version != "" && method != "server/discover" && method != "initialize" {
					assert.Equal(t, "test-session", r.Header.Get("Mcp-Session-Id"))
					if tc.status == 200 {
						assert.Equal(t, tc.version, r.Header.Get("Mcp-Protocol-Version"))
					}
				}
				w.Header().Set("Content-Type", "application/json")
				switch method {
				case "server/discover":
					if tc.version != "" {
						w.WriteHeader(400)
						return
					}
					fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}}`)
				case "initialize":
					w.Header().Set("Mcp-Session-Id", "test-session")
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":%q,"serverInfo":{"name":"test","version":"1"},"capabilities":{"tools":{}}}}`, tc.version)
				case "notifications/initialized":
					w.WriteHeader(202)
				case "tools/list":
					if tc.status != 200 {
						w.Header().Set("Retry-After", "18")
						w.WriteHeader(tc.status)
						fmt.Fprint(w, "private upstream details")
						return
					}
					fmt.Fprint(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
				case "DELETE":
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected upstream method %q", method)
					w.WriteHeader(405)
				}
			}))
			t.Cleanup(up.Close)
			server := addServer(t, up.URL, "auto")
			response := p.request("POST", "/api/mcp/connections/"+server.ID, p.session, "{}", tc.status)
			mu.Lock()
			assert.Equal(t, tc.want, calls)
			mu.Unlock()
			list := p.request("GET", "/api/mcp/connections", p.session, "", 200)
			var page struct{ Data mcp.ServerPage }
			require.NoError(t, common.Unmarshal(list.Body.Bytes(), &page))
			require.Len(t, page.Data.Items, 1)
			view := page.Data.Items[0]
			assert.Positive(t, view.CheckedAt)
			require.NotNil(t, view.CheckDurationMS)
			assert.GreaterOrEqual(t, *view.CheckDurationMS, int64(0))
			assert.Equal(t, tc.reason, view.CheckError)
			assert.NotContains(t, list.Body.String(), "private upstream details")
			if tc.status == 200 {
				assert.Contains(t, response.Body.String(), `"checked":true`)
				assert.Equal(t, "ok", view.CheckStatus)
				assert.Equal(t, "connected", view.Status)
				p.request("POST", "/api/mcp/connections/"+server.ID, p.session, "{}", 200)
				mu.Lock()
				assert.Equal(t, tc.want, calls, "an unchanged connection needs no new negotiation")
				mu.Unlock()
			} else {
				assert.Equal(t, "error", view.CheckStatus)
				if tc.status == 422 {
					assert.Equal(t, "disconnected", view.Status)
				} else {
					assert.Equal(t, "connected", view.Status)
					if tc.status == 429 || tc.status == 503 {
						assert.Equal(t, "18", response.Header().Get("Retry-After"))
					}
				}
			}
		})
	}
}

func TestMCPRefreshWaitsForClaimAndRevalidates(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprintf("revoke_key=%t", revoke), func(t *testing.T) {
			user, proof := fixture(t)
			up := mockUpstream(t)
			up.Expires.Store(1)
			server := addServer(t, up.Resource, "oauth")
			complete(t, server, start(t, server, proof, up), up)
			engine, key := gateway(t, user.Id)
			_, waiterKey := gateway(t, user.Id)
			// Let an independent revision own the refresh, as another instance would.
			up.Expires.Store(3600)
			up.refreshStarted, up.refreshContinue = make(chan struct{}), make(chan struct{})
			var release sync.Once
			resume := func() { release.Do(func() { close(up.refreshContinue) }) }
			defer resume()
			first := make(chan *httptest.ResponseRecorder, 1)
			go func() { first <- invoke(engine, server.ID, key, "tools/list", "") }()
			select {
			case <-up.refreshStarted:
			case early := <-first:
				t.Fatalf("refresh ended with %d", early.Code)
			}
			require.NoError(t, model.PauseMCPConnection(user.Id, server.ID))
			_, err := mcp.StartDashboardConnection(t.Context(), server.ID, proof.AuthSessionIdentity)
			require.NoError(t, err)
			contended := make(chan struct{}, 1)
			require.NoError(t, model.DB.Callback().Update().After("gorm:commit_or_rollback_transaction").Register("peer_refresh", func(tx *gorm.DB) {
				if tx.RowsAffected == 0 && tx.Error == nil {
					select {
					case contended <- struct{}{}:
					default:
					}
				}
			}))
			second := make(chan *httptest.ResponseRecorder, 1)
			go func() { second <- invoke(engine, server.ID, waiterKey, "tools/call", "") }()
			select {
			case <-contended:
			case early := <-second:
				t.Fatalf("waiter ended with %d", early.Code)
			}
			if revoke {
				require.NoError(t, model.DB.Model(&model.Token{}).Where(map[string]any{"key": strings.TrimPrefix(waiterKey, "sk-")}).Update("status", common.TokenStatusDisabled).Error)
			}
			resume()
			assert.Equal(t, 403, (<-first).Code)
			response := <-second
			assert.EqualValues(t, 1, up.Refreshes.Load())
			if revoke {
				assert.Equal(t, 401, response.Code)
				assert.Zero(t, up.Calls.Load())
			} else {
				assert.Equal(t, 200, response.Code)
				assert.EqualValues(t, 1, up.Calls.Load())
			}
		})
	}
}

func TestMCPCheckRefreshPendingPreservesHealth(t *testing.T) {
	user, proof := fixture(t)
	up := mockUpstream(t)
	up.Expires.Store(1)
	server := addServer(t, up.Resource, "oauth")
	complete(t, server, start(t, server, proof, up), up)
	row, err := model.GetMCPConnection(user.Id, server.ID)
	require.NoError(t, err)
	require.NoError(t, model.UpdateMCPConnection(row, map[string]any{
		"refresh_claim": uuid.NewString(), "refresh_until": time.Now().Unix() + 45,
		"checked_at": 1700000000, "check_duration_ms": 15,
	}))
	engine := gin.New()
	router.SetMCPRouter(engine)
	res := httptest.NewRecorder()
	engine.ServeHTTP(res, dashboardCheckRequest(t, proof.AuthSessionIdentity, server.ID))
	assert.Equal(t, 503, res.Code)
	assert.Contains(t, res.Body.String(), "MCP_REFRESH_PENDING")
	assert.Equal(t, "2", res.Header().Get("Retry-After"))
	view, err := mcp.ConnectionStatus(user.Id, server)
	require.NoError(t, err)
	assert.Equal(t, "ok", view.CheckStatus)
	assert.EqualValues(t, 1700000000, view.CheckedAt)
	require.NotNil(t, view.CheckDurationMS)
	assert.EqualValues(t, 15, *view.CheckDurationMS)
	assert.Zero(t, up.Refreshes.Load())
	assert.Zero(t, up.Calls.Load())
}
