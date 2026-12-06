package admin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/store"
	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGatewayKeyVault(t *testing.T) {
	st := newTestStore(t)
	_, account := bootstrapAccount(t, st, "acct")
	v := NewGatewayKeyVault(st, account.ID)
	ctx := context.Background()

	_, err := v.Key(ctx, "openrouter")
	require.ErrorIs(t, err, gateway.ErrNoKey)

	// Import creates an account-scoped ai_upstream credential, sealed.
	require.NoError(t, v.Import(ctx, "openrouter", "sk-one"))
	key, err := v.Key(ctx, "openrouter")
	require.NoError(t, err)
	assert.Equal(t, "sk-one", key)
	tok, err := st.GetAccountAPIToken(account.ID, "openrouter")
	require.NoError(t, err)
	assert.Equal(t, APITokenScopeAccount, tok.Scope)
	assert.Equal(t, ai.ResourceTypeUpstream, tok.Metadata.ResourceType)
	raw, err := st.GetOneRaw(store.ScopedKey(account.ID, "apitoken", APITokenAccountOwner+":openrouter"))
	require.NoError(t, err)
	assert.NotContains(t, raw, "sk-one", "the key is sealed like every other")
	created := tok.CreatedAt

	// The same value changes nothing; a new one replaces it.
	require.NoError(t, v.Import(ctx, "openrouter", "sk-one"))
	require.NoError(t, v.Import(ctx, "openrouter", "sk-two"))
	key, err = v.Key(ctx, "openrouter")
	require.NoError(t, err)
	assert.Equal(t, "sk-two", key)
	tok, err = st.GetAccountAPIToken(account.ID, "openrouter")
	require.NoError(t, err)
	assert.True(t, tok.CreatedAt.Equal(created))

	// A credential of another type is refused, not overwritten.
	model := NewAPIToken(APIToken{Name: "claude", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, Token: "sk-model",
		Metadata: APITokenMetadata{ResourceType: ai.ResourceTypeModel}}, "UADMIN")
	require.NoError(t, st.PutAPIToken(account.ID, model))
	err = v.Import(ctx, "claude", "sk-other")
	require.ErrorIs(t, err, gateway.ErrKeyType)
	assert.NotContains(t, err.Error(), "sk-other")
	_, err = v.Key(ctx, "claude")
	require.ErrorIs(t, err, gateway.ErrKeyType)
	tok, err = st.GetAccountAPIToken(account.ID, "claude")
	require.NoError(t, err)
	assert.Equal(t, "sk-model", tok.Token)

	// A user-scoped token of the name is not the gateway's.
	require.NoError(t, st.PutAPIToken(account.ID, NewAPIToken(APIToken{Name: "mine", Type: APITokenTypeBearer, Token: "sk-user",
		Metadata: APITokenMetadata{ResourceType: ai.ResourceTypeUpstream}}, "UALICE")))
	_, err = v.Key(ctx, "mine")
	require.ErrorIs(t, err, gateway.ErrNoKey)
}

func TestGatewayProxy(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	router := mux.NewRouter()
	router.HandleFunc("/api/v1/ai/gateway/upstreams", adminServer.GetGatewayUpstreams).Methods("GET")
	router.HandleFunc("/api/v1/ai/gateway/grants", adminServer.GetGatewayGrants).Methods("GET")
	router.HandleFunc("/api/v1/ai/gateway/grants/{identity}", adminServer.PutGatewayGrant).Methods("PUT")
	router.HandleFunc("/api/v1/ai/gateway/grants/{identity}", adminServer.DeleteGatewayGrant).Methods("DELETE")
	router.HandleFunc("/api/v1/ai/gateway/keys", adminServer.GetGatewayKeys).Methods("GET")
	router.HandleFunc("/api/v1/ai/gateway/keys", adminServer.PostGatewayKey).Methods("POST")
	router.HandleFunc("/api/v1/ai/gateway/keys/{id}", adminServer.DeleteGatewayKey).Methods("DELETE")
	router.HandleFunc("/api/v1/ai/gateway/spend", adminServer.GetGatewaySpend).Methods("GET")

	send := func(method, path, body string) *httptest.ResponseRecorder {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("Authorization", "Bearer token-123")
		req.Header.Set("X-Blackbox-AccountID", "ACC123")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}

	// No model_gateway endpoint: 503, which the page shows as empty.
	for _, p := range []string{"upstreams", "keys", "spend"} {
		rr := send("GET", "/api/v1/ai/gateway/"+p, "")
		require.Equal(t, http.StatusServiceUnavailable, rr.Code, p)
		assert.Contains(t, rr.Body.String(), "model gateway not configured", p)
	}
	rr := send("POST", "/api/v1/ai/gateway/keys", `{"name":"laptop"}`)
	require.Equal(t, http.StatusServiceUnavailable, rr.Code)

	type seen struct{ method, uri, auth, account, body string }
	var got seen
	status := http.StatusOK
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = seen{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization"), r.Header.Get("X-Blackbox-AccountID"), string(b)}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer gw.Close()
	require.NoError(t, adminServer.st.PutServiceEndpoint(ServiceEndpoint{Kind: gateway.EndpointKind, URL: gw.URL + "/"}))

	rr = send("GET", "/api/v1/ai/gateway/upstreams", "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, seen{"GET", "/api/v1/gateway/upstreams", "Bearer token-123", "ACC123", ""}, got)

	rr = send("GET", "/api/v1/ai/gateway/grants?limit=5&offset=0&other=x", "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "/api/v1/gateway/grants?limit=5&offset=0", got.uri, "only the paging parameters go through")

	rr = send("PUT", "/api/v1/ai/gateway/grants/ACC:user@example.com", `{"aliases":["embed"]}`)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "PUT", got.method)
	assert.Equal(t, "/api/v1/gateway/grants/ACC:user@example.com", got.uri)
	assert.Equal(t, `{"aliases":["embed"]}`, got.body)

	rr = send("DELETE", "/api/v1/ai/gateway/grants/UAGENTKEY", "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, seen{"DELETE", "/api/v1/gateway/grants/UAGENTKEY", "Bearer token-123", "ACC123", ""}, got)

	rr = send("GET", "/api/v1/ai/gateway/keys?limit=10&identity=x", "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, seen{"GET", "/api/v1/gateway/keys?limit=10", "Bearer token-123", "ACC123", ""}, got)

	status = http.StatusCreated
	rr = send("POST", "/api/v1/ai/gateway/keys", `{"name":"laptop","expires_in_days":30}`)
	require.Equal(t, http.StatusCreated, rr.Code)
	assert.Equal(t, seen{"POST", "/api/v1/gateway/keys", "Bearer token-123", "ACC123", `{"name":"laptop","expires_in_days":30}`}, got)
	assert.Equal(t, "no-store", rr.Header().Get("Cache-Control"), "the answer carries the key once")
	status = http.StatusOK

	rr = send("DELETE", "/api/v1/ai/gateway/keys/gk_123", "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, seen{"DELETE", "/api/v1/gateway/keys/gk_123", "Bearer token-123", "ACC123", ""}, got)

	rr = send("GET", "/api/v1/ai/gateway/spend", "")
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, seen{"GET", "/api/v1/gateway/spend", "Bearer token-123", "ACC123", ""}, got)

	// A 401 from the gateway must not sign the console out.
	status = http.StatusUnauthorized
	for _, p := range []string{"upstreams", "keys", "spend"} {
		rr = send("GET", "/api/v1/ai/gateway/"+p, "")
		assert.Equal(t, http.StatusBadGateway, rr.Code, p)
	}
	rr = send("POST", "/api/v1/ai/gateway/keys", `{"name":"laptop"}`)
	assert.Equal(t, http.StatusBadGateway, rr.Code)
	rr = send("DELETE", "/api/v1/ai/gateway/keys/k1", "")
	assert.Equal(t, http.StatusBadGateway, rr.Code)
	status = http.StatusForbidden
	rr = send("GET", "/api/v1/ai/gateway/upstreams", "")
	assert.Equal(t, http.StatusForbidden, rr.Code)

	gw.Close()
	rr = send("GET", "/api/v1/ai/gateway/upstreams", "")
	assert.Equal(t, http.StatusBadGateway, rr.Code)
}

func TestAIUsageSummaryByIdentityAndAlias(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	rec := func(i int, identity, alias string, cost int64) {
		r := aiTestRecord(now.Add(time.Duration(i)*time.Second), "gateway", "h1", "acct", "mongodb/voyage-4", 100, "")
		r.UserID = identity
		r.Alias = alias
		r.Operation = ai.OperationEmbeddings
		r.Usage.CostMicros = cost
		require.NoError(t, us.PutRecord(r))
	}
	rec(1, "acct:alice@example.com", "embed", 60)
	rec(2, "acct:alice@example.com", "rerank", 40)
	rec(3, "UAGENT", "embed", 5)
	plain := aiTestRecord(now.Add(4*time.Second), "admin_service", "h1", "acct", "claude", 10, "")
	plain.UserID = "UALICE"
	require.NoError(t, us.PutRecord(plain))

	byIdentity, err := us.Summary(time.Time{}, AIUsageGroupIdentity)
	require.NoError(t, err)
	require.Len(t, byIdentity, 3)
	assert.Equal(t, "acct:alice@example.com", byIdentity[0].Key)
	assert.Equal(t, int64(100), byIdentity[0].Totals.Usage.CostMicros)
	assert.Equal(t, int64(2), byIdentity[0].Totals.Runs)

	byAlias, err := us.Summary(time.Time{}, AIUsageGroupAlias)
	require.NoError(t, err)
	keys := map[string]int64{}
	for _, g := range byAlias {
		keys[g.Key] = g.Totals.Usage.CostMicros
	}
	assert.Equal(t, map[string]int64{"embed": 65, "rerank": 40, "": 0}, keys, "an assistant run has no alias and no cost")
}
