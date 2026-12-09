package admin

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// summaryRuns is the runs of one instance in a summary by instance.
func summaryRuns(t *testing.T, us *AIUsageStore, since time.Time, instanceID string) int64 {
	t.Helper()
	groups, err := us.Summary(since, AIUsageGroupInstance)
	require.NoError(t, err)
	for _, g := range groups {
		if g.Key == instanceID {
			return g.Totals.Runs
		}
	}
	return 0
}

// withoutIndex runs fn as the store answers before its fill has ended.
func withoutIndex(us *AIUsageStore, fn func()) {
	us.mu.Lock()
	saved := us.index
	us.index = newUsageIndex()
	us.mu.Unlock()
	defer func() {
		us.mu.Lock()
		us.index = saved
		us.mu.Unlock()
	}()
	fn()
}

// indexHeld is the bytes of the strings the indexes hold, and their size
// as estimated.
func indexHeld(us *AIUsageStore) (strs int, size int64) {
	us.mu.Lock()
	defer us.mu.Unlock()
	for s := range us.index.hours.intern {
		strs += len(s)
	}
	for _, c := range us.index.counts.combos {
		strs += len(c.instance) + len(c.host) + len(c.account) + len(c.model)
	}
	return strs, us.index.counts.size() + us.index.hours.size()
}

// The run counts drop a combination (instance, host, account_id, model)
// with its strings once its records have expired (0070).
func TestRunCountsDropExpiredCombinations(t *testing.T) {
	us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", time.Hour, nil)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	start := time.Now().UTC()
	clock := &fakeClock{t: start}
	us.now = clock.now
	const n = 500
	for i := 0; i < n; i++ {
		require.NoError(t, us.PutRecord(aiTestRecord(start, "agent", fmt.Sprintf("host-%d", i), "acct", "m", 1, "")))
	}
	// One combination that stays, written later.
	clock.add(90 * time.Minute)
	require.NoError(t, us.PutRecord(aiTestRecord(clock.now(), "agent", "host-kept", "acct", "m", 1, "")))
	clock.add(30 * time.Minute)
	total, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	require.Equal(t, 1, total, "the first 500 have expired")
	kept, err := us.CountRuns(AIRunQuery{Host: "host-kept"})
	require.NoError(t, err)
	assert.Equal(t, 1, kept)

	us.mu.Lock()
	combos := len(us.index.counts.combos)
	us.mu.Unlock()
	assert.Equal(t, 1, combos, "the combinations of the expired records are gone")
}

// What the indexes hold is bounded (0070): a publisher that writes new
// values into every record, within its rate, makes the store drop them
// once they pass the limit, and the reads walk the records and answer the
// same.
func TestUsageIndexIsBounded(t *testing.T) {
	const limit = 4 << 20
	dir := t.TempDir() + "/ai_usage.db"
	us, err := newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	waitForRunCounts(t, us)
	start := time.Now().UTC()
	clock := &fakeClock{t: start}
	us.now = clock.now
	key := testSenderKey(t)
	rnd := func(n int) string {
		b := make([]byte, n/2)
		_, _ = rand.Read(b)
		return hex.EncodeToString(b)
	}

	const n = 3000 // one minute of one sender at its rate
	var maxSize int64
	for i := 0; i < n; i++ {
		if i > 0 && i%50 == 0 {
			clock.add(time.Second)
		}
		at := clock.now()
		r := usage.Record{
			ID: ulid.MustNew(ulid.Timestamp(at), rand.Reader).String(), Instance: "agent", Host: rnd(1200), At: at,
			RunRecord: ai.RunRecord{AccountID: rnd(800), UserID: rnd(1200), Model: rnd(1000), Alias: rnd(1000),
				Operation: rnd(800), Provider: rnd(800), Turns: 1},
		}
		data := usageJSON(t, r)
		require.LessOrEqual(t, len(data), maxCollectedUsageBytes)
		require.NoError(t, us.handleAIUsageMessage("agents", usage.UsageSubjectFor("agent", key), data), "record %d", i)
		_, size := indexHeld(us)
		maxSize = max(maxSize, size)
	}
	strs, size := indexHeld(us)
	t.Logf("%d records; the index held at most %d bytes as estimated; now %d bytes of strings", n, maxSize, strs)
	assert.LessOrEqual(t, maxSize, int64(limit+16<<10), "never more than the limit and one record")
	assert.Zero(t, size, "dropped past the limit")
	assert.Zero(t, strs)
	us.mu.Lock()
	off := us.index.off
	us.mu.Unlock()
	assert.True(t, off)

	// The reads walk, and agree with what was stored.
	total, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, n, total)
	groups, err := us.Summary(start.Add(-time.Hour), AIUsageGroupInstance)
	require.NoError(t, err)
	var runs int64
	for _, g := range groups {
		runs += g.Totals.Runs
	}
	assert.Equal(t, int64(n), runs)

	require.NoError(t, us.Close())

	// A store opened on these records does not fill past the limit either.
	us, err = newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	require.Eventually(t, func() bool {
		us.mu.Lock()
		defer us.mu.Unlock()
		return us.index.off
	}, 10*time.Second, 5*time.Millisecond)
	select {
	case <-us.fillDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the fill did not end")
	}
	_, size = indexHeld(us)
	assert.Zero(t, size)
	total, err = us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, n, total)
}

// Records with the few values honest use gives stay well within the
// default limit.
func TestUsageIndexKeepsHonestUse(t *testing.T) {
	us := newTestAIUsageStore(t)
	waitForRunCounts(t, us)
	now := time.Now().UTC()
	aliases := []string{"embed", "rerank", "chat", "claude", "a5", "a6", "a7", "a8"}
	for i := 0; i < 2000; i++ {
		r := aiTestRecord(now.Add(time.Duration(i-2000)*time.Minute), "gateway", "hub", "acct", "vendor/"+aliases[i%8], 1, "")
		r.Alias = aliases[i%8]
		r.UserID = fmt.Sprintf("identity-%d", i%5)
		require.NoError(t, us.PutRecord(r))
	}
	_, size := indexHeld(us)
	t.Logf("2,000 records over 33 hours: %d bytes as estimated", size)
	us.mu.Lock()
	off, ready := us.index.off, us.index.ready
	us.mu.Unlock()
	assert.False(t, off)
	assert.True(t, ready)
	assert.Less(t, size, int64(usageIndexMaxBytes/50))
}

// The hours of the summary's index are dropped as records are written, not
// only by a summary read: a hub whose Usage page nobody opens keeps no
// hour past the retention (0070).
func TestUsageIndexHoursGoWithoutARead(t *testing.T) {
	us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", time.Hour, nil)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	start := time.Now().UTC()
	clock := &fakeClock{t: start}
	us.now = clock.now
	for i := 0; i < 100; i++ {
		at := start.Add(time.Duration(i) * time.Minute)
		clock.mu.Lock()
		clock.t = at
		clock.mu.Unlock()
		require.NoError(t, us.PutRecord(aiTestRecord(at, "agent", fmt.Sprintf("host-%d", i), "acct", "m", 1, "")))
	}
	clock.mu.Lock()
	clock.t = start.Add(10 * time.Hour)
	clock.mu.Unlock()
	// Records and heartbeats keep coming; no summary is read.
	require.NoError(t, us.PutRecord(aiTestRecord(clock.now(), "agent", "host-now", "acct", "m", 1, "")))
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	require.Equal(t, 1, n)

	us.mu.Lock()
	hours, strs := len(us.index.hours.hours), len(us.index.hours.intern)
	us.mu.Unlock()
	assert.LessOrEqual(t, hours, 2, "hours held ten hours later with a retention of one hour")
	assert.Less(t, strs, 20, "strings held of records long expired")
}
