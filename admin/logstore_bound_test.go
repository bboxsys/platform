package admin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/dgraph-io/badger/v4"
	"github.com/stretchr/testify/require"
)

func openLogStore(t *testing.T, dir string, o LogStoreOptions) *LogStore {
	t.Helper()
	ls, err := NewLogStoreWithOptions(dir, o, logger.NewLogger("test", "log_store"))
	require.NoError(t, err)
	return ls
}

// putEntries writes n entries one millisecond apart from start, each with
// a field of pad bytes, and returns their ids oldest first.
func putEntries(t *testing.T, ls *LogStore, start time.Time, from, n, pad int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := from; i < from+n; i++ {
		ts := start.Add(time.Duration(i) * time.Millisecond)
		e := &logentry.LogEntry{
			ID:        testLogID(ts, uint64(i)),
			Timestamp: ts.UnixMilli(),
			Service:   "svc",
			Level:     "info",
			Message:   fmt.Sprintf("entry %d", i),
		}
		if pad > 0 {
			e.Fields = map[string]interface{}{"pad": strings.Repeat("p", pad)}
		}
		require.NoError(t, ls.PutLogEntry(e))
		ids = append(ids, e.ID)
	}
	return ids
}

// recount is the store's entries and bytes counted the way open counts
// them, apart from the counters.
func recount(t *testing.T, ls *LogStore) (n, b int64) {
	t.Helper()
	require.NoError(t, ls.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		it := txn.NewIterator(opts)
		defer it.Close()
		p := []byte(logKeyPrefix)
		for it.Seek(p); it.ValidForPrefix(p); it.Next() {
			n++
			b += it.Item().EstimatedSize()
		}
		return nil
	}))
	return n, b
}

func TestLogStorePrunesToNinetyPercentOfTheBytes(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	start := time.Now().Add(-time.Hour)
	ids := putEntries(t, ls, start, 0, 600, 1000) // about 600 KiB
	ls.maxBytes.Store(256 << 10)

	n, b := ls.Size()
	rn, rb := recount(t, ls)
	require.Equal(t, rn, n)
	require.Equal(t, rb, b, "the counters follow the writes")
	require.Greater(t, b, int64(256<<10))

	require.NoError(t, ls.Prune())
	n, b = ls.Size()
	rn, rb = recount(t, ls)
	require.Equal(t, rn, n)
	require.Equal(t, rb, b)
	require.LessOrEqual(t, b, int64(256<<10)/10*9)
	require.Greater(t, b, int64(256<<10)/10*9-2000, "no more than needed goes")

	// The oldest went: what is left is the newest, in order.
	all, total, err := ls.GetLogEntries(&LogQuery{SortDir: "asc"})
	require.NoError(t, err)
	require.Equal(t, int(n), total)
	require.Equal(t, ids[len(ids)-int(n):][0], all[0].ID)
	require.Equal(t, ids[len(ids)-1], all[len(all)-1].ID)
}

func TestLogStorePrunesToNinetyPercentOfTheEntries(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	require.Equal(t, DefaultLogMaxBytes, ls.MaxBytes())
	require.Equal(t, DefaultLogMaxEntries, ls.MaxEntries())
	putEntries(t, ls, time.Now().Add(-time.Hour), 0, 500, 0)
	ls.SetMaxEntries(200)
	n, _ := ls.Size()
	require.Equal(t, int64(180), n)
	count, err := ls.GetLogEntriesCount(&LogQuery{})
	require.NoError(t, err)
	require.Equal(t, 180, count)

	ls.SetMaxEntries(100)
	n, _ = ls.Size()
	require.Equal(t, int64(90), n)
}

func TestLogStoreWritesPruneOnTheirOwn(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{MaxEntries: 100000, MaxBytes: 8 << 20})
	putEntries(t, ls, time.Now().Add(-time.Hour), 0, 2000, 16<<10) // about 32 MiB
	require.NoError(t, ls.Close(), "close waits for a running prune")

	ls = openLogStore(t, ls.Location, LogStoreOptions{MaxEntries: 100000, MaxBytes: 8 << 20})
	_, b := ls.Size()
	require.LessOrEqual(t, b, int64(8<<20), "pruned while written, by the count of open")

	// Over the bound in entries, the same.
	ls.SetMaxEntries(300)
	putEntries(t, ls, time.Now().Add(-time.Minute), 0, 700, 0)
	require.NoError(t, ls.Close())
	ls = openLogStore(t, ls.Location, LogStoreOptions{MaxEntries: 300, MaxBytes: 8 << 20})
	defer ls.Close()
	n, _ := ls.Size()
	require.LessOrEqual(t, n, int64(300))
}

func TestLogStoreOpenCountsAndRemovesStrayKeys(t *testing.T) {
	dir := t.TempDir()
	ls := openLogStore(t, dir, LogStoreOptions{})
	now := time.Now()
	putEntries(t, ls, now.Add(-time.Minute), 0, 10, 100)
	ahead := testLogID(now.Add(time.Hour), 1)
	for _, id := range []string{"zzzz-pinned", "20260101120000.000", strings.ToLower(testLogID(now, 2)), ahead} {
		require.NoError(t, ls.PutLogEntry(&logentry.LogEntry{ID: id, Message: "stray"}))
	}
	// The same id again replaces the entry and is counted once.
	same := testLogID(now.Add(-2*time.Minute), 3)
	require.NoError(t, ls.PutLogEntry(&logentry.LogEntry{ID: same, Message: "first"}))
	require.NoError(t, ls.PutLogEntry(&logentry.LogEntry{ID: same, Message: "second, longer"}))
	n, b := ls.Size()
	rn, rb := recount(t, ls)
	require.Equal(t, int64(15), n)
	require.Equal(t, rn, n)
	require.Equal(t, rb, b)
	require.NoError(t, ls.Close())

	ls = openLogStore(t, dir, LogStoreOptions{})
	defer ls.Close()
	n, b = ls.Size()
	rn, rb = recount(t, ls)
	require.Equal(t, int64(11), n, "the four stray keys are gone")
	require.Equal(t, rn, n)
	require.Equal(t, rb, b)
	got, _, err := ls.GetLogEntries(&LogQuery{Search: "stray"})
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestGetLogEntriesPages(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	ids := putEntries(t, ls, time.Now().Add(-time.Hour), 0, 50, 0)

	page := func(q LogQuery) []string {
		e, _, err := ls.GetLogEntries(&q)
		require.NoError(t, err)
		out := make([]string, len(e))
		for i := range e {
			out[i] = e[i].ID
		}
		return out
	}
	rev := func(s []string) []string {
		out := make([]string, len(s))
		for i := range s {
			out[len(s)-1-i] = s[i]
		}
		return out
	}
	require.Equal(t, rev(ids)[:10], page(LogQuery{Limit: 10}))
	require.Equal(t, rev(ids)[10:20], page(LogQuery{Limit: 10, Offset: 10}))
	require.Equal(t, rev(ids)[45:], page(LogQuery{Limit: 10, Offset: 45}))
	require.Empty(t, page(LogQuery{Limit: 10, Offset: 50}))
	require.Equal(t, ids[:10], page(LogQuery{Limit: 10, SortDir: "asc"}))
	require.Equal(t, ids[40:], page(LogQuery{Limit: 20, Offset: 40, SortDir: "asc"}))
	require.Equal(t, rev(ids), page(LogQuery{}))

	// A filter pages over the matches: entries 1 and 10 to 19 say "entry 1".
	require.Equal(t, []string{ids[18], ids[17], ids[16]}, page(LogQuery{Search: "ENTRY 1", Limit: 3, Offset: 1}))
	_, total, err := ls.GetLogEntries(&LogQuery{Search: "entry 1"})
	require.NoError(t, err)
	require.Equal(t, 11, total)
	_, total, err = ls.GetLogEntries(&LogQuery{Search: "entry 1", Limit: 3, Offset: 2})
	require.NoError(t, err)
	require.Equal(t, 5, total, "a walk that stops at the page counts what it saw")
}

func TestLogSearchReadsTheMessageAsWritten(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	now := time.Now()
	msgs := []string{`say "hi" <b>&</b>`, "Tab\there", "café open", "plain words"}
	for i, m := range msgs {
		require.NoError(t, ls.PutLogEntry(&logentry.LogEntry{
			ID: testLogID(now, uint64(i)), Timestamp: now.UnixMilli(), Message: m,
			Fields: map[string]interface{}{"note": "words in a field"},
		}))
	}
	count := func(search string) int {
		n, err := ls.GetLogEntriesCount(&LogQuery{Search: search})
		require.NoError(t, err)
		return n
	}
	require.Equal(t, 1, count(`"hi" <b>&`))
	require.Equal(t, 1, count("SAY"))
	require.Equal(t, 1, count("tab\th"))
	require.Equal(t, 1, count("CAFÉ"))
	require.Equal(t, 1, count("words"), "a field is not the message")
	require.Equal(t, 0, count("note"))
}

// TestLogReadsStopAtThePage holds a page's cost to the page: a read of 10
// entries of a store of 5,000 allocates about what 10 entries take.
func TestLogReadsStopAtThePage(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	putEntries(t, ls, time.Now().Add(-time.Hour), 0, 5000, 200)
	allocs := testing.AllocsPerRun(5, func() {
		e, _, err := ls.GetLogEntries(&LogQuery{Limit: 10})
		require.NoError(t, err)
		require.Len(t, e, 10)
	})
	require.Less(t, allocs, 2000.0, "a page does not decode the store")
}

// TestLogStoreEntriesCountInTheStoresKeys: PutLogEntry writes through the
// store, so the store's key estimate counts the entries while Badger holds
// them in memory tables (0080), and a rewrite of an entry keeps the bytes
// as open counts them.
func TestLogStoreEntriesCountInTheStoresKeys(t *testing.T) {
	ls := openLogStore(t, t.TempDir(), LogStoreOptions{})
	defer ls.Close()
	start := time.Now().Add(-time.Minute)
	ids := putEntries(t, ls, start, 0, 111, 0)
	m := ls.Store.CollectMetrics()
	if m.NumTables != 0 {
		t.Skipf("Badger wrote %d tables; the test needs every key in memory tables", m.NumTables)
	}
	require.GreaterOrEqual(t, m.NumKeys, int64(111), "num_keys with every entry in memory tables")

	require.NoError(t, ls.PutLogEntry(&logentry.LogEntry{ID: ids[0], Timestamp: start.UnixMilli(), Service: "svc", Level: "info", Message: "rewritten, longer than before"}))
	n, b := recount(t, ls)
	entries, bytes := ls.Size()
	require.Equal(t, n, entries)
	require.Equal(t, b, bytes)
}
