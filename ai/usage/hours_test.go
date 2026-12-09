package usage

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/oklog/ulid/v2"
)

// storedHours sums the hour totals the store keeps.
func storedHours(t *testing.T, s *store.Store) Totals {
	t.Helper()
	var sum Totals
	err := s.DB.View(func(txn *badger.Txn) error {
		hours, err := readHours(txn)
		for _, h := range hours {
			sum.merge(*h)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

// putOldRecords writes n records as a Recorder before v0.41.0 did: the
// record alone, no hour totals.
func putOldRecords(t *testing.T, s *store.Store, n int, at time.Time) {
	t.Helper()
	err := s.DB.Update(func(txn *badger.Txn) error {
		for i := 0; i < n; i++ {
			rec := Record{ID: ulid.MustNew(ulid.Timestamp(at), rand.Reader).String(), Instance: "svc", Host: "h", At: at,
				RunRecord: ai.RunRecord{Turns: 1, Usage: ai.Usage{InputTokens: 1, ThinkingTokens: 2}}}
			v, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			if err := txn.Set([]byte(RecordPrefix+rec.ID), v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func hasVersion(t *testing.T, s *store.Store) bool {
	t.Helper()
	var ok bool
	err := s.DB.View(func(txn *badger.Txn) error {
		item, err := txn.Get([]byte(TotalsVersionKey))
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return item.Value(func(v []byte) error { ok = string(v) == totalsVersion; return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestRecorderStartReadsTheHourTotals: the writer keeps each hour's
// totals in the store with the records, and Start reads them, not the
// records: with the records removed behind its back, a new Recorder still
// counts them.
func TestRecorderStartReadsTheHourTotals(t *testing.T) {
	s := newStore(t)
	first, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	first.Start()
	for i := 0; i < 40; i++ {
		first.RecordRun(context.Background(), run(2, ""))
	}
	first.RecordRun(context.Background(), run(1, "upstream"))
	first.Close()
	if got := storedHours(t, s); got.Runs != 41 || got.Turns != 81 || got.Errors != 1 || got.Usage.InputTokens != 810 {
		t.Fatalf("stored hour totals = %+v, want 41 runs, 81 turns, 1 error, 810 input tokens", got)
	}
	if !hasVersion(t, s) {
		t.Fatal("the store has no totals version after Start")
	}

	if err := s.DB.DropPrefix([]byte(RecordPrefix)); err != nil {
		t.Fatal(err)
	}
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.Start()
	if got := r.Totals(); got.Runs != 41 || got.Turns != 81 || got.Errors != 1 {
		t.Errorf("totals = %+v, want the 41 runs of the hour totals", got)
	}
}

// TestRecorderCountsAStoreWithoutHourTotalsOnce: a store written before
// v0.41.0 holds records and no hour totals. The first Start counts its
// records into them once, beside the records this version wrote before
// Start and while it ran, and marks the store; a later Start reads the
// hour totals alone.
func TestRecorderCountsAStoreWithoutHourTotalsOnce(t *testing.T) {
	s := newStore(t)
	now := time.Now().UTC()
	putOldRecords(t, s, 2000, now.Add(-3*time.Hour))
	putOldRecords(t, s, 1000, now)

	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	one := ai.RunRecord{Turns: 1, Usage: ai.Usage{InputTokens: 1, ThinkingTokens: 2}}
	for i := 0; i < 10; i++ {
		r.RecordRun(context.Background(), one)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				r.RecordRun(context.Background(), one)
			}
		}
	}()
	r.Start()
	close(stop)
	wg.Wait()

	stored, err := r.Records(context.Background(), time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := int64(len(stored))
	if got := r.Totals(); got.Runs != n || got.Turns != n || got.Usage.ThinkingTokens != 2*n {
		t.Errorf("totals = %+v, want %d runs and turns, twice that in thinking", got, n)
	}
	if got := storedHours(t, s); got.Runs != n || got.Usage.InputTokens != n {
		t.Errorf("stored hour totals = %+v, want %d runs", got, n)
	}
	if !hasVersion(t, s) {
		t.Error("the store has no totals version after the count")
	}
	r.Close()

	// Counted once: a record put behind the Recorder's back is not counted
	// at the next start.
	putOldRecords(t, s, 5, now)
	r2, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	r2.Start()
	if got := r2.Totals().Runs; got != n {
		t.Errorf("after a restart runs = %d, want %d", got, n)
	}
}

// TestRecorderHourTotalsExpireWithTheirRecords: an hour's totals expire
// Retention after the hour ends.
func TestRecorderHourTotalsExpireWithTheirRecords(t *testing.T) {
	s := newStore(t)
	at := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, Retention: 48 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	r.now = func() time.Time { return at }
	r.RecordRun(context.Background(), run(1, ""))
	r.Close()
	err = s.DB.View(func(txn *badger.Txn) error {
		item, err := txn.Get([]byte(hourKey(at.Unix() / 3600)))
		if err != nil {
			return err
		}
		if want := uint64(time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC).Unix()); item.ExpiresAt() != want {
			t.Errorf("the hour's totals expire at %d, want %d", item.ExpiresAt(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestRecorderWriteCommitsTheHostsKeys: a host's write is committed by
// the writer, with the newest values puts gives at the commit, done hears
// the outcome, and Flush waits for it. After Close it is written at once.
func TestRecorderWriteCommitsTheHostsKeys(t *testing.T) {
	s := newStore(t)
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	r.beforeWrite = func() { <-release }
	var mu sync.Mutex
	value := "1"
	var outcomes []error
	puts := func() []Put {
		mu.Lock()
		defer mu.Unlock()
		return []Put{{Key: "host:a", Value: []byte(value)}, {Key: "host:gone", Delete: true}}
	}
	done := func(err error) {
		mu.Lock()
		outcomes = append(outcomes, err)
		mu.Unlock()
	}
	if err := s.PutOne("host:gone", "x"); err != nil {
		t.Fatal(err)
	}
	r.Write(puts, done) // returns while the writer waits
	mu.Lock()
	value = "2"
	mu.Unlock()
	close(release)
	r.Flush()
	read := func(key string) string {
		var v string
		err := s.DB.View(func(txn *badger.Txn) error {
			item, err := txn.Get([]byte(key))
			if errors.Is(err, badger.ErrKeyNotFound) {
				v = "absent"
				return nil
			}
			if err != nil {
				return err
			}
			b, err := item.ValueCopy(nil)
			v = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := read("host:a"); got != "2" {
		t.Errorf("host:a = %q, want the value at the commit, 2", got)
	}
	if got := read("host:gone"); got != "absent" {
		t.Errorf("host:gone = %q, want it deleted", got)
	}
	mu.Lock()
	if len(outcomes) != 1 || outcomes[0] != nil {
		t.Errorf("done heard %v, want one nil", outcomes)
	}
	mu.Unlock()

	r.beforeWrite = nil
	r.Close()
	mu.Lock()
	value = "3"
	mu.Unlock()
	r.Write(puts, done)
	if got := read("host:a"); got != "3" {
		t.Errorf("after Close host:a = %q, want 3", got)
	}
}
