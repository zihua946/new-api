package mcp

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOAuthGrantState(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for _, tc := range []struct {
		name                        string
		expiresAt                   int64
		withoutRefresh, withRefresh oauthGrantState
	}{
		{"no expiry", 0, grantValid, grantValid},
		{"31 seconds left", now.Unix() + 31, grantValid, grantValid},
		{"30 seconds left", now.Unix() + 30, grantValid, grantRefreshRequired},
		{"last second", now.Unix() + 1, grantValid, grantRefreshRequired},
		{"at expiry", now.Unix(), grantReauthorizationRequired, grantRefreshRequired},
		{"past expiry", now.Unix() - 1, grantReauthorizationRequired, grantRefreshRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := OAuthGrant{AccessToken: "access", ExpiresAt: tc.expiresAt}
			assert.Equal(t, tc.withoutRefresh, grant.state(now))
			grant.RefreshToken = "refresh"
			assert.Equal(t, tc.withRefresh, grant.state(now))
		})
	}
	grant := OAuthGrant{RefreshToken: "refresh", ExpiresAt: now.Unix() + 1}
	assert.Equal(t, grantReauthorizationRequired, grant.state(now), "missing access token")
}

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
			client := registrationResponse{RegistrationURI: tc.target, RegistrationToken: "private-management-token"}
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
