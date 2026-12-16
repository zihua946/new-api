package mcp

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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
