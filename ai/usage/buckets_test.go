package usage

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
)

// testClock is a clock a test moves.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// TestRecorderTotalsDropTheHoursPastRetention (0069): the totals are kept
// per hour, and an hour whose records are all older than the retention
// leaves them, without a read of the store.
func TestRecorderTotalsDropTheHoursPastRetention(t *testing.T) {
	clock := &testClock{t: time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)}
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: newStore(t), Local: &fakeLocal{}, Retention: 2 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.now = clock.now
	r.RecordRun(context.Background(), run(1, ""))
	clock.add(time.Hour) // 11:30
	r.RecordRun(context.Background(), run(2, ""))
	if got := r.Totals(); got.Runs != 2 || got.Turns != 3 {
		t.Fatalf("totals = %+v, want 2 runs, 3 turns", got)
	}
	clock.add(time.Hour) // 12:30: the 10:00 hour still holds a record younger than 2 h
	if got := r.Totals().Runs; got != 2 {
		t.Errorf("at 12:30 runs = %d, want 2", got)
	}
	clock.add(31 * time.Minute) // 13:01: every record of the 10:00 hour is past 2 h
	if got := r.Totals(); got.Runs != 1 || got.Turns != 2 {
		t.Errorf("at 13:01 totals = %+v, want the 11:30 run alone", got)
	}
	clock.add(time.Hour)
	if got := r.Totals().Runs; got != 0 {
		t.Errorf("at 14:01 runs = %d, want 0", got)
	}
}

// TestRecorderHeartbeatReadsNoRecord (0069): once started, the totals come
// from the buckets alone; a heartbeat does not read the store again.
func TestRecorderHeartbeatReadsNoRecord(t *testing.T) {
	s := newStore(t)
	local := &fakeLocal{}
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: local, HeartbeatInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.Start()
	r.RecordRun(context.Background(), run(1, ""))
	// Once it is stored (Records waits for the writer), the record is
	// removed behind the Recorder's back and stays counted: the heartbeat
	// did not recount it.
	if _, err := r.Records(context.Background(), time.Time{}, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.DropPrefix([]byte(RecordPrefix)); err != nil {
		t.Fatal(err)
	}
	_, before := local.counts()
	waitFor(t, "two more heartbeats", func() bool { _, n := local.counts(); return n >= before+2 })
	local.mu.Lock()
	last := local.heartbeats[len(local.heartbeats)-1]
	local.mu.Unlock()
	if last.Totals.Runs != 1 {
		t.Errorf("heartbeat totals = %+v, want the one run", last.Totals)
	}
}

// TestRecorderStartCountsEveryRecordOnce (0069): Start's scan runs while
// runs are recorded, and every record the store holds is counted once,
// the ones recorded before Start and during its scan included.
func TestRecorderStartCountsEveryRecordOnce(t *testing.T) {
	s := newStore(t)
	first, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3000; i++ {
		first.RecordRun(context.Background(), ai.RunRecord{Turns: 1, Usage: ai.Usage{InputTokens: 1, ThinkingTokens: 2}})
	}
	first.Close()

	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for i := 0; i < 10; i++ {
		r.RecordRun(context.Background(), ai.RunRecord{Turns: 1, Usage: ai.Usage{InputTokens: 1, ThinkingTokens: 2}})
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
				r.RecordRun(context.Background(), ai.RunRecord{Turns: 1, Usage: ai.Usage{InputTokens: 1, ThinkingTokens: 2}})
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
	got := r.Totals()
	if got.Runs != int64(len(stored)) || got.Turns != int64(len(stored)) || got.Usage.ThinkingTokens != 2*int64(len(stored)) {
		t.Errorf("totals = %+v, want %d runs, turns and inputs, twice that in thinking", got, len(stored))
	}
	if len(stored) < 3010 {
		t.Errorf("stored %d records, want at least 3010", len(stored))
	}
}

// TestRecorderStartCountsARecordOfTheSameMillisecond: a record another
// Recorder stored in the millisecond Start takes its bound in is counted.
func TestRecorderStartCountsARecordOfTheSameMillisecond(t *testing.T) {
	s := newStore(t)
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 50; i++ {
		first, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}})
		if err != nil {
			t.Fatal(err)
		}
		first.now = func() time.Time { return at }
		first.RecordRun(context.Background(), run(1, ""))
		first.Close()
		r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour, Retention: 100 * 365 * 24 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		r.now = func() time.Time { return at }
		r.Start()
		got := r.Totals().Runs
		r.Close()
		if got != int64(i+1) {
			t.Fatalf("round %d: loaded %d runs, want %d", i, got, i+1)
		}
	}
}

// TestRecordRunDoesNotWaitOnTheStore (0069): RecordRun returns while the
// store's commit has not happened (a synced store waits on the disk), and
// the totals count the run at once; Records answers it once it is stored,
// and a run that cannot be stored leaves the totals.
func TestRecordRunDoesNotWaitOnTheStore(t *testing.T) {
	s := newStore(t)
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	release := make(chan struct{})
	var once sync.Once
	r.beforeWrite = func() { <-release }
	defer once.Do(func() { close(release) })

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			r.RecordRun(context.Background(), run(1, ""))
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RecordRun waited on the store's commit")
	}
	if got := r.Totals().Runs; got != 100 {
		t.Fatalf("totals before the commit = %d runs, want 100", got)
	}
	once.Do(func() { close(release) })
	stored, err := r.Records(context.Background(), time.Time{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 100 {
		t.Fatalf("stored %d records, want 100", len(stored))
	}

	// A record the store refuses leaves the totals.
	r.beforeWrite = nil
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	r.RecordRun(context.Background(), run(1, ""))
	r.mu.Lock()
	r.waitWrittenLocked(r.seq)
	r.mu.Unlock()
	if got := r.Totals().Runs; got != 100 {
		t.Fatalf("totals after a refused write = %d runs, want 100", got)
	}
}
