package mcp

import (
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

// Keep credentials, paths, arguments and upstream messages out of the log.
type gatewayCall struct {
	RequestID      string `json:"request_id"`
	UserID         int    `json:"user_id,omitempty"`
	TokenID        int    `json:"token_id,omitempty"`
	ServerID       string `json:"server_id,omitempty"`
	Method         string `json:"method,omitempty"`
	ToolName       string `json:"tool_name,omitempty"`
	DurationMS     int64  `json:"duration_ms"`
	Status         int    `json:"http_status"`
	UpstreamStatus int    `json:"upstream_status,omitempty"`
	ErrorCode      string `json:"error_code,omitempty"`
}

func logLabel(s string) string {
	if len(s) > 128 || strings.HasPrefix(s, "sk-") {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./", r)) {
			return ""
		}
	}
	return s
}

func (call *gatewayCall) log(c *gin.Context, start time.Time) {
	call.DurationMS = time.Since(start).Milliseconds()
	call.Status = c.Writer.Status()
	call.ErrorCode = c.GetString("mcp_error_code")
	if line, err := common.Marshal(call); err == nil {
		common.SysLog(common.LogText("MCP gateway %s", line))
	}
}
