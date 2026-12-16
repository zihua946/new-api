package mcp

import (
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/model"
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
// envelopes when retrying an insert collision.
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
