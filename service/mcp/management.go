package mcp

import (
	"crypto/rand"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/google/uuid"
	"golang.org/x/net/http/httpguts"
	"gorm.io/gorm"
)

type ServerInput struct {
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Type        string             `json:"type"`
	URL         string             `json:"url"`
	AuthMode    string             `json:"auth_mode"`
	Timeout     int                `json:"timeout"`
	Enabled     bool               `json:"enabled"`
	Revision    string             `json:"revision"`
	Headers     *map[string]string `json:"headers"`
	Client      *OAuthClient       `json:"oauth_client"`
}

type ServerView struct {
	Headers             map[string]string `json:"headers,omitempty"`
	ID                  string            `json:"id"`
	Source              string            `json:"source"`
	Description         string            `json:"description"`
	AuthorizationStatus string            `json:"authorization_status"`
	CheckStatus         string            `json:"check_status"`
	CheckedAt           int64             `json:"checked_at,omitempty"`
	CheckDurationMS     *int64            `json:"check_duration_ms,omitempty"`
	CheckError          string            `json:"check_error,omitempty"`
	HeaderNames         []string          `json:"header_names,omitempty"`
	Name                string            `json:"name"`
	Type                string            `json:"type"`
	GatewayURL          string            `json:"gateway_url"`
	Status              string            `json:"status"`
	URL                 string            `json:"url,omitempty"`
	AuthMode            string            `json:"auth_mode,omitempty"`
	Timeout             int               `json:"timeout,omitempty"`
	Enabled             bool              `json:"enabled"`
	Revision            string            `json:"revision,omitempty"`
	HasHeaders          bool              `json:"has_headers"`
	HasConnection       bool              `json:"has_connection"`
	HasClient           bool              `json:"has_client"`
}

type ServerPage struct {
	Items     []ServerView `json:"items"`
	Total     int64        `json:"total"`
	MineTotal int64        `json:"mine_total"`
}

func ListServers(userID int, scope string, page int, search string) (*ServerPage, error) {
	base, err := PublicURL()
	if err != nil {
		return nil, err
	}
	query := model.DB.Model(&model.MCPServer{})
	membership := model.DB.Model(&model.MCPUserConnection{}).Select("server_id").Where("user_id = ?", userID)
	mine := model.DB.Model(&model.MCPServer{}).Where("id IN (?) AND (owner_user_id = 0 OR owner_user_id = ?)", membership, userID)
	switch scope {
	case "mine":
		query = mine.Session(&gorm.Session{})
	case "admin":
		query = query.Where("owner_user_id = 0")
	default:
		query = query.Where("owner_user_id = 0 AND enabled = ?", true)
	}
	if search != "" {
		query = query.Where("name LIKE ?", "%"+search+"%")
	}
	result := &ServerPage{Items: []ServerView{}}
	if err = mine.Count(&result.MineTotal).Error; err != nil {
		return nil, DatabaseUnavailable()
	}
	if scope == "mine" && search == "" {
		result.Total = result.MineTotal
	} else if err = query.Count(&result.Total).Error; err != nil {
		return nil, DatabaseUnavailable()
	}
	var servers []model.MCPServer
	if err = query.Order("owner_user_id DESC, created_at DESC, id").Offset((page - 1) * 50).Limit(50).Find(&servers).Error; err != nil {
		return nil, DatabaseUnavailable()
	}
	ids := make([]string, 0, len(servers))
	for _, server := range servers {
		ids = append(ids, server.ID)
	}
	var connections []model.MCPUserConnection
	if len(ids) > 0 && scope != "admin" {
		if err = model.DB.Where("user_id = ? AND server_id IN ?", userID, ids).Find(&connections).Error; err != nil {
			return nil, DatabaseUnavailable()
		}
	}
	byServer := make(map[string]*model.MCPUserConnection, len(connections))
	for i := range connections {
		byServer[connections[i].ServerID] = &connections[i]
	}
	for i := range servers {
		view := serverView(&servers[i], byServer[servers[i].ID], base)
		if scope == "admin" || servers[i].OwnerUserID == userID {
			view.URL, view.AuthMode, view.Timeout, view.Revision = servers[i].URL, servers[i].AuthMode, servers[i].Timeout, servers[i].ManagementRevision()
			view.HasHeaders, view.HasClient = servers[i].HeadersCipher != "", servers[i].ClientCipher != ""
		}
		result.Items = append(result.Items, view)
	}
	return result, nil
}

func serverView(server *model.MCPServer, row *model.MCPUserConnection, base string) ServerView {
	view := ServerView{ID: server.ID, Name: server.Name, Description: server.Description, Source: "marketplace", Type: "streamable-http", GatewayURL: base + "/mcp" + server.GatewayPath + "/" + server.ID,
		Enabled: server.Enabled, Status: "disconnected", AuthorizationStatus: "unauthorized", CheckStatus: "unknown"}
	if server.OwnerUserID != 0 {
		view.Source = "personal"
	}
	if row != nil {
		view.HasConnection = true
		// Older versions recorded a tool's request for more permissions as a
		// failed health check even when the connection still had a valid grant.
		obsoleteCheck := row.CheckError == "authorization" && row.GrantCipher != ""
		if row.CheckedAt > 0 && row.ServerRevision == server.Revision && !obsoleteCheck {
			view.CheckedAt, view.CheckDurationMS = row.CheckedAt, row.CheckDurationMS
			view.CheckStatus = "ok"
			if row.CheckError != "" {
				view.CheckStatus = "error"
				switch row.CheckError {
				case "timeout", "rate_limited", "upstream", "unsupported_version", "protocol", "access_denied", "authorization":
					view.CheckError = row.CheckError
				default:
					view.CheckError = "failed"
				}
			}
		}
		if row.AuthStatus == "reauthorize" {
			view.AuthorizationStatus = "reauthorize"
		}
		if row.AuthStatus == "none" || row.AuthStatus == "" && row.Enabled && row.GrantCipher == "" {
			view.AuthorizationStatus = "not_required"
		}
		if row.GrantCipher != "" {
			view.AuthorizationStatus = "authorized"
			var grant OAuthGrant
			if open(row.GrantCipher, "grant:"+row.ID, &grant) != nil || grant.state(time.Now()) == grantReauthorizationRequired {
				view.AuthorizationStatus = "reauthorize"
			}
		}
		if row.ServerRevision != server.Revision {
			// A membership without a connection has no prior access to renew.
			if row.Enabled || row.AuthStatus != "" || row.GrantCipher != "" {
				view.AuthorizationStatus = "reauthorize"
			}
		}
		if view.AuthorizationStatus == "authorized" || view.AuthorizationStatus == "not_required" {
			view.Status = "paused"
			if row.Enabled {
				view.Status = "connected"
			}
		}
		if view.AuthorizationStatus == "reauthorize" {
			view.Status = "reauthorize"
		}
	}
	if !server.Enabled {
		view.Status = "unavailable"
	}
	return view
}

// ownerID is zero for the administrator's catalog, or the authenticated owner.
func ServerDetails(id string, ownerID int) (*ServerView, error) {
	server, err := model.GetMCPServer(id)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, DatabaseUnavailable()
	}
	if err != nil || server.OwnerUserID != ownerID {
		return nil, gorm.ErrRecordNotFound
	}
	base, err := PublicURL()
	if err != nil {
		return nil, err
	}
	view := serverView(server, nil, base)
	view.URL, view.AuthMode, view.Timeout, view.Revision = server.URL, server.AuthMode, server.Timeout, server.ManagementRevision()
	view.HasHeaders, view.HasClient = server.HeadersCipher != "", server.ClientCipher != ""
	if server.HeadersCipher != "" {
		var headers map[string]string
		if err = open(server.HeadersCipher, "headers:"+server.ID, &headers); err != nil {
			return nil, err
		}
		view.Headers = headers
		for name := range headers {
			view.HeaderNames = append(view.HeaderNames, name)
		}
		slices.Sort(view.HeaderNames)
	}
	return &view, nil
}

func NormalizeServer(input ServerInput, existing *model.MCPServer) (*model.MCPServer, error) {
	input.Name, input.URL = strings.TrimSpace(input.Name), strings.TrimSpace(input.URL)
	input.Description = strings.TrimSpace(input.Description)
	if utf8.RuneCountInString(input.Description) > 500 {
		return nil, fail(400, "MCP description must not exceed 500 characters.")
	}
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 200 {
		return nil, fail(400, "MCP server name must contain 1 to 200 characters.")
	}
	if input.Type != "" && input.Type != "streamable-http" && input.Type != "http" {
		return nil, fail(400, "Only Streamable HTTP MCP servers are supported.")
	}
	if _, err := endpoint(input.URL); err != nil {
		return nil, err
	}
	if input.Timeout == 0 {
		input.Timeout = 60
	}
	if input.Timeout < 1 || input.Timeout > 600 {
		return nil, fail(400, "MCP timeout must be between 1 and 600 seconds.")
	}
	if input.AuthMode == "" {
		input.AuthMode = "auto"
	}
	if !slices.Contains([]string{"auto", "oauth", "headers", "none"}, input.AuthMode) {
		return nil, fail(400, "Invalid MCP authentication mode.")
	}
	server := &model.MCPServer{ID: strings.ToLower(rand.Text()[:8]), GatewayPath: gatewayPath(input.URL)}
	if existing != nil {
		*server = *existing
	}
	if existing != nil && (existing.URL != input.URL || existing.AuthMode != input.AuthMode) {
		server.HeadersCipher, server.ClientCipher = "", ""
	}
	server.Name, server.URL, server.AuthMode, server.Timeout, server.Enabled = input.Name, input.URL, input.AuthMode, input.Timeout, input.Enabled
	server.Description = input.Description
	if input.Headers != nil {
		headers := make(map[string]string)
		for name, value := range *input.Headers {
			name = http.CanonicalHeaderKey(strings.TrimSpace(name))
			if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) || len(value) > 8192 || len(headers) >= 32 ||
				slices.Contains([]string{"Host", "Cookie", "Content-Length", "Content-Type", "Accept", "Connection", "Transfer-Encoding", "Upgrade", "Trailer", "Te", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection", "Forwarded", "Origin"}, name) || strings.HasPrefix(name, "Mcp-") || strings.HasPrefix(name, "X-Forwarded-") || strings.HasPrefix(name, "Sec-") {
				return nil, fail(400, "Invalid or reserved MCP header.")
			}
			if _, exists := headers[name]; exists {
				return nil, fail(400, "Duplicate MCP header.")
			}
			headers[name] = value
		}
		var saved map[string]string
		if open(server.HeadersCipher, "headers:"+server.ID, &saved) != nil || !maps.Equal(saved, headers) {
			server.HeadersCipher = ""
			if len(headers) > 0 {
				var err error
				server.HeadersCipher, err = seal(headers, "headers:"+server.ID)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	if input.Client != nil {
		if input.Client.ID == "" {
			server.ClientCipher = ""
		} else {
			if _, err := endpoint(input.Client.Issuer); err != nil {
				return nil, err
			}
			if len(input.Client.ID) > 4096 || len(input.Client.Secret) > 8192 || !slices.Contains([]string{"none", "client_secret_post", "client_secret_basic"}, input.Client.Method) || input.Client.Method != "none" && input.Client.Secret == "" {
				return nil, fail(400, "Invalid MCP OAuth client configuration.")
			}
			input.Client.Registered = false
			var saved OAuthClient
			if open(server.ClientCipher, "client:"+server.ID, &saved) != nil || saved != *input.Client {
				var err error
				server.ClientCipher, err = seal(input.Client, "client:"+server.ID)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	if input.AuthMode == "oauth" && server.HeadersCipher != "" {
		var headers map[string]string
		if err := open(server.HeadersCipher, "headers:"+server.ID, &headers); err != nil {
			return nil, err
		}
		if headers["Authorization"] != "" {
			return nil, fail(400, "OAuth mode cannot use a shared Authorization header.")
		}
	}
	// Availability and timeout are live operational settings. Only changes to
	// the upstream identity or credentials invalidate existing user grants.
	if existing == nil || server.URL != existing.URL || server.AuthMode != existing.AuthMode ||
		server.HeadersCipher != existing.HeadersCipher || server.ClientCipher != existing.ClientCipher {
		server.Revision = uuid.NewString()
	}
	return server, nil
}

func ImportServers(data []byte) ([]*model.MCPServer, error) {
	var config struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if common.Unmarshal(data, &config) != nil || len(config.Servers) == 0 || len(config.Servers) > 50 {
		return nil, fail(400, "Provide a JSON mcpServers object containing 1 to 50 servers.")
	}
	rows := make([]*model.MCPServer, 0, len(config.Servers))
	for name, values := range config.Servers {
		for key := range values {
			if !slices.Contains([]string{"type", "url", "headers", "timeout"}, key) {
				return nil, fail(400, "Unsupported MCP configuration field.")
			}
		}
		encoded, err := common.Marshal(values)
		if err != nil {
			return nil, err
		}
		var input ServerInput
		if common.Unmarshal(encoded, &input) != nil {
			return nil, fail(400, "Invalid MCP configuration.")
		}
		input.Name, input.Enabled = name, true

		row, err := NormalizeServer(input, nil)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func CreateServers(rows []*model.MCPServer) error {
	if len(rows) == 0 {
		return nil
	}
	var err error
	for range 8 {
		err = model.DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
			for _, server := range rows {
				if server.OwnerUserID == 0 {
					continue
				}
				row := model.MCPUserConnection{ID: uuid.NewString(), UserID: server.OwnerUserID, ServerID: server.ID, ServerRevision: server.Revision, Revision: uuid.NewString()}
				if err := tx.Create(&row).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			return nil
		}
		// Retry only an actual ID collision after rolling back the entire batch.
		// A pre-insert lookup alone cannot protect concurrent creators.
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		var existing []string
		if lookupErr := model.DB.Model(&model.MCPServer{}).Where("id IN ?", ids).Pluck("id", &existing).Error; lookupErr != nil {
			return err
		}
		used := make(map[string]bool, len(existing)+len(rows))
		for _, id := range existing {
			used[id] = true
		}
		collision := false
		for _, row := range rows {
			if used[row.ID] {
				if rekeyErr := replaceServerID(row, strings.ToLower(rand.Text()[:8])); rekeyErr != nil {
					return rekeyErr
				}
				collision = true
			}
			used[row.ID] = true
		}
		if !collision {
			return err
		}
	}
	return err
}

// ConnectionStatus never includes upstream configuration or credentials.
func ConnectionStatus(userID int, server *model.MCPServer) (ServerView, error) {
	base, err := PublicURL()
	if err != nil {
		return ServerView{}, err
	}
	row, err := model.GetMCPConnection(userID, server.ID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row = nil
	} else if err != nil {
		return ServerView{}, DatabaseUnavailable()
	}
	return serverView(server, row, base), nil
}
