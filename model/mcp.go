package model

import (
	"context"
	"errors"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

const MCPEmbedSession = "mcp_embed_session"

var ErrMCPConflict = errors.New("MCP configuration changed. Reload and try again.")

// MCP secrets are encrypted by the service and never serialized to management APIs.
type MCPServer struct {
	ID            string    `json:"id" gorm:"type:varchar(36);primaryKey"`
	Name          string    `json:"name" gorm:"type:varchar(200);not null"`
	OwnerUserID   int       `json:"-" gorm:"not null;default:0;index"`
	Description   string    `json:"description" gorm:"type:text"`
	URL           string    `json:"url" gorm:"type:text;not null"`
	AuthMode      string    `json:"auth_mode" gorm:"type:varchar(16);not null"`
	Timeout       int       `json:"timeout"`
	Enabled       bool      `json:"enabled"`
	Revision      string    `json:"revision" gorm:"type:varchar(36);not null"`
	EditRevision  string    `json:"-" gorm:"type:varchar(36)"`
	HeadersCipher string    `json:"-" gorm:"type:text"`
	ClientCipher  string    `json:"-" gorm:"type:text"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ManagementRevision changes on every edit. Revision only changes when existing
// authorizations must expire; older rows retain their edit token after migration.
func (server *MCPServer) ManagementRevision() string {
	if server.EditRevision != "" {
		return server.EditRevision
	}
	return server.Revision
}

type MCPUserConnection struct {
	ID              string    `json:"-" gorm:"type:varchar(36);primaryKey"`
	UserID          int       `json:"-" gorm:"uniqueIndex:idx_mcp_user_server,priority:1"`
	ServerID        string    `json:"-" gorm:"type:varchar(36);uniqueIndex:idx_mcp_user_server,priority:2"`
	ServerRevision  string    `json:"-" gorm:"type:varchar(36)"`
	Revision        string    `json:"-" gorm:"type:varchar(36)"`
	Enabled         bool      `json:"enabled"`
	GrantCipher     string    `json:"-" gorm:"type:text"`
	ChallengeCipher string    `json:"-" gorm:"type:text"`
	AuthStatus      string    `json:"-" gorm:"type:varchar(16)"`
	RefreshClaim    string    `json:"-" gorm:"type:varchar(36)"`
	RefreshUntil    int64     `json:"-" gorm:"type:bigint"`
	CreatedAt       time.Time `json:"-"`
	UpdatedAt       time.Time `json:"-"`
}

func GetMCPServer(id string) (*MCPServer, error) {
	var server MCPServer
	err := DB.First(&server, "id = ?", id).Error
	return &server, err
}

// A private server is accessible only to its owner, including through the gateway.
func GetMCPServerForUser(id string, userID int) (*MCPServer, error) {
	var server MCPServer
	err := DB.Where("id = ? AND (owner_user_id = 0 OR owner_user_id = ?)", id, userID).First(&server).Error
	return &server, err
}

// EnsureMCPConnection adds a membership without changing an existing grant or
// enabled state and returns the server checked under the membership lock.
func EnsureMCPConnection(userID int, serverID string) (*MCPServer, *MCPUserConnection, error) {
	var server MCPServer
	var row MCPUserConnection
	err := DB.Transaction(func(tx *gorm.DB) error {
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			if err := tx.Model(&MCPServer{}).Where("id = ?", serverID).UpdateColumn("revision", gorm.Expr("revision")).Error; err != nil {
				return err
			}
		}
		if err := lockForUpdate(tx).Where("id = ? AND enabled = ? AND (owner_user_id = 0 OR owner_user_id = ?)", serverID, true, userID).First(&server).Error; err != nil {
			return err
		}
		row = MCPUserConnection{ID: uuid.NewString(), UserID: userID, ServerID: serverID, ServerRevision: server.Revision, Revision: uuid.NewString()}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}, {Name: "server_id"}}, DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		row = MCPUserConnection{}
		return tx.Where("user_id = ? AND server_id = ?", userID, serverID).First(&row).Error
	})
	return &server, &row, err
}

func RemoveMCPConnection(userID int, serverID string) error {
	return DB.Where("user_id = ? AND server_id = ?", userID, serverID).Delete(&MCPUserConnection{}).Error
}

func GetMCPConnection(userID int, serverID string) (*MCPUserConnection, error) {
	var connection MCPUserConnection
	err := DB.Where("user_id = ? AND server_id = ?", userID, serverID).First(&connection).Error
	return &connection, err
}

// GetMCPPrincipal reads the key and its live owner together. Both models retain
// GORM's soft-delete filters. Never log the bound API key, even on SQL errors.
func GetMCPPrincipal(ctx context.Context, key string) (*User, *Token, error) {
	return getMCPPrincipal(DB.WithContext(ctx), map[string]any{"key": key})
}

// Embedded sessions hold a key fingerprint and IDs, never a usable API key.
func GetMCPPrincipalByID(tokenID, userID int) (*User, *Token, error) {
	return getMCPPrincipal(DB, map[string]any{"tokens.id": tokenID, "tokens.user_id": userID})
}

func getMCPPrincipal(db *gorm.DB, filter map[string]any) (*User, *Token, error) {
	db = db.Session(&gorm.Session{Logger: db.Logger.LogMode(logger.Silent)})
	owners := db.Model(&User{}).Select("id", "status", "auth_version")
	var result struct {
		Token
		UserStatus  int
		AuthVersion int64
	}
	err := db.Model(&Token{}).
		Select("tokens.id, tokens.user_id, ?, tokens.status, tokens.expired_time, tokens.allow_ips, u.status AS user_status, u.auth_version", clause.Column{Table: "tokens", Name: "key"}).
		Joins("LEFT JOIN (?) AS u ON u.id = tokens.user_id", owners).
		Where(filter).Take(&result).Error
	user := &User{Id: result.UserId, Status: result.UserStatus, AuthVersion: result.AuthVersion}
	return user, &result.Token, err
}

// GetMCPGatewayConnection reads only the fields needed to forward a request.
// A missing membership leaves the connection empty, distinct from a hidden server.
func GetMCPGatewayConnection(ctx context.Context, userID int, serverID string) (*MCPServer, *MCPUserConnection, error) {
	db := DB.WithContext(ctx)
	connections := db.Model(&MCPUserConnection{}).
		Select("id", "server_id", "server_revision", "revision", "enabled", "auth_status", "grant_cipher", "refresh_claim").
		Where("user_id = ? AND server_id = ?", userID, serverID)
	var result struct {
		MCPServer
		Connection MCPUserConnection `gorm:"embedded;embeddedPrefix:conn_"`
	}
	err := db.Model(&MCPServer{}).
		Select(`mcp_servers.id, mcp_servers.url, mcp_servers.auth_mode,
			mcp_servers.timeout, mcp_servers.enabled, mcp_servers.revision, mcp_servers.headers_cipher,
			c.id AS conn_id, c.server_revision AS conn_server_revision, c.revision AS conn_revision,
			c.enabled AS conn_enabled, c.auth_status AS conn_auth_status, c.grant_cipher AS conn_grant_cipher, c.refresh_claim AS conn_refresh_claim`).
		Joins("LEFT JOIN (?) AS c ON c.server_id = mcp_servers.id", connections).
		Where("mcp_servers.id = ? AND (owner_user_id = 0 OR owner_user_id = ?)", serverID, userID).
		Take(&result).Error
	result.Connection.UserID, result.Connection.ServerID = userID, result.ID
	return &result.MCPServer, &result.Connection, err
}

func UpdateMCPServer(server *MCPServer, expected string) error {
	server.EditRevision = uuid.NewString()
	result := mcpManagementRevisionQuery(DB.Model(&MCPServer{}), server.ID, expected).
		Select("name", "description", "url", "auth_mode", "timeout", "enabled", "revision", "edit_revision", "headers_cipher", "client_cipher").Updates(server)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrMCPConflict
	}
	return nil
}

func mcpManagementRevisionQuery(tx *gorm.DB, id, revision string) *gorm.DB {
	return tx.Where("id = ? AND ((edit_revision <> '' AND edit_revision = ?) OR ((edit_revision IS NULL OR edit_revision = '') AND revision = ?))", id, revision, revision)
}

// WithMCPClientRegistration serializes registration across replicas using a
// short-lived auth flow. Hold a database lock only to reserve the flow, never
// while waiting for another replica or contacting the authorization server.
func WithMCPClientRegistration(ctx context.Context, id, revision string, update func(*MCPServer) (string, error)) (*MCPServer, error) {
	const purpose = "mcp_registration"
	var current MCPServer
	var claim *AuthFlow
	for delay := 50 * time.Millisecond; claim == nil; delay = min(delay*2, time.Second) {
		err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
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
			var count int64
			if err := tx.Model(&AuthFlow{}).Where("purpose = ? AND provider = ? AND expires_at > ?", purpose, id, time.Now()).Count(&count).Error; err != nil {
				return err
			}
			if count != 0 {
				return nil
			}
			var err error
			_, claim, err = createAuthFlowWithTx(tx, AuthFlowCreate{Purpose: purpose, Provider: id, ExpiresAt: time.Now().Add(30 * time.Second)})
			return err
		})
		if err != nil {
			return nil, err
		}
		if claim == nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	// Only the owner can release its claim, including after cancellation.
	defer func() {
		if claim != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			DB.WithContext(cleanup).Where("id = ? AND token_hash = ?", claim.Id, claim.TokenHash).Delete(&AuthFlow{})
		}
	}()
	encrypted, err := update(&current)
	if err != nil || encrypted == current.ClientCipher {
		return &current, err
	}
	expected := current.ManagementRevision()
	err = DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current.EditRevision = uuid.NewString()
		updates := map[string]any{"client_cipher": encrypted, "edit_revision": current.EditRevision}
		// Evicting a rejected registration affects future logins only. Each
		// grant contains its own client. A change of issuer still fences old grants.
		if current.ClientCipher != "" && encrypted != "" {
			current.Revision = uuid.NewString()
			updates["revision"] = current.Revision
		}
		// Compare the edit revision too: first registration preserves the
		// authorization revision, and must not overwrite an intervening edit.
		result := mcpManagementRevisionQuery(tx.Model(&MCPServer{}), id, expected).
			Where("revision = ? AND enabled = ?", revision, true).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrMCPConflict
		}
		result = tx.Where("id = ? AND token_hash = ? AND expires_at > ?", claim.Id, claim.TokenHash, time.Now()).Delete(&AuthFlow{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrMCPConflict
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	claim = nil
	current.ClientCipher = encrypted
	return &current, nil
}

func DeleteMCPServer(id, revision string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		result := mcpManagementRevisionQuery(tx, id, revision).Delete(&MCPServer{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrMCPConflict
		}
		return tx.Where("server_id = ?", id).Delete(&MCPUserConnection{}).Error
	})
}

func UpdateMCPConnection(row *MCPUserConnection, updates map[string]any) error {
	return updateMCPConnection(DB, row, updates)
}

func MCPEmbedMatch(session AuthSessionIdentity) AuthFlowMatch {
	return AuthFlowMatch{Purpose: MCPEmbedSession, UserId: session.UserID, SessionId: session.SessionID}
}

// A concurrent logout or expiry always wins over renewal.
func RenewMCPEmbed(proof string, session AuthSessionIdentity, expiry time.Time) error {
	result := applyAuthFlowMatch(DB.Model(&AuthFlow{}), proof, MCPEmbedMatch(session)).
		Where("consumed_at IS NULL AND expires_at > ?", time.Now()).Update("expires_at", expiry)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrAuthFlowInvalid
	}
	return nil
}

// Serialize callback completion with host logout and dashboard revocation.
// Only the final write is transactional, never the OAuth exchange.
func SaveMCPGrant(row *MCPUserConnection, session AuthSessionIdentity, proof, ciphertext string) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		if proof != "" {
			match := AuthFlowMatch{Purpose: MCPEmbedSession, UserId: row.UserID, SessionId: session.SessionID}
			var flow AuthFlow
			if err := applyAuthFlowMatch(lockForUpdate(tx), proof, match).First(&flow).Error; err != nil {
				return err
			}
			if flow.ConsumedAt != nil || !flow.ExpiresAt.After(time.Now()) {
				return ErrAuthFlowInvalid
			}
		}
		if err := ValidateAuthSessionWithTx(tx, session); err != nil {
			return err
		}
		return updateMCPConnection(tx, row, map[string]any{
			"enabled": true, "revision": uuid.NewString(), "grant_cipher": ciphertext, "challenge_cipher": "", "auth_status": "oauth",
		})
	})
}

// A refresh replaces the grant without changing the MCP session revision.
// A delayed denial must not disable a newer grant or interrupt rotation.
func RecordMCPAuthorizationChallenge(row *MCPUserConnection, challengeCipher string) error {
	query := DB.Where("enabled = ?", true)
	status := "oauth"
	if row.GrantCipher != "" {
		status = "reauthorize"
		query = query.Where("grant_cipher = ?", row.GrantCipher).
			Where("refresh_claim = ? OR refresh_claim IS NULL OR refresh_until < ?", "", time.Now().Unix())
	} else {
		query = query.Where("grant_cipher = ? OR grant_cipher IS NULL", "")
	}
	return updateMCPConnection(query, row, map[string]any{
		"enabled": false, "auth_status": status, "challenge_cipher": challengeCipher,
		"revision": uuid.NewString(), "refresh_claim": "", "refresh_until": 0,
	})
}

// Guard connection and server revisions in the same write, without holding a
// database lock while contacting an OAuth server.
func updateMCPConnection(tx *gorm.DB, row *MCPUserConnection, updates map[string]any) error {
	server := DB.Model(&MCPServer{}).Select("1").Where("id = ? AND revision = ? AND enabled = ?", row.ServerID, row.ServerRevision, true)
	query := tx.Model(&MCPUserConnection{}).Where("id = ? AND revision = ?", row.ID, row.Revision).Where("EXISTS (?)", server)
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

// FinishMCPRefresh saves credentials for the claimed grant even if access was
// paused/resumed while the issuer rotated its refresh token. Deleting authorization
// clears the claim; configuration changes invalidate the server revision.
// This write must never enable access or restore a previous connection revision.
func FinishMCPRefresh(ctx context.Context, row *MCPUserConnection, grantCipher string, rejected bool) error {
	if row.RefreshClaim == "" {
		return ErrMCPConflict
	}
	updates := map[string]any{"refresh_claim": "", "refresh_until": 0}
	if rejected {
		updates["revision"], updates["enabled"], updates["auth_status"] = uuid.NewString(), false, "reauthorize"
	} else {
		updates["grant_cipher"] = grantCipher
	}
	// An administrator can temporarily disable a server during rotation.
	// Persist the new refresh token even then. Callers recheck enabled before use.
	server := DB.Model(&MCPServer{}).Select("1").Where("id = ? AND revision = ?", row.ServerID, row.ServerRevision)
	result := DB.WithContext(ctx).Model(&MCPUserConnection{}).
		Where("id = ? AND server_revision = ? AND refresh_claim = ? AND grant_cipher = ?", row.ID, row.ServerRevision, row.RefreshClaim, row.GrantCipher).
		Where("EXISTS (?)", server).Updates(updates)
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
		Updates(map[string]any{"enabled": false, "grant_cipher": "", "revision": uuid.NewString(), "refresh_claim": "", "refresh_until": 0, "auth_status": "", "challenge_cipher": ""}).Error
}

// Pausing preserves credentials but invalidates pending callbacks and MCP sessions.
func PauseMCPConnection(userID int, serverID string) error {
	return DB.Model(&MCPUserConnection{}).Where("user_id = ? AND server_id = ?", userID, serverID).
		Updates(map[string]any{"enabled": false, "revision": uuid.NewString()}).Error
}
