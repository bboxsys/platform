package instance

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// defaultOnly hides the lister of a resolver: a host that answers its
// default alone.
type defaultOnly struct{ ai.CredentialResolver }

// failingCreds is a host whose vault cannot be read.
type failingCreds struct {
	mapCreds
	err error
}

func (f failingCreds) Model(context.Context, string, string, string) (ai.Credential, error) {
	return ai.Credential{}, f.err
}

func (f failingCreds) Models(context.Context, string, string) ([]ai.Credential, error) {
	return nil, f.err
}

func credNames(creds []ai.Credential) []string {
	out := []string{}
	for _, c := range creds {
		out = append(out, c.Name+"/"+c.Provider)
	}
	return out
}

func onlyAccount(id string) func(string) bool {
	return func(accountID string) bool { return accountID == id }
}

// TestGatewayAccountsResolve: what each name resolves to and what is
// listed, for a gateway without Accounts, for an account it accepts (the
// same) and for one it refuses (the host's credentials alone, whatever
// OfferCredentials says).
func TestGatewayAccountsResolve(t *testing.T) {
	// "sneaky" is the host's first: its default, were it usable.
	host := mapCreds{models: []ai.Credential{
		{Name: "sneaky", Provider: ai.ProviderGateway, Model: "opus"},
		{Name: "vault", Provider: ai.ProviderAnthropic, Bearer: "k"},
		{Name: "sonnet", Provider: ai.ProviderAnthropic, Bearer: "k"},
		{Name: GatewayCredentialName, Provider: ai.ProviderAnthropic, Bearer: "k"},
	}}
	const none = ""
	alone := map[string]string{
		"": "opus/gateway", "opus": "opus/gateway", "sonnet": "sonnet/gateway", "vault": "opus/gateway",
		GatewayCredentialName: "opus/gateway", "unknown": "opus/gateway", "sneaky": "opus/gateway",
	}
	beside := map[string]string{
		"": "opus/gateway", "opus": "opus/gateway", "sonnet": "sonnet/gateway", "vault": "vault/anthropic",
		GatewayCredentialName: "opus/gateway", "unknown": "opus/gateway", "sneaky": "opus/gateway",
	}
	refused := map[string]string{
		"": "vault/anthropic", "opus": none, "sonnet": "sonnet/anthropic", "vault": "vault/anthropic",
		GatewayCredentialName: "gateway/anthropic", "unknown": none, "sneaky": none,
	}
	refusedList := []string{"vault/anthropic", "sonnet/anthropic", "gateway/anthropic"}
	aliases := []string{"opus/gateway", "sonnet/gateway"}
	for _, tc := range []struct {
		name     string
		accounts func(string) bool
		offer    bool
		want     map[string]string
		list     []string
	}{
		{"nil, alone", nil, false, alone, aliases},
		{"nil, beside", nil, true, beside, append(aliases[:2:2], "vault/anthropic")},
		{"allowed, alone", onlyAccount("A"), false, alone, aliases},
		{"allowed, beside", onlyAccount("A"), true, beside, append(aliases[:2:2], "vault/anthropic")},
		{"refused, alone", onlyAccount("B"), false, refused, refusedList},
		{"refused, beside", onlyAccount("B"), true, refused, refusedList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &ModelGateway{URL: "https://gateway.example.com/v1", Alias: "opus", Aliases: []string{"sonnet"},
				Token: staticKey, OfferCredentials: tc.offer, Accounts: tc.accounts}
			creds := gatewayCredentials{inner: host, gw: g}
			for name, want := range tc.want {
				c, err := creds.Model(context.Background(), "A", "U", name)
				if want == none {
					assert.ErrorIs(t, err, ai.ErrNoCredential, name)
					assert.Empty(t, c, name)
					continue
				}
				require.NoError(t, err, name)
				assert.Equal(t, want, c.Name+"/"+c.Provider, name)
			}
			list, err := creds.Models(context.Background(), "A", "U")
			require.NoError(t, err)
			assert.Equal(t, tc.list, credNames(list))
		})
	}
}

// TestGatewayRefusedAccountHosts: a refused account and the shapes of a
// host's resolver: one without a list, one with nothing, one whose only
// credential names the gateway, and one that fails, whose error is passed
// on rather than hidden. No alias, or none yet, changes nothing.
func TestGatewayRefusedAccountHosts(t *testing.T) {
	ctx := context.Background()
	vault := mapCreds{models: []ai.Credential{{Name: "vault", Provider: ai.ProviderAnthropic}}}
	sneaky := mapCreds{models: []ai.Credential{{Name: "sneaky", Provider: ai.ProviderGateway}}}
	broken := errors.New("the vault is sealed")
	for _, tc := range []struct {
		name  string
		inner ai.CredentialResolver
		want  []string
		err   error
	}{
		{"a list", vault, []string{"vault/anthropic"}, nil},
		{"no list", defaultOnly{vault}, []string{"vault/anthropic"}, nil},
		{"nothing", ai.StaticCredentials{}, []string{}, nil},
		{"nothing and no list", defaultOnly{mapCreds{}}, []string{}, nil},
		{"the gateway's provider alone", sneaky, []string{}, nil},
		{"the gateway's provider and no list", defaultOnly{sneaky}, []string{}, nil},
		{"failing", failingCreds{err: broken}, nil, broken},
		{"failing and no list", defaultOnly{failingCreds{err: broken}}, nil, broken},
	} {
		for _, offer := range []bool{true, false} {
			for _, more := range [][]GatewayAlias{nil, {{Name: "opus", Type: GatewayMessages}}} {
				g := &ModelGateway{URL: "https://gateway.example.com/v1", Token: staticKey, OfferCredentials: offer,
					More: func() []GatewayAlias { return more }, Accounts: func(string) bool { return false }}
				creds := gatewayCredentials{inner: tc.inner, gw: g}
				list, err := creds.Models(ctx, "A", "U")
				c, merr := creds.Model(ctx, "A", "U", "")
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, tc.name)
					assert.ErrorIs(t, merr, tc.err, tc.name)
					continue
				}
				require.NoError(t, err, tc.name)
				assert.Equal(t, tc.want, credNames(list), tc.name)
				if len(tc.want) == 0 {
					assert.ErrorIs(t, merr, ai.ErrNoCredential, tc.name)
					continue
				}
				require.NoError(t, merr, tc.name)
				assert.Equal(t, tc.want[0], c.Name+"/"+c.Provider, tc.name)
			}
		}
	}
}

// TestGatewayAccountsIsAskedForTheCaller: the predicate gets the caller's
// account id, "" as it is, at every resolution and listing; the other
// kinds of credential never ask it.
func TestGatewayAccountsIsAskedForTheCaller(t *testing.T) {
	ctx := context.Background()
	var asked []string
	g := &ModelGateway{URL: "https://gateway.example.com/v1", Alias: "opus", Token: staticKey,
		Accounts: func(id string) bool { asked = append(asked, id); return id == "" }}
	emb := &ai.Credential{Name: "emb"}
	creds := gatewayCredentials{gw: g, inner: ai.StaticCredentials{EmbeddingCredential: emb, RerankCredential: &ai.Credential{Name: "rr"},
		MCPServerCredentials: []ai.Credential{{Name: "mcp"}}}}

	_, err := creds.Model(ctx, "ACCT-1", "U", "opus")
	assert.ErrorIs(t, err, ai.ErrNoCredential)
	_, err = creds.Models(ctx, "ACCT-2", "U")
	require.NoError(t, err)
	c, err := creds.Model(ctx, "", "U", "opus")
	require.NoError(t, err)
	assert.Equal(t, ai.ProviderGateway, c.Provider, "the predicate decides for a caller without an account")
	assert.Equal(t, []string{"ACCT-1", "ACCT-2", ""}, asked)

	c, err = creds.Embedding(ctx, "ACCT-1", "U", "")
	require.NoError(t, err)
	assert.Equal(t, "emb", c.Name)
	c, err = creds.Rerank(ctx, "ACCT-1", "U", "")
	require.NoError(t, err)
	assert.Equal(t, "rr", c.Name)
	servers, err := creds.MCPServers(ctx, "ACCT-1", "U")
	require.NoError(t, err)
	assert.Len(t, servers, 1)
	assert.Len(t, asked, 3)
}

// TestGatewayRefusedAccountNeverReachesTheGateway runs the whole service
// with real providers. While the account is accepted it runs on both kinds
// of alias, which leaves their providers, token and all, in the service's
// cache. Refused, nothing it can do reaches them: a new session, a stale
// session, a switch, or a host's turn. A stale session fails cleanly and
// goes on once switched to a credential of the caller's.
func TestGatewayRefusedAccountNeverReachesTheGateway(t *testing.T) {
	for _, offer := range []bool{true, false} {
		gwSrv, elsewhere := newStandIn(t), newStandIn(t)
		var allowed atomic.Bool
		allowed.Store(true)
		h, _ := besideHarness(t, gwSrv.URL, elsewhere.URL, func(g *ModelGateway) {
			g.OfferCredentials = offer
			g.Accounts = func(id string) bool { return id == "ACCT" && allowed.Load() }
		})
		const sessions = "/api/v1/ai/sessions"
		create := func(cred string) (int, ai.Session) {
			t.Helper()
			rr := h.do("alice", http.MethodPost, sessions, `{"credential":"`+cred+`"}`)
			var s ai.Session
			if rr.Code == http.StatusCreated {
				require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &s))
			}
			return rr.Code, s
		}
		send := func(id string) int {
			t.Helper()
			return h.do("alice", http.MethodPost, sessions+"/"+id+"/messages", `{"content":"hi"}`).Code
		}
		patch := func(id, cred string) int {
			t.Helper()
			return h.do("alice", http.MethodPatch, sessions+"/"+id, `{"credential":"`+cred+`"}`).Code
		}
		turn := func(in ai.TurnRequest) error {
			in.Prompt = "hi"
			_, err := h.inst.Service().Turn(context.Background(), ai.Caller{AccountID: "ACCT", UserID: "alice", Bearer: "tok-alice"}, in)
			return err
		}

		code, messages := create("claude-opus-5-5")
		require.Equal(t, http.StatusCreated, code)
		require.Equal(t, http.StatusOK, send(messages.ID))
		code, chat := create("gemini-pro")
		require.Equal(t, http.StatusCreated, code)
		require.Equal(t, http.StatusOK, send(chat.ID))
		before, _, _, _ := gwSrv.seen()
		require.Len(t, before, 2, "both providers are built and cached")

		allowed.Store(false)
		st := status(t, h)
		require.NotNil(t, st.Model)
		assert.Equal(t, "anthropic-direct", st.Model.Name)
		assert.Equal(t, []string{"anthropic-direct/anthropic", "claude-sonnet-5-5/anthropic", "gateway/anthropic"}, refNames(st.Models))

		// New sessions, and turns, on an alias.
		for _, name := range []string{"claude-opus-5-5", "gemini-pro", "qwen-fast", "sneaky"} {
			code, _ = create(name)
			assert.Equal(t, http.StatusPreconditionFailed, code, name)
			assert.ErrorIs(t, turn(ai.TurnRequest{Model: name}), ai.ErrNoModelCredential, name)
		}
		// Stale sessions, by message and by turn.
		for _, id := range []string{messages.ID, chat.ID} {
			assert.Equal(t, http.StatusPreconditionFailed, send(id))
			assert.ErrorIs(t, turn(ai.TurnRequest{SessionID: id}), ai.ErrNoModelCredential)
		}
		// A switch to an alias, from a session on a credential.
		code, own := create("")
		require.Equal(t, http.StatusCreated, code)
		assert.Equal(t, "anthropic-direct", own.Credential)
		assert.Equal(t, http.StatusOK, send(own.ID))
		for _, name := range []string{"claude-opus-5-5", "gemini-pro", "sneaky"} {
			assert.Equal(t, http.StatusNotFound, patch(own.ID, name), name)
		}
		// The stale session goes on once the caller chooses a credential,
		// one named like an alias included: it is the host's.
		assert.Equal(t, http.StatusOK, patch(messages.ID, "claude-sonnet-5-5"))
		assert.Equal(t, http.StatusOK, send(messages.ID))

		after, _, _, _ := gwSrv.seen()
		assert.Equal(t, before, after, "the gateway was not called for the refused account")
		paths, auth, keys, _ := elsewhere.seen()
		assert.Len(t, paths, 2)
		for i := range paths {
			assert.Equal(t, vaultKey, keys[i])
			assert.NotContains(t, auth[i], gatewayJWT)
		}
	}
}

// TestRemoteGatewayLeavesAccountsToTheHost: the configured names are
// carried, not applied.
func TestRemoteGatewayLeavesAccountsToTheHost(t *testing.T) {
	s := newRemoteStandIn(t)
	r, _ := newRemote(t, RemoteGatewayOptions{URL: s.URL + "/v1", Key: staticKey, Accounts: []string{"family"}})
	assert.Nil(t, r.ModelGateway().Accounts)
	assert.Equal(t, []string{"family"}, r.Accounts())
}
