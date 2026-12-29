package admin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAGatewayInAProcessOfItsOwn is the four halves of docs/INSTALLATION.md
// together: a model gateway without the admin's store pairs as a process,
// tells its callers and reads its upstream's key over the network, and
// reports what its calls used; and another process applies an agent at the
// admin server and grants it an alias at the gateway. Then the admin server
// falls silent, and nobody is refused for it.
func TestAGatewayInAProcessOfItsOwn(t *testing.T) {
	const providerKey = "sk-provider-key-of-the-test"
	f := newVaultFixture(t)
	require.NoError(t, f.as.InitAIUsageStore(filepath.Join(t.TempDir(), "usage.db"), 0))
	var away atomic.Bool
	front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if away.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		f.as.Srv.Handler.ServeHTTP(w, r)
	}))
	defer front.Close()
	require.NoError(t, f.as.PutServiceEndpointsMap(map[string]ServiceEndpoint{endpointAdmin: {Kind: endpointAdmin, URL: front.URL}}))
	require.NoError(t, NewGatewayKeyVault(f.as.Store(), f.adminAccount).Import(t.Context(), "provider", providerKey))
	require.NoError(t, f.as.SetServiceProcesses([]ServiceProcess{
		{Name: "gateway", Kind: AgentKindHost, Services: []ProcessService{{AccountID: f.adminAccount, Service: "gateway",
			Capabilities: []string{CapabilityIdentitiesResolve, CapabilityGatewayKeys}, Permissions: &user.NATSPermissions{}}}},
		{Name: "library", Kind: AgentKindHost, Services: []ProcessService{{AccountID: f.tenant, Service: "library",
			Capabilities: []string{CapabilityIdentitiesResolve, CapabilityAgentsManage}}}},
	}))

	// Each process: a token spent once, its file, and a session on it.
	join := func(process string) *installation.Session {
		r := f.as_(f.super, f.adminAccount, "POST", serviceTokensPath, map[string]any{"process": process}, t)
		require.Equal(t, http.StatusCreated, r.status)
		var token ServicePairingToken
		r.decode(t, &token)
		file := filepath.Join(t.TempDir(), "service", "credentials.json")
		_, err := installation.Pair(t.Context(), token.Token, process+".example.com", file, front.Client())
		require.NoError(t, err)
		joined, err := installation.Join(t.Context(), installation.JoinOptions{Process: process, File: file, Client: front.Client()})
		require.NoError(t, err)
		require.Equal(t, f.adminAccount, joined.AdminAccount)
		s := installation.NewSession(installation.SessionOptions{AdminURL: joined.AdminURL, Client: front.Client(), Credentials: joined.Services[0]})
		t.Cleanup(s.Close)
		return s
	}
	mine, library := join("gateway"), join("library")
	o := installation.ClientOptions{BaseURL: front.URL, Client: front.Client(), Token: mine.Token, Account: f.adminAccount}

	var asked atomic.Value
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"object":"list","model":"m","data":[{"object":"embedding","index":0,"embedding":[1,2]}],"usage":{"prompt_tokens":7,"total_tokens":7,"cost":0.000123}}`)
	}))
	defer provider.Close()
	clock := newTestClock()
	ids, err := installation.NewIdentities(installation.IdentitiesOptions{AdminURL: front.URL, Client: front.Client(), Token: mine.Token, Account: f.adminAccount, Now: clock.now})
	require.NoError(t, err)
	grants, err := ids.Services(f.tenant, []string{"library"})
	require.NoError(t, err)
	libraryKey := mustPublicKey(t, library.Credentials().Seed)
	require.Equal(t, map[string]string{"library": libraryKey}, grants)
	keyPEM, certPEM := selfSignedCert(t)
	gw, err := gateway.NewServer(gateway.Options{
		Server: &server.ServerOptions{Application: "unit_testing", Component: gateway.ServiceName, PrivateKey: keyPEM, Certificate: certPEM, CA: certPEM},
		Config: gateway.Config{
			Upstreams: map[string]gateway.Upstream{"provider": {Kind: gateway.KindOpenAICompatible, BaseURL: provider.URL + "/v1", Credential: "provider", Timeout: 5 * time.Second}},
			Aliases:   map[string]gateway.Alias{"embed": {Type: gateway.TypeEmbedding, Upstream: "provider", Model: "m"}},
		},
		AdminAccountID: f.adminAccount, IdentityStore: ids, TrustAllAccounts: true, StorePath: filepath.Join(t.TempDir(), "gateway.db"),
		Keys:           gateway.NewRemoteKeys(gateway.RemoteKeysOptions{RemoteOptions: o, Now: clock.now}),
		Grants:         map[string][]string{libraryKey: {"*"}},
		UsagePublisher: installation.NewUsage(o, mustPublicKey(t, mine.Credentials().Seed)),
	})
	require.NoError(t, err)
	defer gw.Close()
	gwWeb := httptest.NewTLSServer(gw.Srv.Handler)
	defer gwWeb.Close()

	embed := func(account, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"embed","input":"x"}`))
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("X-Blackbox-AccountID", account)
		rr := httptest.NewRecorder()
		gw.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}

	// The library applies an agent and grants it an alias, over both routes.
	apart := installation.NewAgents(installation.ClientOptions{BaseURL: front.URL, Client: front.Client(), Token: library.Token, Account: f.tenant})
	granting := gateway.NewRemoteGrants(gateway.RemoteOptions{BaseURL: gwWeb.URL, Client: gwWeb.Client(), Token: library.Token, Account: f.tenant})
	state, err := apart.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "reader", ManagedBy: "library", Kind: AgentKindHost})
	require.NoError(t, err)
	agent, err := f.as.Store().GetAgentByName(f.tenant, "reader")
	require.NoError(t, err)
	agentBearer := mintBearer(t, f.as, f.tenant, &agent.UserBase)
	assert.Equal(t, http.StatusForbidden, embed(f.tenant, agentBearer).Code, "no grant yet")
	require.NoError(t, granting.PutManagedGrant(gateway.Grant{Identity: state.PublicKey, Aliases: []string{"embed"}, ManagedBy: "library"}))

	// The call goes out with the vault's key, and its record arrives.
	rr := embed(f.tenant, agentBearer)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body)
	assert.Equal(t, "Bearer "+providerKey, asked.Load())
	require.Equal(t, http.StatusOK, embed(f.tenant, library.Credentials().JWT).Code, "a static grant of a key asked by name")
	assert.Equal(t, http.StatusUnauthorized, embed("A"+strings.Repeat("B", 55), agentBearer).Code)
	require.Eventually(t, func() bool {
		recs, _, err := f.as.aiUsageStore.Runs(AIRunQuery{Limit: 10})
		return err == nil && len(recs) == 2 && recs[0].Instance == gateway.UsageInstance && recs[0].Sender == mustPublicKey(t, mine.Credentials().Seed)
	}, 10*time.Second, 20*time.Millisecond)

	// The admin server falls silent: who and what is known goes on for a
	// while, and then the answer is to come again, never a refusal.
	away.Store(true)
	clock.add(30 * time.Second)
	assert.Equal(t, http.StatusOK, embed(f.tenant, agentBearer).Code, "known 30 s ago")
	clock.add(time.Minute)
	for _, c := range [][2]string{{f.tenant, agentBearer}, {f.tenant, f.member.bearer}} {
		rr = embed(c[0], c[1])
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
		assert.Equal(t, "5", rr.Header().Get("Retry-After"))
	}
	_, err = apart.ManagedAgentStates()
	assert.ErrorIs(t, err, installation.ErrUnavailable)

	// It is back: the agent is deleted, and refused within the cache.
	away.Store(false)
	clock.add(2 * time.Second)
	assert.Equal(t, http.StatusOK, embed(f.tenant, agentBearer).Code)
	require.NoError(t, granting.DeleteManagedGrant(state.PublicKey))
	require.NoError(t, apart.DeleteManagedAgent(f.tenant, "reader"))
	clock.add(11 * time.Second)
	assert.Equal(t, http.StatusUnauthorized, embed(f.tenant, agentBearer).Code)
	f.noLeak(t, []string{providerKey, mine.Credentials().Seed, library.Credentials().Seed, agent.Seed, agentBearer})
}
