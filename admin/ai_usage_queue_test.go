package admin

import (
	"context"
	"fmt"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Recorder with the store as its Local queues its records (0069); every
// read of the store answers with the records queued before it.
func TestQueuedRecordsAreReadAfterTheyAreStored(t *testing.T) {
	us := newTestAIUsageStore(t)
	rec, err := usage.NewRecorder(usage.RecorderOptions{Instance: gateway.UsageInstance, Host: "hub", Store: newRecorderStore(t), Local: us})
	require.NoError(t, err)
	defer rec.Close()

	const n = 200
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n/4; i++ {
				rec.RecordRun(context.Background(), ai.RunRecord{AccountID: "acct", UserID: "caller", Model: "m", Turns: 1})
			}
		}()
	}
	wg.Wait()

	_, total, err := us.Runs(AIRunQuery{Instance: gateway.UsageInstance})
	require.NoError(t, err)
	assert.Equal(t, n, total)
	ins, err := us.Instances()
	require.NoError(t, err)
	require.Len(t, ins, 1)
	assert.Equal(t, int64(n), ins[0].Totals.Runs)
	groups, err := us.Summary(time.Now().Add(-time.Hour), AIUsageGroupIdentity)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, int64(n), groups[0].Totals.Runs)

	us.qmu.Lock()
	pending := us.pending
	us.qmu.Unlock()
	assert.Zero(t, pending)
}

// Close stores what is queued.
func TestCloseStoresTheQueue(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	us, err := NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	now := time.Now().UTC()
	for i := 0; i < 50; i++ {
		us.QueueRecord(aiTestRecord(now.Add(time.Duration(i)*time.Millisecond), "gateway", "hub", "acct", "m", 1, ""))
	}
	require.NoError(t, us.Close())

	us, err = NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	defer us.Close()
	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 50, n)
}

// A batch is stored in one transaction, and each record keeps its own
// outcome: one refused for its sender fails alone, one stored twice is
// stored once.
func TestStoreRecordsKeepsEachOutcome(t *testing.T) {
	us := newTestAIUsageStore(t)
	now := time.Now().UTC()
	first := aiTestRecord(now, "agent", "h1", "acct", "m", 1, "")
	first.Sender = "UONE"
	other := aiTestRecord(now.Add(time.Millisecond), "agent", "h1", "acct", "m", 1, "")
	other.Sender = "UTWO"
	again := first
	last := aiTestRecord(now.Add(2*time.Millisecond), "agent", "h1", "acct", "m", 1, "")
	last.Sender = "UONE"

	us.mu.Lock()
	errs := us.storeRecords([]usage.Record{first, other, again, last})
	us.mu.Unlock()
	require.Len(t, errs, 4)
	assert.NoError(t, errs[0])
	assert.ErrorIs(t, errs[1], errAIRecordSender)
	assert.NoError(t, errs[2])
	assert.NoError(t, errs[3])

	n, err := us.CountRuns(AIRunQuery{})
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	ins, err := us.Instances()
	require.NoError(t, err)
	require.Len(t, ins, 1)
	assert.Equal(t, int64(2), ins[0].Totals.Runs)
}

// Disk-bound: run with AI_USAGE_SYNC_TIMING=1 on a host whose disk
// honours fsync. With the admin's store as its Local, RecordRun, on the
// gateway's request path, does not wait for a synced commit of
// ai_usage.db, nor for the collector's writes (0069 with 0059).
func TestRecordRunDoesNotWaitForTheUsageStore(t *testing.T) {
	if os.Getenv("AI_USAGE_SYNC_TIMING") == "" {
		t.Skip("AI_USAGE_SYNC_TIMING not set")
	}
	for _, flood := range []int{0, 200, 500} {
		t.Run(fmt.Sprintf("collector at %d a second", flood), func(t *testing.T) {
			us, err := NewAIUsageStore(t.TempDir()+"/ai_usage.db", 0, nil)
			require.NoError(t, err)
			defer us.Close()
			waitForRunCounts(t, us)
			gw, err := store.NewStore(&store.Options{Location: t.TempDir(), Application: "test", Component: "gateway"})
			require.NoError(t, err)
			defer gw.Close()
			rec, err := usage.NewRecorder(usage.RecorderOptions{Instance: gateway.UsageInstance, Host: "hub", Store: gw, Local: us})
			require.NoError(t, err)
			defer rec.Close()

			stop := make(chan struct{})
			var wg sync.WaitGroup
			if flood > 0 {
				wg.Add(1)
				go func() { // what the usage collector stores, at a rate one account may send
					defer wg.Done()
					tick := time.NewTicker(time.Second / time.Duration(flood))
					defer tick.Stop()
					for {
						select {
						case <-stop:
							return
						case <-tick.C:
						}
						r := aiTestRecord(time.Now().UTC(), "agent", "h1", "acct", "m", 1, "")
						r.SourceAccount, r.Sender = "acct", "UFLOOD"
						_ = us.PutRecord(r)
					}
				}()
			}

			const n = 1000
			waits := make([]time.Duration, 0, n)
			for i := 0; i < n; i++ {
				t0 := time.Now()
				rec.RecordRun(context.Background(), ai.RunRecord{AccountID: "acct", UserID: "caller", Model: "m", Turns: 1})
				waits = append(waits, time.Since(t0))
				time.Sleep(5 * time.Millisecond)
			}
			close(stop)
			wg.Wait()
			sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
			t.Logf("RecordRun with the admin's store as Local: median %v, p99 %v, max %v", waits[n/2], waits[n*99/100], waits[n-1])
			assert.Less(t, waits[n-1], 5*time.Millisecond, "0069: no RecordRun waits over 5 ms")
			total, err := us.CountRuns(AIRunQuery{Instance: gateway.UsageInstance})
			require.NoError(t, err)
			assert.Equal(t, n, total)
		})
	}
}
