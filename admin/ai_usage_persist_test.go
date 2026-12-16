package admin

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/store"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// messageHook keeps the messages a logger writes.
type messageHook struct {
	mu   sync.Mutex
	msgs []string
}

func (h *messageHook) Run(_ *zerolog.Event, _ zerolog.Level, msg string) {
	h.mu.Lock()
	h.msgs = append(h.msgs, msg)
	h.mu.Unlock()
}

func (h *messageHook) count(prefix string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.msgs {
		if strings.HasPrefix(m, prefix) {
			n++
		}
	}
	return n
}

const countedLine = "ai usage store: records counted"

// openUsageStore opens the store at dir with a logger whose messages hook
// keeps, and waits for its fill.
func openUsageStore(t *testing.T, dir string, retention time.Duration, hook *messageHook) *AIUsageStore {
	t.Helper()
	us, err := NewAIUsageStore(dir, retention, logger.NewLoggerWithHook("unit_testing", "ai_usage", hook))
	require.NoError(t, err)
	select {
	case <-us.fillDone:
	case <-time.After(20 * time.Second):
		t.Fatal("the fill did not end")
	}
	return us
}

// writeOldRecords writes recs as a store before v0.41.0 holds them: the
// record keys alone, with the retention as their expiry when ttl is set.
func writeOldRecords(t *testing.T, dir string, recs []usage.Record, ttl time.Duration) {
	t.Helper()
	st, err := store.NewStore(&store.Options{Location: dir, Application: "blackbox", Component: "ai_usage_store"})
	require.NoError(t, err)
	require.NoError(t, st.Update(func(tx *store.Tx) error {
		for _, r := range recs {
			v, err := json.Marshal(r)
			if err != nil {
				return err
			}
			if ttl > 0 {
				err = tx.PutWithTTL(aiUsageRecordPrefix+r.ID, v, ttl)
			} else {
				err = tx.Put(aiUsageRecordPrefix+r.ID, v)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}))
	require.NoError(t, st.Close())
}

// usageRecords are n records over the last n minutes, of three instances
// and several values of every other field.
func usageRecords(now time.Time, n, from int) []usage.Record {
	recs := make([]usage.Record, 0, n)
	for i := from; i < from+n; i++ {
		r := aiTestRecord(now.Add(-time.Duration(i)*time.Minute), fmt.Sprintf("inst%d", i%3), fmt.Sprintf("h%d", i%2),
			fmt.Sprintf("acct%d", i%5), fmt.Sprintf("m%d", i%4), int64(i), "")
		r.Alias, r.Operation, r.Provider, r.UserID = fmt.Sprintf("a%d", i%2), "messages", "p", fmt.Sprintf("id%d", i%3)
		recs = append(recs, r)
	}
	return recs
}

// assertIndexMatchesTheWalk checks the counts and the summaries the
// indexes answer against a walk of the records.
func assertIndexMatchesTheWalk(t *testing.T, us *AIUsageStore, now time.Time, total int) {
	t.Helper()
	for _, q := range []AIRunQuery{{}, {Instance: "inst1"}, {Host: "h0"}, {AccountID: "acct3"}, {Instance: "inst2", Model: "m1"}} {
		walked, err := us.walkCountRuns(q)
		require.NoError(t, err)
		counted, ok := us.countedRuns(q)
		require.True(t, ok)
		assert.Equal(t, walked, counted, "%+v", q)
	}
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, total, n)
	for _, since := range []time.Time{{}, now.Add(-7 * time.Hour), now.Add(-90 * time.Minute)} {
		for _, group := range []string{"day", "instance,alias", "instance,identity,account,alias,operation,model,provider,sender"} {
			got, err := us.Summary(since, group)
			require.NoError(t, err)
			assert.Equal(t, walkedSummary(t, us, since, group), got, "since %v, group %s", since, group)
		}
	}
}

// The open reads the persisted indexes, not the records: with every
// record's bytes made unreadable after a close, the counts and the
// summary's whole hours still answer as before.
func TestUsageIndexIsReadFromItsOwnKeys(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	hook := &messageHook{}
	us := openUsageStore(t, dir, 0, hook)
	now := time.Now().UTC()
	recs := usageRecords(now, 600, 1)
	for _, r := range recs {
		require.NoError(t, us.PutRecord(r))
	}
	since := now.Add(-24 * time.Hour)
	want, err := us.Summary(since, "instance,alias")
	require.NoError(t, err)
	require.NoError(t, us.Close())

	st, err := store.NewStore(&store.Options{Location: dir, Application: "blackbox", Component: "ai_usage_store"})
	require.NoError(t, err)
	require.NoError(t, st.Update(func(tx *store.Tx) error {
		for _, r := range recs {
			if err := tx.PutWithTTL(aiUsageRecordPrefix+r.ID, []byte("not json"), time.Hour); err != nil {
				return err
			}
		}
		return nil
	}))
	require.NoError(t, st.Close())

	us = openUsageStore(t, dir, 0, hook)
	defer us.Close()
	assert.True(t, us.byInstance.Load())
	n, ok := us.countedRuns(AIRunQuery{Instance: "inst1"})
	require.True(t, ok)
	assert.Equal(t, 200, n)
	n, err = us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 600, n)
	// The whole hours come from the index; the hour since begins in, and
	// the hours that may have begun to expire, from the records.
	fromHour := hourOf(since) + 1
	groups := map[string]*AIUsageGroup{}
	require.True(t, us.indexedSummary(fromHour, 0, []string{"instance", "alias"}, groups))
	var runs int64
	for _, g := range groups {
		runs += g.Totals.Runs
	}
	var wantRuns int64
	for _, g := range want {
		wantRuns += g.Totals.Runs
	}
	assert.Equal(t, wantRuns, runs)
	assert.Equal(t, 1, hook.count(countedLine), "the new store is marked at its first open, and not counted again")
}

// A store written before v0.41.0 is counted once at its first open, with
// one line, and marked; its counts, summaries and pages then answer as a
// walk does, and the next open counts nothing.
func TestUsageStoreFromBeforeIsCountedOnce(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	now := time.Now().UTC()
	recs := usageRecords(now, 1500, 1)
	writeOldRecords(t, dir, recs[:1000], DefaultAIUsageRetention)
	writeOldRecords(t, dir, recs[1000:], 0) // and some without an expiry
	hook := &messageHook{}

	us := openUsageStore(t, dir, 0, hook)
	assert.Equal(t, 1, hook.count(countedLine))
	assert.True(t, us.byInstance.Load())
	assertIndexMatchesTheWalk(t, us, now, 1500)
	page, more, err := us.RunsPage(AIRunQuery{Instance: "inst2", Limit: 5, Offset: 3})
	require.NoError(t, err)
	assert.True(t, more)
	require.Len(t, page, 5)
	var inst2 []string
	for _, r := range recs {
		if r.Instance == "inst2" {
			inst2 = append(inst2, r.ID)
		}
	}
	assert.Equal(t, inst2[3], page[0].ID, "the fourth newest of inst2")
	require.NoError(t, us.Close())

	us = openUsageStore(t, dir, 0, hook)
	defer us.Close()
	assert.Equal(t, 1, hook.count(countedLine), "counted once")
	assertIndexMatchesTheWalk(t, us, now, 1500)
}

// Records a version before v0.41.0 wrote after this one (a downgrade and
// back) are counted at the next open, and the records counted before are
// not counted twice.
func TestUsageRecordsWrittenByAnOlderVersionAreCountedOnce(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	now := time.Now().UTC()
	recs := usageRecords(now, 900, 1)
	hook := &messageHook{}
	us := openUsageStore(t, dir, 0, hook)
	for _, r := range recs[300:] { // the older ones
		require.NoError(t, us.PutRecord(r))
	}
	require.NoError(t, us.Close())
	assert.Equal(t, 1, hook.count(countedLine), "the empty store is marked at its first open")

	writeOldRecords(t, dir, recs[:300], DefaultAIUsageRetention)
	us = openUsageStore(t, dir, 0, hook)
	defer us.Close()
	assert.Equal(t, 2, hook.count(countedLine))
	assertIndexMatchesTheWalk(t, us, now, 900)
	n, err := us.CountRuns(AIRunQuery{Instance: "inst0"})
	require.NoError(t, err)
	assert.Equal(t, 300, n)
}

// A page filtered by an instance reads that instance's keys, and answers
// as the walk of every record does, with and without more filters, while
// records of other instances come in.
func TestRunsPageByInstanceMatchesTheWalk(t *testing.T) {
	us := newTestAIUsageStore(t)
	waitForRunCounts(t, us)
	now := time.Now().UTC()
	var few []string
	for i := 0; i < 3000; i++ {
		inst := "busy"
		if i%300 == 7 {
			inst = "quiet"
		}
		r := aiTestRecord(now.Add(time.Duration(i-3000)*time.Second), inst, fmt.Sprintf("h%d", i%2), "acct", "m", 1, "")
		require.NoError(t, us.PutRecord(r))
		if inst == "quiet" {
			few = append([]string{r.ID}, few...)
		}
	}
	require.Len(t, few, 10)
	walked := func(q AIRunQuery) ([]usage.Record, bool, int) {
		us.byInstance.Store(false)
		defer us.byInstance.Store(true)
		page, more, err := us.RunsPage(q)
		require.NoError(t, err)
		n, err := us.walkCountRuns(q)
		require.NoError(t, err)
		return page, more, n
	}
	require.True(t, us.byInstance.Load())
	for _, q := range []AIRunQuery{
		{Instance: "quiet"}, {Instance: "quiet", Limit: 3, Offset: 4}, {Instance: "quiet", Offset: 10},
		{Instance: "quiet", Host: "h1"}, {Instance: "quiet", Host: "h1", Limit: 2, Offset: 1},
		{Instance: "busy", Limit: 500, Offset: 1000}, {Instance: "busy", Host: "h0", Limit: 7, Offset: 13},
		{Instance: "nobody"},
	} {
		page, more, err := us.RunsPage(q)
		require.NoError(t, err)
		n, err := us.walkCountRuns(q)
		require.NoError(t, err)
		wantPage, wantMore, wantN := walked(q)
		assert.Equal(t, wantPage, page, "%+v", q)
		assert.Equal(t, wantMore, more, "%+v", q)
		assert.Equal(t, wantN, n, "%+v", q)
	}
	page, _, err := us.RunsPage(AIRunQuery{Instance: "quiet"})
	require.NoError(t, err)
	var ids []string
	for _, r := range page {
		ids = append(ids, r.ID)
	}
	assert.Equal(t, few, ids, "the ten, newest first")
}

// The persisted counts expire with their records: a store reopened after
// its first records' minute has ended counts the rest alone.
func TestPersistedCountsExpireWithTheRecords(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us := openUsageStore(t, dir, time.Hour, &messageHook{})
	start := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	clock := &fakeClock{t: start}
	us.now = clock.now
	require.NoError(t, us.PutRecord(aiTestRecord(start, "agent", "h1", "acct", "m", 1, "")))
	clock.add(30 * time.Minute)
	require.NoError(t, us.PutRecord(aiTestRecord(clock.now(), "agent", "h1", "acct", "m", 1, "")))
	require.NoError(t, us.Close())

	us, err := newAIUsageStore(dir, time.Hour, nil, usageIndexMaxBytes)
	require.NoError(t, err)
	defer us.Close()
	us.now = clock.now
	waitForRunCounts(t, us)
	count := func() int {
		n, ok := us.countedRuns(AIRunQuery{Instance: "agent"})
		require.True(t, ok)
		return n
	}
	assert.Equal(t, 2, count())
	clock.mu.Lock()
	clock.t = start.Add(time.Hour + 30*time.Second)
	clock.mu.Unlock()
	assert.Equal(t, 1, count())
}

// The count of an older store charges a sender's new run combination once,
// as the counts in memory hold it, however many expiry hours its records
// fall in: the same records counted from an older store and stored one at a
// time fit the same share.
func TestUsageCountChargesACombinationOnce(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	now := time.Now().UTC()
	const combos, hours = 10, 6
	for h := 0; h < hours; h++ {
		var recs []usage.Record
		for c := 0; c < combos; c++ {
			r := aiTestRecord(now.Add(-time.Duration(h*combos+c+1)*time.Second), fmt.Sprintf("agent%d", c), "h", "acct", "m", 1, "")
			r.Sender = "UAGENTKEY"
			recs = append(recs, r)
		}
		writeOldRecords(t, dir, recs, DefaultAIUsageRetention-time.Duration(h)*time.Hour)
	}
	// A share holds the ten combinations of the runs (about 2.2 kB) and of
	// the hours (about 3.6 kB), not sixty.
	const limit = 8 * 8000
	us, err := newAIUsageStore(dir, 0, nil, limit)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	us.mu.Lock()
	overflowing := us.index.counts.overflowing()
	us.mu.Unlock()

	// The same records stored by this version, one at a time.
	ref, err := newAIUsageStore(t.TempDir()+"/ai_usage.db", 0, nil, limit)
	require.NoError(t, err)
	defer ref.Close()
	waitForRunCounts(t, ref)
	for h := 0; h < hours; h++ {
		for c := 0; c < combos; c++ {
			r := aiTestRecord(now.Add(-time.Duration(h*combos+c+1)*time.Second), fmt.Sprintf("agent%d", c), "h", "acct", "m", 1, "")
			r.Sender = "UAGENTKEY"
			require.NoError(t, ref.PutRecord(r))
		}
	}
	ref.mu.Lock()
	refOverflowing := ref.index.counts.overflowing()
	ref.mu.Unlock()
	require.False(t, refOverflowing, "stored one at a time, the ten combinations fit the share")
	assert.False(t, overflowing, "counted from an older store, the same records go under the overflow")
}

// A downgrade and back where the older version stored only records whose
// ids sort before the newest record this version stored (a record dated up
// to collectAhead ahead, then a short run of the older version, or an
// agent's late records): every record after the version key's version
// without an aux key is counted at the next open.
func TestUsageRecordsOfADowngradeAreCountedWhereverTheySort(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	now := time.Now().UTC()
	hook := &messageHook{}
	us := openUsageStore(t, dir, 0, hook)
	// This version's newest record, dated 30 s ahead (the collector takes
	// up to collectAhead).
	require.NoError(t, us.PutRecord(aiTestRecord(now.Add(30*time.Second), "gateway", "h", "acct", "m", 1, "")))
	for i := 1; i <= 20; i++ {
		require.NoError(t, us.PutRecord(aiTestRecord(now.Add(-time.Duration(i)*time.Minute), "gateway", "h", "acct", "m", 1, "")))
	}
	require.NoError(t, us.Close())

	// The older version stores three records of an agent, dated now.
	var late []usage.Record
	for i := 0; i < 3; i++ {
		late = append(late, aiTestRecord(now.Add(time.Duration(i)*time.Second), "agent", "h2", "acct", "m", 1, ""))
	}
	writeOldRecords(t, dir, late, DefaultAIUsageRetention)

	us = openUsageStore(t, dir, 0, hook)
	defer us.Close()
	keys, err := us.countRecordKeys()
	require.NoError(t, err)
	require.Equal(t, 24, keys)
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, keys, n, "every stored record is counted")
	n, err = us.CountRuns(AIRunQuery{Instance: "agent"})
	require.NoError(t, err)
	assert.Equal(t, 3, n, "the agent's records are counted")
	page, _, err := us.RunsPage(AIRunQuery{Instance: "agent"})
	require.NoError(t, err)
	assert.Len(t, page, 3, "the agent's page lists its records")
}

// Records stored while an older store is counted are counted once, in
// memory and on disk, and the next open agrees with the walk.
func TestUsageWritesDuringTheCountOfAnOlderStore(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	now := time.Now().UTC()
	old := usageRecords(now.Add(-2*time.Hour), 6000, 1)
	writeOldRecords(t, dir, old, DefaultAIUsageRetention)
	hook := &messageHook{}
	us, err := NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	fresh := usageRecords(now, 600, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for _, r := range fresh[:300] {
			assert.NoError(t, us.PutRecord(r))
		}
	}()
	go func() {
		defer wg.Done()
		for _, r := range fresh[300:] {
			us.QueueRecord(r)
		}
	}()
	wg.Wait()
	<-us.fillDone
	assertIndexMatchesTheWalk(t, us, now, 6600)
	require.NoError(t, us.Close())
	us = openUsageStore(t, dir, 0, hook)
	defer us.Close()
	assert.Equal(t, 0, hook.count(countedLine))
	assertIndexMatchesTheWalk(t, us, now, 6600)
}

// RunsPage filtered by an instance reads the instance's keys whatever its
// share of the records: page 1 of an instance whose records are old (a
// batch a week ago, a fifth of the store) costs about what its keys cost,
// not a read of every newer record.
func TestRunsPageOfAnOldInstanceReadsItsKeys(t *testing.T) {
	us := newTestAIUsageStore(t)
	waitForRunCounts(t, us)
	now := time.Now().UTC()
	const oldN, newN = 15000, 60000
	var recs []usage.Record
	for i := 0; i < oldN; i++ {
		recs = append(recs, aiTestRecord(now.Add(-7*24*time.Hour+time.Duration(i)*time.Second), "batch", "h", "acct", "m", 1, ""))
	}
	for i := 0; i < newN; i++ {
		recs = append(recs, aiTestRecord(now.Add(-time.Duration(newN-i)*time.Second), "gateway", "h", "acct", "m", 1, ""))
	}
	us.mu.Lock()
	for _, err := range us.storeRecords(recs) {
		if err != nil {
			us.mu.Unlock()
			t.Fatal(err)
		}
	}
	us.mu.Unlock()
	require.True(t, us.byInstance.Load())

	q := AIRunQuery{Instance: "batch", Limit: 10}
	best := time.Duration(1 << 62)
	for i := 0; i < 3; i++ {
		start := time.Now()
		page, _, err := us.RunsPage(q)
		require.NoError(t, err)
		require.Len(t, page, 10)
		best = min(best, time.Since(start))
	}
	// The same page by the instance's keys.
	byKeys := time.Duration(1 << 62)
	for i := 0; i < 3; i++ {
		start := time.Now()
		got := 0
		require.NoError(t, us.runsByInstance("batch", nil, func([]byte) (bool, error) {
			got++
			return got == 11, nil
		}))
		byKeys = min(byKeys, time.Since(start))
	}
	t.Logf("RunsPage(batch, 10): %v by the walk, %v by the instance's keys", best, byKeys)
	assert.Less(t, best, 4*byKeys+2*time.Millisecond,
		"page 1 of an instance should not cost a walk of every newer record")
}
