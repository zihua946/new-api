package model

import (
	"context"
	"errors"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrMCPConflict = errors.New("MCP configuration changed. Reload and try again.")

// MCP secrets are encrypted by the service and never serialized to management APIs.
type MCPServer struct {
	ID            string    `json:"id" gorm:"type:varchar(36);primaryKey"`
	Name          string    `json:"name" gorm:"type:varchar(200);not null"`
	URL           string    `json:"url" gorm:"type:text;not null"`
	AuthMode      string    `json:"auth_mode" gorm:"type:varchar(16);not null"`
	Timeout       int       `json:"timeout"`
	Enabled       bool      `json:"enabled"`
	Revision      string    `json:"revision" gorm:"type:varchar(36);not null"`
	HeadersCipher string    `json:"-" gorm:"type:text"`
	ClientCipher  string    `json:"-" gorm:"type:text"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type MCPUserConnection struct {
	ID             string    `json:"-" gorm:"type:varchar(36);primaryKey"`
	UserID         int       `json:"-" gorm:"uniqueIndex:idx_mcp_user_server,priority:1"`
	ServerID       string    `json:"-" gorm:"type:varchar(36);uniqueIndex:idx_mcp_user_server,priority:2"`
	ServerRevision string    `json:"-" gorm:"type:varchar(36)"`
	Revision       string    `json:"-" gorm:"type:varchar(36)"`
	Enabled        bool      `json:"enabled"`
	GrantCipher    string    `json:"-" gorm:"type:text"`
	RefreshClaim   string    `json:"-" gorm:"type:varchar(36)"`
	RefreshUntil   int64     `json:"-" gorm:"type:bigint"`
	CreatedAt      time.Time `json:"-"`
	UpdatedAt      time.Time `json:"-"`
}

func GetMCPServer(id string) (*MCPServer, error) {
	var server MCPServer
	err := DB.First(&server, "id = ?", id).Error
	return &server, err
}

func GetMCPConnection(userID int, serverID string) (*MCPUserConnection, error) {
	var connection MCPUserConnection
	err := DB.Where("user_id = ? AND server_id = ?", userID, serverID).First(&connection).Error
	return &connection, err
}

func UpdateMCPServer(server *MCPServer, expected string) error {
	result := DB.Model(&MCPServer{}).Where("id = ? AND revision = ?", server.ID, expected).
		Select("name", "url", "auth_mode", "timeout", "enabled", "revision", "headers_cipher", "client_cipher").Updates(server)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrMCPConflict
	}
	return nil
}

// WithMCPClientRegistration serializes registration across replicas. Network work
// in update must have a bounded context; no user grants are changed on failure.
func WithMCPClientRegistration(ctx context.Context, id, revision string, update func(*MCPServer) (string, error)) (*MCPServer, error) {
	var current MCPServer
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			// Acquire SQLite's writer reservation before reading (it has no FOR UPDATE).
			if err := tx.Model(&MCPServer{}).Where("id = ?", id).UpdateColumn("revision", gorm.Expr("revision")).Error; err != nil {
				return err
			}
		}
		if err := lockForUpdate(tx).First(&current, "id = ?", id).Error; err != nil {
			return err
		}
		if current.Revision != revision || !current.Enabled {
			return ErrMCPConflict
		}
		encrypted, err := update(&current)
		if err != nil {
			return err
		}
		if encrypted == current.ClientCipher {
			return nil
		}
		updates := map[string]any{"client_cipher": encrypted}
		if current.ClientCipher != "" {
			current.Revision = uuid.NewString()
			updates["revision"] = current.Revision
			if err := tx.Model(&MCPUserConnection{}).Where("server_id = ?", id).Updates(map[string]any{
				"enabled": false, "grant_cipher": "", "revision": uuid.NewString(), "refresh_claim": "", "refresh_until": 0,
			}).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&MCPServer{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return err
		}
		current.ClientCipher = encrypted
		return nil
	})
	return &current, err
}

func DeleteMCPServer(id, revision string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		result := tx.Where("id = ? AND revision = ?", id, revision).Delete(&MCPServer{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrMCPConflict
		}
		return tx.Where("server_id = ?", id).Delete(&MCPUserConnection{}).Error
	})
}

// A new attempt invalidates callbacks and legacy MCP sessions from earlier grants.
func BeginMCPConnection(userID int, server *MCPServer) (*MCPUserConnection, error) {
	row := MCPUserConnection{ID: uuid.NewString(), UserID: userID, ServerID: server.ID,
		ServerRevision: server.Revision, Revision: uuid.NewString()}
	err := DB.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}, {Name: "server_id"}},
		DoUpdates: clause.Assignments(map[string]any{"server_revision": row.ServerRevision, "revision": row.Revision,
			"enabled": false, "grant_cipher": "", "refresh_claim": "", "refresh_until": 0, "updated_at": time.Now()})}).Create(&row).Error
	if err != nil {
		return nil, err
	}
	current, err := GetMCPConnection(userID, server.ID)
	if err != nil {
		return nil, err
	}
	if current.Revision != row.Revision {
		return nil, ErrMCPConflict
	}
	return current, nil
}

// Guard both the grant generation and the server configuration in the same write.
// No database lock is held while contacting an OAuth server.
func UpdateMCPConnection(row *MCPUserConnection, updates map[string]any) error {
	server := DB.Model(&MCPServer{}).Select("1").Where("id = ? AND revision = ? AND enabled = ?", row.ServerID, row.ServerRevision, true)
	query := DB.Model(&MCPUserConnection{}).Where("id = ? AND revision = ?", row.ID, row.Revision).Where("EXISTS (?)", server)
	if row.RefreshClaim != "" {
		query = query.Where("refresh_claim = ?", row.RefreshClaim)
	}
	result := query.Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrMCPConflict
	}
	return nil
}

func DisconnectMCPConnection(userID int, serverID string) error {
	return DB.Model(&MCPUserConnection{}).Where("user_id = ? AND server_id = ?", userID, serverID).
		Updates(map[string]any{"enabled": false, "grant_cipher": "", "revision": uuid.NewString(), "refresh_claim": "", "refresh_until": 0}).Error
}

// Pausing preserves credentials but invalidates pending callbacks and MCP sessions.
func PauseMCPConnection(userID int, serverID string) error {
	return DB.Model(&MCPUserConnection{}).Where("user_id = ? AND server_id = ?", userID, serverID).
		Updates(map[string]any{"enabled": false, "revision": uuid.NewString(), "refresh_claim": "", "refresh_until": 0}).Error
}
