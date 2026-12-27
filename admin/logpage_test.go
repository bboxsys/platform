package admin

import (
	"fmt"
	"testing"
	"time"

	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pageStore(t *testing.T, n int, at time.Time) (*LogStore, []string) {
	t.Helper()
	ls, err := NewLogStore(t.TempDir(), 100000, logger.NewLogger("test", "logs"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = ls.Close() })
	ids := make([]string, n)
	for i := range n {
		e := logentry.NewLogEntry("svc", []string{"info", "warn", "error"}[i%3], fmt.Sprintf("m%d", i), "c")
		when := at.Add(time.Duration(i) * time.Second)
		e.ID, e.Timestamp = ulid.MustNew(ulid.Timestamp(when), ulid.DefaultEntropy()).String(), when.UnixMilli()
		ids[i] = e.ID
		require.NoError(t, ls.PutLogEntry(e))
	}
	return ls, ids
}

// TestLogEntriesAfterSeesEveryEntryOnce follows the cursor over small
// pages, whichever bound ends a page, and then waits at the end.
func TestLogEntriesAfterSeesEveryEntryOnce(t *testing.T) {
	ls, ids := pageStore(t, 30, time.Now().Add(-time.Hour))
	for name, q := range map[string]LogPageQuery{
		"limit": {Level: "warn", Limit: 3},
		"scan":  {Level: "warn", Scan: 4},
		"bytes": {Level: "warn", MaxBytes: 400},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			cursor, calls := "", 0
			for {
				q.After = cursor
				p, err := ls.LogEntriesAfter(q)
				require.NoError(t, err)
				for _, e := range p.Entries {
					assert.NotEqual(t, "info", e.Level)
					got = append(got, e.ID)
				}
				cursor = p.Cursor
				assert.False(t, p.Gap)
				if calls++; !p.More {
					break
				}
				require.Less(t, calls, 40, "the cursor does not get on")
			}
			var want []string
			for i, id := range ids {
				if i%3 != 0 {
					want = append(want, id)
				}
			}
			assert.Equal(t, want, got)
			assert.Greater(t, calls, 1)
			assert.Equal(t, ids[29], cursor)
			p, err := ls.LogEntriesAfter(LogPageQuery{After: cursor})
			require.NoError(t, err)
			assert.Empty(t, p.Entries)
			assert.Equal(t, cursor, p.Cursor)
		})
	}
}

func TestLogEntriesAfterSinceAndGap(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	ls, ids := pageStore(t, 10, at)
	p, err := ls.LogEntriesAfter(LogPageQuery{Since: at.Add(7 * time.Second)})
	require.NoError(t, err)
	assert.Len(t, p.Entries, 3)

	require.NoError(t, ls.Store.DeleteKeys([][]byte{[]byte(logKeyPrefix + ids[0]), []byte(logKeyPrefix + ids[1]), []byte(logKeyPrefix + ids[2])}))
	p, err = ls.LogEntriesAfter(LogPageQuery{After: ids[1]})
	require.NoError(t, err)
	assert.True(t, p.Gap, "entries after the cursor were pruned")
	assert.Equal(t, ids[3], p.Entries[0].ID)
	p, err = ls.LogEntriesAfter(LogPageQuery{After: ids[4]})
	require.NoError(t, err)
	assert.False(t, p.Gap)

	_, err = ls.LogEntriesAfter(LogPageQuery{After: "../x"})
	assert.Error(t, err)
}
