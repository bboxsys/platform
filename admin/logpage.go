package admin

import (
	"encoding/json"
	"time"

	"github.com/bboxsys/platform/logentry"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
)

// LogPageQuery asks for the entries that follow a cursor, oldest first.
type LogPageQuery struct {
	// After is the cursor: the ID LogPage.Cursor answered. Empty starts at
	// Since, or at the oldest entry when Since is zero too.
	After string
	Since time.Time
	// Level is the least level an entry needs ("warn" passes warn, error
	// and fatal); empty is every level.
	Level   string
	Service string
	Search  string
	// Scan is the most entries one call reads (DefaultLogPageScan when
	// zero or less), MaxBytes the most bytes of entries it answers
	// (unbounded when zero or less), Limit the most entries (unbounded
	// when zero or less).
	Scan, MaxBytes, Limit int
}

// DefaultLogPageScan is the entries one LogPage call reads at most.
const DefaultLogPageScan = 20000

// LogPage is what LogEntriesAfter answers.
type LogPage struct {
	Entries []logentry.LogEntry `json:"entries"`
	// Cursor is what the next call passes as After. It moves past entries
	// that did not match too, so a caller always gets on.
	Cursor string `json:"cursor"`
	// More says there were entries left to read.
	More bool `json:"more"`
	// Gap says the cursor's own entry was pruned, so entries after it may
	// have been too: the caller was away longer than the log is kept.
	Gap bool `json:"gap,omitempty"`
}

// LogEntriesAfter reads the log forward from a cursor. The IDs are the
// store's own, in the order it stored them, so a reader that keeps the
// cursor sees every entry once, whatever happened to it in between, for
// as long as the store still has them.
func (ls *LogStore) LogEntriesAfter(q LogPageQuery) (LogPage, error) {
	if q.After != "" {
		if _, ok := canonicalLogID(q.After); !ok {
			return LogPage{}, errLogCursor
		}
	}
	scan := q.Scan
	if scan <= 0 {
		scan = DefaultLogPageScan
	}
	m := newLogMatcher(&LogQuery{Level: q.Level, Service: q.Service, Search: q.Search})
	page := LogPage{Entries: []logentry.LogEntry{}, Cursor: q.After}
	start := logKeyPrefix
	switch {
	case q.After != "":
		start = logKeyPrefix + q.After
	case !q.Since.IsZero() && q.Since.UnixMilli() > 0:
		var u ulid.ULID
		if err := u.SetTime(uint64(q.Since.UnixMilli())); err == nil {
			start = logKeyPrefix + u.String()
		}
	}
	size := 0
	err := ls.Store.DB.View(func(txn *badger.Txn) error {
		opts := badger.DefaultIteratorOptions
		opts.PrefetchValues = false
		opts.Prefix = []byte(logKeyPrefix)
		it := txn.NewIterator(opts)
		defer it.Close()
		if q.After != "" {
			// A prune deletes the oldest first, so the cursor's own entry
			// being gone, with every entry before it, means some after it
			// may be too.
			it.Seek([]byte(logKeyPrefix))
			page.Gap = it.Valid() && string(it.Item().Key()) > start
		}
		it.Seek([]byte(start))
		for read := 0; it.Valid(); it.Next() {
			key := string(it.Item().Key())
			if q.After != "" && key == start {
				continue
			}
			if read >= scan || (q.Limit > 0 && len(page.Entries) >= q.Limit) {
				page.More = true
				return nil
			}
			read++
			full := false
			err := it.Item().Value(func(raw []byte) error {
				var head logEntryHead
				if json.Unmarshal(raw, &head) != nil || !m.match(&head) {
					return nil
				}
				if q.MaxBytes > 0 && len(page.Entries) > 0 && size+len(raw) > q.MaxBytes {
					full = true
					return nil
				}
				var e logentry.LogEntry
				if json.Unmarshal(raw, &e) != nil {
					return nil
				}
				size += len(raw)
				page.Entries = append(page.Entries, e)
				return nil
			})
			if err != nil {
				return err
			}
			if full {
				page.More = true
				return nil
			}
			page.Cursor = key[len(logKeyPrefix):]
		}
		return nil
	})
	return page, err
}
