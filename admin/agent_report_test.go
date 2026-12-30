package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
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

const myStatusPath = "/api/v1/agents/me/status"

// managedRunner applies the managed agent "runner" of the tenant and
// answers its state and a bearer for it.
func managedRunner(t *testing.T, f *vaultFixture, config string) (ManagedAgentState, string) {
	t.Helper()
	st := applyRunner(t, f, config)
	agent, err := f.as.Store().GetAgentByName(f.tenant, "runner")
	require.NoError(t, err)
	return st, f.bearerFor(t, f.tenant, agent)
}

func applyRunner(t *testing.T, f *vaultFixture, config string) ManagedAgentState {
	t.Helper()
	st, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "runner", ManagedBy: "BrianAgent brian/runner",
		Kind: AgentKindHost, Config: json.RawMessage(config)})
	require.NoError(t, err)
	return st
}

// runnerState is the runner as ManagedAgentStates lists it.
func runnerState(t *testing.T, f *vaultFixture) ManagedAgentState {
	t.Helper()
	states, err := f.as.ManagedAgentStates()
	require.NoError(t, err)
	require.Len(t, states, 1)
	return states[0]
}

// postStatus sends raw as the body of the report route.
func postStatus(f *vaultFixture, bearer, raw string) vaultReply {
	r := httptest.NewRequest(http.MethodPost, myStatusPath, strings.NewReader(raw))
	r.Header.Set("X-Blackbox-AccountID", f.tenant)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	return vaultReply{status: rr.Code, body: rr.Body.Bytes()}
}

// TestASectionsGenerationCountsItsChanges: the first section is generation
// 1, an apply that changes nothing keeps it, a change and a removal raise it
// by one, and a change of anything but the section does not. The state and
// GET agents/me/config answer the same number.
func TestASectionsGenerationCountsItsChanges(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, "")
	generation := func(want int64, st ManagedAgentState, why string) {
		t.Helper()
		assert.Equal(t, want, st.ConfigGeneration, why)
		assert.Equal(t, want, runnerState(t, f).ConfigGeneration, why)
		var ans AgentConfigResponse
		f.do(t, bearer, f.tenant, "GET", "/api/v1/agents/me/config", nil).decode(t, &ans)
		assert.Equal(t, want, ans.Generation, why)
		assert.Equal(t, st.ConfigVersion, ans.Version, why)
	}
	generation(0, st, "never a section")
	generation(1, applyRunner(t, f, `{"tasks":[]}`), "the first section")
	before := sealedValues(t, f.as.Store().Store)
	st = applyRunner(t, f, `{ "tasks": [ ] }`)
	assert.Equal(t, before, sealedValues(t, f.as.Store().Store), "an unchanged section writes nothing")
	generation(1, st, "the same section")
	generation(2, applyRunner(t, f, `{"tasks":["a"]}`), "a changed section")
	generation(3, applyRunner(t, f, `{"tasks":[]}`), "an earlier section again is a change")

	st, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "runner", ManagedBy: "BrianAgent brian/runner",
		Kind: AgentKindHost, Config: json.RawMessage(`{"tasks":[]}`), Secrets: []string{"db"},
		Permissions: &user.NATSPermissions{PublishAllow: []string{"api.brian.>"}}})
	require.NoError(t, err)
	generation(3, st, "secrets and permissions are not the section")

	generation(4, applyRunner(t, f, "null"), "a removed section")
	generation(4, applyRunner(t, f, ""), "none to none")
	generation(5, applyRunner(t, f, `{"tasks":[]}`), "a section again")

	// An agent created with its section starts at 1.
	st, err = f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.other, Name: "born", ManagedBy: "BrianAgent brian/born",
		Kind: AgentKindHost, Config: json.RawMessage(`{"tasks":[]}`)})
	require.NoError(t, err)
	assert.EqualValues(t, 1, st.ConfigGeneration)
}

// TestASectionWithCharactersTheEncoderEscapesIsOneChange: the store's JSON
// encoder writes <, >, & and U+2028 as escapes. The same section applied
// again is no change, and its version is the one the agent reads.
func TestASectionWithCharactersTheEncoderEscapesIsOneChange(t *testing.T) {
	f := newVaultFixture(t)
	section := `{"p":"a < b && c > d","q":"\\u003c","r":"` + "\u2028" + `"}`
	st, bearer := managedRunner(t, f, section)
	var ans AgentConfigResponse
	r := f.do(t, bearer, f.tenant, "GET", "/api/v1/agents/me/config", nil)
	r.decode(t, &ans)
	stored, err := f.as.Store().GetAgentByName(f.tenant, "runner")
	require.NoError(t, err)
	assert.Equal(t, `{"config":`+string(stored.ManagedConfig)+`,"version":"`+ConfigVersion(stored.ManagedConfig)+`","generation":1,"access_version":"`+agentAccessVersion(stored)+`"}`+"\n", string(r.body),
		"the stored bytes go out untouched")
	assert.Equal(t, st.ConfigVersion, ans.Version)
	assert.Equal(t, ConfigVersion(ans.Config), ans.Version, "the version is of the bytes the agent gets")
	assert.JSONEq(t, section, string(ans.Config))
	before := sealedValues(t, f.as.Store().Store)
	st = applyRunner(t, f, section)
	assert.EqualValues(t, 1, st.ConfigGeneration)
	assert.Equal(t, before, sealedValues(t, f.as.Store().Store), "an unchanged section writes nothing")
	assert.Equal(t, ans.Version, runnerState(t, f).ConfigVersion)
}

// TestASectionStoredBeforeTheCounterIsGenerationZero: a record without the
// counter stays at 0, unwritten, until its section changes.
func TestASectionStoredBeforeTheCounterIsGenerationZero(t *testing.T) {
	f := newVaultFixture(t)
	applyRunner(t, f, `{"tasks":[]}`)
	agent, err := f.as.Store().GetAgentByName(f.tenant, "runner")
	require.NoError(t, err)
	agent.ManagedConfigGeneration = 0
	require.NoError(t, f.as.Store().PutAgent(f.tenant, agent))

	before := sealedValues(t, f.as.Store().Store)
	assert.Zero(t, applyRunner(t, f, `{"tasks":[]}`).ConfigGeneration)
	assert.Equal(t, before, sealedValues(t, f.as.Store().Store))
	assert.EqualValues(t, 1, applyRunner(t, f, `{"tasks":["a"]}`).ConfigGeneration)
}

// TestAnAgentsReportIsInItsState: the last report is carried by
// ManagedAgentStates and GET managed-agents with the admin's own time,
// counts as the agent being seen, replaces the one before, is nowhere in the
// store or the log, and goes with the agent.
func TestAnAgentsReportIsInItsState(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, `{"prompt":"section-text"}`)
	require.Nil(t, st.Report)
	require.True(t, st.LastSeen.IsZero())
	raw := string(f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/managed-agents", nil, t).body)
	assert.NotContains(t, raw, `"report"`, "none before the first report")

	start := time.Now().UTC()
	r := postStatus(f, bearer, `{"version":"`+st.ConfigVersion+`","generation":1,"source":"hub","agent_version":"0.51.0","transport":"nats",
		"product":{ "tasks": [ {"name":"product-text"} ] },"reported_at":"2001-01-01T00:00:00Z"}`)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	assert.Empty(t, r.body)

	got := runnerState(t, f)
	require.NotNil(t, got.Report)
	assert.WithinRange(t, got.Report.ReportedAt, start, time.Now().UTC())
	assert.WithinRange(t, got.LastSeen, start, time.Now().UTC(), "a report counts as seen")
	want := AgentReport{Version: st.ConfigVersion, Generation: 1, Source: AgentReportSourceHub, AgentVersion: "0.51.0", Transport: "nats",
		Product: json.RawMessage(`{"tasks":[{"name":"product-text"}]}`), ReportedAt: got.Report.ReportedAt}
	assert.Equal(t, want, *got.Report)

	// The list carries it under its JSON names.
	var states []struct {
		Report map[string]any `json:"report"`
	}
	f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/managed-agents", nil, t).decode(t, &states)
	require.Len(t, states, 1)
	keys := []string{}
	for k := range states[0].Report {
		keys = append(keys, k)
	}
	assert.ElementsMatch(t, []string{"version", "generation", "source", "agent_version", "transport", "product", "reported_at"}, keys)

	// What a caller does to its copy stays its own.
	got.Report.Product[0] = 'x'
	assert.Equal(t, want, *runnerState(t, f).Report)

	// The next report replaces it; none of a section and of a product is a
	// report too.
	require.Equal(t, http.StatusNoContent, postStatus(f, bearer, `{"version":"","generation":0,"source":"copy","agent_version":"0.51.0","transport":"https","product":null}`).status)
	got = runnerState(t, f)
	assert.Equal(t, AgentReport{Source: AgentReportSourceCopy, AgentVersion: "0.51.0", Transport: "https", ReportedAt: got.Report.ReportedAt}, *got.Report)

	// Its text is in no log line.
	time.Sleep(50 * time.Millisecond)
	f.noLeak(t, []string{"product-text", "section-text"})

	// Another agent's report is its own.
	other, otherBearer := f.agentToken(t, f.tenant, "plain")
	require.Equal(t, http.StatusNoContent, postStatus(f, otherBearer, `{"version":"other","source":"hub"}`).status)
	assert.Empty(t, runnerState(t, f).Report.Version)

	// Deleting an agent drops its report, a managed one's and a plain one's.
	require.NotNil(t, f.as.agentReports.get(f.tenant, st.PublicKey))
	require.NoError(t, f.as.DeleteManagedAgent(f.tenant, "runner"))
	assert.Nil(t, f.as.agentReports.get(f.tenant, st.PublicKey))
	require.NotNil(t, f.as.agentReports.get(f.tenant, other.PublicKey))
	require.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/agents/"+other.HostID+"?account_id="+f.tenant, nil, t).status)
	assert.Nil(t, f.as.agentReports.get(f.tenant, other.PublicKey))
	assert.Equal(t, http.StatusUnauthorized, postStatus(f, bearer, `{"source":"hub"}`).status, "a deleted agent is not on record")
	assert.Nil(t, f.as.agentReports.get(f.tenant, st.PublicKey))
}

// bodyThen is a request body that calls then as it is read.
type bodyThen struct {
	io.Reader
	then func()
}

func (b *bodyThen) Read(p []byte) (int, error) {
	if b.then != nil {
		b.then()
		b.then = nil
	}
	return b.Reader.Read(p)
}

// TestAnAgentDeletedWhileItsReportArrivesLeavesNone: a body may take as long
// as the server allows, and what a deletion dropped is not kept again.
func TestAnAgentDeletedWhileItsReportArrivesLeavesNone(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, `{"tasks":[]}`)
	r := httptest.NewRequest(http.MethodPost, myStatusPath, &bodyThen{Reader: strings.NewReader(`{"source":"hub"}`), then: func() {
		assert.NoError(t, f.as.DeleteManagedAgent(f.tenant, "runner"))
	}})
	r.Header.Set("X-Blackbox-AccountID", f.tenant)
	r.Header.Set("Authorization", "Bearer "+bearer)
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
	assert.Nil(t, f.as.agentReports.get(f.tenant, st.PublicKey))
	assert.True(t, f.as.Store().agentLastSeen(f.tenant, st.PublicKey).IsZero())
}

// TestDeletingAnAccountDropsItsAgentsReports: nothing of the account stays
// in memory.
func TestDeletingAnAccountDropsItsAgentsReports(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, `{"tasks":[]}`)
	require.Equal(t, http.StatusNoContent, postStatus(f, bearer, `{"source":"hub"}`).status)
	require.NotNil(t, f.as.agentReports.get(f.tenant, st.PublicKey))
	require.Equal(t, http.StatusNoContent, f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/accounts/"+f.tenant, nil, t).status)
	assert.Nil(t, f.as.agentReports.get(f.tenant, st.PublicKey))
}

// TestAReportThatIsRefusedKeepsNothing: the statuses of the route, an error
// that names no value, and no trace of a refused report.
func TestAReportThatIsRefusedKeepsNothing(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, `{"tasks":[]}`)
	filled := func(n int) string { return `{"v":"` + strings.Repeat("v", n-len(`{"v":""}`)) + `"}` }
	report := func(product string) string { return `{"source":"hub","product":` + product + `}` }

	for name, c := range map[string]struct {
		body   string
		status int
	}{
		"no body":                    {"", http.StatusBadRequest},
		"not JSON":                   {`{"source":"hub"`, http.StatusBadRequest},
		"two values":                 {`{"source":"hub"} {"source":"hub"}`, http.StatusBadRequest},
		"an array":                   {`["vvvv"]`, http.StatusBadRequest},
		"no source":                  {`{"version":"vvvv"}`, http.StatusBadRequest},
		"another source":             {`{"source":"vvvv"}`, http.StatusBadRequest},
		"a generation of text":       {`{"source":"hub","generation":"vvvv"}`, http.StatusBadRequest},
		"a product array":            {report(`["vvvv"]`), http.StatusBadRequest},
		"a product text":             {report(`"vvvv"`), http.StatusBadRequest},
		"a product number":           {report(`42`), http.StatusBadRequest},
		"a product too large":        {report(filled(MaxAgentReportProductBytes + 1)), http.StatusBadRequest},
		"a body too large":           {report(filled(MaxAgentStatusBytes)), http.StatusRequestEntityTooLarge},
		"a body too large, no JSON":  {strings.Repeat("v", MaxAgentStatusBytes+1), http.StatusRequestEntityTooLarge},
		"a body too large of spaces": {`{"source":"hub"}` + strings.Repeat(" ", MaxAgentStatusBytes), http.StatusRequestEntityTooLarge},
	} {
		r := postStatus(f, bearer, c.body)
		assert.Equal(t, c.status, r.status, "%s: %s", name, r.body)
		assert.NotEmpty(t, errorBody(t, r), name)
		assert.NotContains(t, string(r.body), "vvvv", name)
	}
	// No bearer, and a person or a service, whatever the body.
	assert.Equal(t, http.StatusUnauthorized, postStatus(f, "", `{"source":"hub"}`).status)
	assert.Equal(t, http.StatusForbidden, postStatus(f, f.tenantAdmin.bearer, `{"source":"hub"}`).status)
	svc, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.tenant, Name: "worker"})
	require.NoError(t, err)
	svcBearer := f.bearerFor(t, f.tenant, &user.Agent{UserBase: svc.UserBase})
	assert.Equal(t, http.StatusForbidden, postStatus(f, svcBearer, "").status)

	state := runnerState(t, f)
	assert.Nil(t, state.Report)
	assert.True(t, state.LastSeen.IsZero(), "a refused report is not seen")

	// The largest product and the largest body are taken.
	require.Equal(t, http.StatusNoContent, postStatus(f, bearer, report(filled(MaxAgentReportProductBytes))).status)
	full := `{"source":"hub"}`
	full += strings.Repeat(" ", MaxAgentStatusBytes-len(full))
	assert.Len(t, f.as.agentReports.get(f.tenant, st.PublicKey).Product, MaxAgentReportProductBytes)
	require.Equal(t, http.StatusNoContent, postStatus(f, bearer, full).status)
}

// TestAnAgentReportsOverNATSWithItsOwnJWT: on an operator-mode server an
// agent with permissions of its own, whose JWT lists what it may publish,
// reads its section and posts its report over natsapi. The subject of the
// report is one the JWT already had for its renewals.
func TestAnAgentReportsOverNATSWithItsOwnJWT(t *testing.T) {
	f := newVaultFixture(t)
	hub := startOperatorHub(t, f.as)
	kp, err := f.as.Store().GetAccountKeyPair(f.tenant)
	require.NoError(t, err)

	// The admin serves its API on its collector connection in the account.
	collector, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.tenant, Name: "collector"})
	require.NoError(t, err)
	token, err := collector.MintToken(kp, time.Hour)
	require.NoError(t, err)
	nc, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(token, collector.Seed))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	mc, err := messenger.NewClientFromConn(nc, "test", "collector")
	require.NoError(t, err)
	f.as.collectors = &Collectors{adminServer: f.as, clients: map[string]*messenger.Client{f.tenant: mc}}
	require.NoError(t, f.as.StartNATSAPI(NATSAPIOptions{}))
	require.NoError(t, nc.Flush())

	st, err := f.as.ApplyManagedAgent(ManagedAgent{AccountID: f.tenant, Name: "runner", ManagedBy: "BrianAgent brian/runner",
		Kind: AgentKindHost, Config: json.RawMessage(`{"tasks":[]}`),
		Permissions: &user.NATSPermissions{PublishAllow: []string{"api.brian.>"}}})
	require.NoError(t, err)
	agent, err := f.as.Store().GetAgentByName(f.tenant, "runner")
	require.NoError(t, err)
	agentToken, _, err := f.as.issueAgentJWT(f.tenant, agent)
	require.NoError(t, err)
	claims, err := jwt.DecodeUserClaims(agentToken)
	require.NoError(t, err)
	assert.Contains(t, claims.Permissions.Pub.Allow, "api.admin_service.POST.agents")
	assert.NotContains(t, claims.Permissions.Pub.Allow, "api.>", "the JWT is restricted")
	agentNC, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(agentToken, agent.Seed),
		nats.CustomInboxPrefix(user.AgentInboxPrefix(agent.PublicKey)))
	require.NoError(t, err)
	t.Cleanup(agentNC.Close)

	call := func(method, path string, body []byte) (int, []byte) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := natsapi.NewRequest(ctx, method, AdminNATSService, path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+agentToken)
		resp, err := natsapi.NewClient(agentNC).Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		answer, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, answer
	}
	status, raw := call(http.MethodGet, "/api/v1/agents/me/config", nil)
	require.Equal(t, http.StatusOK, status, string(raw))
	var section AgentConfigResponse
	require.NoError(t, json.Unmarshal(raw, &section))
	assert.EqualValues(t, 1, section.Generation)

	product := json.RawMessage(`{"text":"` + strings.Repeat("p", 12<<10) + `"}`)
	body, err := json.Marshal(AgentStatusReport{Version: section.Version, Generation: section.Generation, Source: AgentReportSourceHub,
		AgentVersion: "0.51.0", Transport: "nats", Product: product})
	require.NoError(t, err)
	status, raw = call(http.MethodPost, myStatusPath, body)
	require.Equal(t, http.StatusNoContent, status, string(raw))
	got := runnerState(t, f).Report
	require.NotNil(t, got)
	assert.Equal(t, st.ConfigVersion, got.Version)
	assert.EqualValues(t, 1, got.Generation)
	assert.Equal(t, string(product), string(got.Product))

	status, _ = call(http.MethodPost, myStatusPath, bytes.Repeat([]byte("v"), MaxAgentStatusBytes+1))
	assert.Equal(t, http.StatusRequestEntityTooLarge, status)
}

// TestAnAgentsFirstReportIsStoredOnce: the first report writes its time to
// the agent's record; a later one, an apply and a pairing again keep it.
func TestAnAgentsFirstReportIsStoredOnce(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, `{"tasks":[]}`)
	require.True(t, st.FirstReportAt.IsZero())
	list := func() string {
		return string(f.as_(f.tenantAdmin, f.tenant, "GET", "/api/v1/managed-agents", nil, t).body)
	}
	assert.NotContains(t, list(), "first_report_at")
	require.Equal(t, http.StatusBadRequest, postStatus(f, bearer, `{"source":"other"}`).status)
	require.True(t, runnerState(t, f).FirstReportAt.IsZero(), "a refused report is none")

	require.Equal(t, http.StatusNoContent, postStatus(f, bearer, `{"source":"hub"}`).status)
	got := runnerState(t, f)
	first := got.FirstReportAt
	require.False(t, first.IsZero())
	assert.Equal(t, got.Report.ReportedAt, first)
	assert.Contains(t, list(), `"first_report_at"`)

	// A write of the record seals its seed again under a new nonce, so
	// equal sealed values are no write.
	before := sealedValues(t, f.as.Store().Store)
	require.Equal(t, http.StatusNoContent, postStatus(f, bearer, `{"source":"copy"}`).status)
	assert.Equal(t, before, sealedValues(t, f.as.Store().Store), "a second report writes no record")
	assert.Equal(t, first, runnerState(t, f).FirstReportAt)

	assert.Equal(t, first, applyRunner(t, f, `{"tasks":["a"]}`).FirstReportAt, "an apply keeps it")

	r := f.as_(f.tenantAdmin, f.tenant, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "runner"}, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var tok PairingToken
	r.decode(t, &tok)
	r = f.do(t, "", f.tenant, "POST", "/api/v1/agents/pair", map[string]any{"token": tok.Token, "hostname": "again.example.com", "host_id": "again"})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	got = runnerState(t, f)
	assert.True(t, got.Paired)
	assert.Equal(t, first, got.FirstReportAt, "a pairing keeps it")

	// It goes with the agent: one of the same name starts without.
	require.NoError(t, f.as.DeleteManagedAgent(f.tenant, "runner"))
	assert.True(t, applyRunner(t, f, "").FirstReportAt.IsZero())
}

// TestTheFirstReportOutlivesAStartOfTheAdmin: on the same store a new admin
// has no report and still says when the first one came.
func TestTheFirstReportOutlivesAStartOfTheAdmin(t *testing.T) {
	location := t.TempDir() + "/admin.db"
	as := newTestAdminServer(t, location)
	f := &vaultFixture{as: as, tenant: makeAccount(t, as, "tenant")}
	as.AddHandlers()
	_, bearer := managedRunner(t, f, `{"tasks":[]}`)
	status := postStatus(f, bearer, `{"source":"hub"}`).status
	first := runnerState(t, f).FirstReportAt
	as.Close()
	require.Equal(t, http.StatusNoContent, status)
	require.False(t, first.IsZero())

	f.as = newTestAdminServer(t, location)
	t.Cleanup(f.as.Close)
	got := runnerState(t, f)
	assert.Nil(t, got.Report)
	assert.Equal(t, first, got.FirstReportAt)
	assert.EqualValues(t, 1, got.ConfigGeneration)
}

// TestAStateWithAReportHasTheTimeOfTheFirst: a first report is stopped where
// it stores its time, which waits for the writes of the agents' records. The
// state shows no report until the time is there, and an agent whose time is
// there was seen.
func TestAStateWithAReportHasTheTimeOfTheFirst(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, `{"tasks":[]}`)
	require.True(t, st.LastSeen.IsZero())

	f.as.Store().agentNames.Lock()
	answered := make(chan int, 1)
	go func() { answered <- postStatus(f, bearer, `{"source":"hub"}`).status }()
	// The handler has begun once either shows.
	begun := assert.Eventually(t, func() bool {
		st = runnerState(t, f)
		return st.Report != nil || !st.LastSeen.IsZero()
	}, 30*time.Second, time.Millisecond)
	f.as.Store().agentNames.Unlock()
	require.Equal(t, http.StatusNoContent, <-answered)
	require.True(t, begun)
	assert.Nil(t, st.Report, "a report without the time of the first")
	assert.True(t, st.FirstReportAt.IsZero())
	assert.False(t, st.LastSeen.IsZero(), "seen before the time is stored")

	st = runnerState(t, f)
	require.NotNil(t, st.Report)
	assert.Equal(t, st.Report.ReportedAt, st.FirstReportAt)
	assert.False(t, st.LastSeen.Before(st.FirstReportAt))
}

// TestAListReadsTheReportsBeforeTheRecords: a first report that arrives while
// the agents are listed is in the list with its time or not at all. The list
// is stopped where it reads the reports.
func TestAListReadsTheReportsBeforeTheRecords(t *testing.T) {
	for name, list := range map[string]func(*AdminServer) ([]ManagedAgentState, error){
		"as it can be read": (*AdminServer).ManagedAgentStates,
		"whole":             (*AdminServer).wholeManagedAgentStates,
	} {
		t.Run(name, func(t *testing.T) {
			f := newVaultFixture(t)
			st, _ := managedRunner(t, f, `{"tasks":[]}`)
			now := time.Now().UTC()

			f.as.agentReports.mu.Lock()
			type answer struct {
				states []ManagedAgentState
				err    error
			}
			listed := make(chan answer, 1)
			go func() {
				states, err := list(f.as)
				listed <- answer{states, err}
			}()
			waits := assert.Eventually(t, func() bool { return waitsInAgentReports() }, 30*time.Second, time.Millisecond)
			err := f.as.Store().markFirstReport(f.tenant, st.PublicKey, now)
			f.as.agentReports.last = map[string]map[string]keptReport{f.tenant: {st.PublicKey: {AgentReport: AgentReport{Source: AgentReportSourceHub, ReportedAt: now}}}}
			f.as.agentReports.mu.Unlock()
			got := <-listed
			require.True(t, waits)
			require.NoError(t, err)
			require.NoError(t, got.err)
			require.Len(t, got.states, 1)
			require.NotNil(t, got.states[0].Report)
			assert.Equal(t, now, got.states[0].FirstReportAt)
		})
	}
}

// TestAnEarlierReportDoesNotReplaceALaterOne: a report that waits for the
// store while the agent's next one is kept is dropped, though it is done last.
func TestAnEarlierReportDoesNotReplaceALaterOne(t *testing.T) {
	f := newVaultFixture(t)
	st, bearer := managedRunner(t, f, `{"tasks":[]}`)

	f.as.Store().agentNames.Lock()
	answered := make(chan int, 1)
	go func() { answered <- postStatus(f, bearer, `{"source":"hub","generation":1}`).status }()
	begun := assert.Eventually(t, func() bool {
		return !f.as.Store().agentLastSeen(f.tenant, st.PublicKey).IsZero() || f.as.agentReports.get(f.tenant, st.PublicKey) != nil
	}, 30*time.Second, time.Millisecond)
	// The time is there, so the next report waits for nothing.
	agent, err := f.as.Store().GetAgentByName(f.tenant, "runner")
	if err == nil {
		agent.FirstReportAt = time.Now().UTC()
		err = f.as.Store().PutAgent(f.tenant, agent)
	}
	later := 0
	if begun && err == nil {
		later = postStatus(f, bearer, `{"source":"hub","generation":2}`).status
	}
	f.as.Store().agentNames.Unlock()
	require.Equal(t, http.StatusNoContent, <-answered)
	require.True(t, begun)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, later)
	got := runnerState(t, f).Report
	require.NotNil(t, got)
	assert.EqualValues(t, 2, got.Generation)

	// The next one is kept as any other.
	require.Equal(t, http.StatusNoContent, postStatus(f, bearer, `{"source":"hub","generation":3}`).status)
	assert.EqualValues(t, 3, runnerState(t, f).Report.Generation)
}

// waitsInAgentReports is whether a goroutine waits for the lock of an
// agentReports.
func waitsInAgentReports() bool {
	buf := make([]byte, 1<<20)
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "[sync.Mutex.Lock") && strings.Contains(g, "admin.(*agentReports).") {
			return true
		}
	}
	return false
}

// TestAnAgentDeletedDuringItsFirstReportLeavesNone: the agent is deleted
// after the report found it on record and before the report is kept.
func TestAnAgentDeletedDuringItsFirstReportLeavesNone(t *testing.T) {
	for name, again := range map[string]bool{"gone": false, "made again with its host id": true} {
		t.Run(name, func(t *testing.T) {
			f := newVaultFixture(t)
			st, bearer := managedRunner(t, f, `{"tasks":[]}`)
			agent, err := f.as.Store().GetAgentByName(f.tenant, "runner")
			require.NoError(t, err)

			f.as.Store().agentNames.Lock() // as DeleteManagedAgent does
			answered := make(chan int, 1)
			go func() { answered <- postStatus(f, bearer, `{"source":"hub"}`).status }()
			begun := assert.Eventually(t, func() bool {
				return !f.as.Store().agentLastSeen(f.tenant, st.PublicKey).IsZero() || f.as.agentReports.get(f.tenant, st.PublicKey) != nil
			}, 30*time.Second, time.Millisecond)
			err = f.as.deleteAgentData(f.tenant, agent)
			next := *agent
			next.PublicKey = "another"
			if again && err == nil {
				err = f.as.Store().PutAgent(f.tenant, &next)
			}
			f.as.Store().agentNames.Unlock()
			<-answered
			require.True(t, begun)
			require.NoError(t, err)
			assert.Nil(t, f.as.agentReports.get(f.tenant, st.PublicKey))
			assert.True(t, f.as.Store().agentLastSeen(f.tenant, st.PublicKey).IsZero())
			if again {
				got := runnerState(t, f)
				assert.Nil(t, got.Report, "the new agent has not reported")
				assert.True(t, got.FirstReportAt.IsZero())
			}
		})
	}
}

// TestAFirstReportAndAnotherWriteKeepBoth: a first report at the moment of
// an apply, or of a registration that changes the roles, loses neither.
func TestAFirstReportAndAnotherWriteKeepBoth(t *testing.T) {
	f := newVaultFixture(t)
	for i := range 15 {
		name := fmt.Sprintf("agent-%d", i)
		m := ManagedAgent{AccountID: f.tenant, Name: name, ManagedBy: "BrianAgent brian/" + name, Kind: AgentKindHost, Config: json.RawMessage(`{"n":1}`)}
		_, err := f.as.ApplyManagedAgent(m)
		require.NoError(t, err)
		managed, err := f.as.Store().GetAgentByName(f.tenant, name)
		require.NoError(t, err)
		plain, _ := f.agentToken(t, f.tenant, "plain-"+name)

		m.Config = json.RawMessage(`{"n":2}`)
		var wg sync.WaitGroup
		wg.Go(func() { _, err := f.as.ApplyManagedAgent(m); assert.NoError(t, err) })
		wg.Go(func() { assert.NoError(t, f.as.Store().markFirstReport(f.tenant, managed.PublicKey, time.Now())) })
		wg.Go(func() {
			_, err := f.as.AgentConfiguration(&user.AgentConfigurationOptions{AccountID: f.tenant, HostID: plain.HostID, Roles: []string{user.RoleUser}})
			assert.NoError(t, err)
		})
		wg.Go(func() { assert.NoError(t, f.as.Store().markFirstReport(f.tenant, plain.PublicKey, time.Now())) })
		wg.Wait()

		managed, err = f.as.Store().GetAgentByName(f.tenant, name)
		require.NoError(t, err)
		assert.False(t, managed.FirstReportAt.IsZero())
		assert.Equal(t, `{"n":2}`, string(managed.ManagedConfig))
		assert.EqualValues(t, 2, managed.ManagedConfigGeneration)
		plain, err = f.as.Store().GetAgentByHostID(f.tenant, plain.HostID)
		require.NoError(t, err)
		assert.False(t, plain.FirstReportAt.IsZero())
		assert.Equal(t, []string{user.RoleUser}, plain.Roles)
	}
}
