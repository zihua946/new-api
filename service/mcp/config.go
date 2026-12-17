package mcp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/setting/system_setting"
)

const MaxBody = 2 << 20
const databaseError = "Database error, please contact the administrator"

type Failure struct {
	Status     int
	RetryAfter int
	Message    string
	oauthError string
	challenge  *oauthChallenge
}

func (e *Failure) Error() string            { return e.Message }
func fail(status int, message string) error { return &Failure{Status: status, Message: message} }

// DatabaseUnavailable distinguishes a failed lookup from a revoked credential.
func DatabaseUnavailable() *Failure {
	return &Failure{Status: 503, Message: databaseError, RetryAfter: 2}
}

func Enabled() bool { return os.Getenv("MCP_ENABLED") == "true" }

func PublicURL() (string, error) {
	value := strings.TrimRight(os.Getenv("MCP_PUBLIC_BASE_URL"), "/")
	if value == "" {
		value = strings.TrimRight(system_setting.ServerAddress, "/")
	}
	u, err := endpoint(value)
	if err != nil || u.Path != "" || u.RawQuery != "" {
		return "", fail(503, "Configure the MCP public HTTPS origin.")
	}
	return value, nil
}

// Only canonical HTTPS origins are eligible for frame-ancestors and postMessage.
func EmbedOrigins() []string {
	var origins []string
	if Enabled() {
		for raw := range strings.SplitSeq(os.Getenv("MCP_EMBED_ALLOWED_ORIGINS"), ",") {
			origin, err := common.NormalizeOrigin(raw)
			if err == nil && strings.HasPrefix(origin, "https://") && !strings.ContainsAny(origin, ";'") {
				origins = append(origins, origin)
			}
		}
	}
	return origins
}

func AllowedOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	base, err := PublicURL()
	if err == nil && origin == base {
		return true
	}
	for value := range strings.SplitSeq(os.Getenv("MCP_ALLOWED_ORIGINS"), ",") {
		if value = strings.TrimSpace(value); value != "" && value == origin {
			return true
		}
	}
	return false
}

func encryption() (cipher.AEAD, error) {
	key, err := base64.StdEncoding.DecodeString(os.Getenv("MCP_ENCRYPTION_KEY"))
	if err != nil || len(key) != 32 {
		return nil, fail(503, "Configure a stable 32-byte MCP encryption key.")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func seal(value any, purpose string) (string, error) {
	box, err := encryption()
	if err != nil {
		return "", err
	}
	data, err := common.Marshal(value)
	if err != nil {
		return "", err
	}
	// Keep ciphertext within MySQL TEXT's limit, including nonce and GCM tag.
	if len(data) > 48000 {
		return "", fail(413, "MCP request is too large.")
	}
	nonce := make([]byte, box.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(box.Seal(nonce, nonce, data, []byte(purpose))), nil
}

func open(value, purpose string, result any) error {
	box, err := encryption()
	if err != nil {
		return err
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(data) < box.NonceSize() {
		return errors.New("invalid encrypted MCP credential")
	}
	plain, err := box.Open(nil, data[:box.NonceSize()], data[box.NonceSize():], []byte(purpose))
	if err != nil {
		return errors.New("invalid encrypted MCP credential")
	}
	return common.Unmarshal(plain, result)
}

func privateHost(host, allowed string) bool {
	for value := range strings.SplitSeq(allowed, ",") {
		if strings.EqualFold(strings.TrimSpace(value), host) {
			return true
		}
	}
	return false
}

func endpoint(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || len(value) > 4096 || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.ContainsAny(value, "\r\n\t ") {
		return nil, fail(400, "Invalid MCP endpoint.")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && os.Getenv("MCP_ALLOW_HTTP") == "true" && privateHost(u.Hostname(), os.Getenv("MCP_ALLOWED_PRIVATE_HOSTS"))) {
		return nil, fail(400, "MCP endpoints must use HTTPS.")
	}
	return u, nil
}

// ErrorCode gives clients a stable decision independent of localized messages.
func ErrorCode(status int, message string) string {
	switch message {
	case databaseError:
		return "MCP_DATABASE_UNAVAILABLE"
	case "MCP server is unavailable.":
		return "MCP_NOT_FOUND"
	case "MCP configuration changed. Reload and try again.":
		return "MCP_CONFLICT"
	case "MCP connection is paused.":
		return "MCP_CONNECTION_PAUSED"
	case "Authorize this MCP server in the marketplace first.", "Authorize this MCP server again.":
		return "MCP_AUTHORIZATION_REQUIRED"
	case "MCP upstream access denied.", "MCP authorization request was rejected.":
		return "MCP_UPSTREAM_FORBIDDEN"
	case "MCP authorization is refreshing. Retry shortly.":
		return "MCP_REFRESH_PENDING"
	case i18n.MsgMCPTokenRefreshed:
		return "MCP_TOKEN_REFRESHED"
	case i18n.MsgMCPSessionExpired:
		return "MCP_SESSION_EXPIRED"
	case "MCP authorization expired or could not be verified.":
		return "MCP_INVALID_REQUEST_TICKET"
	}
	switch status {
	case 401:
		return "MCP_UNAUTHORIZED"
	case 403:
		return "MCP_FORBIDDEN"
	case 404:
		return "MCP_NOT_FOUND"
	case 429:
		return "MCP_RATE_LIMITED"
	case 409:
		return "MCP_CONFLICT"
	case 400, 413, 422:
		return "MCP_INVALID_REQUEST"
	default:
		return "MCP_REQUEST_FAILED"
	}
}
