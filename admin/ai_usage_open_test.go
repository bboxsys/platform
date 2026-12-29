package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allocated is how many bytes fn allocates, in every goroutine.
func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// What the open allocates follows the combinations and hours the indexes
// hold, not the records: the indexes of twenty times the records, over the
// same hours and combinations, are read in the same memory, and the open
// of either store stays far under one memory table of Badger's default.
func TestUsageOpenAllocatesTheSameForMoreRecords(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	open := func(n int) (load, whole uint64) {
		dir := t.TempDir() + "/ai_usage.db"
		us := openUsageStore(t, dir, 0, &messageHook{})
		us.mu.Lock()
		us.now = func() time.Time { return now } // one minute of expiry
		us.mu.Unlock()
		recs := make([]usage.Record, 0, n)
		for i := range n {
			at := now.Add(-time.Duration(i) * 24 * time.Hour / time.Duration(n))
			r := aiTestRecord(at, "gateway", "h", "acct", fmt.Sprintf("m%d", i%8), int64(i), "")
			r.Alias, r.Operation, r.Provider, r.UserID = fmt.Sprintf("a%d", i%8), "messages", "p", fmt.Sprintf("id%d", i%5)
			recs = append(recs, r)
		}
		us.mu.Lock()
		errs := us.storeRecords(recs)
		us.mu.Unlock()
		for _, err := range errs {
			require.NoError(t, err)
		}
		require.NoError(t, us.Close())

		st, err := store.NewStore(&store.Options{Location: dir, Application: "blackbox", Component: "ai_usage_store"})
		require.NoError(t, err)
		txn := st.DB.NewTransaction(false)
		load = allocated(func() {
			_, err := loadIndexes(context.Background(), txn, newRunCounts(), newUsageHours())
			require.NoError(t, err)
		})
		txn.Discard()
		require.NoError(t, st.Close())

		whole = allocated(func() { us = openUsageStore(t, dir, 0, &messageHook{}) })
		count, err := us.CountRuns(AIRunQuery{Instance: "gateway"})
		require.NoError(t, err)
		assert.Equal(t, n, count)
		require.NoError(t, us.Close())
		return load, whole
	}
	few, fewWhole := open(1000)
	many, manyWhole := open(20000)
	t.Logf("reading the indexes allocates %d KiB with 1,000 records, %d KiB with 20,000; the open %d and %d MiB",
		few>>10, many>>10, fewWhole>>20, manyWhole>>20)
	assert.Less(t, many, few+few/2, "reading the indexes takes memory by the record")
	assert.Less(t, manyWhole, uint64(56<<20))
}

// The load of the persisted indexes holds a few buffers beside the indexes
// themselves: what it allocates for each key is little more than the key's
// bytes and its place in the index.
func TestUsageIndexLoadAllocatesLittlePerKey(t *testing.T) {
	const hours, combos = 500, 40
	us := openUsageStore(t, t.TempDir()+"/ai_usage.db", 0, &messageHook{})
	defer us.Close()
	first := hourOf(time.Now()) - hours
	size := 0
	for hr := first; hr < first+hours; hr++ {
		require.NoError(t, us.Store.Update(func(tx *store.Tx) error {
			for i := range combos {
				c := usageCombo{instance: "gateway@host", model: fmt.Sprintf("model-%d", i%8), account: "account", identity: fmt.Sprintf("identity-%d", i%5),
					alias: fmt.Sprintf("alias-%d", i%8), operation: "messages", provider: "provider"}
				at := time.Unix(hr*3600, 0)
				v, err := json.Marshal(persistedHour{Hour: hr, Combo: c.fields(), Totals: usage.Totals{Runs: 1}, First: at, Last: at})
				if err != nil {
					return err
				}
				size += len(v)
				if err := tx.Put(hourKey(hr, c), v); err != nil {
					return err
				}
			}
			return nil
		}))
	}
	counts, sums := newRunCounts(), newUsageHours()
	txn := us.Store.DB.NewTransaction(false)
	defer txn.Discard()
	keys := 0
	bytes := allocated(func() {
		var err error
		keys, err = loadIndexes(context.Background(), txn, counts, sums)
		require.NoError(t, err)
	})
	assert.Equal(t, hours*combos, keys)
	assert.EqualValues(t, hours*combos, sums.aggs)
	perKey := bytes / uint64(keys)
	t.Logf("%d keys of %d bytes: %d bytes allocated a key", keys, size/keys, perKey)
	limit := uint64(1000)
	if raceOn {
		// Under the race detector sync.Pool drops buffers at random, the
		// decoder's among them.
		limit = 2500
	}
	assert.Less(t, perKey, limit)
}

// The records stored while the persisted indexes are read are counted with
// what was read.
func TestUsageRecordsStoredDuringTheFillAreCounted(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	now := time.Now().UTC()
	us := openUsageStore(t, dir, 0, &messageHook{})
	us.mu.Lock()
	us.storeRecords(usageRecords(now, 300, 1))
	us.mu.Unlock()
	require.NoError(t, us.Close())

	us, err := NewAIUsageStore(dir, 0, nil)
	require.NoError(t, err)
	defer us.Close()
	for _, r := range usageRecords(now, 100, 301) {
		require.NoError(t, us.PutRecord(r))
	}
	<-us.fillDone
	assertIndexMatchesTheWalk(t, us, now, 400)
}

// A store whose last process did not close it, and whose memory table is
// larger than those the store opens with now, opens with its records.
func TestUsageStoreOpensWithALargerMemoryTableLeft(t *testing.T) {
	dir := t.TempDir() + "/ai_usage.db"
	st, err := store.NewStore(&store.Options{Location: dir, Application: "blackbox", Component: "ai_usage_store"})
	require.NoError(t, err)
	r := aiTestRecord(time.Now().UTC(), "inst", "h", "acct", "m", 1, "")
	v, err := json.Marshal(r)
	require.NoError(t, err)
	require.NoError(t, st.Update(func(tx *store.Tx) error { return tx.Put(aiUsageRecordPrefix+r.ID, v) }))
	for i := range 60 {
		require.NoError(t, st.PutOneRaw(fmt.Sprintf("filler:%d", i), string(make([]byte, 512<<10))))
	}
	// The directory as a process that ends now leaves it.
	left := t.TempDir() + "/ai_usage.db"
	require.NoError(t, os.Mkdir(left, 0o700))
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, f := range files {
		if f.Name() == "LOCK" {
			continue
		}
		copyFile(t, filepath.Join(dir, f.Name()), filepath.Join(left, f.Name()))
	}
	require.NoError(t, st.Close())

	size, err := usageMemTableSize(left)
	require.NoError(t, err)
	assert.Zero(t, size, "a memory table's log is there: Badger's default size")
	us := openUsageStore(t, left, 0, &messageHook{})
	n, err := us.CountRuns(AIRunQuery{Instance: "inst"})
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	require.NoError(t, us.Close())

	size, err = usageMemTableSize(left)
	require.NoError(t, err)
	assert.EqualValues(t, aiUsageMemTableSize, size, "closed, the store opens with its own size again")
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	require.NoError(t, err)
	defer src.Close()
	dst, err := os.Create(to)
	require.NoError(t, err)
	_, err = io.Copy(dst, src)
	require.NoError(t, err)
	require.NoError(t, dst.Close())
}
