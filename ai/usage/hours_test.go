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

	// Counted once: a later start reads the hour totals alone.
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

// TestUsageRecordsOfADowngradeAreCountedWhereverTheySort: a store this
// version has counted, then written by a version before v0.41.0 (records,
// no hour totals), then opened by this version again. The next Start
// counts the records of the downgrade, older and newer than this
// version's, once; the records this version wrote, before Start and
// while it runs, are not counted twice.
func TestUsageRecordsOfADowngradeAreCountedWhereverTheySort(t *testing.T) {
	s := newStore(t)
	now := time.Now().UTC()
	open := func() *Recorder {
		t.Helper()
		r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	one := ai.RunRecord{Turns: 1, Usage: ai.Usage{InputTokens: 1, ThinkingTokens: 2}}

	putOldRecords(t, s, 300, now.Add(-2*time.Hour))
	r := open()
	r.Start()
	for i := 0; i < 20; i++ {
		r.RecordRun(context.Background(), one)
	}
	r.Close()

	// The downgrade: records before, among and after this version's.
	putOldRecords(t, s, 40, now.Add(-5*time.Hour))
	putOldRecords(t, s, 30, now.Add(-time.Hour))
	putOldRecords(t, s, 5, now.Add(time.Minute))

	r = open()
	for i := 0; i < 3; i++ {
		r.RecordRun(context.Background(), one) // before Start
	}
	// Committed before Start as well: the key the writer writes with them
	// is then newer than every record of the downgrade.
	r.Flush()
	r.Start()
	for i := 0; i < 7; i++ {
		r.RecordRun(context.Background(), one)
	}
	const want = 300 + 20 + 40 + 30 + 5 + 3 + 7
	if got := r.Totals(); got.Runs != want || got.Usage.ThinkingTokens != 2*want {
		t.Errorf("totals after the downgrade = %d runs, %d thinking; want %d, %d", got.Runs, got.Usage.ThinkingTokens, want, 2*want)
	}
	r.Close()
	if got := storedHours(t, s); got.Runs != want {
		t.Errorf("stored hour totals = %d runs, want %d", got.Runs, want)
	}

	r = open()
	defer r.Close()
	r.Start()
	if got := r.Totals().Runs; got != want {
		t.Errorf("at the next start runs = %d, want %d: counted once", got, want)
	}
}

// TestUsageRecordsOfADowngradeAreCountedWithoutAStart: a Recorder that
// records and is closed without a Start leaves nothing uncounted for the
// next one: the records of the downgrade are counted, once.
func TestUsageRecordsOfADowngradeAreCountedWithoutAStart(t *testing.T) {
	s := newStore(t)
	now := time.Now().UTC()
	open := func() *Recorder {
		t.Helper()
		r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := open()
	r.Start()
	r.RecordRun(context.Background(), run(1, ""))
	r.Close()

	putOldRecords(t, s, 75, now.Add(-time.Hour))

	r = open()
	r.RecordRun(context.Background(), run(1, ""))
	r.Close() // never started
	const want = 1 + 75 + 1
	if got := storedHours(t, s).Runs; got != want {
		t.Errorf("stored hour totals = %d runs, want %d", got, want)
	}

	for range 2 {
		r = open()
		r.Start()
		if got := r.Totals().Runs; got != want {
			t.Errorf("at the next start runs = %d, want %d: counted once", got, want)
		}
		r.Close()
	}
}

// TestARecorderMadeBesideAnotherCountsNothingTwice: a Recorder made on a
// store another one writes to takes none of its records for those of an
// earlier version, whenever they are committed.
func TestARecorderMadeBesideAnotherCountsNothingTwice(t *testing.T) {
	s := newStore(t)
	open := func(name string) *Recorder {
		t.Helper()
		r, err := NewRecorder(RecorderOptions{Instance: name, Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	busy := open("busy")
	busy.Start()
	stop, done := make(chan struct{}), make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				done <- n
				return
			default:
				busy.RecordRun(context.Background(), run(1, ""))
				busy.Flush() // a commit each
				n++
			}
		}
	}()
	for range 300 {
		open("beside").Close()
	}
	close(stop)
	want := <-done
	busy.Close()
	if got := storedHours(t, s).Runs; got != int64(want) {
		t.Errorf("stored hour totals = %d runs, want %d", got, want)
	}
}

// TestRecorderWritesCountInTheStoresKeys: the writer commits through the
// store, so the store's key estimate counts the records and hour totals
// while Badger holds them in memory tables (0080).
func TestRecorderWritesCountInTheStoresKeys(t *testing.T) {
	s := newStore(t)
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	r.Start()
	for i := 0; i < 50; i++ {
		r.RecordRun(context.Background(), run(1, ""))
	}
	r.Close()
	m := s.CollectMetrics()
	if m.NumTables != 0 {
		t.Skipf("Badger wrote %d tables; the test needs every key in memory tables", m.NumTables)
	}
	// 50 records, one hour's totals (two when the hour turned), the key.
	if m.NumKeys < 52 {
		t.Errorf("num_keys = %d with every key in memory tables, want at least 52", m.NumKeys)
	}
}

// TestRecorderHourTotalsExpireWithTheirRecords: an hour's totals expire
// Retention after the hour ends.
func TestRecorderHourTotalsExpireWithTheirRecords(t *testing.T) {
	s := newStore(t)
	// The current hour: a fixed date expires its key once the date is two
	// days past, and Badger then answers that the key is not found.
	at := time.Now().UTC().Truncate(time.Hour).Add(30 * time.Minute)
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
		if want := uint64(at.Truncate(time.Hour).Add(time.Hour + 48*time.Hour).Unix()); item.ExpiresAt() != want {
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
// the outcome after it, and Flush waits for the write. After Close it is
// written at once.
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
	// Flush waits for the write, and done is called just after it.
	heard := func() []error { mu.Lock(); defer mu.Unlock(); return append([]error(nil), outcomes...) }
	for deadline := time.Now().Add(5 * time.Second); len(heard()) == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if got := heard(); len(got) != 1 || got[0] != nil {
		t.Errorf("done heard %v, want one nil", got)
	}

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
