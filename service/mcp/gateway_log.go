package mcp

import (
	"bytes"
	"io"
	"net/http"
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
	HTTPMethod     string `json:"http_method"`
	Method         string `json:"method,omitempty"`
	Tool           string `json:"tool,omitempty"`
	DurationMS     int64  `json:"duration_ms"`
	Status         int    `json:"http_status"`
	UpstreamStatus int    `json:"upstream_status,omitempty"`
	ErrorCode      string `json:"error_code,omitempty"`
	ToolOutcome    string `json:"tool_outcome,omitempty"`
	RPCError       *int   `json:"rpc_error_code,omitempty"`
	response       *observedResponse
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

// Observe small JSON and SSE results as ReverseProxy reads them. Never delay
// forwarding, read ahead, or treat an unrecognized HTTP 200 as a tool success.
const maxObservedResponse = 64 << 10

type observedResponse struct {
	io.ReadCloser
	data      []byte
	sse       bool
	complete  bool
	oversized bool
}

func (call *gatewayCall) observe(response *http.Response) {
	call.ToolOutcome = "unknown"
	kind := response.Header.Get("Content-Type")
	sse := strings.HasPrefix(kind, "text/event-stream")
	if (!sse && !strings.HasPrefix(kind, "application/json")) || response.ContentLength > maxObservedResponse {
		return
	}
	call.response = &observedResponse{ReadCloser: response.Body, sse: sse}
	response.Body = call.response
}

func (r *observedResponse) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if r.oversized {
		return n, err
	}
	if len(r.data)+n <= maxObservedResponse {
		r.data = append(r.data, p[:n]...)
		r.complete = err == io.EOF
	} else {
		r.data = nil
		r.oversized = true
	}
	return n, err
}

func (call *gatewayCall) classify(data, id []byte) bool {
	var reply struct {
		ID    common.RawMessage `json:"id"`
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
		Result *struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if len(id) == 0 || common.Unmarshal(data, &reply) != nil || !bytes.Equal(reply.ID, id) {
		return false
	}
	switch {
	case reply.Error != nil:
		call.ToolOutcome, call.RPCError = "rpc_error", &reply.Error.Code
	case reply.Result == nil:
		return false
	case reply.Result.IsError:
		call.ToolOutcome = "tool_error"
	default:
		call.ToolOutcome = "success"
	}
	return true
}

func (call *gatewayCall) log(c *gin.Context, start time.Time) {
	call.DurationMS = time.Since(start).Milliseconds()
	call.Status = c.Writer.Status()
	call.ErrorCode = c.GetString("mcp_error_code")
	if r := call.response; r != nil && r.complete {
		value, _ := c.Get("mcp_rpc_id")
		id, _ := value.(common.RawMessage)
		if r.sse {
			var event []byte
			for line := range bytes.SplitSeq(r.data, []byte("\n")) {
				line = bytes.TrimSuffix(line, []byte("\r"))
				if len(line) == 0 {
					if call.classify(event, id) {
						break
					}
					event = event[:0]
				} else if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
					event = append(event, data...)
					event = append(event, '\n')
				}
			}
		} else {
			call.classify(r.data, id)
		}
	}
	if line, err := common.Marshal(call); err == nil {
		common.SysLog(common.LogText("MCP gateway %s", line))
	}
}
