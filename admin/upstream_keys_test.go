package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/oidctoken/oidctokentest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	providerKey = "sk-provider-key-never-logged"
	modelKey    = "sk-model-key-never-answered"
)

// newKeysFixture has an upstream's key, and credentials of the same account
// that are none.
func newKeysFixture(t *testing.T) *remoteFixture {
	t.Helper()
	f := newRemoteFixture(t)
	require.NoError(t, NewGatewayKeyVault(f.as.st, f.adminAccount).Import(context.Background(), "openrouter", providerKey))
	require.NoError(t, f.as.st.PutAPIToken(f.adminAccount, NewAPIToken(APIToken{Name: "claude", Type: APITokenTypeBearer, Scope: APITokenScopeAccount,
		Token: modelKey, Metadata: APITokenMetadata{ResourceType: ai.ResourceTypeModel}}, "UADMIN")))
	require.NoError(t, NewGatewayKeyVault(f.as.st, f.tenant).Import(context.Background(), "tenants", providerKey+"-tenant"))
	return f
}

func (f *remoteFixture) keyAudit(t *testing.T, name string) []AuditRecord {
	t.Helper()
	recs, err := f.as.auditRecords(f.adminAccount, upstreamKeyAuditPrefix+name, 100)
	require.NoError(t, err)
	return recs
}

func TestAnUpstreamsKeyIsReadByTheHolderOfGatewayKeysAlone(t *testing.T) {
	f := newKeysFixture(t)
	const path = "/api/v1/ai/upstream-keys/"
	for _, c := range f.strangers(t, f.keys) {
		there := f.do(t, c.bearer, c.account, "GET", path+"openrouter", nil)
		missing := f.do(t, c.bearer, c.account, "GET", path+"nothing", nil)
		assert.True(t, refused(there.status), "%s: GET answers %d", c.name, there.status)
		assert.Equal(t, missing, there, "%s: the answer does not tell whether the name exists", c.name)
		r := f.do(t, c.bearer, c.account, "PUT", path+"openrouter", map[string]string{"key": "sk-mine"})
		assert.True(t, refused(r.status), "%s: PUT answers %d", c.name, r.status)
		f.noLeak(t, []string{providerKey, "sk-mine"}, there.body, r.body)
	}
	key, err := NewGatewayKeyVault(f.as.st, f.adminAccount).Key(context.Background(), "openrouter")
	require.NoError(t, err)
	assert.Equal(t, providerKey, key, "nobody replaced it")

	r := f.do(t, f.keys.bearer, f.keys.account, "GET", path+"openrouter", nil)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.JSONEq(t, `{"name":"openrouter","key":"`+providerKey+`"}`, string(r.body), "no expiry for a key that is stored")

	// Nothing else of the vault, whatever the name spells.
	r = f.do(t, f.keys.bearer, f.keys.account, "GET", path+"claude", nil)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.JSONEq(t, `{"error":"not an upstream key"}`, string(r.body))
	for _, name := range []string{"nothing", "tenants", "_account:openrouter", "a%3Ab", "%20openrouter"} {
		r = f.do(t, f.keys.bearer, f.keys.account, "GET", path+name, nil)
		assert.Equal(t, http.StatusNotFound, r.status, name)
		assert.JSONEq(t, `{"error":"no key"}`, string(r.body), name)
	}
	r = f.do(t, f.keys.bearer, f.keys.account, "PUT", path+"claude", map[string]string{"key": "sk-mine"})
	assert.Equal(t, http.StatusConflict, r.status)
	f.noLeak(t, []string{providerKey, modelKey, "sk-mine"})
}

func TestTheAnswerWithAKeyIsNotStoredByAnybody(t *testing.T) {
	f := newKeysFixture(t)
	rq := httptest.NewRequest("GET", "/api/v1/ai/upstream-keys/openrouter", nil)
	rq.Header.Set("X-Blackbox-AccountID", f.keys.account)
	rq.Header.Set("Authorization", "Bearer "+f.keys.bearer)
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, rq)
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "no-store", rr.Header().Get("Cache-Control"))

	// Over NATS the answer would be a message of the account.
	rq = httptest.NewRequest("GET", "/api/v1/ai/upstream-keys/openrouter", nil)
	rq.Header.Set("X-Blackbox-AccountID", f.keys.account)
	rq.Header.Set("Authorization", "Bearer "+f.keys.bearer)
	rq.Header.Set(natsapi.HeaderTransport, natsapi.TransportNATS)
	rq.RemoteAddr = "nats:" + f.keys.account
	rr = httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, rq)
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.NotContains(t, rr.Body.String(), providerKey)
	recs := f.keyAudit(t, "openrouter")
	require.Len(t, recs, 2)
	assert.Equal(t, SecretOutcomeDenied, recs[0].Outcome)
}

func TestEveryRequestForAnUpstreamsKeyIsAudited(t *testing.T) {
	f := newKeysFixture(t)
	const path = "/api/v1/ai/upstream-keys/"
	last := func(name, action, outcome string, status int, r vaultReply) {
		t.Helper()
		require.Equal(t, status, r.status, string(r.body))
		recs := f.keyAudit(t, name)
		require.NotEmpty(t, recs)
		a := recs[0]
		assert.Equal(t, []string{f.keys.key, action, outcome, "https"}, []string{a.Identity, a.Action, a.Outcome, a.Transport})
		assert.WithinDuration(t, time.Now(), a.At, time.Minute)
	}
	get := func(name string) vaultReply {
		return f.do(t, f.keys.bearer, f.keys.account, "GET", path+name, nil)
	}
	put := func(name string, body any) vaultReply {
		return f.do(t, f.keys.bearer, f.keys.account, "PUT", path+name, body)
	}
	last("openrouter", "read", "ok", 200, get("openrouter"))
	last("nothing", "read", "not_found", 404, get("nothing"))
	last("claude", "read", "not_an_upstream_key", 409, get("claude"))
	last("openrouter", "import", "ok", 204, put("openrouter", map[string]string{"key": "sk-second-key"}))
	last("claude", "import", "not_an_upstream_key", 409, put("claude", map[string]string{"key": "sk-second-key"}))
	last("openrouter", "import", "refused", 400, put("openrouter", map[string]string{}))
	last("openrouter", "import", "refused", 400, put("openrouter", "no object"))
	last("openrouter", "import", "refused", 400, put("openrouter", map[string]string{"key": strings.Repeat("k", maxUpstreamKeyBytes+1)}))
	assert.Len(t, f.keyAudit(t, "openrouter"), 5, "one record a request")

	// An administrator of the account reads them, where a secret's are; a
	// secret of the credential's name has its own.
	r := f.do(t, f.super.bearer, f.adminAccount, "GET", "/api/v1/secrets/upstream-key.openrouter/audit", nil)
	require.Equal(t, http.StatusOK, r.status)
	var shown []AuditRecord
	r.decode(t, &shown)
	assert.Len(t, shown, 5)
	assert.NotContains(t, string(r.body), "sk-")
	r = f.do(t, f.super.bearer, f.adminAccount, "GET", "/api/v1/secrets/openrouter/audit", nil)
	assert.JSONEq(t, `[]`, string(r.body))

	// One line each, with the four words of it.
	require.Eventually(t, func() bool { return strings.Count(f.logs.all(), `"upstream key"`) == 8 }, 5*time.Second, 5*time.Millisecond)
	f.noLeak(t, []string{providerKey, modelKey, "sk-second-key"})
}

func TestAKeyWhoseReadCannotBeRecordedIsNotAnswered(t *testing.T) {
	f := newKeysFixture(t)
	c := idCaller{Account: f.keys.account, PublicKey: f.keys.key, ID: f.keys.key}
	// A record the store does not take: the name is no text JSON can hold
	// in a key of the store's size.
	err := f.as.auditUpstreamKey(c, strings.Repeat("n", 1<<17), SecretActionRead, SecretOutcomeOK, "https")
	require.Error(t, err, "what the test rests on")

	rq := httptest.NewRequest("GET", "/api/v1/ai/upstream-keys/x", nil)
	rr := httptest.NewRecorder()
	answer := f.as.upstreamKeyAnswer(rr, rq, "x", SecretActionRead)
	f.as.st.Close()
	assert.False(t, answer(nil), "no answer may follow")
	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	require.Eventually(t, func() bool { return strings.Count(f.logs.all(), upstreamKeyOutcomeUnrecorded) == 2 }, 5*time.Second, 5*time.Millisecond)
	assert.NotContains(t, f.logs.all(), `"outcome":"ok"`, "no line says a key was answered")
}

// mintedCredential is an ai_upstream credential whose key an OIDC provider
// mints.
func mintedCredential(t *testing.T, f *remoteFixture, issuer *oidctokentest.Issuer) {
	t.Helper()
	secret, err := APITokenOIDCSecret{ClientSecret: "client-secret-never-answered", RefreshToken: "refresh-token-never-answered"}.Encode()
	require.NoError(t, err)
	require.NoError(t, f.as.st.PutAPIToken(f.adminAccount, NewAPIToken(APIToken{Name: "minted", Type: APITokenTypeBearer, Scope: APITokenScopeAccount, ID: "client", Token: secret,
		Metadata: APITokenMetadata{ResourceType: ai.ResourceTypeUpstream, Tags: map[string]string{
			APITokenAuthModeTag: string(APITokenAuthModeRefreshToken), APITokenOIDCIssuerTag: issuer.URL(), APITokenOIDCInsecureSkipVerifyTag: "true"}}}, "UADMIN")))
}

func TestAMintedKeyIsAnsweredWithItsExpiryAndNothingItIsMintedFrom(t *testing.T) {
	f := newKeysFixture(t)
	issuer := oidctokentest.NewIssuer(t, "client_secret_basic")
	issuer.SetResponse("refresh_token", "refresh-token-second")
	mintedCredential(t, f, issuer)
	read := func() client.UpstreamKey {
		t.Helper()
		r := f.do(t, f.keys.bearer, f.keys.account, "GET", "/api/v1/ai/upstream-keys/minted", nil)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		f.noLeak(t, []string{"client-secret-never-answered", "refresh-token-never-answered", "refresh-token-second", "minted-access-token"})
		assert.NotContains(t, string(r.body), "refresh-token")
		assert.NotContains(t, string(r.body), "client-secret")
		var k client.UpstreamKey
		r.decode(t, &k)
		return k
	}
	k := read()
	assert.Equal(t, "minted-access-token", k.Key)
	assert.WithinDuration(t, time.Now().Add(time.Hour), k.ExpiresAt, time.Minute)
	read()
	assert.Equal(t, 1, issuer.TokenCalls(), "the reads share what was minted")
	tok, err := f.as.st.GetAccountAPIToken(f.adminAccount, "minted")
	require.NoError(t, err)
	assert.Contains(t, tok.Token, "refresh-token-second", "the replaced refresh token is stored")

	// A provider that does not answer is a 503 and no "no key".
	issuer.Server.Close()
	f.as.upstreams.vault = nil
	r := f.do(t, f.keys.bearer, f.keys.account, "GET", "/api/v1/ai/upstream-keys/minted", nil)
	assert.Equal(t, http.StatusServiceUnavailable, r.status, string(r.body))
	assert.Equal(t, upstreamKeyOutcomeFailed, f.keyAudit(t, "minted")[0].Outcome)
	assert.NotContains(t, string(r.body), issuer.URL())
}

// The vault of the process and the one over the network are one KeyVault.
func TestTheVaultAnswersAlikeInTheProcessAndOverTheNetwork(t *testing.T) {
	test := func(t *testing.T, f *remoteFixture, vault gateway.KeyVault) {
		ctx := context.Background()
		key, err := vault.Key(ctx, "openrouter")
		require.NoError(t, err)
		assert.Equal(t, providerKey, key)
		for name, want := range map[string]error{"nothing": gateway.ErrNoKey, "tenants": gateway.ErrNoKey, "claude": gateway.ErrKeyType} {
			_, err = vault.Key(ctx, name)
			assert.ErrorIs(t, err, want, name)
			assert.NotErrorIs(t, err, gateway.ErrKeysUnavailable, name)
			assert.NotContains(t, err.Error(), "sk-")
		}
		require.NoError(t, vault.Import(ctx, "openrouter", "sk-replaced"))
		key, err = vault.Key(ctx, "openrouter")
		require.NoError(t, err)
		assert.Equal(t, "sk-replaced", key, "an import counts at once")
		require.NoError(t, vault.Import(ctx, "new one", "sk-new"))
		key, err = vault.Key(ctx, "new one")
		require.NoError(t, err)
		assert.Equal(t, "sk-new", key)
		err = vault.Import(ctx, "claude", "sk-other")
		require.ErrorIs(t, err, gateway.ErrKeyType)
		assert.NotContains(t, err.Error(), "sk-other")
		require.ErrorIs(t, vault.Import(ctx, "openrouter", ""), gateway.ErrNoKey)
		stored, err := f.as.st.GetAccountAPIToken(f.adminAccount, "claude")
		require.NoError(t, err)
		assert.Equal(t, modelKey, stored.Token)
		// Stored as the console stores one: sealed, and of its type.
		token, err := f.as.st.GetAccountAPIToken(f.adminAccount, "new one")
		require.NoError(t, err)
		assert.Equal(t, ai.ResourceTypeUpstream, token.Metadata.ResourceType)
		f.noLeak(t, []string{providerKey, modelKey, "sk-replaced", "sk-new", "sk-other"})
	}
	t.Run("in the process", func(t *testing.T) {
		f := newKeysFixture(t)
		test(t, f, NewGatewayKeyVault(f.as.st, f.adminAccount))
	})
	t.Run("over the network", func(t *testing.T) {
		f := newKeysFixture(t)
		test(t, f, gateway.NewRemoteKeys(gateway.RemoteKeysOptions{RemoteOptions: f.options(f.keys)}))
	})
}

func TestAStrangersVaultOverTheNetworkHasNoKeys(t *testing.T) {
	f := newKeysFixture(t)
	for _, m := range []machine{f.agents, f.plain, f.far} {
		_, err := gateway.NewRemoteKeys(gateway.RemoteKeysOptions{RemoteOptions: f.options(m)}).Key(context.Background(), "openrouter")
		assert.ErrorIs(t, err, gateway.ErrKeysUnavailable)
	}
	raw, _ := json.Marshal(f.keyAudit(t, "openrouter"))
	assert.Equal(t, "[]", string(raw), "a refused caller never reaches the vault")
}
