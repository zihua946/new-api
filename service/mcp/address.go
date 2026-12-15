package mcp

import (
	"crypto/rand"
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func validServerID(id string) bool {
	if len(id) != 8 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func gatewayPath(upstream string) string {
	u, err := url.Parse(upstream)
	if err != nil {
		return ""
	}
	path := strings.Trim(u.EscapedPath(), "/")
	if path == "mcp" {
		return ""
	}
	path = strings.TrimPrefix(path, "mcp/")
	if path == "" {
		return ""
	}
	for segment := range strings.SplitSeq(path, "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." {
			// Avoid public routes that browsers or reverse proxies normalize.
			return ""
		}
	}
	return "/" + path
}

// The credential encryption context includes the server ID. Rebind both
// envelopes before changing the ID, including when retrying an insert collision.
func replaceServerID(server *model.MCPServer, id string) error {
	headers, client := server.HeadersCipher, server.ClientCipher
	if headers != "" {
		var value map[string]string
		if err := open(headers, "headers:"+server.ID, &value); err != nil {
			return err
		}
		var err error
		headers, err = seal(value, "headers:"+id)
		if err != nil {
			return err
		}
	}
	if client != "" {
		var value OAuthClient
		if err := open(client, "client:"+server.ID, &value); err != nil {
			return err
		}
		var err error
		client, err = seal(value, "client:"+id)
		if err != nil {
			return err
		}
	}
	server.ID, server.HeadersCipher, server.ClientCipher = id, headers, client
	return nil
}

// MigrateServerAddresses replaces pre-release UUID server IDs atomically.
// Existing header connections are preserved; OAuth must authorize again because
// its callback and client metadata addresses contain the server ID.
func MigrateServerAddresses() error {
	return model.DB.Transaction(func(tx *gorm.DB) error {
		var servers []model.MCPServer
		if err := tx.Where("LENGTH(id) <> ?", 8).Find(&servers).Error; err != nil {
			return err
		}
		for _, server := range servers {
			oldID := server.ID
			for range 8 {
				id := strings.ToLower(rand.Text()[:8])
				var count int64
				if err := tx.Model(&model.MCPServer{}).Where("id = ?", id).Count(&count).Error; err != nil {
					return err
				}
				if count != 0 {
					continue
				}
				if err := replaceServerID(&server, id); err != nil {
					return err
				}
				break
			}
			if server.ID == oldID {
				return model.ErrMCPConflict
			}
			// A registered client still refers to the old callback. Drop only
			// gateway-managed registrations, retaining manually configured clients.
			if server.ClientCipher != "" {
				var client OAuthClient
				if err := open(server.ClientCipher, "client:"+server.ID, &client); err != nil {
					return err
				}
				if client.Registered || strings.HasSuffix(client.ID, "/api/mcp/oauth/client/"+oldID) {
					server.ClientCipher = ""
				}
			}
			result := tx.Model(&model.MCPServer{}).Where("id = ? AND revision = ?", oldID, server.Revision).
				Updates(map[string]any{"id": server.ID, "gateway_path": gatewayPath(server.URL),
					"headers_cipher": server.HeadersCipher, "client_cipher": server.ClientCipher})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return model.ErrMCPConflict
			}
			if err := tx.Model(&model.MCPUserConnection{}).Where("server_id = ? AND (grant_cipher <> ? OR auth_status = ?)", oldID, "", "oauth").
				Updates(map[string]any{"enabled": false, "grant_cipher": "", "revision": uuid.NewString(),
					"auth_status": "oauth", "challenge_cipher": "", "checked_at": 0, "check_duration_ms": nil, "check_error": "", "refresh_claim": "", "refresh_until": 0}).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.MCPUserConnection{}).Where("server_id = ?", oldID).Update("server_id", server.ID).Error; err != nil {
				return err
			}
			if err := tx.Where("purpose = ? AND provider = ?", flowPurpose, oldID).Delete(&model.AuthFlow{}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
