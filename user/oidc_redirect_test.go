package user

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func redirectConnection(more ...string) *OIDCConnection {
	c := NewOIDCConnection("acct", "acme", "https://idp.example.com", "client", "secret", "https://console.example.com/api/v1/oidc/acme/callback")
	c.AdditionalRedirectURIs = more
	return c
}

// TestRedirectURIForTakesTheOriginsOwnAddress: the origin of the page
// chooses among the connection's addresses by exact origin, and anything
// else gets redirect_uri.
func TestRedirectURIForTakesTheOriginsOwnAddress(t *testing.T) {
	const admin = "https://admin.example.com/api/v1/oidc/acme/callback"
	const local = "http://localhost:9900/api/v1/oidc/acme/callback"
	c := redirectConnection(admin, local)
	assert.NoError(t, c.Validate())
	for origin, want := range map[string]string{
		"https://admin.example.com":           admin,
		"https://ADMIN.example.com:443":       admin,
		"http://localhost:9900":               local,
		"https://console.example.com":         c.RedirectURI,
		"":                                    c.RedirectURI,
		"null":                                c.RedirectURI,
		"http://admin.example.com":            c.RedirectURI,
		"https://admin.example.com:8443":      c.RedirectURI,
		"https://admin.example.com.evil.test": c.RedirectURI,
		"https://evil.test":                   c.RedirectURI,
		"http://localhost":                    c.RedirectURI,
	} {
		assert.Equal(t, want, c.RedirectURIFor(origin), "%q", origin)
	}
	assert.True(t, c.HasRedirectURI(admin))
	assert.True(t, c.HasRedirectURI(c.RedirectURI))
	assert.False(t, c.HasRedirectURI("https://evil.test/callback"))
}

func TestAdditionalRedirectURIsAreChecked(t *testing.T) {
	for _, bad := range []string{
		"", "/callback", "admin.example.com/cb", "http://admin.example.com/cb", "http://localhost.evil.test/cb",
		"https://user@admin.example.com/cb", "https://admin.example.com/cb?a=1", "https://admin.example.com/cb#x",
		"javascript:alert(1)", "https://console.example.com:443/other",
	} {
		assert.Error(t, redirectConnection(bad).Validate(), "%q", bad)
	}
	assert.Error(t, redirectConnection("https://admin.example.com/a", "https://admin.example.com/b").Validate(), "two of one origin")
	var many []string
	for i := 0; i <= MaxAdditionalRedirectURIs; i++ {
		many = append(many, fmt.Sprintf("https://c%d.example.com/cb", i))
	}
	assert.Error(t, redirectConnection(many...).Validate())
	assert.NoError(t, redirectConnection(many[1:]...).Validate())
}
