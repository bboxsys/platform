package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hexSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestManagedAgentConfig(t *testing.T) {
	f := newVaultFixture(t)
	const by = "BrianAgent brian/runner"

	// Notices go out on the account's collector connection.
	srv := startTestNATS(t)
	mc, err := messenger.NewClientFromConn(natsConnect(t, srv), "test", "collector")
	require.NoError(t, err)
	f.as.collectors = &Collectors{adminServer: f.as, clients: map[string]*messenger.Client{f.tenant: mc}}
	notices := make(chan *nats.Msg, 8)
	sub, err := natsConnect(t, srv).ChanSubscribe("agents.config.>", notices)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	time.Sleep(50 * time.Millisecond)
	noNotice := func(why string) {
		t.Helper()
		select {
		case m := <-notices:
			t.Fatalf("%s: a notice on %s", why, m.Subject)
		case <-time.After(200 * time.Millisecond):
		}
	}
	notice := func(pk string) {
		t.Helper()
		select {
		case m := <-notices:
			assert.Equal(t, "agents.config."+pk, m.Subject)
			assert.Empty(t, m.Data)
		case <-time.After(2 * time.Second):
			t.Fatal("no config notice")
		}
	}

	apply := func(config string) (ManagedAgentState, error) {
		m := ManagedAgent{AccountID: f.tenant, Name: "runner", ManagedBy: by, Kind: AgentKindKubernetes}
		if config != "" {
			m.Config = json.RawMessage(config)
		}
		return f.as.ApplyManagedAgent(m)
	}

	// Stored compacted, versioned by the stored bytes; a new agent has no
	// one to tell.
	st, err := apply(`{ "jobs": [ "sweep" ], "every": "1h" }`)
	require.NoError(t, err)
	stored := `{"jobs":["sweep"],"every":"1h"}`
	assert.Equal(t, stored, string(st.Config))
	assert.Equal(t, hexSHA256(stored), st.ConfigVersion)
	noNotice("a new agent")

	// The same section again changes nothing.
	st2, err := apply(`{"jobs":["sweep"],   "every":"1h"}`)
	require.NoError(t, err)
	assert.Equal(t, st.ConfigVersion, st2.ConfigVersion)
	noNotice("an unchanged section")

	// The list carries it.
	var states []ManagedAgentState
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/managed-agents", nil, t).decode(t, &states)
	require.Len(t, states, 1)
	assert.JSONEq(t, stored, string(states[0].Config))
	assert.Equal(t, st.ConfigVersion, states[0].ConfigVersion)

	// The agent reads it with its bearer.
	agent, err := f.as.Store().GetAgentByName(f.tenant, "runner")
	require.NoError(t, err)
	bearer := f.bearerFor(t, f.tenant, agent)
	r := f.do(t, bearer, f.tenant, "GET", "/api/v1/agents/me/config", nil)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var ans AgentConfigResponse
	r.decode(t, &ans)
	assert.Equal(t, stored, string(ans.Config))
	assert.Equal(t, st.ConfigVersion, ans.Version)

	// A change is announced on the agent's own subject.
	st3, err := apply(`{"jobs":["sweep","index"]}`)
	require.NoError(t, err)
	assert.NotEqual(t, st.ConfigVersion, st3.ConfigVersion)
	notice(st.PublicKey)
	f.do(t, bearer, f.tenant, "GET", "/api/v1/agents/me/config", nil).decode(t, &ans)
	assert.Equal(t, `{"jobs":["sweep","index"]}`, string(ans.Config))

	// Removing it is a change too; null and empty are none.
	st4, err := apply(`null`)
	require.NoError(t, err)
	assert.Nil(t, st4.Config)
	assert.Empty(t, st4.ConfigVersion)
	notice(st.PublicKey)
	// The version of the access goes with it (TestAgentAccessVersion).
	accessOf := func(name string) string {
		t.Helper()
		a, err := f.as.Store().GetAgentByName(f.tenant, name)
		require.NoError(t, err)
		return agentAccessVersion(a)
	}
	r = f.do(t, bearer, f.tenant, "GET", "/api/v1/agents/me/config", nil)
	assert.JSONEq(t, `{"config":null,"version":"","generation":3,"access_version":"`+accessOf("runner")+`"}`, string(r.body))
	_, err = apply("")
	require.NoError(t, err)
	noNotice("none to none")

	// New permissions are announced too, so the agent renews its JWT now.
	_, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "runner", ManagedBy: by, Kind: AgentKindKubernetes,
		Permissions: &user.NATSPermissions{PublishAllow: []string{"api.brian.>"}, SubscribeAllow: []string{"jobs.>"}}})
	require.NoError(t, err)
	notice(st.PublicKey)

	// Only an object, and at most 64 KiB; the error names no value.
	for _, bad := range []string{`[1,2]`, `"text"`, `42`, `{"open":`, `{"a":1} {"b":2}`, `{"big":"` + strings.Repeat("v", MaxManagedConfigBytes) + `"}`} {
		_, err := apply(bad)
		require.Error(t, err, bad)
		assert.NotContains(t, err.Error(), "vvvv")
		assert.NotContains(t, err.Error(), "text")
	}
	noNotice("refused sections")

	// Any other identity gets none; no bearer is refused.
	plain, plainBearer := f.agentToken(t, f.tenant, "plain")
	r = f.do(t, plainBearer, f.tenant, "GET", "/api/v1/agents/me/config", nil)
	require.Equal(t, http.StatusOK, r.status)
	assert.JSONEq(t, `{"config":null,"version":"","generation":0,"access_version":"`+agentAccessVersion(plain)+`"}`, string(r.body))
	r = f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/agents/me/config", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	assert.JSONEq(t, `{"config":null,"version":"","generation":0}`, string(r.body))
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", f.tenant, "GET", "/api/v1/agents/me/config", nil).status)

	// Over natsapi, as over HTTPS.
	_, err = apply(`{"over":"nats"}`)
	require.NoError(t, err)
	notice(st.PublicKey)
	// The bridge serves the tenant's collector connection.
	require.NoError(t, f.as.StartNATSAPI(NATSAPIOptions{}))
	req, err := natsapi.NewRequest(context.Background(), http.MethodGet, AdminNATSService, "/api/v1/agents/me/config", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := natsapi.NewClient(natsConnect(t, srv)).Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.JSONEq(t, `{"config":{"over":"nats"},"version":"`+hexSHA256(`{"over":"nats"}`)+`","generation":4,"access_version":"`+accessOf("runner")+`"}`, string(body))
}

func claimsOf(t *testing.T, token string) *jwt.UserClaims {
	t.Helper()
	claims, err := jwt.DecodeUserClaims(token)
	require.NoError(t, err)
	return claims
}

// TestAgentAccessVersion: with its section an agent reads the version of the
// access a JWT issued to it now carries. It is its own JWT's until its
// permissions or its roles change, and again once it has renewed.
func TestAgentAccessVersion(t *testing.T) {
	f := newVaultFixture(t)
	m := ManagedAgent{AccountID: f.tenant, Name: "pod", ManagedBy: "BrianAgent brian/pod", Kind: AgentKindKubernetes,
		Permissions: &user.NATSPermissions{PublishAllow: []string{"api.brian.>"}, SubscribeAllow: []string{"jobs.>"}}}
	f.as.SetSignInVerifier(fakeVerifier{account: f.tenant, name: "pod"})
	signIn := func() string {
		t.Helper()
		r := f.do(t, "", "", "POST", "/api/v1/agents/signin", map[string]any{"kind": "kubernetes", "credential": "good-credential"})
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var ac user.AgentConfiguration
		r.decode(t, &ac)
		return ac.JWT
	}
	answered := func(token string) string {
		t.Helper()
		r := f.do(t, token, f.tenant, "GET", "/api/v1/agents/me/config", nil)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var ans AgentConfigResponse
		r.decode(t, &ans)
		return ans.AccessVersion
	}

	_, err := f.as.ApplyManagedAgent(m)
	require.NoError(t, err)
	token := signIn()
	require.NotEmpty(t, answered(token))
	assert.Equal(t, user.AccessVersion(claimsOf(t, token)), answered(token))

	for name, change := range map[string]func(){
		"a publish subject": func() {
			m.Permissions = &user.NATSPermissions{PublishAllow: []string{"api.brian.>", "api.command_server.>"}, SubscribeAllow: []string{"jobs.>"}}
		},
		"a subscribe subject": func() {
			m.Permissions = &user.NATSPermissions{PublishAllow: []string{"api.brian.>"}, SubscribeAllow: []string{"hooks.>"}}
		},
		"no permissions": func() { m.Permissions = nil },
		"a role":         func() { m.Roles = []string{user.RoleUser} },
	} {
		before := answered(token)
		change()
		_, err := f.as.ApplyManagedAgent(m)
		require.NoError(t, err)
		assert.NotEqual(t, before, answered(token), name)
		token = signIn()
		assert.Equal(t, user.AccessVersion(claimsOf(t, token)), answered(token), name)
	}

	// The section is no part of it.
	before := answered(token)
	m.Config = json.RawMessage(`{"tasks":[]}`)
	_, err = f.as.ApplyManagedAgent(m)
	require.NoError(t, err)
	assert.Equal(t, before, answered(token))
}

func TestManagedAgentPermissions(t *testing.T) {
	f := newVaultFixture(t)
	const by = "BrianAgent brian/pod"
	perms := &user.NATSPermissions{
		PublishAllow:   []string{"api.brian.>"},
		SubscribeAllow: []string{"jobs.>"},
		PublishDeny:    []string{"api.admin_service.DELETE.>"},
	}
	st, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "pod", ManagedBy: by, Kind: AgentKindKubernetes, Permissions: perms})
	require.NoError(t, err)
	assert.Equal(t, perms, st.Permissions)
	f.as.SetSignInVerifier(fakeVerifier{account: f.tenant, name: "pod"})

	checkClaims := func(token string, pubAllow, subAllow []string) {
		t.Helper()
		claims, err := jwt.DecodeUserClaims(token)
		require.NoError(t, err)
		assert.Equal(t, st.PublicKey, claims.Subject)
		for _, s := range pubAllow {
			assert.True(t, slices.Contains(claims.Permissions.Pub.Allow, s), "publish allow lacks %s: %v", s, claims.Permissions.Pub.Allow)
		}
		for _, s := range subAllow {
			assert.True(t, slices.Contains(claims.Permissions.Sub.Allow, s), "subscribe allow lacks %s: %v", s, claims.Permissions.Sub.Allow)
		}
	}
	session := func() []string {
		// The admin API on its own routes' subjects only.
		// Logs and usage on the agent's own key's subjects.
		return []string{"api.admin_service.GET.agents", "api.admin_service.POST.agents", "api.admin_service.GET.secrets", "_INBOX.>", user.AgentLogSubject(st.PublicKey), "sys.ai.usage.*." + st.PublicKey}
	}

	// Sign-in carries the permissions with the session's subjects.
	r := f.do(t, "", "", "POST", "/api/v1/agents/signin", map[string]any{"kind": "kubernetes", "credential": "good-credential"})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var ac user.AgentConfiguration
	r.decode(t, &ac)
	checkClaims(ac.JWT, append(session(), "api.brian.>"), []string{"jobs.>", "secrets.rotated.>", "_INBOX." + st.PublicKey + ".>", "agents.config." + st.PublicKey})
	claims, _ := jwt.DecodeUserClaims(ac.JWT)
	assert.Equal(t, []string{"api.admin_service.DELETE.>"}, []string(claims.Permissions.Pub.Deny), "deny lists are kept")

	// A kubernetes agent does not renew: it signs in again.
	assert.Equal(t, http.StatusUnauthorized, f.do(t, ac.JWT, f.tenant, "POST", "/api/v1/agents/renew", nil).status)
	signIn := func() string {
		t.Helper()
		r := f.do(t, "", "", "POST", "/api/v1/agents/signin", map[string]any{"kind": "kubernetes", "credential": "good-credential"})
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var again user.AgentConfiguration
		r.decode(t, &again)
		return again.JWT
	}
	checkClaims(signIn(), append(session(), "api.brian.>"), []string{"jobs.>", "agents.config." + st.PublicKey})

	// A change takes effect at the next sign-in; the identity is kept.
	st2, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "pod", ManagedBy: by, Kind: AgentKindKubernetes,
		Permissions: &user.NATSPermissions{PublishAllow: []string{"api.knowledge_server.>"}}})
	require.NoError(t, err)
	assert.Equal(t, st.PublicKey, st2.PublicKey)
	token := signIn()
	checkClaims(token, append(session(), "api.knowledge_server.>"), nil)
	claims, _ = jwt.DecodeUserClaims(token)
	assert.NotContains(t, claims.Permissions.Pub.Allow, "api.brian.>")
	own := []string{"secrets.rotated.>", user.AgentInboxPrefix(st.PublicKey) + ".>", user.AgentConfigSubject(st.PublicKey)}
	assert.ElementsMatch(t, own, []string(claims.Permissions.Sub.Allow), "without a subscribe list the agent hears its own subjects alone")

	// None on record: the JWT still has both lists, the agent's own
	// subjects and the calls of the API.
	st3, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "pod", ManagedBy: by, Kind: AgentKindKubernetes})
	require.NoError(t, err)
	assert.Nil(t, st3.Permissions)
	token = signIn()
	checkClaims(token, append(session(), user.MachinePublishSubjects()...), own)
	claims, _ = jwt.DecodeUserClaims(token)
	assert.ElementsMatch(t, own, []string(claims.Permissions.Sub.Allow))
	assert.NotContains(t, claims.Permissions.Pub.Allow, ">")
	stored, err := f.as.Store().GetAgentByName(f.tenant, "pod")
	require.NoError(t, err)
	assert.Nil(t, stored.Permissions)
}

// TestApplyManagedAgentUnchangedWritesNothing: an apply equal to the record
// stored writes no record (a write seals the seed again under a new nonce),
// logs no "managed agent applied" line and sends no notice, and still
// answers the state; a change writes, logs and announces once.
func TestApplyManagedAgentUnchangedWritesNothing(t *testing.T) {
	f := newVaultFixture(t)
	srv := startTestNATS(t)
	mc, err := messenger.NewClientFromConn(natsConnect(t, srv), "test", "collector")
	require.NoError(t, err)
	f.as.collectors = &Collectors{adminServer: f.as, clients: map[string]*messenger.Client{f.tenant: mc}}
	notices := make(chan *nats.Msg, 8)
	sub, err := natsConnect(t, srv).ChanSubscribe("agents.config.>", notices)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	time.Sleep(50 * time.Millisecond)
	countNotices := func() int {
		n := 0
		for {
			select {
			case <-notices:
				n++
			case <-time.After(200 * time.Millisecond):
				return n
			}
		}
	}
	// Log lines reach the capture asynchronously.
	applied := func() int { return strings.Count(f.logs.all(), "managed agent applied") }
	appliedIs := func(n int, why string) {
		t.Helper()
		require.Eventually(t, func() bool { return applied() == n }, 2*time.Second, 10*time.Millisecond, "%s: %d lines", why, applied())
	}
	stored := func() map[string]string { return sealedValues(t, f.as.Store().Store) }

	m := ManagedAgent{AccountID: f.tenant, Name: "pod", ManagedBy: "BrianAgent brian/pod", Kind: AgentKindKubernetes,
		Roles: []string{user.RoleUser}, Secrets: []string{"db", "api"}, Config: json.RawMessage(`{"tasks":[]}`),
		Permissions: &user.NATSPermissions{PublishAllow: []string{"api.knowledge_server.>"}}}
	first, err := f.as.ApplyManagedAgent(m)
	require.NoError(t, err)
	appliedIs(1, "the first apply")
	before := stored()

	for i := range 3 {
		again := m
		again.Secrets = []string{"api", "db", "db"}
		again.Config = json.RawMessage(`{ "tasks": [ ] }`)
		st, err := f.as.ApplyManagedAgent(again)
		require.NoError(t, err)
		assert.Equal(t, first.PublicKey, st.PublicKey)
		assert.Equal(t, first.ConfigVersion, st.ConfigVersion, "pass %d", i)
		assert.Equal(t, []string{"api", "db"}, st.Secrets)
	}
	assert.Equal(t, before, stored(), "an equal apply writes no record")
	assert.Zero(t, countNotices(), "an equal apply announces nothing")
	assert.Equal(t, 1, applied(), "an equal apply logs nothing")

	changed := m
	changed.Config = json.RawMessage(`{"tasks":[{"name":"t"}]}`)
	_, err = f.as.ApplyManagedAgent(changed)
	require.NoError(t, err)
	assert.NotEqual(t, before, stored())
	appliedIs(2, "a changed section")
	assert.Equal(t, 1, countNotices())
	_, err = f.as.ApplyManagedAgent(changed)
	require.NoError(t, err)
	assert.Zero(t, countNotices())
	assert.Equal(t, 2, applied())

	// Each field counts: the managed_by, the kind, the secrets.
	for name, edit := range map[string]func(*ManagedAgent){
		"managed_by": func(m *ManagedAgent) { m.ManagedBy = "BrianAgent brian/other" },
		"kind":       func(m *ManagedAgent) { m.Kind = AgentKindHost },
		"secrets":    func(m *ManagedAgent) { m.Secrets = []string{"db"} },
	} {
		n := applied()
		edit(&changed)
		_, err = f.as.ApplyManagedAgent(changed)
		require.NoError(t, err)
		appliedIs(n+1, name)
	}
}
