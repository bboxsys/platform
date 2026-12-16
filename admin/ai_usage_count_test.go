package admin

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func waitForRunCounts(t *testing.T, us *AIUsageStore) {
	t.Helper()
	require.Eventually(t, func() bool {
		us.mu.Lock()
		defer us.mu.Unlock()
		return us.index.ready
	}, 10*time.Second, 5*time.Millisecond)
}

// TestRunCountsMatchTheWalk: the runs route's total comes from the
// counts the store keeps, filled at the open while records keep coming,
// and they agree with a walk of the records for every filter.
func TestRunCountsMatchTheWalk(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us, err := NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	now := time.Now().UTC()
	put := func(us *AIUsageStore, i int) {
		r := aiTestRecord(now.Add(time.Duration(i-20000)*time.Millisecond), fmt.Sprintf("inst%d", i%3), fmt.Sprintf("h%d", i%2),
			fmt.Sprintf("acct%d", i%5), fmt.Sprintf("m%d", i%4), 1, "")
		require.NoError(t, us.PutRecord(r))
	}
	for i := 0; i < 3000; i++ {
		put(us, i)
	}
	require.NoError(t, us.Close())

	us, err = NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	defer us.Close()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // records stored while the counts fill
		defer wg.Done()
		for i := 3000; i < 3300; i++ {
			put(us, i)
		}
	}()
	waitForRunCounts(t, us)
	wg.Wait()

	for _, q := range []AIRunQuery{
		{}, {Instance: "inst1"}, {Host: "h0"}, {AccountID: "acct3"}, {Model: "m2"},
		{Instance: "inst2", Host: "h1", AccountID: "acct4", Model: "m1"}, {Instance: "nobody"},
	} {
		walked, err := us.walkCountRuns(q)
		require.NoError(t, err)
		counted, ok := us.countedRuns(q)
		require.True(t, ok)
		assert.Equal(t, walked, counted, "%+v", q)
	}
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 3300, n)
}

// TestRunCountsExpireWithTheRecords: a count leaves once the minute
// its records expire in has ended.
func TestRunCountsExpireWithTheRecords(t *testing.T) {
	us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", time.Hour, nil)
	require.NoError(t, err)
	defer us.Close()
	waitForRunCounts(t, us)
	start := time.Date(2026, 12, 8, 10, 0, 30, 0, time.UTC)
	clock := &fakeClock{t: start}
	us.now = clock.now
	require.NoError(t, us.PutRecord(aiTestRecord(start, "agent", "h1", "acct", "m", 1, "")))
	clock.add(30 * time.Minute)
	require.NoError(t, us.PutRecord(aiTestRecord(clock.now(), "agent", "h1", "acct", "m", 1, "")))
	count := func() int {
		n, ok := us.countedRuns(AIRunQuery{Instance: "agent"})
		require.True(t, ok)
		return n
	}
	assert.Equal(t, 2, count())
	clock.t = start.Add(time.Hour) // the first record's minute has not ended
	assert.Equal(t, 2, count())
	clock.t = start.Add(time.Hour + 30*time.Second) // 11:01:00
	assert.Equal(t, 1, count())
	clock.t = start.Add(2 * time.Hour)
	assert.Equal(t, 0, count())
}

// TestAStoppedFillLeavesTheWalk: a fill stopped before its end (the store
// closing) leaves the indexes unready, and the reads walk.
func TestAStoppedFillLeavesTheWalk(t *testing.T) {
	us := newTestAIUsageStore(t)
	<-us.fillDone
	us.mu.Lock()
	us.index = newUsageIndex()
	us.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, us.PutRecord(aiTestRecord(time.Now(), "agent", "h1", "acct", "m", 1, "")))
	us.fillIndex(ctx)
	_, ok := us.countedRuns(AIRunQuery{})
	assert.False(t, ok)
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	got, err := us.Summary(time.Time{}, "instance")
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.EqualValues(t, 1, got[0].Totals.Runs)
}

// walkedSummary is Summary with the index set aside: a walk of every
// record from since on.
func walkedSummary(t *testing.T, us *AIUsageStore, since time.Time, group string) []AIUsageGroup {
	t.Helper()
	us.mu.Lock()
	us.index.ready = false
	us.mu.Unlock()
	defer func() {
		us.mu.Lock()
		us.index.ready = true
		us.mu.Unlock()
	}()
	got, err := us.Summary(since, group)
	require.NoError(t, err)
	return got
}

// TestSummaryFromTheIndexMatchesTheWalk: the summary's whole hours
// come from the index, filled at the open while records keep coming, the
// rest from a walk; for every grouping and every since, the answer is the
// walk's.
func TestSummaryFromTheIndexMatchesTheWalk(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us, err := NewAIUsageStore(dir, 3*time.Hour, nil)
	require.NoError(t, err)
	now := time.Date(2026, 12, 8, 12, 17, 0, 0, time.UTC)
	us.now = func() time.Time { return now }
	put := func(us *AIUsageStore, i int) {
		r := aiTestRecord(now.Add(-time.Duration(i)*1300*time.Millisecond), fmt.Sprintf("inst%d", i%3), "h1",
			fmt.Sprintf("acct%d", i%5), fmt.Sprintf("m%d", i%4), int64(i), "")
		r.Alias, r.Operation, r.Provider, r.UserID = fmt.Sprintf("a%d", i%2), "messages", fmt.Sprintf("p%d", i%3), "id"
		if i%7 == 0 { // arrived over NATS, under an instance of its own
			r.Instance, r.Sender, r.SourceAccount = "remote", testCaptureKey, "SRC"
		}
		r.Usage.ThinkingTokens = 3
		require.NoError(t, us.PutRecord(r))
	}
	for i := 0; i < 8000; i++ { // about 2.9 hours
		put(us, i)
	}
	require.NoError(t, us.Close())

	us, err = NewAIUsageStore(dir, 3*time.Hour, nil)
	require.NoError(t, err)
	defer us.Close()
	us.now = func() time.Time { return now }
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 8000; i < 8300; i++ {
			put(us, i)
		}
	}()
	waitForRunCounts(t, us)
	wg.Wait()

	for _, since := range []time.Time{{}, now.Add(-4 * time.Hour), now.Add(-150 * time.Minute), now.Add(-2 * time.Hour), now.Add(-37 * time.Minute), now} {
		for _, group := range []string{"day", "instance", "alias,operation,provider,sender", "day,instance,provider", "instance,identity,account,alias,operation,model,provider,sender"} {
			got, err := us.Summary(since, group)
			require.NoError(t, err)
			want := walkedSummary(t, us, since, group)
			assert.Equal(t, want, got, "since %v, group %s", since, group)
		}
	}
}

// TestSummaryBetweenMatchesTheWalk: with an end, the whole hours between
// since and until come from the index and both partial hours from walks;
// for every window, the answer is the walk's, and it holds the records of
// the window alone.
func TestSummaryBetweenMatchesTheWalk(t *testing.T) {
	us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", 3*time.Hour, nil)
	require.NoError(t, err)
	defer us.Close()
	now := time.Date(2026, 12, 8, 12, 17, 0, 0, time.UTC)
	us.now = func() time.Time { return now }
	const n = 6000
	at := func(i int) time.Time { return now.Add(-time.Duration(i) * 1700 * time.Millisecond) } // about 2.8 hours
	for i := 0; i < n; i++ {
		r := aiTestRecord(at(i), fmt.Sprintf("inst%d", i%3), "h1", "acct", fmt.Sprintf("m%d", i%4), 1, "")
		require.NoError(t, us.PutRecord(r))
	}
	waitForRunCounts(t, us)

	walked := func(since, until time.Time, group string) []AIUsageGroup {
		us.mu.Lock()
		us.index.ready = false
		us.mu.Unlock()
		defer func() {
			us.mu.Lock()
			us.index.ready = true
			us.mu.Unlock()
		}()
		got, err := us.SummaryBetween(since, until, group)
		require.NoError(t, err)
		return got
	}
	runs := func(gs []AIUsageGroup) (total int64) {
		for _, g := range gs {
			total += g.Totals.Runs
		}
		return total
	}
	windows := [][2]time.Time{
		{now.Add(-150 * time.Minute), now.Add(-37 * time.Minute)},                                      // partial hours at both ends, whole ones between
		{now.Add(-2 * time.Hour), now.Add(-1 * time.Hour)},                                             // on the hour (12:17 is not: both partial)
		{time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}, // whole hours only
		{now.Add(-50 * time.Minute), now.Add(-40 * time.Minute)},                                       // inside one hour
		{now.Add(-4 * time.Hour), now.Add(-2 * time.Hour)},                                             // before the oldest record
		{now.Add(-10 * time.Minute), now.Add(time.Hour)},                                               // past now
	}
	for _, w := range windows {
		for _, group := range []string{"day", "instance", "instance,model"} {
			got, err := us.SummaryBetween(w[0], w[1], group)
			require.NoError(t, err)
			assert.Equal(t, walked(w[0], w[1], group), got, "%v to %v, %s", w[0], w[1], group)
		}
		var want int64
		for i := 0; i < n; i++ {
			if a := at(i); !a.Before(w[0]) && a.Before(w[1]) && !a.Before(now.Add(-3*time.Hour)) {
				want++
			}
		}
		got, err := us.SummaryBetween(w[0], w[1], "instance")
		require.NoError(t, err)
		assert.Equal(t, want, runs(got), "the window's records alone, %v to %v", w[0], w[1])
	}
	// No end is Summary.
	all, err := us.Summary(now.Add(-150*time.Minute), "instance")
	require.NoError(t, err)
	open, err := us.SummaryBetween(now.Add(-150*time.Minute), time.Time{}, "instance")
	require.NoError(t, err)
	assert.Equal(t, all, open)
}
