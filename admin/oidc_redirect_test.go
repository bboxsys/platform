package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestASignInReturnsToTheConsoleItStartedFrom: one connection serves two
// consoles. The Origin of the authorize request chooses the callback among
// the connection's own, the code exchange repeats it, and an address taken
// off the connection meanwhile ends the sign-in.
func TestASignInReturnsToTheConsoleItStartedFrom(t *testing.T) {
	f := newVaultFixture(t)
	const issuer = "https://idp.example.com"
	const first = "https://console.example.com/api/v1/oidc/acme/callback"
	const second = "https://admin.example.com/api/v1/oidc/acme/callback"
	idp := newSigningIdP(t, f.as, issuer)
	conn := user.NewOIDCConnection(f.tenant, "acme", issuer, "client-id", "client-secret", first)
	conn.AdditionalRedirectURIs = []string{second}
	require.NoError(t, f.as.Store().PutOIDCConnection(f.tenant, conn))

	authorize := func(origin string) url.Values {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/oidc/acme/authorize", strings.NewReader(`{"return_to":"/oauth/callback"}`))
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, r)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		var ans authorizeResponse
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &ans))
		u, err := url.Parse(ans.URL)
		require.NoError(t, err)
		return u.Query()
	}
	callback := func(q url.Values) string {
		t.Helper()
		idp.assert("client-id", "sub-1", "person@tenant.example.com", true, q.Get("nonce"))
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/oidc/acme/callback?code=c&state="+url.QueryEscape(q.Get("state")), nil))
		require.Equal(t, http.StatusFound, rr.Code)
		return rr.Header().Get("Location")
	}

	for origin, want := range map[string]string{
		"":                            first,
		"https://console.example.com": first,
		"https://admin.example.com":   second,
		"https://evil.test":           first,
	} {
		q := authorize(origin)
		assert.Equal(t, want, q.Get("redirect_uri"), "%q", origin)
		assert.True(t, strings.HasPrefix(callback(q), "/oauth/callback#session="), "%q", origin)
		assert.Equal(t, want, idp.redirect, "the exchange repeats the address: %q", origin)
	}

	// A state of an earlier version names no callback: redirect_uri.
	old := user.NewOIDCState("old-state", f.tenant, "old-nonce", "/oauth/callback", "")
	require.NoError(t, f.as.Store().PutOAuthState(old))
	assert.Contains(t, callback(url.Values{"state": {"old-state"}, "nonce": {"old-nonce"}}), "#session=")
	assert.Equal(t, first, idp.redirect)

	// Taken away while someone signs in: refused before the exchange.
	q := authorize("https://admin.example.com")
	conn.AdditionalRedirectURIs = nil
	require.NoError(t, f.as.Store().PutOIDCConnection(f.tenant, conn))
	idp.redirect = ""
	assert.Equal(t, "/oauth/callback#oidc_error=sign_in_failed", callback(q))
	assert.Empty(t, idp.redirect)
}
