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

// TestAPITokenUpdateNeedsTheSecretToMoveIt (0015): an update that changes
// where a stored secret is sent must carry the secret.
func TestAPITokenUpdateNeedsTheSecretToMoveIt(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "tenant-dest")
	as.AddHandlers()
	admin := makeTokenTestUser(t, as, tenant, "admin@tenant-dest.example.com", []string{user.RoleAdministrator})
	member := makeTokenTestUser(t, as, tenant, "member@tenant-dest.example.com", []string{user.RoleUser})

	send := func(u tokenTestUser, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Blackbox-AccountID", tenant)
		r.Header.Set("Authorization", "Bearer "+u.bearer)
		rr := httptest.NewRecorder()
		as.Router.ServeHTTP(rr, r)
		return rr
	}
	const stored = `"id":"client-1","metadata":{"resource_type":"ai_model","resource_name":"Models","endpoint":"https://models.example.com/v1",` +
		`"tags":{"ai_provider":"openai_compat","ai_model":"m-1","oidc_issuer":"https://id.example.com","oidc_audience":"models"}}`
	create := `{"name":"ep","type":"bearer","token":"` + testSecret + `",` + stored + `}`
	require.Equal(t, http.StatusCreated, send(admin, http.MethodPost, "/api/v1/accounts/me/apitokens", create).Code)
	require.Equal(t, http.StatusCreated, send(member, http.MethodPost, "/api/v1/apitokens", strings.Replace(create, `"name":"ep"`, `"name":"mine"`, 1)).Code)
	original, err := as.Store().GetAccountAPIToken(tenant, "ep")
	require.NoError(t, err)

	meta := func(resourceType, endpoint, provider, oidc string) string {
		rt := ""
		if resourceType != "" {
			rt = `"resource_type":"` + resourceType + `",`
		}
		return `"metadata":{` + rt + `"resource_name":"Models","endpoint":"` + endpoint + `","tags":{"ai_provider":"` + provider + `","ai_model":"m-1"` + oidc + `}}`
	}
	const ep, prov, oidc = "https://models.example.com/v1", "openai_compat", `,"oidc_issuer":"https://id.example.com","oidc_audience":"models"`
	cases := []struct {
		name, body string
		fields     []string
	}{
		{"id", `{"id":"client-2"}`, []string{"id"}},
		{"resource_type", `{` + meta("ai_embedding", ep, prov, oidc) + `}`, []string{"metadata.resource_type"}},
		{"resource_type left out", `{` + meta("", ep, prov, oidc) + `}`, []string{"metadata.resource_type"}},
		{"endpoint", `{` + meta("ai_model", "https://elsewhere.example.com/v1", prov, oidc) + `}`, []string{"metadata.endpoint"}},
		{"ai_provider", `{` + meta("ai_model", ep, "anthropic", oidc) + `}`, []string{"metadata.tags.ai_provider"}},
		{"oidc changed", `{` + meta("ai_model", ep, prov, `,"oidc_issuer":"https://other.example.com","oidc_audience":"models"`) + `}`, []string{"metadata.tags.oidc_issuer"}},
		{"oidc removed", `{` + meta("ai_model", ep, prov, `,"oidc_issuer":"https://id.example.com"`) + `}`, []string{"metadata.tags.oidc_audience"}},
		{"oidc added", `{` + meta("ai_model", ep, prov, oidc+`,"oidc_scope":"all"`) + `}`, []string{"metadata.tags.oidc_scope"}},
		{"several", `{"id":"client-2","token":"` + APITokenMaskedSecret + `",` + meta("ai_model", "https://elsewhere.example.com", "anthropic", "") + `}`,
			[]string{"id", "metadata.endpoint", "metadata.tags.ai_provider", "metadata.tags.oidc_audience", "metadata.tags.oidc_issuer"}},
	}
	for _, c := range cases {
		for _, route := range []struct {
			who  tokenTestUser
			path string
		}{{admin, "/api/v1/accounts/me/apitokens/ep"}, {member, "/api/v1/apitokens/mine"}} {
			rr := send(route.who, http.MethodPut, route.path, c.body)
			require.Equal(t, http.StatusBadRequest, rr.Code, "%s on %s: %s", c.name, route.path, rr.Body.String())
			var got struct {
				Error  string   `json:"error"`
				Fields []string `json:"fields"`
			}
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
			assert.Equal(t, "the secret is required to change where it is sent", got.Error)
			assert.Equal(t, c.fields, got.Fields, c.name)
			assert.NotContains(t, rr.Body.String(), "elsewhere", "names, never values")
		}
		now, err := as.Store().GetAccountAPIToken(tenant, "ep")
		require.NoError(t, err)
		assert.Equal(t, original.ID, now.ID, c.name)
		assert.Equal(t, original.Metadata, now.Metadata, "%s: nothing is stored", c.name)
	}

	// The stored values sent back unchanged pass, and so does a change of
	// a field that is not a destination.
	for _, body := range []string{`{` + stored + `}`, `{"token":"` + APITokenMaskedSecret + `",` + stored + `}`, `{"type":"bearer"}`,
		`{` + strings.Replace(stored, `"resource_name":"Models"`, `"resource_name":"Renamed"`, 1) + `}`} {
		rr := send(admin, http.MethodPut, "/api/v1/accounts/me/apitokens/ep", body)
		assert.Equal(t, http.StatusOK, rr.Code, "%s: %s", body, rr.Body.String())
	}

	// The same change with the secret passes.
	rr := send(admin, http.MethodPut, "/api/v1/accounts/me/apitokens/ep", `{"token":"rotated-secret",`+meta("ai_model", "https://elsewhere.example.com/v1", prov, oidc)+`}`)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	now, err := as.Store().GetAccountAPIToken(tenant, "ep")
	require.NoError(t, err)
	assert.Equal(t, "https://elsewhere.example.com/v1", now.Metadata.Endpoint)
	assert.Equal(t, "rotated-secret", now.Token)
}

func TestDestinationChanges(t *testing.T) {
	a := &APIToken{ID: "x", Metadata: APITokenMetadata{Endpoint: "https://a.example.com", Tags: map[string]string{"oidc_b": "1", "oidc_a": "2", "other": "3"}}}
	b := &APIToken{ID: "x", Metadata: APITokenMetadata{Endpoint: "https://a.example.com", Tags: map[string]string{"oidc_b": "1", "oidc_a": "2", "other": "4"}}}
	assert.Empty(t, destinationChanges(a, b), "a tag outside the list is not a destination")
	b.Metadata.Tags = map[string]string{"oidc_c": ""}
	assert.Equal(t, []string{"metadata.tags.oidc_a", "metadata.tags.oidc_b", "metadata.tags.oidc_c"}, destinationChanges(a, b))
}
