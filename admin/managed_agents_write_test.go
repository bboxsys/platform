package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlyAHolderOfAgentsManageWritesManagedAgents(t *testing.T) {
	f := newRemoteFixture(t)
	_, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "there", ManagedBy: "test there", Kind: AgentKindHost})
	require.NoError(t, err)
	body := map[string]any{"managed_by": "test", "kind": AgentKindHost}
	for _, c := range f.strangers(t, f.agents) {
		for _, path := range []string{"/api/v1/managed-agents/" + f.tenant + "/there", "/api/v1/managed-agents/" + f.tenant + "/new"} {
			r := f.do(t, c.bearer, c.account, "PUT", path, body)
			assert.True(t, refused(r.status), "%s: PUT answers %d", c.name, r.status)
			assert.NotContains(t, string(r.body), "there", c.name)
			r = f.do(t, c.bearer, c.account, "DELETE", path, nil)
			assert.True(t, refused(r.status), "%s: DELETE answers %d", c.name, r.status)
		}
	}
	states, err := f.as.ManagedAgentStates()
	require.NoError(t, err)
	require.Len(t, states, 1, "nothing was made and nothing removed")
	assert.Equal(t, "test there", states[0].ManagedBy)

	r := f.do(t, f.agents.bearer, f.agents.account, "PUT", "/api/v1/managed-agents/"+f.tenant+"/new", body)
	assert.Equal(t, http.StatusOK, r.status, string(r.body))
}

// Who read the list before the capability existed reads the same now.
func TestAdministratorsKeepTheListOfTheirManagedAgents(t *testing.T) {
	f := newRemoteFixture(t)
	for _, account := range []string{f.tenant, f.other} {
		_, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: account, Name: "reader", ManagedBy: "test", Kind: AgentKindHost, Config: json.RawMessage(`{"a":1}`)})
		require.NoError(t, err)
	}
	list := func(bearer, account, query string) ([]ManagedAgentState, int) {
		t.Helper()
		r := f.do(t, bearer, account, "GET", "/api/v1/managed-agents"+query, nil)
		var got []ManagedAgentState
		if r.status == http.StatusOK {
			r.decode(t, &got)
		}
		return got, r.status
	}
	got, status := list(f.tenantAdmin.bearer, f.tenant, "")
	require.Equal(t, http.StatusOK, status)
	require.Len(t, got, 1)
	assert.Equal(t, f.tenant, got[0].AccountID)
	got, _ = list(f.super.bearer, f.adminAccount, "")
	assert.Len(t, got, 2)
	got, _ = list(f.super.bearer, f.adminAccount, "?account_id="+f.other)
	require.Len(t, got, 1)
	assert.NotEmpty(t, got[0].Config)
	got, _ = list(f.super.bearer, f.adminAccount, "?sections=false")
	require.Len(t, got, 2)
	assert.Empty(t, got[0].Config)
	r := f.do(t, f.super.bearer, f.adminAccount, "GET", "/api/v1/managed-agents?limit=1", nil)
	assert.Contains(t, string(r.body), `"has_more":true`, "a page is an administrator's to ask for")

	for _, c := range f.strangers(t, f.agents) {
		if c.name == "a super administrator" || c.name == "an account administrator" {
			continue
		}
		_, status := list(c.bearer, c.account, "")
		assert.True(t, refused(status), "%s: the list answers %d", c.name, status)
	}
}

func TestTheListOfAHolderIsWholeOrAnError(t *testing.T) {
	f := newRemoteFixture(t)
	for _, account := range []string{f.tenant, f.other, f.adminAccount} {
		_, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: account, Name: "reader", ManagedBy: "test", Kind: AgentKindHost, Config: json.RawMessage(`{"a":1}`)})
		require.NoError(t, err)
	}
	f.agentToken(t, f.tenant, "plain")
	remote := installation.NewAgents(f.options(f.agents))

	whole, err := remote.ManagedAgentStates()
	require.NoError(t, err)
	inProcess, err := f.as.ManagedAgentStates()
	require.NoError(t, err)
	slices.SortFunc(inProcess, func(a, b ManagedAgentState) int { return strings.Compare(a.AccountID, b.AccountID) })
	want, _ := json.Marshal(inProcess)
	got, _ := json.Marshal(whole)
	assert.JSONEq(t, string(want), string(got), "every account's, and the unmanaged agent not among them")

	bare, err := remote.ManagedAgentStatesWithoutSections()
	require.NoError(t, err)
	require.Len(t, bare, 3)
	for i, s := range bare {
		assert.Empty(t, s.Config)
		assert.Equal(t, whole[i].ConfigVersion, s.ConfigVersion)
		assert.NotEmpty(t, s.ConfigVersion)
		assert.Equal(t, int64(1), s.ConfigGeneration)
	}

	for _, part := range []string{"limit=1", "offset=0", "account_id=" + f.tenant, "sections=no"} {
		r := f.do(t, f.agents.bearer, f.agents.account, "GET", "/api/v1/managed-agents?"+part, nil)
		assert.Equal(t, http.StatusBadRequest, r.status, part)
	}

	// An agent whose record does not open would be missing from the list:
	// the whole is refused, and nobody takes it for a short one.
	agent, err := f.as.st.GetAgentByName(f.other, "reader")
	require.NoError(t, err)
	key := store.ScopedKey(f.other, "agent", agent.HostID)
	raw, err := f.as.st.GetOneRaw(key)
	require.NoError(t, err)
	var broken map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &broken))
	broken["seed"] = "enc2:AAAA"
	require.NoError(t, f.as.st.PutOne(key, broken))
	short, err := f.as.ManagedAgentStates()
	require.NoError(t, err)
	require.Len(t, short, 2, "what the test is about")
	r := f.do(t, f.agents.bearer, f.agents.account, "GET", "/api/v1/managed-agents", nil)
	assert.Equal(t, http.StatusInternalServerError, r.status, string(r.body))
	_, err = remote.ManagedAgentStates()
	assert.ErrorIs(t, err, installation.ErrUnavailable)
}

// managedAgents is what the in-process form and the network form both are.
type managedAgents interface {
	ApplyManagedAgent(ManagedAgent) (ManagedAgentState, error)
	DeleteManagedAgent(accountID, name string) error
	ManagedAgentStates() ([]ManagedAgentState, error)
}

// bothManagedAgents runs a test over the two forms.
func bothManagedAgents(t *testing.T, test func(t *testing.T, f *remoteFixture, agents managedAgents)) {
	t.Run("in the process", func(t *testing.T) { f := newRemoteFixture(t); test(t, f, f.as) })
	t.Run("over the network", func(t *testing.T) {
		f := newRemoteFixture(t)
		test(t, f, installation.NewAgents(f.options(f.agents)))
	})
}

func TestAManagedAgentIsAppliedAlikeInTheProcessAndOverTheNetwork(t *testing.T) {
	bothManagedAgents(t, func(t *testing.T, f *remoteFixture, agents managedAgents) {
		f.agentToken(t, f.tenant, "console")
		full := ManagedAgent{AccountID: f.tenant, Name: "reader", ManagedBy: "test reader", Kind: AgentKindKubernetes, Roles: []string{user.RoleUser},
			Secrets: []string{"db", "api", "db"}, Config: json.RawMessage(`{ "tasks": { "a<b": 1 } }`), SignIn: "agents/reader",
			Permissions: &user.NATSPermissions{PublishAllow: []string{"api.example.>"}, SubscribeAllow: []string{"jobs.>"}}}
		change := func(edit func(*ManagedAgent)) ManagedAgent { m := full; edit(&m); return m }

		state, err := agents.ApplyManagedAgent(full)
		require.NoError(t, err)
		assert.Equal(t, []string{"api", "db"}, state.Secrets)
		assert.Equal(t, []string{"api", "db"}, state.MissingSecrets)
		assert.Equal(t, "agents/reader", state.SignIn)
		assert.Equal(t, int64(1), state.ConfigGeneration)
		assert.Equal(t, full.Permissions, state.Permissions)
		stored, err := f.as.st.GetAgentByName(f.tenant, "reader")
		require.NoError(t, err)
		assert.Equal(t, stored.PublicKey, state.PublicKey)
		assert.Equal(t, ConfigVersion(stored.ManagedConfig), state.ConfigVersion)
		assert.Equal(t, "agents/reader", stored.SignIn)

		tooLarge := json.RawMessage(`{"big":"` + strings.Repeat("v", MaxManagedConfigBytes) + `"}`)
		for _, c := range []struct {
			name string
			m    ManagedAgent
			want error // nil: refused, by no sentinel
		}{
			{"no managed_by", change(func(m *ManagedAgent) { m.ManagedBy = "" }), nil},
			{"another kind", change(func(m *ManagedAgent) { m.Kind = "robot" }), nil},
			{"a role that is none", change(func(m *ManagedAgent) { m.Roles = []string{"operator"} }), nil},
			{"a name that is no label", change(func(m *ManagedAgent) { m.Name = "Reader One" }), nil},
			{"a secret that is no label", change(func(m *ManagedAgent) { m.Secrets = []string{"a:b"} }), nil},
			{"a section that is no object", change(func(m *ManagedAgent) { m.Config = json.RawMessage(`[1]`) }), nil},
			{"a section too large", change(func(m *ManagedAgent) { m.Config = tooLarge }), nil},
			{"a sign-in with a space", change(func(m *ManagedAgent) { m.SignIn = "agents/ reader" }), nil},
			{"a sign-in of a host", change(func(m *ManagedAgent) { m.Kind = AgentKindHost }), nil},
			{"another agent's sign-in", change(func(m *ManagedAgent) { m.Name = "second" }), nil},
			{"another account's agent's sign-in", change(func(m *ManagedAgent) { m.AccountID = f.other }), nil},
			{"no such account", change(func(m *ManagedAgent) { m.AccountID = "ANOBODY"; m.SignIn = "" }), nil},
			{"a name the console gave", change(func(m *ManagedAgent) { m.Name = "console"; m.SignIn = "" }), ErrAgentNameTaken},
		} {
			_, err := agents.ApplyManagedAgent(c.m)
			require.Error(t, err, c.name)
			assert.NotErrorIs(t, err, installation.ErrUnavailable, "%s: a refusal is an answer", c.name)
			if c.want != nil {
				assert.ErrorIs(t, err, c.want, c.name)
			}
		}
		states, err := agents.ManagedAgentStates()
		require.NoError(t, err)
		require.Len(t, states, 1, "nothing refused was stored")
		assert.Equal(t, int64(1), states[0].ConfigGeneration)

		// A change, then the agent moves its sign-in to another one.
		state, err = agents.ApplyManagedAgent(change(func(m *ManagedAgent) { m.Config = json.RawMessage(`{"b":2}`); m.SignIn = "agents/moved" }))
		require.NoError(t, err)
		assert.Equal(t, int64(2), state.ConfigGeneration)
		_, err = agents.ApplyManagedAgent(change(func(m *ManagedAgent) { m.Name = "second" }))
		require.NoError(t, err, "the subject is free again")

		assert.ErrorIs(t, agents.DeleteManagedAgent(f.tenant, "console"), ErrAgentNotManaged)
		require.NoError(t, agents.DeleteManagedAgent(f.tenant, "reader"))
		require.NoError(t, agents.DeleteManagedAgent(f.tenant, "reader"), "one that is gone is no error")
		require.NoError(t, agents.DeleteManagedAgent("ANOBODY", "reader"))
		states, err = agents.ManagedAgentStates()
		require.NoError(t, err)
		require.Len(t, states, 1)
		assert.Equal(t, "second", states[0].Name)
		_, err = f.as.st.GetAgentByName(f.tenant, "console")
		assert.NoError(t, err, "the console's agent stays")
	})
}

// An encoder writes "<" as six bytes: a section that is nearly the largest
// is as large over the network as in the process.
func TestASectionIsMeasuredAlikeInTheProcessAndOverTheNetwork(t *testing.T) {
	versions := map[string]bool{}
	bothManagedAgents(t, func(t *testing.T, f *remoteFixture, agents managedAgents) {
		section := func(size int) ManagedAgent {
			text := strings.Repeat(`<&>`, 1000) + `\\u003c \"\n\u00e9`
			text += strings.Repeat("v", size-len(text)-len(`{"p":""}`))
			return ManagedAgent{AccountID: f.tenant, Name: "reader", ManagedBy: "test", Kind: AgentKindHost, Config: json.RawMessage(`{"p":"` + text + `"}`)}
		}
		state, err := agents.ApplyManagedAgent(section(MaxManagedConfigBytes))
		require.NoError(t, err)
		versions[state.ConfigVersion] = true
		var got struct{ P string }
		stored, err := f.as.st.GetAgentByName(f.tenant, "reader")
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(stored.ManagedConfig, &got))
		assert.Contains(t, got.P, `<&>\u003c "`+"\n\u00e9v", "the text is what it was")
		_, err = agents.ApplyManagedAgent(section(MaxManagedConfigBytes + 1))
		assert.Error(t, err)
	})
	assert.Len(t, versions, 1, "one section, one version")
}

func TestAnApplyThatChangesNothingWritesAndAnnouncesNothing(t *testing.T) {
	bothManagedAgents(t, func(t *testing.T, f *remoteFixture, agents managedAgents) {
		srv := startTestNATS(t)
		mc, err := messenger.NewClientFromConn(natsConnect(t, srv), "test", "collector")
		require.NoError(t, err)
		f.as.collectors = &Collectors{adminServer: f.as, clients: map[string]*messenger.Client{f.tenant: mc}}
		t.Cleanup(func() { f.as.collectors = nil })
		notices := make(chan *nats.Msg, 8)
		listener := natsConnect(t, srv)
		_, err = listener.ChanSubscribe("agents.config.>", notices)
		require.NoError(t, err)
		require.NoError(t, listener.Flush())

		m := ManagedAgent{AccountID: f.tenant, Name: "reader", ManagedBy: "test", Kind: AgentKindKubernetes, Config: json.RawMessage(`{"a": "<b>"}`), SignIn: "agents/reader",
			Permissions: &user.NATSPermissions{PublishAllow: []string{"api.example.>"}}}
		first, err := agents.ApplyManagedAgent(m)
		require.NoError(t, err)
		agent, err := f.as.st.GetAgentByName(f.tenant, "reader")
		require.NoError(t, err)
		key := store.ScopedKey(f.tenant, "agent", agent.HostID)
		before, err := f.as.st.GetOneRaw(key)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return strings.Count(f.logs.all(), "managed agent applied") == 1 }, 5*time.Second, 5*time.Millisecond)

		for range 3 {
			again, err := agents.ApplyManagedAgent(m)
			require.NoError(t, err)
			assert.Equal(t, first.ConfigVersion, again.ConfigVersion)
			assert.Equal(t, int64(1), again.ConfigGeneration)
		}
		after, err := f.as.st.GetOneRaw(key)
		require.NoError(t, err)
		// A sealed value has a nonce: equal bytes are the same write.
		assert.Equal(t, before, after)

		m.SignIn = "agents/moved"
		_, err = agents.ApplyManagedAgent(m)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return strings.Count(f.logs.all(), "managed agent applied") == 2 }, 5*time.Second, 5*time.Millisecond,
			"one line for the first and one for the change")
		require.NoError(t, mc.Client.Conn.Flush())
		require.NoError(t, listener.Flush())
		assert.Empty(t, notices, "neither a new agent, nor the same one, nor a sign-in is announced")
	})
}

func TestNoAnswerHandsOutAnAgentsCredentials(t *testing.T) {
	f := newRemoteFixture(t)
	path := "/api/v1/managed-agents/" + f.tenant + "/reader"
	body := map[string]any{"managed_by": "test", "kind": AgentKindHost, "config": map[string]any{"a": 1}}
	var bodies [][]byte
	r := f.do(t, f.agents.bearer, f.agents.account, "PUT", path, body)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	bodies = append(bodies, r.body, f.do(t, f.agents.bearer, f.agents.account, "PUT", path, body).body,
		f.do(t, f.agents.bearer, f.agents.account, "GET", "/api/v1/managed-agents", nil).body)
	agent, err := f.as.st.GetAgentByName(f.tenant, "reader")
	require.NoError(t, err)
	require.NotEmpty(t, agent.Seed)
	bodies = append(bodies, f.do(t, f.agents.bearer, f.agents.account, "DELETE", path, nil).body)
	for _, b := range bodies {
		assert.NotContains(t, string(b), agent.Seed)
		assert.NotContains(t, string(b), `"seed"`)
		assert.NotContains(t, string(b), `"jwt"`)
		assert.NotContains(t, string(b), `"token"`)
		assert.NotContains(t, string(b), "eyJ", "a JWT begins so")
	}
	f.noLeak(t, []string{agent.Seed, f.agents.bearer})

	// Nor does the capability open another way to them.
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/pairing-tokens", map[string]any{"name": "reader"}},
		{"GET", "/api/v1/agents", nil},
		{"POST", "/api/v1/agents", map[string]any{"name": "mine"}},
		{"GET", "/api/v1/ai/upstream-keys/openrouter", nil},
	} {
		r := f.do(t, f.agents.bearer, f.agents.account, c.method, c.path, c.body)
		assert.True(t, refused(r.status), "%s %s answers %d", c.method, c.path, r.status)
	}
}

func TestAManagedAgentAdministersNothingWhateverItsRoles(t *testing.T) {
	f := newRemoteFixture(t)
	put := func(account, name string, body map[string]any) vaultReply {
		t.Helper()
		return f.do(t, f.agents.bearer, f.agents.account, "PUT", "/api/v1/managed-agents/"+account+"/"+name, body)
	}
	r := put(f.adminAccount, "mighty", map[string]any{"managed_by": "test", "kind": AgentKindHost, "roles": []string{user.RoleAdministrator}})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	agent, err := f.as.st.GetAgentByName(f.adminAccount, "mighty")
	require.NoError(t, err)
	bearer := f.bearerFor(t, f.adminAccount, agent)
	for _, path := range []string{"/api/v1/accounts", "/api/v1/managed-agents", "/api/v1/services", "/api/v1/secrets", "/api/v1/ai/usage/runs"} {
		assert.Equal(t, http.StatusForbidden, f.do(t, bearer, f.adminAccount, "GET", path, nil).status, path)
	}
	assert.Equal(t, http.StatusForbidden, f.do(t, bearer, f.adminAccount, "PUT", "/api/v1/managed-agents/"+f.tenant+"/x", map[string]any{"managed_by": "t", "kind": "host"}).status)

	// What the body says of the account and the name is the path's.
	r = put(f.tenant, "reader", map[string]any{"managed_by": "test", "kind": AgentKindHost, "account_id": f.other})
	assert.Equal(t, http.StatusBadRequest, r.status)
	r = put(f.tenant, "reader", map[string]any{"managed_by": "test", "kind": AgentKindHost, "name": "writer"})
	assert.Equal(t, http.StatusBadRequest, r.status)
	r = put(f.tenant, "reader", map[string]any{"managed_by": "test", "kind": AgentKindHost, "account_id": f.tenant, "name": "reader"})
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, http.StatusNotFound, put("ANOBODY", "reader", map[string]any{"managed_by": "test", "kind": AgentKindHost}).status)

	// The accounts the platform keeps for itself take no agent.
	sys, err := f.as.st.GetAccountByName(systemAccountName)
	require.NoError(t, err)
	require.NotEmpty(t, sys.ID)
	nodes := makeAccount(t, f.as, NodesAccountName)
	for _, account := range []string{sys.ID, nodes} {
		r = put(account, "listener", map[string]any{"managed_by": "test", "kind": AgentKindHost,
			"permissions": map[string]any{"subscribe_allow": []string{"$SYS.>"}}})
		assert.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		_, err := f.as.st.GetAgentByName(account, "listener")
		assert.ErrorIs(t, err, errAgentNotFound)
	}
}

func TestTheAgentASubjectSignsInAs(t *testing.T) {
	f := newRemoteFixture(t)
	by := func(subject string) (account, name string, known bool) {
		t.Helper()
		account, name, known, err := f.as.AgentBySignIn(subject)
		require.NoError(t, err)
		return account, name, known
	}
	apply := func(account, name, kind, subject string) {
		t.Helper()
		_, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: account, Name: name, ManagedBy: "test", Kind: kind, SignIn: subject})
		require.NoError(t, err)
	}
	_, _, known := by("agents/reader")
	assert.True(t, known, "no agent at all: nobody signs in, and that is known")

	apply(f.tenant, "reader", AgentKindKubernetes, "agents/reader")
	apply(f.other, "host", AgentKindHost, "")
	f.agentToken(t, f.tenant, "plain")
	account, name, known := by("agents/reader")
	assert.Equal(t, []any{f.tenant, "reader", true}, []any{account, name, known})
	_, name, known = by("agents/other")
	assert.Equal(t, []any{"", true}, []any{name, known}, "a host's agent and one that is not managed have no part in it")

	// One stored before the subjects were: it may be the one that asks.
	apply(f.other, "older", AgentKindKubernetes, "")
	_, name, known = by("agents/other")
	assert.Equal(t, []any{"", false}, []any{name, known})
	_, name, known = by("agents/reader")
	assert.Equal(t, []any{"reader", true}, []any{name, known}, "a match is one all the same")

	// An empty subject is not the agent without one.
	_, name, known, err := f.as.AgentBySignIn("")
	assert.Error(t, err)
	assert.Equal(t, []any{"", false}, []any{name, known})

	// Two with one subject, which no apply makes: nobody's.
	older, err := f.as.st.GetAgentByName(f.other, "older")
	require.NoError(t, err)
	older.SignIn = "agents/reader"
	require.NoError(t, f.as.st.PutAgent(f.other, older))
	_, name, _, err = f.as.AgentBySignIn("agents/reader")
	assert.Error(t, err)
	assert.Empty(t, name)
}

func TestAServiceWhoseCapabilityWasTakenAwayIsRefused(t *testing.T) {
	f := newRemoteFixture(t)
	remote := installation.NewAgents(f.options(f.agents))
	_, err := remote.ManagedAgentStates()
	require.NoError(t, err)
	require.NoError(t, f.as.st.setProcessIdentities(nil))
	_, err = remote.ManagedAgentStates()
	assert.ErrorIs(t, err, installation.ErrUnavailable, "it is about this process, and no empty list")
	var refusal *installation.RefusedError
	require.True(t, errors.As(err, &refusal))
	assert.Equal(t, http.StatusForbidden, refusal.Status)
	assert.ErrorIs(t, remote.DeleteManagedAgent(f.tenant, "x"), installation.ErrUnavailable)
}
