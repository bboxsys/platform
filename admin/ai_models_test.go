package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keyRecorder is an OpenAI-compatible models endpoint that records the
// bearer of every request.
type keyRecorder struct {
	mu      sync.Mutex
	bearers []string
	url     string
}

func newKeyRecorder(t *testing.T) *keyRecorder {
	t.Helper()
	k := &keyRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		k.bearers = append(k.bearers, r.Header.Get("Authorization"))
		k.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"m-1"}]}`)
	}))
	t.Cleanup(srv.Close)
	k.url = srv.URL + "/v1"
	return k
}

// take answers the bearers recorded since the last call.
func (k *keyRecorder) take() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := k.bearers
	k.bearers = nil
	return out
}

// TestListModelsKeepsASavedKeyToItsEndpoint (0016): a saved key is sent
// only to the credential's own endpoint and provider.
func TestListModelsKeepsASavedKeyToItsEndpoint(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	tenant := makeAccount(t, as, "tenant-models")
	as.AddHandlers()
	require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir()}))
	admin := makeTokenTestUser(t, as, tenant, "admin@tenant-models.example.com", []string{user.RoleAdministrator})
	member := makeTokenTestUser(t, as, tenant, "member@tenant-models.example.com", []string{user.RoleUser})
	own, elsewhere := newKeyRecorder(t), newKeyRecorder(t)

	send := func(u tokenTestUser, method, path, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		as.Srv.Handler.ServeHTTP(rr, tokenRequest(t, tenant, u, method, path, body, nil))
		return rr
	}
	const key = "sk-saved-models-key"
	rr := send(admin, http.MethodPost, "/api/v1/accounts/me/apitokens", fmt.Sprintf(
		`{"name":"shared","type":"bearer","token":%q,"metadata":{"resource_type":"ai_model","endpoint":%q,"tags":{"ai_provider":%q,"ai_model":"m-1"}}}`,
		key, own.url, ai.ProviderOpenAICompat))
	require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())

	list := func(u tokenTestUser, body string) *httptest.ResponseRecorder {
		rr := send(u, http.MethodPost, "/api/v1/ai/credentials/models", body)
		assert.NotContains(t, rr.Body.String(), key, "the key never reaches the answer")
		return rr
	}
	for _, u := range []tokenTestUser{admin, member} {
		// The saved endpoint, left out or named, receives the saved key.
		for _, endpoint := range []string{"", own.url, " " + own.url + "/ "} {
			rr := list(u, fmt.Sprintf(`{"provider":%q,"name":"shared","endpoint":%q}`, ai.ProviderOpenAICompat, endpoint))
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			assert.Contains(t, rr.Body.String(), `"ok":true`)
			assert.Equal(t, []string{"Bearer " + key}, own.take(), "endpoint %q", endpoint)
		}

		// Another endpoint or provider gets 400 and no request.
		for _, body := range []string{
			fmt.Sprintf(`{"provider":%q,"name":"shared","endpoint":%q}`, ai.ProviderOpenAICompat, elsewhere.url),
			fmt.Sprintf(`{"provider":%q,"name":"shared","endpoint":%q}`, ai.ProviderOpenAICompat, own.url+"/other"),
			fmt.Sprintf(`{"provider":%q,"name":"shared"}`, ai.ProviderOllama),
			fmt.Sprintf(`{"provider":%q,"name":"shared","endpoint":%q}`, ai.ProviderOllama, own.url),
		} {
			rr := list(u, body)
			require.Equal(t, http.StatusBadRequest, rr.Code, body)
			assert.JSONEq(t, `{"error":"send the key to list the models of another endpoint"}`, rr.Body.String())
		}
		assert.Empty(t, own.take())
		assert.Empty(t, elsewhere.take(), "nothing reached another endpoint")

		// A typed key goes where the form says; a name not saved sends none.
		rr := list(u, fmt.Sprintf(`{"provider":%q,"name":"shared","endpoint":%q,"token":"typed-key"}`, ai.ProviderOpenAICompat, elsewhere.url))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, []string{"Bearer typed-key"}, elsewhere.take())
		rr = list(u, fmt.Sprintf(`{"provider":%q,"name":"unsaved","endpoint":%q}`, ai.ProviderOpenAICompat, elsewhere.url))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		for _, b := range elsewhere.take() {
			assert.NotContains(t, b, key)
		}
	}
}
