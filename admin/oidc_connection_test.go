package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOIDCConnectionSecretStaysWithItsDestination: a PUT without the client
// secret keeps the stored one only while the issuer, the client and the
// redirect stay as they are; a change of any of them needs the secret.
func TestOIDCConnectionSecretStaysWithItsDestination(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "tenant-oidc")
	as.AddHandlers()
	admin := makeTokenTestUser(t, as, tenant, "admin@tenant-oidc.example.com", []string{user.RoleAdministrator})

	const secret = "made-up-client-secret"
	base := map[string]any{
		"slug": "walk", "enabled": true, "issuer_url": "https://idp.example.com",
		"client_id": "client-1", "redirect_uri": "https://console.example.com/callback",
	}
	put := func(change map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{}
		for k, v := range base {
			body[k] = v
		}
		for k, v := range change {
			body[k] = v
		}
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPut, "/api/v1/oidc/connection", strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Blackbox-AccountID", tenant)
		r.Header.Set("Authorization", "Bearer "+admin.bearer)
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}
	stored := func() *user.OIDCConnection {
		t.Helper()
		c, err := as.st.GetOIDCConnectionByAccount(tenant)
		require.NoError(t, err)
		return c
	}

	require.Equal(t, http.StatusOK, put(map[string]any{"client_secret": secret}).Code)

	for _, tc := range []struct {
		field string
		value string
	}{
		{"issuer_url", "https://other-idp.example.com"},
		{"client_id", "client-2"},
		{"redirect_uri", "https://elsewhere.example.com/callback"},
	} {
		rr := put(map[string]any{tc.field: tc.value})
		require.Equal(t, http.StatusBadRequest, rr.Code, tc.field)
		var ans struct {
			Error  string   `json:"error"`
			Fields []string `json:"fields"`
		}
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &ans))
		assert.Equal(t, "the secret is required to change where it is sent", ans.Error)
		assert.Equal(t, []string{tc.field}, ans.Fields)
		assert.NotContains(t, rr.Body.String(), tc.value, "fields, never values")
		c := stored()
		assert.Equal(t, base[tc.field], map[string]string{
			"issuer_url": c.IssuerURL, "client_id": c.ClientID, "redirect_uri": c.RedirectURI,
		}[tc.field], "nothing is stored")
		assert.Equal(t, secret, c.ClientSecret)
	}

	// Two fields at once: both named, in order.
	rr := put(map[string]any{"redirect_uri": "https://elsewhere.example.com/callback", "issuer_url": "https://other-idp.example.com"})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), `"fields":["issuer_url","redirect_uri"]`)

	// Another console's address is a destination too; taking one away is not.
	more := []string{"https://admin.example.com/callback"}
	rr = put(map[string]any{"additional_redirect_uris": more})
	require.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Contains(t, rr.Body.String(), `"fields":["additional_redirect_uris"]`)
	assert.Empty(t, stored().AdditionalRedirectURIs)
	require.Equal(t, http.StatusOK, put(map[string]any{"additional_redirect_uris": more, "client_secret": secret}).Code)
	assert.Equal(t, more, stored().AdditionalRedirectURIs)
	require.Equal(t, http.StatusOK, put(map[string]any{"additional_redirect_uris": more}).Code)
	require.Equal(t, http.StatusOK, put(map[string]any{}).Code)
	assert.Empty(t, stored().AdditionalRedirectURIs)
	assert.Equal(t, secret, stored().ClientSecret)

	// The same destination without the secret keeps it.
	require.Equal(t, http.StatusOK, put(map[string]any{"enabled": false}).Code)
	assert.Equal(t, secret, stored().ClientSecret)
	assert.False(t, stored().Enabled)

	// A new destination with a new secret passes.
	require.Equal(t, http.StatusOK, put(map[string]any{"issuer_url": "https://other-idp.example.com", "client_secret": "another-made-up-secret"}).Code)
	assert.Equal(t, "https://other-idp.example.com", stored().IssuerURL)
	assert.Equal(t, "another-made-up-secret", stored().ClientSecret)
}
