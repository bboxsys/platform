package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/installation"
	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newUsageFixture(t *testing.T) *remoteFixture {
	t.Helper()
	f := newRemoteFixture(t)
	require.NoError(t, f.as.InitAIUsageStore(t.TempDir()+"/ai_usage.db", 0))
	return f
}

func (f *remoteFixture) postRecord(t *testing.T, bearer, account, subject string, data any) vaultReply {
	t.Helper()
	return f.do(t, bearer, account, "POST", "/api/v1/ai/usage/records", map[string]any{"subject": subject, "data": data})
}

func (f *remoteFixture) records(t *testing.T) []usage.Record {
	t.Helper()
	recs, _, err := f.as.aiUsageStore.Runs(AIRunQuery{Limit: 500})
	require.NoError(t, err)
	return recs
}

func TestAUsageRecordIsTakenFromItsOwnSenderAlone(t *testing.T) {
	f := newUsageFixture(t)
	now := time.Now().UTC()
	record := func() usage.Record { return aiTestRecord(now, "gateway", "h1", "acct", "m", 5, "") }
	mine := usage.UsageSubjectFor("gateway", f.keys.key)
	agent, agentBearer := f.agentToken(t, f.tenant, "worker")

	for _, c := range []remoteCaller{
		{"a super administrator", f.adminAccount, f.super.bearer},
		{"an account administrator", f.tenant, f.tenantAdmin.bearer},
		{"a member", f.tenant, f.member.bearer},
		{"an API key of the service", f.keys.account, f.apiKeyOf(t, f.keys)},
		{"no bearer", f.keys.account, ""},
	} {
		r := f.postRecord(t, c.bearer, c.account, mine, record())
		assert.True(t, refused(r.status), "%s answers %d", c.name, r.status)
	}
	// Another's key, and a subject that ends in one's own but names none.
	for _, subject := range []string{usage.UsageSubjectFor("gateway", agent.PublicKey), "", "gateway", f.keys.key, usage.UsageSubject("gateway"),
		"sys.log.gateway." + f.keys.key, mine + ".x", "sys.ai.usage.gateway." + agent.PublicKey + "." + f.keys.key} {
		r := f.postRecord(t, f.keys.bearer, f.keys.account, subject, record())
		assert.Equal(t, http.StatusBadRequest, r.status, "%q: %s", subject, r.body)
	}
	assert.Empty(t, f.records(t))

	require.Equal(t, http.StatusNoContent, f.postRecord(t, f.keys.bearer, f.keys.account, mine, record()).status)
	forged := record()
	forged.Instance, forged.SourceAccount, forged.Sender = "worker", f.adminAccount, f.keys.key
	require.Equal(t, http.StatusNoContent, f.postRecord(t, agentBearer, f.tenant, usage.UsageSubjectFor("worker", agent.PublicKey), forged).status)
	recs := f.records(t)
	require.Len(t, recs, 2)
	for _, r := range recs {
		want := []string{f.keys.key, ""} // the gateway: its caller's account counts
		if r.Instance == "worker" {
			want = []string{agent.PublicKey, f.tenant}
		}
		assert.Equal(t, want, []string{r.Sender, r.SourceAccount}, "who sent it is the bearer's, whatever it says")
	}
}

func TestAUsageRecordSentTwiceCountsOnce(t *testing.T) {
	f := newUsageFixture(t)
	now := time.Now().UTC()
	rec := aiTestRecord(now, "gateway", "h1", "acct", "m", 5, "")
	rec.Usage.CostMicros, rec.Usage.CostReported = 700, true
	flat := aiTestRecord(now, "gateway", "h1", "acct", "m", 5, "")
	flat.Usage.CostMicros, flat.Notional = 9000, true
	subject := usage.UsageSubjectFor("gateway", f.keys.key)
	for range 3 {
		for _, r := range []usage.Record{rec, flat} {
			got := f.postRecord(t, f.keys.bearer, f.keys.account, subject, r)
			require.Equal(t, http.StatusNoContent, got.status, string(got.body))
			assert.Empty(t, got.body)
		}
	}
	// And once more on NATS, as a sender that changes its way would.
	require.NoError(t, f.as.aiUsageStore.handleAIUsageMessage(f.adminAccount, subject, usageJSON(t, rec)))
	require.Len(t, f.records(t), 2)
	groups, err := f.as.aiUsageStore.Summary(now.Add(-time.Hour), AIUsageGroupInstance)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, int64(2), groups[0].Totals.Runs)
	assert.Equal(t, int64(700), groups[0].Totals.Usage.CostMicros)
	assert.Equal(t, int64(9000), groups[0].Totals.NotionalMicros, "a notional record keeps its flag")
	assert.False(t, strings.Contains(f.logs.all(), "collectors: dropped"))
}

func TestARecordThatIsNotTakenSaysWhetherToSendItAgain(t *testing.T) {
	f := newUsageFixture(t)
	us := f.as.aiUsageStore
	clock := &fakeClock{t: time.Now().UTC()}
	us.now = clock.now
	subject := usage.UsageSubjectFor("gateway", f.keys.key)
	send := func(data any) (int, string) {
		t.Helper()
		r := f.postRecord(t, f.keys.bearer, f.keys.account, subject, data)
		var e struct{ Reason string }
		if len(r.body) > 0 {
			r.decode(t, &e)
		}
		return r.status, e.Reason
	}
	record := func(at time.Time) usage.Record {
		return aiTestRecord(at, "gateway", "h1", "acct", "m", 1, "")
	}
	for _, c := range []struct {
		name   string
		data   any
		status int
		reason string
	}{
		{"older than the retention", record(clock.now().Add(-DefaultAIUsageRetention - time.Hour)), 400, dropOld},
		{"no record", "text", 400, dropDecode},
		{"too large", func() usage.Record { r := record(clock.now()); r.Error = strings.Repeat("e", 8200); return r }(), 400, dropSize},
		{"of another instance than the subject's", aiTestRecord(clock.now(), "other", "h1", "acct", "m", 1, ""), 400, dropSubject},
	} {
		status, reason := send(c.data)
		assert.Equal(t, c.status, status, c.name)
		assert.Equal(t, c.reason, reason, c.name)
	}
	r := f.do(t, f.keys.bearer, f.keys.account, "POST", "/api/v1/ai/usage/records", strings.Repeat("x", 2*maxUsageRecordBody))
	assert.Equal(t, http.StatusBadRequest, r.status)

	// A clock ahead of the admin server's: the record is taken once its time
	// has come.
	early := record(clock.now().Add(3 * time.Minute))
	status, reason := send(early)
	assert.Equal(t, []any{409, dropAhead}, []any{status, reason})
	clock.add(4 * time.Minute)
	status, _ = send(early)
	assert.Equal(t, 204, status)

	// Another sender reports as the instance: once it is silent, this one is
	// taken.
	other := testSenderKey(t)
	clock.add(5 * time.Minute)
	require.NoError(t, us.handleAIUsageMessage("acct", usage.HeartbeatSubjectFor("gateway", other), usageJSON(t, usage.Heartbeat{Instance: "gateway", Host: "h1", At: clock.now(), IntervalSeconds: 60})))
	waits := record(clock.now())
	status, reason = send(waits)
	assert.Equal(t, []any{409, dropSender}, []any{status, reason})
	clock.add(4 * time.Minute)
	status, _ = send(waits)
	assert.Equal(t, 204, status)

	// Over the rate.
	limited := 0
	for range 1200 {
		_, _, why, err := us.collectFrom(f.keys.account, f.keys.key, subject, usageJSON(t, record(clock.now())), false)
		require.NoError(t, err)
		if why == dropRate {
			limited++
		}
	}
	require.Positive(t, limited)
	rq := httptest.NewRequest("POST", "/api/v1/ai/usage/records", strings.NewReader(`{"subject":"`+subject+`","data":`+string(usageJSON(t, record(clock.now())))+`}`))
	rq.Header.Set("X-Blackbox-AccountID", f.keys.account)
	rq.Header.Set("Authorization", "Bearer "+f.keys.bearer)
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, rq)
	assert.Equal(t, http.StatusTooManyRequests, rr.Code)
	assert.Equal(t, "1", rr.Header().Get("Retry-After"))

	// What will be sent again is not counted as dropped.
	us.gate.mu.Lock()
	defer us.gate.mu.Unlock()
	drops := us.gate.drops[gateDropKey{f.keys.account, collectKindUsage}]
	require.NotNil(t, drops)
	assert.Equal(t, map[string]int{dropOld: 1, dropDecode: 1, dropSize: 1, dropSubject: 1}, drops.reasons)
}

// recorderOver is a gateway's recorder that reports over the route.
func recorderOver(t *testing.T, st *store.Store, o installation.ClientOptions, key string) *usage.Recorder {
	t.Helper()
	rec, err := usage.NewRecorder(usage.RecorderOptions{Instance: "gateway", Service: "gateway_server", Host: "h1", Store: st,
		Publisher: installation.NewUsage(o, key), HeartbeatInterval: 50 * time.Millisecond})
	require.NoError(t, err)
	return rec
}

func TestARecorderOverTheRouteLosesNothingAtARestart(t *testing.T) {
	f := newUsageFixture(t)
	var away, deaf atomic.Bool
	front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if away.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if deaf.Load() {
			// The record arrives and its answer does not.
			f.as.Srv.Handler.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		f.as.Srv.Handler.ServeHTTP(w, r)
	}))
	defer front.Close()
	o := f.options(f.keys)
	o.BaseURL, o.Client = front.URL, front.Client()
	st := newRecorderStore(t)
	run := func(rec *usage.Recorder, n int, notional bool) {
		for range n {
			rec.RecordRun(context.Background(), ai.RunRecord{AccountID: "acct", Model: "m", Turns: 1, Notional: notional, Usage: ai.Usage{InputTokens: 3, CostMicros: 10}})
		}
	}

	// Away from the first record to the end of the process.
	away.Store(true)
	first := recorderOver(t, st, o, f.keys.key)
	first.Start()
	began := time.Now()
	run(first, 40, false)
	run(first, 2, true)
	require.NoError(t, first.Close())
	assert.Less(t, time.Since(began), 4*time.Second, "a close does not wait for each record's own timeout")
	assert.Empty(t, f.records(t))

	// The next process sends them; the answer to the first is lost, so it is
	// sent twice.
	away.Store(false)
	deaf.Store(true)
	second := recorderOver(t, st, o, f.keys.key)
	run(second, 1, false)
	require.Eventually(t, func() bool { return len(f.records(t)) == 1 }, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, second.Close())
	deaf.Store(false)
	third := recorderOver(t, st, o, f.keys.key)
	third.Start()
	defer third.Close()
	require.Eventually(t, func() bool {
		var waiting []usage.Record
		return st.Get(usage.OutboxPrefix, &waiting) == nil && len(waiting) == 0 && len(f.records(t)) == 43
	}, 20*time.Second, 20*time.Millisecond)

	groups, err := f.as.aiUsageStore.Summary(time.Now().Add(-time.Hour), AIUsageGroupInstance)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, int64(43), groups[0].Totals.Runs)
	assert.Equal(t, int64(410), groups[0].Totals.Usage.CostMicros)
	assert.Equal(t, int64(20), groups[0].Totals.NotionalMicros)
	require.Eventually(t, func() bool {
		ins, err := f.as.aiUsageStore.Instances()
		return err == nil && len(ins) == 1 && ins[0].Online && ins[0].IntervalSeconds == 1 && ins[0].Sender == f.keys.key
	}, 5*time.Second, 20*time.Millisecond, "the heartbeats go the same way")
	raw, _ := json.Marshal(f.records(t)[0])
	assert.NotContains(t, string(raw), f.keys.bearer)
}

// A process that ends without a close, between a record's commit and its
// answer, leaves the record in the outbox.
func TestARecordWithoutAnAnswerIsInTheOutboxFromItsCommit(t *testing.T) {
	f := newUsageFixture(t)
	hold := make(chan struct{})
	front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hold; f.as.Srv.Handler.ServeHTTP(w, r) }))
	defer front.Close()
	o := f.options(f.keys)
	o.BaseURL, o.Client = front.URL, front.Client()
	st := newRecorderStore(t)
	rec := recorderOver(t, st, o, f.keys.key)
	for range 5 {
		rec.RecordRun(context.Background(), ai.RunRecord{AccountID: "acct", Model: "m"})
	}
	rec.Flush()
	waiting := func() int {
		var recs []usage.Record
		require.NoError(t, st.Get(usage.OutboxPrefix, &recs))
		return len(recs)
	}
	assert.Equal(t, 5, waiting(), "nothing was answered yet")
	assert.Empty(t, f.records(t))
	close(hold)
	require.Eventually(t, func() bool { return waiting() == 0 && len(f.records(t)) == 5 }, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, rec.Close())
}

// The gateway of the installation, which holds gateway.keys, sends the
// records of callers of any account: each counts under its caller's account
// and identity, as those of a gateway in the admin server's process do. What
// any other sender says of an account counts for nothing: a service that holds
// another capability or none, and an agent.
func TestTheGatewaysRecordsCountUnderTheirCallers(t *testing.T) {
	f := newUsageFixture(t)
	now := time.Now().UTC()
	beside, err := NewAIUsageStore(t.TempDir(), 0, nil)
	require.NoError(t, err)
	defer beside.Close()
	fields := strings.Join([]string{AIUsageGroupInstance, AIUsageGroupAccount, AIUsageGroupIdentity}, ",")
	for _, account := range []string{f.adminAccount, f.tenant} {
		rec := aiTestRecord(now, "gateway", "h1", account, "m", 5, "")
		rec.UserID = account + ":caller@example.com"
		require.NoError(t, beside.PutRecord(rec))
		r := f.postRecord(t, f.keys.bearer, f.keys.account, usage.UsageSubjectFor("gateway", f.keys.key), rec)
		require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	}
	want, err := beside.Summary(now.Add(-time.Hour), fields)
	require.NoError(t, err)
	got, err := f.as.aiUsageStore.Summary(now.Add(-time.Hour), fields)
	require.NoError(t, err)
	require.Len(t, want, 2)
	assert.Equal(t, want, got)

	agent, agentBearer := f.agentToken(t, f.tenant, "worker")
	for _, s := range []struct{ instance, bearer, account, key string }{
		{"plain", f.plain.bearer, f.plain.account, f.plain.key},
		{"agents", f.agents.bearer, f.agents.account, f.agents.key},
		{"worker", agentBearer, f.tenant, agent.PublicKey},
	} {
		named := f.tenant
		if s.account == f.tenant {
			named = f.adminAccount
		}
		rec := aiTestRecord(now, s.instance, "h1", named, "m", 5, "")
		rec.UserID = named + ":caller@example.com"
		r := f.postRecord(t, s.bearer, s.account, usage.UsageSubjectFor(s.instance, s.key), rec)
		require.Equal(t, http.StatusNoContent, r.status, string(r.body))
		groups, err := f.as.aiUsageStore.Summary(now.Add(-time.Hour), fields)
		require.NoError(t, err)
		found := false
		for _, g := range groups {
			if g.Values[AIUsageGroupInstance] == s.instance+"@h1" {
				found = true
				assert.Equal(t, s.account, g.Values[AIUsageGroupAccount], s.instance)
				assert.Equal(t, s.account+"/"+s.key+"/"+rec.UserID, g.Values[AIUsageGroupIdentity], s.instance)
			}
		}
		assert.True(t, found, s.instance)
	}
}
