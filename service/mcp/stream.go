package mcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

// Recheck the original API key, owner and connection after waiting for a
// refresh and periodically during subscriptions. A normal grant rotation
// preserves the connection revision, so it does not interrupt existing streams.
type gatewayAccess struct {
	key, clientIP string
	tokenID       int
	connection    *model.MCPUserConnection
}

func (a gatewayAccess) revalidate(ctx context.Context, matchGrant bool) (*model.MCPServer, error) {
	user, token, err := gatewayPrincipal(ctx, a.clientIP, a.key)
	if err != nil {
		return nil, err
	}
	row := a.connection
	if user.Id != row.UserID || token.Id != a.tokenID {
		return nil, fail(403, "API key access is denied.")
	}
	server, current, err := model.GetMCPGatewayConnection(ctx, row.UserID, row.ServerID)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fail(503, databaseError)
	}
	if err != nil || !server.Enabled || server.Revision != row.ServerRevision || !current.Enabled ||
		current.ID != row.ID || current.Revision != row.Revision || current.ServerRevision != server.Revision {
		return nil, fail(403, "Authorize this MCP server again.")
	}
	if matchGrant && current.GrantCipher != row.GrantCipher {
		return nil, model.ErrMCPConflict
	}
	return server, nil
}

// One registry per gateway instance. Counters cover both stream transports,
// including time spent waiting for the first upstream response.
type streamLimits struct {
	mu                 sync.Mutex
	users              map[int]int
	servers            map[string]int
	perUser, perServer int
	idle, recheck      time.Duration
}

func newStreamLimits() *streamLimits {
	return &streamLimits{
		users: make(map[int]int), servers: make(map[string]int),
		perUser:   max(1, common.GetEnvOrDefault("MCP_MAX_STREAMS_PER_USER", 8)),
		perServer: max(1, common.GetEnvOrDefault("MCP_MAX_STREAMS_PER_SERVER", 128)),
		idle:      time.Duration(min(86400, max(1, common.GetEnvOrDefault("MCP_STREAM_IDLE_TIMEOUT", 300)))) * time.Second,
		recheck:   time.Duration(min(300, max(1, common.GetEnvOrDefault("MCP_STREAM_RECHECK_INTERVAL", 30)))) * time.Second,
	}
}

func (s *streamLimits) acquire(userID int, serverID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.users[userID] >= s.perUser || s.servers[serverID] >= s.perServer {
		return false
	}
	s.users[userID]++
	s.servers[serverID]++
	return true
}

func (s *streamLimits) release(userID int, serverID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[userID]--
	if s.users[userID] == 0 {
		delete(s.users, userID)
	}
	s.servers[serverID]--
	if s.servers[serverID] == 0 {
		delete(s.servers, serverID)
	}
}

func (a gatewayAccess) watch(ctx context.Context, cancel context.CancelCauseFunc, interval time.Duration, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, stop := context.WithTimeout(ctx, 5*time.Second)
			_, err := a.revalidate(check, false)
			stop()
			if err != nil {
				cancel(err)
				return
			}
		}
	}
}

// All upstream bytes, including SSE comments and heartbeats, count as activity.
type streamBody struct {
	io.ReadCloser
	timer  *time.Timer
	idle   time.Duration
	writer *http.ResponseController
}

func (s *streamBody) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if n > 0 {
		s.timer.Reset(s.idle)
		// Also bound slow downstream writes, which context cancellation alone
		// cannot interrupt once ReverseProxy is blocked writing a chunk.
		_ = s.writer.SetWriteDeadline(time.Now().Add(s.idle))
	}
	return n, err
}
