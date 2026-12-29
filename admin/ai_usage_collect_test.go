package admin

import (
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func usageJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// TestUsageCollectDropsForgedRecords is TestM2UsageRecordsFromAnyPublisher
// with its expectation turned: the forged record and heartbeat are
// dropped, and the gateway instance's totals are its own.
func TestUsageCollectDropsForgedRecords(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	const host = "the-gateways-host"

	// The gateway of the process reports in process and reserves its name.
	rec, err := usage.NewRecorder(usage.RecorderOptions{Instance: gateway.UsageInstance, Store: newRecorderStore(t), Local: us})
	require.NoError(t, err)
	defer rec.Close()
	for i := 0; i < 3; i++ {
		require.NoError(t, us.PutRecord(aiTestRecord(now.Add(time.Duration(i-10)*time.Minute), gateway.UsageInstance, host, "admin-account", "m", 1000, "")))
	}
	require.NoError(t, us.PutHeartbeat(usage.Heartbeat{Instance: gateway.UsageInstance, Host: host, At: now.Add(-time.Minute), IntervalSeconds: 60, Totals: usage.Totals{Runs: 3}}))

	key := testSenderKey(t)
	forged := aiTestRecord(now, gateway.UsageInstance, host, "admin-account", "m", 5_000_000, "")
	forged.Usage.CostMicros = 999_000_000
	assert.Equal(t, dropReserved, dropReason(us.handleAIUsageMessage("agents", usage.UsageSubjectFor(gateway.UsageInstance, key), usageJSON(t, forged))))
	assert.Equal(t, dropSubject, dropReason(us.handleAIUsageMessage("agents", usage.UsageSubject(gateway.UsageInstance), usageJSON(t, forged))),
		"the legacy subject is refused since v0.40.0")
	assert.Equal(t, dropSubject, dropReason(us.handleAIUsageMessage("agents", usage.UsageSubjectFor("anything", key), usageJSON(t, forged))),
		"a subject that names another instance than the record's")
	hb := usage.Heartbeat{Instance: gateway.UsageInstance, Host: host, At: now.AddDate(10, 0, 0), IntervalSeconds: 60, Totals: usage.Totals{Runs: 1}}
	assert.Equal(t, dropReserved, dropReason(us.handleAIUsageMessage("agents", usage.HeartbeatSubjectFor(gateway.UsageInstance, key), usageJSON(t, hb))))

	require.NoError(t, us.PutRecord(aiTestRecord(now.Add(time.Second), gateway.UsageInstance, host, "admin-account", "m", 1000, "")))
	require.NoError(t, us.PutHeartbeat(usage.Heartbeat{Instance: gateway.UsageInstance, Host: host, At: now.Add(2 * time.Second), IntervalSeconds: 60, Totals: usage.Totals{Runs: 4}}))

	_, total, err := us.Runs(AIRunQuery{Instance: gateway.UsageInstance})
	require.NoError(t, err)
	assert.Equal(t, 4, total)
	ins, err := us.Instances()
	require.NoError(t, err)
	require.Len(t, ins, 1)
	assert.Equal(t, int64(4), ins[0].Totals.Runs, "the gateway's own totals")
	assert.True(t, ins[0].LastSeen.Before(now.Add(time.Minute)))
}

func newRecorderStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.NewStore(&store.Options{Location: t.TempDir(), Application: "test", Component: "usage"})
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })
	return st
}

func TestUsageCollectChecksTimeSizeAndSubject(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	us.now = func() time.Time { return now }
	key := testSenderKey(t)
	subject := usage.UsageSubjectFor("agent", key)
	ok := aiTestRecord(now, "agent", "h1", "acct", "m", 1, "")

	cases := []struct {
		name   string
		subj   string
		data   []byte
		reason string
	}{
		{"an id that is no ULID", subject, usageJSON(t, func() usage.Record { r := ok; r.ID = "zzzz-1"; return r }()), dropDecode},
		{"a lower-case ULID", subject, usageJSON(t, func() usage.Record { r := ok; r.ID = strings.ToLower(ulid.Make().String()); return r }()), dropDecode},
		{"an id dated ahead", subject, usageJSON(t, func() usage.Record {
			r := ok
			r.ID = ulid.MustNew(ulid.Timestamp(now.Add(2*time.Minute)), rand.Reader).String()
			return r
		}()), dropAhead},
		{"a time ahead", subject, usageJSON(t, func() usage.Record { r := ok; r.At = now.Add(2 * time.Minute); return r }()), dropAhead},
		{"a time older than the retention", subject, usageJSON(t, func() usage.Record { r := ok; r.At = now.Add(-DefaultAIUsageRetention - time.Hour); return r }()), dropOld},
		{"no time", subject, usageJSON(t, func() usage.Record { r := ok; r.At = time.Time{}; return r }()), dropOld},
		{"over 8,192 bytes", subject, usageJSON(t, func() usage.Record { r := ok; r.Error = strings.Repeat("e", 8200); return r }()), dropSize},
		{"not JSON", subject, []byte("{"), dropDecode},
		{"another instance than the subject's", usage.UsageSubjectFor("other", key), usageJSON(t, ok), dropSubject},
		{"a last token that is no key", "sys.ai.usage.agent.not-a-key", usageJSON(t, ok), dropSubject},
		{"a token too many", subject + ".x", usageJSON(t, ok), dropSubject},
		{"an unknown kind", "sys.ai.other.agent", usageJSON(t, ok), dropSubject},
		{"a heartbeat dated ahead", usage.HeartbeatSubjectFor("agent", key), usageJSON(t, usage.Heartbeat{Instance: "agent", Host: "h1", At: now.Add(2 * time.Minute)}), dropAhead},
	}
	for _, c := range cases {
		assert.Equal(t, c.reason, dropReason(us.handleAIUsageMessage("acct", c.subj, c.data)), c.name)
	}
	_, total, err := us.Runs(AIRunQuery{})
	require.NoError(t, err)
	assert.Zero(t, total)
	ins, err := us.Instances()
	require.NoError(t, err)
	assert.Empty(t, ins)

	// What passes is stamped with the arrival account and the sender, and
	// keeps the publisher's ULID as its key.
	ok.SourceAccount, ok.Sender = "spoofed", "spoofed"
	require.NoError(t, us.handleAIUsageMessage("acct", subject, usageJSON(t, ok)))
	assert.Equal(t, dropSubject, dropReason(us.handleAIUsageMessage("acct", "sys.ai.usage.agent", usageJSON(t, aiTestRecord(now, "agent", "h2", "acct", "m", 1, "")))), "the legacy subject is refused since v0.40.0")
	runs, total, err := us.Runs(AIRunQuery{})
	require.NoError(t, err)
	require.Equal(t, 1, total)
	var keyed usage.Record
	for _, r := range runs {
		if r.ID == ok.ID {
			keyed = r
		}
	}
	assert.Equal(t, "acct", keyed.SourceAccount)
	assert.Equal(t, key, keyed.Sender)
	ins, err = us.Instances()
	require.NoError(t, err)
	require.Len(t, ins, 1)
	for _, in := range ins {
		if in.Host == "h1" {
			assert.Equal(t, key, in.Sender)
		}
	}
}

func TestUsageCollectKeepsAnOnlineInstanceToItsSender(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	clock := &fakeClock{t: now}
	us.now = clock.now
	owner, other := testSenderKey(t), testSenderKey(t)
	beat := func(key string, runs int64) error {
		h := usage.Heartbeat{Instance: "agent", Host: "h1", At: clock.now(), IntervalSeconds: 60, Totals: usage.Totals{Runs: runs}}
		return us.handleAIUsageMessage("acct", usage.HeartbeatSubjectFor("agent", key), usageJSON(t, h))
	}
	require.NoError(t, beat(owner, 2))
	clock.add(time.Second)
	assert.Equal(t, dropSender, dropReason(beat(other, 1)), "another sender while the row is online")
	assert.Equal(t, dropSubject, dropReason(beat("", 1)), "a heartbeat without the key, refused since v0.40.0")
	// A record from another sender is refused too: stored, it would name
	// the row's account under the other key.
	r := aiTestRecord(clock.now(), "agent", "h1", "acct", "m", 1, "")
	assert.Equal(t, dropSender, dropReason(us.handleAIUsageMessage("other-acct", usage.UsageSubjectFor("agent", other), usageJSON(t, r))))
	_, total, err := us.Runs(AIRunQuery{})
	require.NoError(t, err)
	assert.Zero(t, total)
	ins, err := us.Instances()
	require.NoError(t, err)
	require.Len(t, ins, 1)
	assert.Equal(t, owner, ins[0].Sender)
	assert.Equal(t, "acct", ins[0].SourceAccount)
	// The owner's own record is taken.
	require.NoError(t, us.handleAIUsageMessage("acct", usage.UsageSubjectFor("agent", owner), usageJSON(t, aiTestRecord(clock.now(), "agent", "h1", "acct", "m", 1, ""))))
	clock.add(time.Second)
	require.NoError(t, beat(owner, 3))
	ins, _ = us.Instances()
	assert.Equal(t, int64(3), ins[0].Totals.Runs)

	// Offline, the row goes to whoever reports next.
	clock.add(4 * time.Minute)
	require.NoError(t, beat(other, 1))
	ins, _ = us.Instances()
	assert.Equal(t, other, ins[0].Sender)
}

// An instance that reported from another process and now runs in the admin
// server's own, on the same host: its records and heartbeats are taken at
// once, and none is lost while the row still looks online under the key it
// had there.
func TestAnInstanceThatMovesIntoTheProcessLosesNoRecord(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	key := testSenderKey(t)
	apart := aiTestRecord(now, "gateway", "h1", "acct", "m", 1, "")
	require.NoError(t, us.handleAIUsageMessage("acct", usage.UsageSubjectFor("gateway", key), usageJSON(t, apart)))
	require.NoError(t, us.handleAIUsageMessage("acct", usage.HeartbeatSubjectFor("gateway", key),
		usageJSON(t, usage.Heartbeat{Instance: "gateway", Host: "h1", At: now, IntervalSeconds: 60, Totals: usage.Totals{Runs: 1}})))

	us.ReserveInstance("gateway")
	for i, queued := range []bool{false, true} {
		r := aiTestRecord(now.Add(time.Duration(i+1)*time.Millisecond), "gateway", "h1", "acct", "m", 1, "")
		if queued {
			us.QueueRecord(r)
		} else {
			require.NoError(t, us.PutRecord(r))
		}
	}
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	ins, err := us.Instances()
	require.NoError(t, err)
	require.Len(t, ins, 1)
	assert.Empty(t, ins[0].Sender, "the row is the process's")
	assert.Empty(t, ins[0].SourceAccount)
	assert.Equal(t, int64(3), ins[0].Totals.Runs)
	assert.Equal(t, dropReserved, dropReason(us.handleAIUsageMessage("acct", usage.UsageSubjectFor("gateway", key),
		usageJSON(t, aiTestRecord(now.Add(time.Second), "gateway", "h1", "acct", "m", 1, "")))))

	// The heartbeat alone takes a row over too.
	beat := usage.Heartbeat{Instance: "worker", Host: "h1", At: now, IntervalSeconds: 60}
	require.NoError(t, us.handleAIUsageMessage("acct", usage.HeartbeatSubjectFor("worker", key), usageJSON(t, beat)))
	require.NoError(t, us.PutHeartbeat(beat))
}

func TestUsageCollectLimitsTheRate(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	clock := &fakeClock{t: now}
	us.now = clock.now
	key := testSenderKey(t)
	send := func(n int) (stored, rate int) {
		for i := 0; i < n; i++ {
			r := aiTestRecord(clock.now(), "agent", "h1", "acct", "m", 1, "")
			err := us.handleAIUsageMessage("acct", usage.UsageSubjectFor("agent", key), usageJSON(t, r))
			switch {
			case err == nil:
				stored++
			case dropReason(err) == dropRate:
				rate++
			default:
				t.Fatalf("unexpected %v", err)
			}
		}
		return
	}
	stored, rate := send(1010)
	assert.Equal(t, 1000, stored, "a burst of 1,000: an outbox flush and its heartbeat pass")
	assert.Equal(t, 10, rate)
	clock.add(time.Second)
	stored, _ = send(100)
	assert.Equal(t, 50, stored, "50 a second after the burst")
}

func TestUsageSummaryByAccountTakesTheSourceAccount(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	own := aiTestRecord(now, "gateway", "h", "ADMIN", "m", 1, "")
	require.NoError(t, us.PutRecord(own))
	forged := aiTestRecord(now, "agent", "h", "ADMIN", "m", 1, "")
	require.NoError(t, us.handleAIUsageMessage("TENANT", usage.UsageSubjectFor("agent", testSenderKey(t)), usageJSON(t, forged)))
	groups, err := us.Summary(time.Time{}, AIUsageGroupAccount)
	require.NoError(t, err)
	got := map[string]int64{}
	for _, g := range groups {
		got[g.Key] = g.Totals.Runs
	}
	assert.Equal(t, map[string]int64{"ADMIN": 1, "TENANT": 1}, got)
}

func TestUsageStoreOpenRemovesRowsAhead(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us, err := NewAIUsageStore(dir, 0, logger.NewLogger("test", "ai_usage"))
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, us.PutHeartbeat(usage.Heartbeat{Instance: "gateway", Host: "h", At: now.AddDate(10, 0, 0), IntervalSeconds: 60, Totals: usage.Totals{Runs: 1}}))
	require.NoError(t, us.PutHeartbeat(usage.Heartbeat{Instance: "agent", Host: "h", At: now, IntervalSeconds: 60, Totals: usage.Totals{Runs: 2}}))
	require.NoError(t, us.PutRecord(aiTestRecord(now.Add(time.Hour), "late", "h", "a", "m", 1, "")))
	require.NoError(t, us.Close())

	us, err = NewAIUsageStore(dir, 0, logger.NewLogger("test", "ai_usage"))
	require.NoError(t, err)
	defer us.Close()
	ins, err := us.Instances()
	require.NoError(t, err)
	ids := []string{}
	for _, in := range ins {
		ids = append(ids, in.ID)
	}
	assert.Equal(t, []string{"agent@h"}, ids, "rows dated ahead are deleted; the others stay")
	_, total, err := us.Runs(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 1, total, "records keep their keys")
}

// TestUsageSummaryByIdentityKeepsWhatArrivedOverNATSApart: the identity a
// record that arrived over NATS names is its publisher's word, so the
// identity summary counts it under the account and the key it came from,
// never under the identity it names.
func TestUsageSummaryByIdentityKeepsWhatArrivedOverNATSApart(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	us.now = func() time.Time { return now }
	key := testSenderKey(t)
	const named = "admin-account:someone@example.com"

	local := aiTestRecord(now, "gateway", "hub", "acct", "m", 1, "")
	local.UserID = named
	require.NoError(t, us.PutRecord(local))
	claimed := aiTestRecord(now, "agent", "h1", "acct", "m", 1, "")
	claimed.UserID = named
	require.NoError(t, us.handleAIUsageMessage("agents-account", usage.UsageSubjectFor("agent", key), usageJSON(t, claimed)))

	groups, err := us.Summary(now.Add(-time.Hour), AIUsageGroupIdentity)
	require.NoError(t, err)
	keys := map[string]int64{}
	for _, g := range groups {
		keys[g.Key] = g.Totals.Runs
	}
	assert.Equal(t, map[string]int64{named: 1, "agents-account/" + key + "/" + named: 1}, keys)
}
