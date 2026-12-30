package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// services answers what a key may name.
func (f *keyFixture) services(t *testing.T) APIKeyServices {
	t.Helper()
	rr := f.do(f.member.bearer, f.tenant, http.MethodGet, "/api/v1/apikeys/services", "")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var out APIKeyServices
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &out))
	require.NotNil(t, out.Services)
	return out
}

// A key that names services is refused by the admin server, as every key
// nobody has, unless it is one of them; the lists and the resolve answer say
// what it names, and a key that names none is good as it always was.
func TestAKeyThatNamesServicesIsGoodAtThoseAlone(t *testing.T) {
	f := newKeyFixture(t)
	assert.Empty(t, f.services(t).Services)
	rr := f.do(f.member.bearer, f.tenant, http.MethodPost, "/api/v1/apikeys", `{"name":"k","services":["library_service"]}`)
	assert.Equal(t, http.StatusBadRequest, rr.Code, "a host that named none")

	require.Error(t, f.as.SetAPIKeyServices([]string{"Library"}, ""))
	require.Error(t, f.as.SetAPIKeyServices([]string{"library_service"}, "model_gateway"))
	require.NoError(t, f.as.SetAPIKeyServices([]string{AdminServiceKind, "library_service", "model_gateway"}, "library_service"))
	assert.Equal(t, APIKeyServices{Services: []string{AdminServiceKind, "library_service", "model_gateway"}, Proposed: "library_service"}, f.services(t))
	for _, body := range []string{`{"name":"k","services":["librery_service"]}`, `{"name":"k","services":["library_service",""]}`, `{"name":"k","services":"library_service"}`} {
		assert.Equal(t, http.StatusBadRequest, f.do(f.member.bearer, f.tenant, http.MethodPost, "/api/v1/apikeys", body).Code, body)
	}

	library := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"library","services":["model_gateway","library_service","library_service"]}`)
	assert.Equal(t, []string{"library_service", "model_gateway"}, library.Services)
	everywhere := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"everywhere","services":[]}`)
	assert.Empty(t, everywhere.Services)
	here := f.makeKey(t, f.member, "/api/v1/apikeys", `{"name":"here","services":["admin_service"]}`)
	program := f.makeKey(t, f.admin, "/api/v1/services/"+f.service.ID+"/apikeys", `{"name":"program","services":["library_service"]}`)

	nobody := f.do(APIKeyPrefix+"made-up", f.tenant, http.MethodGet, "/api/v1/users/me", "")
	for _, path := range []string{"/api/v1/users/me", "/api/v1/secrets", "/api/v1/apikeys"} {
		rr := f.do(library.Key, f.tenant, http.MethodGet, path, "")
		assert.Equal(t, http.StatusUnauthorized, rr.Code, path)
		assert.Equal(t, nobody.Body.String(), rr.Body.String(), "it tells no more than a key nobody has")
	}
	assert.Equal(t, http.StatusUnauthorized, f.do(program.Key, f.tenant, http.MethodGet, "/api/v1/secrets", "").Code)
	for _, k := range []APIKeyCreated{everywhere, here} {
		assert.Equal(t, http.StatusOK, f.do(k.Key, f.tenant, http.MethodGet, "/api/v1/users/me", "").Code, k.Name)
	}

	// What the host names later changes no key.
	require.NoError(t, f.as.SetAPIKeyServices(nil, ""))
	assert.Equal(t, http.StatusUnauthorized, f.do(library.Key, f.tenant, http.MethodGet, "/api/v1/users/me", "").Code)

	rr = f.do(f.member.bearer, f.tenant, http.MethodGet, "/api/v1/apikeys", "")
	var list []map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &list))
	require.Len(t, list, 3)
	for _, k := range list {
		_, there := k["services"]
		assert.Equal(t, k["name"] != "everywhere", there, "%v", k)
	}
	for _, c := range []struct {
		key  APIKeyCreated
		want []string
	}{{library, []string{"library_service", "model_gateway"}}, {everywhere, nil}, {program, []string{"library_service"}}} {
		got, err := f.as.Store().resolveAPIKey(c.key.Key)
		require.NoError(t, err)
		require.Len(t, got.Identities, 1)
		assert.Equal(t, c.want, got.Identities[0].KeyServices, c.key.Name)
	}

	// Its own service takes it, by the same store.
	auth := client.NewAuth(client.AuthConfig{Logger: logger.NewLogger("test", "library"), Store: f.as.Store(), Audience: "library_service", TrustedAccounts: []string{f.tenant}})
	called := false
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+library.Key)
	auth.Bearer(func(http.ResponseWriter, *http.Request) { called = true })(httptest.NewRecorder(), r)
	assert.True(t, called)
}
