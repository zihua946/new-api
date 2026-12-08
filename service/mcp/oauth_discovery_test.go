package mcp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These transport boundaries need direct coverage: the integration fixture uses
// HTTP on loopback and cannot exercise HTTPS termination without altering trust roots.
func TestClientManagementTransportValidation(t *testing.T) {
	t.Setenv("MCP_ALLOW_HTTP", "false")
	for _, tc := range []struct{ name, target, want string }{
		{"https management", "https://sso.example/registration/123", "https://sso.example/registration/123"},
		{"TLS terminated registration", "http://sso.example/registration/123", "https://sso.example/registration/123"},
		{"different host", "http://evil.example/registration/123", ""},
		{"different port", "http://sso.example:8000/registration/123", ""},
		{"userinfo", "http://attacker@sso.example/registration/123", ""},
		{"fragment", "https://sso.example/registration/123#token", ""},
		{"relative URL", "/registration/123", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := OAuthClient{RegistrationURI: tc.target, RegistrationToken: "private-management-token"}
			err := validateClientManagement(&client, "https://sso.example/api/oauth/register?organization=example")
			if tc.want == "" {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), client.RegistrationToken)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, client.RegistrationURI)
		})
	}
}
