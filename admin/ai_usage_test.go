package admin

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestAIUsageStore(t *testing.T) *AIUsageStore {
	t.Helper()
	us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", 0, logger.NewLogger("unit_testing", "ai_usage"))
	require.NoError(t, err)
	t.Cleanup(func() { us.Close() })
	return us
}

func aiTestRecord(at time.Time, instance, host, account, model string, in int64, errMsg string) usage.Record {
	return usage.Record{
		ID:       ulid.MustNew(ulid.Timestamp(at), rand.Reader).String(),
		Instance: instance,
		Service:  instance,
		Host:     host,
		At:       at,
		RunRecord: ai.RunRecord{
			AccountID: account,
			Model:     model,
			Turns:     2,
			ToolCalls: 1,
			Usage:     ai.Usage{InputTokens: in, OutputTokens: 10},
			Error:     errMsg,
		},
	}
}

func TestAIUsageStore(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	us.now = func() time.Time { return now }

	day1 := now.Add(-48 * time.Hour)
	day2 := now.Add(-24 * time.Hour)
	recs := []usage.Record{
		aiTestRecord(day1, "admin_service", "h1", "acct-a", "m1", 100, ""),
		aiTestRecord(day1.Add(time.Minute), "admin_service", "h1", "acct-a", "m2", 200, "boom"),
		aiTestRecord(day2, "agent", "h2", "acct-b", "m1", 300, ""),
		aiTestRecord(day2.Add(time.Minute), "agent", "h3", "acct-b", "m1", 400, ""),
		aiTestRecord(now.Add(-time.Minute), "admin_service", "h1", "acct-b", "m1", 500, ""),
	}
	for _, r := range recs {
		require.NoError(t, us.PutRecord(r))
	}
	// Idempotent: the same ID is stored and counted once.
	dup := recs[0]
	dup.SourceAccount = "SRC"
	require.NoError(t, us.PutRecord(dup))

	t.Run("instances from records", func(t *testing.T) {
		inst, err := us.Instances()
		require.NoError(t, err)
		require.Len(t, inst, 3)
		assert.Equal(t, []string{"admin_service@h1", "agent@h2", "agent@h3"}, []string{inst[0].ID, inst[1].ID, inst[2].ID})
		a := inst[0]
		assert.Equal(t, int64(3), a.Totals.Runs, "totals computed from records, duplicate not counted")
		assert.Equal(t, int64(1), a.Totals.Errors)
		assert.Equal(t, int64(800), a.Totals.Usage.InputTokens)
		assert.True(t, a.LastRunAt.Equal(now.Add(-time.Minute)))
		assert.True(t, a.Online, "a run a minute ago is within three default intervals")
		assert.Empty(t, a.SourceAccount, "the duplicate does not update the instance")
		assert.False(t, inst[1].Online, "silent for a day")
	})

	t.Run("instance from heartbeat", func(t *testing.T) {
		hb := usage.Heartbeat{
			Instance: "admin_service", Service: "admin_service", Host: "h1",
			Version: "v1", Provider: "anthropic", Model: "m1",
			StartedAt: now.Add(-time.Hour), At: now.Add(-2 * time.Minute),
			IntervalSeconds: 30,
			Totals:          usage.Totals{Runs: 42},
			SourceAccount:   "SYS",
		}
		require.NoError(t, us.PutHeartbeat(hb))
		inst, err := us.Instances()
		require.NoError(t, err)
		a := inst[0]
		assert.Equal(t, int64(42), a.Totals.Runs, "heartbeat totals win over records")
		assert.Equal(t, "v1", a.Version)
		assert.Equal(t, "anthropic", a.Provider)
		assert.Equal(t, 30, a.IntervalSeconds)
		assert.Equal(t, "SYS", a.SourceAccount)
		assert.True(t, a.LastSeen.Equal(now.Add(-time.Minute)), "an older heartbeat does not move last seen back")
		assert.True(t, a.LastRunAt.Equal(now.Add(-time.Minute)), "last run kept from records")
		assert.True(t, a.Online, "60 s <= 3 x 30 s")

		us.now = func() time.Time { return now.Add(40 * time.Second) }
		inst, err = us.Instances()
		require.NoError(t, err)
		assert.False(t, inst[0].Online, "100 s > 3 x 30 s")
		us.now = func() time.Time { return now }

		// A brand new instance from a heartbeat only.
		require.NoError(t, us.PutHeartbeat(usage.Heartbeat{Instance: "svc", Host: "h9", At: now, IntervalSeconds: 60}))
		inst, err = us.Instances()
		require.NoError(t, err)
		require.Len(t, inst, 4)
		assert.Equal(t, "svc@h9", inst[3].ID)
		assert.True(t, inst[3].Online)
	})

	t.Run("runs filtering and paging", func(t *testing.T) {
		all, total, err := us.Runs(AIRunQuery{})
		require.NoError(t, err)
		assert.Equal(t, 5, total)
		require.Len(t, all, 5)
		for i := range all {
			assert.Equal(t, recs[len(recs)-1-i].ID, all[i].ID, "newest first")
		}
		page, total, err := us.Runs(AIRunQuery{Limit: 2, Offset: 1})
		require.NoError(t, err)
		assert.Equal(t, 5, total)
		require.Len(t, page, 2)
		assert.Equal(t, recs[3].ID, page[0].ID)
		assert.Equal(t, recs[2].ID, page[1].ID)

		got, total, err := us.Runs(AIRunQuery{Instance: "agent"})
		require.NoError(t, err)
		assert.Equal(t, 2, total)
		assert.Len(t, got, 2)
		_, total, err = us.Runs(AIRunQuery{Instance: "agent", Host: "h3"})
		require.NoError(t, err)
		assert.Equal(t, 1, total)
		_, total, err = us.Runs(AIRunQuery{AccountID: "acct-b", Model: "m1"})
		require.NoError(t, err)
		assert.Equal(t, 3, total)
		got, total, err = us.Runs(AIRunQuery{Offset: 10})
		require.NoError(t, err)
		assert.Equal(t, 5, total)
		assert.Empty(t, got)
	})

	t.Run("summary", func(t *testing.T) {
		byInst, err := us.Summary(time.Time{}, AIUsageGroupInstance)
		require.NoError(t, err)
		require.Len(t, byInst, 3)
		assert.Equal(t, "admin_service@h1", byInst[0].Key)
		assert.Equal(t, int64(3), byInst[0].Totals.Runs)

		byModel, err := us.Summary(time.Time{}, AIUsageGroupModel)
		require.NoError(t, err)
		require.Len(t, byModel, 2)
		assert.Equal(t, "m1", byModel[0].Key)
		assert.Equal(t, int64(4), byModel[0].Totals.Runs)
		assert.Equal(t, int64(1300), byModel[0].Totals.Usage.InputTokens)

		byAccount, err := us.Summary(time.Time{}, AIUsageGroupAccount)
		require.NoError(t, err)
		require.Len(t, byAccount, 2)
		assert.Equal(t, AIUsageGroup{Key: "acct-b", Values: map[string]string{"account": "acct-b"}, Totals: byAccount[0].Totals,
			FirstAt: day2, LastAt: now.Add(-time.Minute)}, byAccount[0])
		assert.Equal(t, int64(3), byAccount[0].Totals.Runs)

		byDay, err := us.Summary(time.Time{}, AIUsageGroupDay)
		require.NoError(t, err)
		require.Len(t, byDay, 3)
		assert.Equal(t, []string{"2026-10-16", "2026-10-17", "2026-10-18"}, []string{byDay[0].Key, byDay[1].Key, byDay[2].Key})

		recent, err := us.Summary(now.Add(-time.Hour), AIUsageGroupDay)
		require.NoError(t, err)
		require.Len(t, recent, 1)
		assert.Equal(t, int64(1), recent[0].Totals.Runs)

		_, err = us.Summary(time.Time{}, "bogus")
		assert.Error(t, err)
	})

	t.Run("prune silent instances", func(t *testing.T) {
		us.now = func() time.Time { return now.Add(AIInstancePruneAfter - 12*time.Hour) }
		defer func() { us.now = func() time.Time { return now } }()
		n, err := us.PruneInstances()
		require.NoError(t, err)
		assert.Equal(t, 2, n, "agent@h2 and agent@h3 were last seen over 30 days ago")
		inst, err := us.Instances()
		require.NoError(t, err)
		assert.Len(t, inst, 2)
	})
}

func TestAIUsageMessages(t *testing.T) {
	us := newTestAIUsageStore(t)
	r := aiTestRecord(time.Now(), "agent", "h1", "acct", "m1", 5, "")
	r.SourceAccount = "spoofed"
	data, err := json.Marshal(r)
	require.NoError(t, err)

	srv := startTestNATS(t)
	require.NoError(t, subscribeAIUsage(natsConnect(t, srv), "TENANT", us))
	pub := natsConnect(t, srv)
	key := testSenderKey(t)
	require.NoError(t, pub.Publish(usage.UsageSubject("agent"), data), "the legacy subject, refused")
	require.NoError(t, pub.Publish(usage.UsageSubjectFor("agent", key), data))
	require.NoError(t, pub.Publish(usage.UsageSubjectFor("agent", key), data))
	require.NoError(t, pub.Publish(usage.UsageSubjectFor("agent", key), []byte("not json")))
	hb, err := json.Marshal(usage.Heartbeat{Instance: "agent", Host: "h1", Version: "v2", At: time.Now(), IntervalSeconds: 60})
	require.NoError(t, err)
	require.NoError(t, pub.Publish(usage.HeartbeatSubject("agent"), hb), "the legacy subject, refused")
	require.NoError(t, pub.Publish(usage.HeartbeatSubjectFor("agent", key), hb))
	require.NoError(t, pub.Flush())

	// The heartbeat and the records are stored by different handlers: wait
	// for both, then make sure the second copy of the record never lands.
	require.Eventually(t, func() bool {
		inst, err := us.Instances()
		if err != nil || len(inst) != 1 || inst[0].Version != "v2" {
			return false
		}
		_, total, err := us.Runs(AIRunQuery{})
		return err == nil && total >= 1
	}, 5*time.Second, 20*time.Millisecond)
	assert.Never(t, func() bool {
		_, total, err := us.Runs(AIRunQuery{})
		return err != nil || total != 1
	}, 300*time.Millisecond, 20*time.Millisecond, "a record published twice is stored once")
	runs, total, err := us.Runs(AIRunQuery{})
	require.NoError(t, err)
	require.Equal(t, 1, total, "a record published twice is stored once")
	assert.Equal(t, "TENANT", runs[0].SourceAccount, "source account comes from the connection")
	inst, err := us.Instances()
	require.NoError(t, err)
	assert.Equal(t, "TENANT", inst[0].SourceAccount)
	assert.True(t, inst[0].Online)

	assert.Error(t, us.handleAIUsageMessage("X", "sys.ai.other.agent", data))
	assert.Error(t, us.handleAIUsageMessage("X", usage.HeartbeatSubject("a"), []byte("{")))
}

func TestAIUsageHandlers(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	adminAccountID := adminServer.AdminAccountID()
	tenant := makeAccount(t, adminServer, "tenant")
	adminServer.AddHandlers()
	superAdmin := makeTokenTestUser(t, adminServer, adminAccountID, "root@admin.local", []string{user.RoleAdministrator})
	tenantAdmin := makeTokenTestUser(t, adminServer, tenant, "admin@tenant.local", []string{user.RoleAdministrator})

	do := func(accountID string, u tokenTestUser, target string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, accountID, u, http.MethodGet, target, "", nil))
		return rr
	}

	require.Nil(t, adminServer.AIUsageStore())
	rr := do(adminAccountID, superAdmin, "/api/v1/ai/usage/instances")
	require.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.Contains(t, rr.Body.String(), "ai usage store not initialized")

	require.NoError(t, adminServer.InitAIUsageStore(t.TempDir()+"/ai_usage.db", 0))
	us := adminServer.AIUsageStore()
	require.NotNil(t, us)
	now := time.Now()
	for i, model := range []string{"m1", "m1", "m2"} {
		require.NoError(t, us.PutRecord(aiTestRecord(now.Add(time.Duration(i-10)*time.Minute), "admin_service", "h1", tenant, model, 10, "")))
	}
	require.NoError(t, us.PutHeartbeat(usage.Heartbeat{Instance: "admin_service", Host: "h1", At: now, IntervalSeconds: 60, Totals: usage.Totals{Runs: 3}}))

	for _, target := range []string{"/api/v1/ai/usage/instances", "/api/v1/ai/usage/runs", "/api/v1/ai/usage/summary", "/api/v1/ai/usage/sessions"} {
		rr := do(tenant, tenantAdmin, target)
		assert.Equal(t, http.StatusForbidden, rr.Code, "%s for a tenant admin", target)
	}

	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/instances")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var inst []AIInstanceSummary
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &inst))
	require.Len(t, inst, 1)
	assert.Equal(t, "admin_service@h1", inst[0].ID)
	assert.True(t, inst[0].Online)
	assert.Equal(t, int64(3), inst[0].Totals.Runs)

	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/runs?model=m1&limit=1")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var runs struct {
		Records []usage.Record `json:"records"`
		More    bool           `json:"more"`
		Total   int            `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &runs))
	assert.Equal(t, 2, runs.Total)
	assert.True(t, runs.More, "another m1 follows the page")
	require.Len(t, runs.Records, 1)
	assert.Equal(t, "m1", runs.Records[0].Model)
	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/runs?model=m1&limit=1&offset=1")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	runs.More = true
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &runs))
	assert.False(t, runs.More, "the last m1")
	assert.Equal(t, 2, runs.Total)

	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/summary?group=model,day")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var multi []AIUsageGroup
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &multi))
	require.NotEmpty(t, multi)
	assert.Equal(t, "m1|"+multi[0].Values["day"], multi[0].Key)
	for _, g := range []string{"model,model", "model,", "", "instance,model,account,day,identity,alias,operation,provider,sender", "model,color"} {
		rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/summary?group="+g)
		if g == "" {
			assert.Equal(t, http.StatusOK, rr.Code, "an empty group is the default")
			continue
		}
		assert.Equal(t, http.StatusBadRequest, rr.Code, "group=%s", g)
		assert.Contains(t, rr.Body.String(), "group must be", "group=%s", g)
	}

	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/summary?group=model")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var groups []AIUsageGroup
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &groups))
	require.Len(t, groups, 2)
	assert.Equal(t, "m1", groups[0].Key)
	assert.Equal(t, int64(2), groups[0].Totals.Runs)

	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/summary")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	groups = nil
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &groups))
	require.Len(t, groups, 1)
	assert.Equal(t, "admin_service@h1", groups[0].Key)

	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/summary?since="+now.Add(time.Hour).Format(time.RFC3339))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.JSONEq(t, "[]", rr.Body.String())

	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/summary?since=yesterday")
	assert.Equal(t, http.StatusBadRequest, rr.Code)
	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/summary?group=color")
	assert.Equal(t, http.StatusBadRequest, rr.Code)

	call := aiTestRecord(now.Add(-time.Minute), gateway.UsageInstance, "h1", tenant, "anthropic/claude", 100, "")
	call.UserID, call.SessionID, call.Alias = tenant+":dev@tenant.local", "sess-1", "sonnet"
	require.NoError(t, us.PutRecord(call))
	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/sessions")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var sessions []AISessionSpend
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	assert.Equal(t, "sess-1", sessions[0].SessionID)
	assert.Equal(t, []string{"sonnet"}, sessions[0].Aliases)
	rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/sessions?identity=someone-else")
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.JSONEq(t, "[]", rr.Body.String())
	for _, q := range []string{"since=yesterday", "limit=0", "limit=x"} {
		rr = do(adminAccountID, superAdmin, "/api/v1/ai/usage/sessions?"+q)
		assert.Equal(t, http.StatusBadRequest, rr.Code, q)
	}
}

func TestAIUsageSessions(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	alice, bob := "acct:alice@example.com", "UAGENTBOB"
	call := func(at time.Time, identity, session, agent, alias string, in, out, cacheRead, cost int64, errMsg string) {
		r := aiTestRecord(at, gateway.UsageInstance, "h1", "acct", "anthropic/claude-sonnet", in, errMsg)
		r.UserID, r.SessionID, r.AgentID, r.Alias = identity, session, agent, alias
		r.Operation = ai.OperationMessages
		r.Usage.OutputTokens = out
		r.Usage.CacheReadTokens = cacheRead
		r.Usage.CacheWriteTokens = 1
		r.Usage.CostMicros = cost
		require.NoError(t, us.PutRecord(r))
	}
	call(now.Add(-3*time.Hour), alice, "s1", "main", "sonnet", 100, 20, 1000, 500, "")
	call(now.Add(-2*time.Hour), alice, "s1", "sub-1", "haiku", 50, 10, 0, 100, "status_529")
	call(now.Add(-90*time.Minute), alice, "s1", "main", "sonnet", 10, 5, 2000, 50, "")
	// The same session id from another identity is another session.
	call(now.Add(-time.Hour), bob, "s1", "", "sonnet", 7, 3, 0, 9, "")
	call(now.Add(-30*time.Minute), alice, "s2", "", "sonnet", 1, 1, 0, 1, "")
	// Older than since, without a session, or not the gateway's: not counted.
	call(now.Add(-40*24*time.Hour), alice, "s0", "", "sonnet", 1, 1, 0, 1, "")
	call(now.Add(-10*time.Minute), alice, "", "", "embed", 1, 0, 0, 1, "")
	assistant := aiTestRecord(now.Add(-5*time.Minute), "admin_service", "h1", "acct", "claude", 1, "")
	assistant.UserID, assistant.SessionID = alice, "s3"
	require.NoError(t, us.PutRecord(assistant))

	since := now.Add(-30 * 24 * time.Hour)
	got, err := us.Sessions(AISessionQuery{Since: since})
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, []string{"s2", "s1", "s1"}, []string{got[0].SessionID, got[1].SessionID, got[2].SessionID}, "newest last call first")
	assert.Equal(t, bob, got[1].Identity)

	s1 := got[2]
	assert.Equal(t, alice, s1.Identity)
	assert.Equal(t, "acct", s1.AccountID)
	assert.Equal(t, []string{"haiku", "sonnet"}, s1.Aliases)
	assert.Equal(t, 2, s1.Agents)
	assert.Equal(t, int64(3), s1.Calls)
	assert.Equal(t, int64(1), s1.Errors)
	assert.Equal(t, ai.Usage{InputTokens: 160, OutputTokens: 35, CacheReadTokens: 3000, CacheWriteTokens: 3, CostMicros: 650}, s1.Usage)
	assert.True(t, s1.FirstSeen.Equal(now.Add(-3*time.Hour)))
	assert.True(t, s1.LastSeen.Equal(now.Add(-90*time.Minute)))
	assert.Equal(t, 0, got[0].Agents)
	assert.Equal(t, []string{"sonnet"}, got[0].Aliases)

	got, err = us.Sessions(AISessionQuery{Since: since, Identity: bob})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, int64(9), got[0].Usage.CostMicros)

	got, err = us.Sessions(AISessionQuery{Since: since, Limit: 1})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "s2", got[0].SessionID)

	got, err = us.Sessions(AISessionQuery{})
	require.NoError(t, err)
	assert.Len(t, got, 4, "a zero since counts every stored record")

	// An end leaves out the records from it on: s2 (30 minutes ago) and
	// bob's s1 (an hour ago) fall after it, and alice's s1 keeps only its
	// calls before it.
	got, err = us.Sessions(AISessionQuery{Since: since, Until: now.Add(-100 * time.Minute)})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, alice, got[0].Identity)
	assert.Equal(t, int64(2), got[0].Calls)
	assert.True(t, got[0].LastSeen.Equal(now.Add(-2*time.Hour)))
}

// The summary and sessions routes take until: an RFC 3339 time after
// since, else a 400.
func TestAIUsageUntilParameter(t *testing.T) {
	adminServer := &AdminServer{Server: &server.Server{Logger: logger.NewLogger("test", "admin")}, aiUsageStore: newTestAIUsageStore(t)}
	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, adminServer.aiUsageStore.PutRecord(aiTestRecord(now.Add(-2*time.Hour), "inst", "h1", "acct", "m", 1, "")))
	require.NoError(t, adminServer.aiUsageStore.PutRecord(aiTestRecord(now.Add(-10*time.Minute), "inst", "h1", "acct", "m", 1, "")))
	get := func(h http.HandlerFunc, q string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h(rr, httptest.NewRequest(http.MethodGet, "/x?"+q, nil))
		return rr
	}
	since := url.QueryEscape(now.Add(-3 * time.Hour).Format(time.RFC3339))
	until := url.QueryEscape(now.Add(-time.Hour).Format(time.RFC3339))
	rr := get(adminServer.GetAIUsageSummary, "since="+since+"&until="+until)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var groups []AIUsageGroup
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &groups))
	require.Len(t, groups, 1)
	assert.Equal(t, int64(1), groups[0].Totals.Runs, "only the record before until")

	for _, h := range []http.HandlerFunc{adminServer.GetAIUsageSummary, adminServer.GetAIUsageSessions} {
		assert.Equal(t, http.StatusBadRequest, get(h, "until=yesterday").Code)
		assert.Equal(t, http.StatusBadRequest, get(h, "since="+until+"&until="+since).Code, "until before since")
		assert.Equal(t, http.StatusOK, get(h, "since="+since+"&until="+until).Code)
	}
}

// The answer is capped, keeping the newest sessions.
func TestAIUsageSessionsCap(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	for i := 0; i < aiUsageMaxSessions+5; i++ {
		r := aiTestRecord(now.Add(time.Duration(i)*time.Second), gateway.UsageInstance, "h1", "acct", "m", 1, "")
		r.UserID, r.SessionID, r.Alias = "U1", fmt.Sprintf("s%03d", i), "sonnet"
		require.NoError(t, us.PutRecord(r))
	}
	got, err := us.Sessions(AISessionQuery{Limit: 1000})
	require.NoError(t, err)
	require.Len(t, got, aiUsageMaxSessions)
	assert.Equal(t, fmt.Sprintf("s%03d", aiUsageMaxSessions+4), got[0].SessionID)
}

// A record newer than the last heartbeat counts toward the instance at
// once; an older one is already in the heartbeat's totals.
func TestAIUsageStoreTotalsBetweenHeartbeats(t *testing.T) {
	st, err := NewAIUsageStore(t.TempDir(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	base := time.Now().UTC().Add(-time.Minute)
	hb := usage.Heartbeat{Instance: "svc", Host: "h", At: base, IntervalSeconds: 60, Totals: usage.Totals{Runs: 5}}
	if err := st.PutHeartbeat(hb); err != nil {
		t.Fatal(err)
	}
	old := usage.Record{ID: "01OLD", Instance: "svc", Host: "h", At: base.Add(-time.Second)}
	newer := usage.Record{ID: "01NEW", Instance: "svc", Host: "h", At: base.Add(time.Second)}
	newer.Turns = 2
	for _, r := range []usage.Record{old, newer, newer} {
		if err := st.PutRecord(r); err != nil {
			t.Fatal(err)
		}
	}
	inst, err := st.Instances()
	if err != nil || len(inst) != 1 {
		t.Fatalf("instances = %v %v", inst, err)
	}
	if inst[0].Totals.Runs != 6 || inst[0].Totals.Turns != 2 {
		t.Fatalf("totals = %+v, want 6 runs (5 + the newer record once), 2 turns", inst[0].Totals)
	}
	// An out-of-order older heartbeat does not roll back.
	stale := hb
	stale.At = base.Add(-time.Hour)
	stale.Totals = usage.Totals{Runs: 1}
	if err := st.PutHeartbeat(stale); err != nil {
		t.Fatal(err)
	}
	inst, _ = st.Instances()
	if inst[0].Totals.Runs != 6 {
		t.Fatalf("stale heartbeat rolled totals back to %+v", inst[0].Totals)
	}
}

// TestAIUsageSummaryGroupsByUpToEightFields: a summary groups by a
// list of fields, keys its groups by their values joined with "|" in the
// order asked, and gives each group its values and its first and last
// time.
func TestAIUsageSummaryGroupsByUpToEightFields(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	us.now = func() time.Time { return now }
	put := func(at time.Time, alias, op, provider, sender string) {
		r := aiTestRecord(at, gateway.UsageInstance, "h1", "acct", "m", 10, "")
		r.Alias, r.Operation, r.Provider, r.Sender, r.UserID = alias, op, provider, sender, "id-1"
		require.NoError(t, us.PutRecord(r))
	}
	put(now.Add(-3*time.Hour), "sonnet", ai.OperationMessages, "anthropic", "")
	put(now.Add(-2*time.Hour), "sonnet", ai.OperationMessages, "anthropic", "")
	put(now.Add(-time.Hour), "embed", ai.OperationEmbeddings, "local", "")

	got, err := us.Summary(time.Time{}, "alias,operation,provider,sender")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "sonnet|messages|anthropic|", got[0].Key, "most runs first")
	assert.Equal(t, map[string]string{"alias": "sonnet", "operation": "messages", "provider": "anthropic", "sender": ""}, got[0].Values)
	assert.EqualValues(t, 2, got[0].Totals.Runs)
	assert.True(t, got[0].FirstAt.Equal(now.Add(-3*time.Hour)) && got[0].LastAt.Equal(now.Add(-2*time.Hour)), "%v %v", got[0].FirstAt, got[0].LastAt)
	assert.Equal(t, "embed|embeddings|local|", got[1].Key)

	all, err := us.Summary(time.Time{}, "instance,identity,account,alias,operation,model,provider,sender")
	require.NoError(t, err)
	var runs int64
	for _, g := range all {
		runs += g.Totals.Runs
	}
	assert.EqualValues(t, 3, runs, "the lines add up to the records")

	days, err := us.Summary(time.Time{}, "day,alias")
	require.NoError(t, err)
	assert.Equal(t, "2026-12-08|sonnet", days[0].Key, "with more than day, by runs")

	for _, bad := range []string{"alias,alias", "alias,", "colour", "instance,model,account,day,identity,alias,operation,provider,sender"} {
		_, err := us.Summary(time.Time{}, bad)
		assert.ErrorIs(t, err, errAIUsageGroup, bad)
	}
}

// TestAIUsageReadsSeekToSince: a summary and the sessions read the
// records from since on, and still count a record whose id is dated a
// little before its time.
func TestAIUsageReadsSeekToSince(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	us.now = func() time.Time { return now }
	since := now.Add(-time.Hour)
	old := aiTestRecord(since.Add(-time.Second), gateway.UsageInstance, "h1", "acct", "m", 1, "")
	early := aiTestRecord(since.Add(time.Second), gateway.UsageInstance, "h1", "acct", "m", 2, "")
	early.ID = ulid.MustNew(ulid.Timestamp(since.Add(-30*time.Second)), rand.Reader).String()
	late := aiTestRecord(now, gateway.UsageInstance, "h1", "acct", "m", 4, "")
	for _, r := range []usage.Record{old, early, late} {
		r.SessionID, r.UserID = "s", "id"
		require.NoError(t, us.PutRecord(r))
	}
	got, err := us.Summary(since, AIUsageGroupModel)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.EqualValues(t, 6, got[0].Totals.Usage.InputTokens, "the record before since is not counted, the early id is")
	sessions, err := us.Sessions(AISessionQuery{Since: since})
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	assert.EqualValues(t, 2, sessions[0].Calls)
}

// TestAIUsageRunsPageWalksFromTheNewest: a page stops once it has
// one match past it, says whether one follows, and the filters match the
// stored fields exactly, whatever another field holds.
func TestAIUsageRunsPageWalksFromTheNewest(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	us.now = func() time.Time { return now }
	var ids []string
	for i := 0; i < 7; i++ {
		model := "m<1>"
		if i%2 == 1 {
			model = "m2"
		}
		r := aiTestRecord(now.Add(time.Duration(i-10)*time.Minute), "agent", "h1", "acct", model, 1, `"model":"m<1>"`)
		require.NoError(t, us.PutRecord(r))
		if model == "m<1>" {
			ids = append(ids, r.ID)
		}
	}
	page, more, err := us.RunsPage(AIRunQuery{Model: "m<1>", Limit: 2})
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.True(t, more)
	assert.Equal(t, []string{ids[3], ids[2]}, []string{page[0].ID, page[1].ID}, "newest first")
	page, more, err = us.RunsPage(AIRunQuery{Model: "m<1>", Limit: 2, Offset: 2})
	require.NoError(t, err)
	assert.Equal(t, []string{ids[1], ids[0]}, []string{page[0].ID, page[1].ID})
	assert.False(t, more)
	n, err := us.CountRuns(AIRunQuery{Model: "m<1>"})
	require.NoError(t, err)
	assert.Equal(t, 4, n, "an error that quotes the field does not match")
	n, err = us.CountRuns(AIRunQuery{Model: "m2", Instance: "agent", Host: "h1", AccountID: "acct"})
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	n, err = us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 7, n)
	_, more, err = us.RunsPage(AIRunQuery{Limit: 7})
	require.NoError(t, err)
	assert.False(t, more)
}

// TestAIUsageInstancesReadTheRowsAlone: a row without a heartbeat
// keeps the totals of its records as they arrive, and one written before
// v0.40.0 gets them once, at the open.
func TestAIUsageInstancesReadTheRowsAlone(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us, err := NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		require.NoError(t, us.PutRecord(aiTestRecord(now.Add(time.Duration(i-5)*time.Minute), "agent", "h1", "acct", "m", 10, "")))
	}
	inst, err := us.Instances()
	require.NoError(t, err)
	require.Len(t, inst, 1)
	assert.EqualValues(t, 3, inst[0].Totals.Runs)

	// The row as v0.39.0 wrote it: no totals, no flag.
	row, ok, err := us.getInstance("agent@h1")
	require.NoError(t, err)
	require.True(t, ok)
	row.Totals, row.RecordTotals = usage.Totals{}, false
	require.NoError(t, us.Store.PutOne(aiUsageInstancePrefix+row.ID, row))
	require.NoError(t, us.Close())

	us, err = NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	defer us.Close()
	inst, err = us.Instances()
	require.NoError(t, err)
	assert.EqualValues(t, 3, inst[0].Totals.Runs)
	assert.EqualValues(t, 30, inst[0].Totals.Usage.InputTokens)
	row, _, err = us.getInstance("agent@h1")
	require.NoError(t, err)
	assert.True(t, row.RecordTotals)
}

// TestAIUsageKeepsThinkingAndEstimated: the new record
// fields are stored, answered and summed as they are.
func TestAIUsageKeepsThinkingAndEstimated(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	r := aiTestRecord(now, gateway.UsageInstance, "h1", "acct", "m", 10, "")
	r.Usage.OutputTokens, r.Usage.ThinkingTokens, r.Estimated = 2000, 1800, true
	require.NoError(t, us.PutRecord(r))
	runs, _, err := us.Runs(AIRunQuery{})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.EqualValues(t, 1800, runs[0].Usage.ThinkingTokens)
	assert.True(t, runs[0].Estimated)
	sum, err := us.Summary(time.Time{}, AIUsageGroupAlias)
	require.NoError(t, err)
	assert.EqualValues(t, 1800, sum[0].Totals.Usage.ThinkingTokens)
	data, err := json.Marshal(runs[0])
	require.NoError(t, err)
	assert.Contains(t, string(data), `"thinking_tokens":1800`)
	assert.Contains(t, string(data), `"estimated":true`)

	old := aiTestRecord(now, gateway.UsageInstance, "h1", "acct", "m", 10, "")
	data, err = json.Marshal(old)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "thinking_tokens", "omitted when 0")
	assert.NotContains(t, string(data), "estimated", "omitted when false")
}

// TestAIUsageStoreSyncsEachCommit: ai_usage.db is one of the stores
// a backup holds, and syncs each commit.
func TestAIUsageStoreSyncsEachCommit(t *testing.T) {
	us := newTestAIUsageStore(t)
	assert.True(t, us.Store.DB.Opts().SyncWrites)
}

// Sessions tells the records it skips by their bytes, and a value that
// holds the patterns' text does not fool it.
func TestAIUsageSessionsSkipByBytes(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	put := func(instance, identity, session, alias string) {
		r := aiTestRecord(now.Add(-time.Minute), instance, "h1", "acct", "m", 1, "")
		r.UserID, r.SessionID, r.Alias = identity, session, alias
		require.NoError(t, us.PutRecord(r))
	}
	put(gateway.UsageInstance, "alice", "s1", `"session_id":""`)
	put(gateway.UsageInstance, `"user_id":"bob"`, "s2", "a")
	put("other", "alice", "s3", `"instance":"gateway"`)
	put(gateway.UsageInstance, "alice", "", `"session_id":"s9"`)

	got, err := us.Sessions(AISessionQuery{Since: now.Add(-time.Hour)})
	require.NoError(t, err)
	ids := map[string]string{}
	for _, s := range got {
		ids[s.SessionID] = s.Identity
	}
	assert.Equal(t, map[string]string{"s1": "alice", "s2": `"user_id":"bob"`}, ids)

	got, err = us.Sessions(AISessionQuery{Since: now.Add(-time.Hour), Identity: "bob"})
	require.NoError(t, err)
	assert.Empty(t, got)
	got, err = us.Sessions(AISessionQuery{Since: now.Add(-time.Hour), Identity: "alice"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "s1", got[0].SessionID)
}
