package schedule

import (
	"context"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func chicago(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skipf("no time zone database: %v", err)
	}
	return loc
}

func mustParse(t *testing.T, spec string, loc *time.Location) Schedule {
	t.Helper()
	s, err := Parse(spec, loc)
	if err != nil {
		t.Fatalf("Parse(%q): %v", spec, err)
	}
	return s
}

func TestParseErrors(t *testing.T) {
	for _, spec := range []string{
		"",
		"* * * *",
		"* * * * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * 32 * *",
		"* * * 0 *",
		"* * * 13 *",
		"* * * * 8",
		"5-3 * * * *",
		"*/0 * * * *",
		"*/x * * * *",
		"1,,2 * * * *",
		"- * * * *",
		"a * * * *",
		"* * * foo *",
		"* * * * funday",
		"0 0 30 2 *",
		"0 0 31 4,6,9,11 *",
		"@every 30s",
		"@every",
		"@every soon",
		"@yearly",
		"@daily extra",
		"@monthly",
	} {
		if _, err := Parse(spec, nil); err == nil {
			t.Errorf("Parse(%q) accepted", spec)
		}
	}
}

func TestParseAccepts(t *testing.T) {
	for _, spec := range []string{
		"* * * * *",
		"  0   9 * * 1-5  ",
		"*/15 * * * *",
		"5/20 * * * *",
		"0 0 1,15 * *",
		"0 0 * JAN-mar Mon-FRI",
		"0 0 * * 7",
		"0 0 * * 5-7",
		"0 0 29 2 *",
		"0 0 31 * *",
		"0 0 30 2 mon",
		"@every 1m",
		"@every 1h30m",
		"@HOURLY",
		"@daily",
		"@weekly",
	} {
		s, err := Parse(spec, nil)
		if err != nil {
			t.Errorf("Parse(%q): %v", spec, err)
			continue
		}
		if s.String() != strings.TrimSpace(spec) {
			t.Errorf("String() = %q, want %q", s.String(), strings.TrimSpace(spec))
		}
	}
}

func TestNext(t *testing.T) {
	utc := time.UTC
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		spec, after, want string
	}{
		{"* * * * *", "2026-01-01T10:00:00Z", "2026-01-01T10:01:00Z"},
		{"* * * * *", "2026-01-01T10:00:30Z", "2026-01-01T10:01:00Z"},
		{"* * * * *", "2026-01-01T10:00:59.999Z", "2026-01-01T10:01:00Z"},
		{"*/15 * * * *", "2026-01-01T10:14:00Z", "2026-01-01T10:15:00Z"},
		{"*/15 * * * *", "2026-01-01T10:15:00Z", "2026-01-01T10:30:00Z"},
		{"5/20 * * * *", "2026-01-01T10:46:00Z", "2026-01-01T11:05:00Z"},
		{"0 9 * * 1-5", "2026-01-02T09:00:00Z", "2026-01-05T09:00:00Z"}, // Friday to Monday
		{"0 9 * * mon-fri", "2026-01-03T00:00:00Z", "2026-01-05T09:00:00Z"},
		{"0 0 * * 0", "2026-01-01T00:00:00Z", "2026-01-04T00:00:00Z"},
		{"0 0 * * 7", "2026-01-01T00:00:00Z", "2026-01-04T00:00:00Z"},
		{"0 0 * * 6-7", "2026-01-01T00:00:00Z", "2026-01-03T00:00:00Z"},
		{"0 0 * * sat,sun", "2026-01-03T00:00:00Z", "2026-01-04T00:00:00Z"},
		{"0 0 13 * *", "2026-01-01T00:00:00Z", "2026-01-13T00:00:00Z"},
		// Both day fields restricted: either matches (Friday the 2nd
		// comes before the 13th).
		{"0 0 13 * fri", "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"},
		// A day of month starting with * is unrestricted: Mondays only.
		{"0 0 */7 * mon", "2026-01-01T00:00:00Z", "2026-01-05T00:00:00Z"},
		{"0 0 1 * *", "2026-01-31T12:00:00Z", "2026-02-01T00:00:00Z"},
		{"0 0 31 * *", "2026-02-01T00:00:00Z", "2026-03-31T00:00:00Z"},
		{"0 0 29 2 *", "2026-03-01T00:00:00Z", "2028-02-29T00:00:00Z"},
		{"0 12 * jun *", "2026-07-01T00:00:00Z", "2027-06-01T12:00:00Z"},
		{"30 23 31 12 *", "2026-12-31T23:30:00Z", "2027-12-31T23:30:00Z"},
		{"@hourly", "2026-01-01T10:00:00Z", "2026-01-01T11:00:00Z"},
		{"@daily", "2026-01-01T10:00:00Z", "2026-01-02T00:00:00Z"},
		{"@weekly", "2026-01-01T10:00:00Z", "2026-01-04T00:00:00Z"},
		{"@every 90m", "2026-01-01T10:00:07Z", "2026-01-01T11:30:07Z"},
		// February 30 never comes, but February Mondays do.
		{"0 0 30 2 mon", "2026-01-01T00:00:00Z", "2026-02-02T00:00:00Z"},
	} {
		s := mustParse(t, tc.spec, utc)
		got := s.Next(at(tc.after))
		if !got.Equal(at(tc.want)) {
			t.Errorf("%q after %s: got %s, want %s", tc.spec, tc.after, got.UTC().Format(time.RFC3339), tc.want)
		}
	}
}

func TestNextNilLocationIsUTC(t *testing.T) {
	s := mustParse(t, "0 12 * * *", nil)
	got := s.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	if !got.Equal(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %s", got)
	}
	if s.Location() != time.UTC {
		t.Fatalf("location %s", s.Location())
	}
}

func TestNextZero(t *testing.T) {
	if !(Schedule{}).Next(time.Now()).IsZero() {
		t.Fatal("the zero schedule runs")
	}
}

func TestNextInLocation(t *testing.T) {
	loc := chicago(t)
	s := mustParse(t, "0 9 * * *", loc)
	got := s.Next(time.Date(2026, 1, 1, 16, 0, 0, 0, time.UTC)) // 10:00 CST
	want := time.Date(2026, 1, 2, 9, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got.Location() != loc {
		t.Fatalf("Next is in %s", got.Location())
	}
}

// 2026 in America/Chicago: clocks go from 02:00 CST to 03:00 CDT on
// March 8 and from 02:00 CDT back to 01:00 CST on November 1.
func TestNextDaylightSaving(t *testing.T) {
	loc := chicago(t)
	cst := time.FixedZone("CST", -6*3600)
	cdt := time.FixedZone("CDT", -5*3600)
	for _, tc := range []struct {
		name        string
		spec        string
		after, want time.Time
	}{
		{"skipped hour is skipped", "30 2 * * *",
			time.Date(2026, 3, 7, 12, 0, 0, 0, cst), time.Date(2026, 3, 9, 2, 30, 0, 0, cdt)},
		{"hourly over the gap", "0 * * * *",
			time.Date(2026, 3, 8, 1, 30, 0, 0, cst), time.Date(2026, 3, 8, 3, 0, 0, 0, cdt)},
		{"every minute over the gap", "* * * * *",
			time.Date(2026, 3, 8, 1, 59, 0, 0, cst), time.Date(2026, 3, 8, 3, 0, 0, 0, cdt)},
		{"before the gap on the day", "0 1 * * *",
			time.Date(2026, 3, 8, 0, 0, 0, 0, cst), time.Date(2026, 3, 8, 1, 0, 0, 0, cst)},
		{"after the gap on the day", "30 3 * * *",
			time.Date(2026, 3, 8, 0, 0, 0, 0, cst), time.Date(2026, 3, 8, 3, 30, 0, 0, cdt)},
		{"repeated time runs at its first occurrence", "30 1 * * *",
			time.Date(2026, 11, 1, 0, 0, 0, 0, cdt), time.Date(2026, 11, 1, 1, 30, 0, 0, cdt)},
		{"repeated time runs once", "30 1 * * *",
			time.Date(2026, 11, 1, 1, 30, 0, 0, cdt), time.Date(2026, 11, 2, 1, 30, 0, 0, cst)},
		{"between the occurrences", "30 1 * * *",
			time.Date(2026, 11, 1, 1, 0, 0, 0, cst), time.Date(2026, 11, 2, 1, 30, 0, 0, cst)},
		{"half-hourly through the repeated hour", "*/30 * * * *",
			time.Date(2026, 11, 1, 1, 30, 0, 0, cdt), time.Date(2026, 11, 1, 2, 0, 0, 0, cst)},
		{"hourly over the repeated hour", "0 * * * *",
			time.Date(2026, 11, 1, 1, 0, 0, 0, cdt), time.Date(2026, 11, 1, 2, 0, 0, 0, cst)},
		{"daily at midnight over the change", "@daily",
			time.Date(2026, 10, 31, 12, 0, 0, 0, cdt), time.Date(2026, 11, 1, 0, 0, 0, 0, cdt)},
		{"daily after the change", "@daily",
			time.Date(2026, 11, 1, 0, 0, 0, 0, cdt), time.Date(2026, 11, 2, 0, 0, 0, 0, cst)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := mustParse(t, tc.spec, loc)
			got := s.Next(tc.after)
			if !got.Equal(tc.want) {
				t.Fatalf("got %s, want %s", got, tc.want.In(loc))
			}
		})
	}
}

// TestNextRepeatedHourCount counts the runs of an every-minute schedule
// across the day clocks go back: the repeated hour runs once, so the day
// has as many runs as a day has minutes.
func TestNextRepeatedHourCount(t *testing.T) {
	loc := chicago(t)
	s := mustParse(t, "* * * * *", loc)
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, loc)
	to := time.Date(2026, 11, 2, 0, 0, 0, 0, loc)
	n := 0
	for at := s.Next(from.Add(-time.Second)); at.Before(to); at = s.Next(at) {
		n++
	}
	if n != 24*60 {
		t.Fatalf("%d runs on the day clocks go back, want %d", n, 24*60)
	}
	from = time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	to = time.Date(2026, 3, 9, 0, 0, 0, 0, loc)
	n = 0
	for at := s.Next(from.Add(-time.Second)); at.Before(to); at = s.Next(at) {
		n++
	}
	if n != 23*60 {
		t.Fatalf("%d runs on the day clocks go forward, want %d", n, 23*60)
	}
}

// TestNextAgainstBruteForce checks Next against a walk minute by minute in
// UTC, where every wall-clock time exists once.
func TestNextAgainstBruteForce(t *testing.T) {
	specs := []string{
		"* * * * *", "*/7 * * * *", "0 */5 * * *", "15 10 * * *",
		"0 0 1,15 * *", "0 12 * * 1-5", "30 6 13 * fri", "0 0 */10 * sun",
		"0 0 * feb,aug *", "45 23 31 * *", "0 0 * * 5-7", "10-20/5 3 * * *",
	}
	r := rand.New(rand.NewSource(1))
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, spec := range specs {
		s := mustParse(t, spec, time.UTC)
		for range 20 {
			after := base.Add(time.Duration(r.Int63n(int64(400 * 24 * time.Hour))))
			got := s.Next(after)
			want := brute(s, after)
			if !got.Equal(want) {
				t.Errorf("%q after %s: got %s, want %s", spec, after, got, want)
			}
		}
	}
}

func brute(s Schedule, after time.Time) time.Time {
	t := after.Truncate(time.Minute).Add(time.Minute)
	for end := after.Add(2 * 366 * 24 * time.Hour); t.Before(end); t = t.Add(time.Minute) {
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		if s.minute&(1<<t.Minute()) != 0 && s.hour&(1<<t.Hour()) != 0 && s.dayMatches(day) {
			return t
		}
	}
	return time.Time{}
}

// fakeClock moves only when the loop sleeps.
type fakeClock struct {
	mu       sync.Mutex
	now      time.Time
	launches atomic.Int32
	// onSleep is called with the time before each sleep; it may move the
	// clock, and its false stops the loop.
	onSleep func(now time.Time, d time.Duration) (time.Duration, bool)
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) launched() { c.launches.Add(1) }

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	advance, ok := c.onSleep(c.Now(), d)
	if !ok {
		return false
	}
	c.mu.Lock()
	c.now = c.now.Add(advance)
	c.mu.Unlock()
	return true
}

// runRecord collects the clock's time at each call.
type runRecord struct {
	c       *fakeClock
	mu      sync.Mutex
	calls   []time.Time
	started atomic.Int32
	busy    atomic.Int32
}

func (r *runRecord) times() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.calls...)
}

// call records a call and, when block is not nil, waits for it to close.
func (r *runRecord) call(block <-chan struct{}) {
	r.busy.Add(1)
	defer r.busy.Add(-1)
	r.mu.Lock()
	r.calls = append(r.calls, r.c.Now())
	r.mu.Unlock()
	r.started.Add(1)
	if block != nil {
		<-block
	}
}

// settle waits until every call the loop launched has recorded its time
// and, with idle, returned, before the clock moves on.
func (r *runRecord) settle(idle bool) {
	for r.started.Load() < r.c.launches.Load() {
		time.Sleep(time.Millisecond)
	}
	if !idle {
		return
	}
	for r.busy.Load() > 0 {
		time.Sleep(time.Millisecond)
	}
	// The loop clears its own flag just after fn returns.
	time.Sleep(2 * time.Millisecond)
}

func sameTimes(t *testing.T, got []time.Time, want ...time.Time) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("calls at %v, want %v", got, want)
	}
	for i := range got {
		if !got[i].Equal(want[i]) {
			t.Fatalf("calls at %v, want %v", got, want)
		}
	}
}

func newRecord(start time.Time) (*runRecord, *fakeClock) {
	c := &fakeClock{now: start}
	return &runRecord{c: c}, c
}

func TestRunCallsOnSchedule(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC)
	stop := time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC)
	rec, c := newRecord(start)
	c.onSleep = func(now time.Time, d time.Duration) (time.Duration, bool) {
		rec.settle(true)
		return d, now.Before(stop)
	}
	run(context.Background(), mustParse(t, "* * * * *", nil), func(context.Context) { rec.call(nil) }, c)
	sameTimes(t, rec.times(),
		time.Date(2026, 1, 1, 10, 1, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 10, 2, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC))
}

func TestRunSkipsWhileRunning(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC)
	release := time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC)
	stop := time.Date(2026, 1, 1, 10, 6, 0, 0, time.UTC)
	rec, c := newRecord(start)
	unblock := make(chan struct{})
	released := false
	c.onSleep = func(now time.Time, d time.Duration) (time.Duration, bool) {
		if !released && !now.Before(release) {
			released = true
			close(unblock)
		}
		rec.settle(released)
		return d, now.Before(stop)
	}
	var first atomic.Bool
	first.Store(true)
	run(context.Background(), mustParse(t, "* * * * *", nil), func(context.Context) {
		if first.Swap(false) {
			rec.call(unblock)
			return
		}
		rec.call(nil)
	}, c)
	// 10:02 and 10:03 come due while the first call is still going.
	sameTimes(t, rec.times(),
		time.Date(2026, 1, 1, 10, 1, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 10, 4, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 10, 6, 0, 0, time.UTC))
}

func TestRunNoCatchUp(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC)
	asleep := time.Date(2026, 1, 1, 10, 1, 0, 0, time.UTC)
	stop := time.Date(2026, 1, 1, 12, 3, 0, 0, time.UTC)
	rec, c := newRecord(start)
	slept := false
	c.onSleep = func(now time.Time, d time.Duration) (time.Duration, bool) {
		rec.settle(true)
		if !slept && !now.Before(asleep) {
			// The host sleeps for two hours in the middle of a wait.
			slept = true
			return 2*time.Hour + 30*time.Second, true
		}
		return d, now.Before(stop)
	}
	run(context.Background(), mustParse(t, "* * * * *", nil), func(context.Context) { rec.call(nil) }, c)
	// 10:01 runs; 10:02 is found at 12:01:30, too late; then 12:02 and
	// 12:03 run, and nothing between is caught up.
	sameTimes(t, rec.times(),
		time.Date(2026, 1, 1, 10, 1, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 12, 2, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 12, 3, 0, 0, time.UTC))
}

func TestRunEveryCountsFromThePreviousRun(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 7, 0, time.UTC)
	due := time.Date(2026, 1, 1, 11, 0, 7, 0, time.UTC)
	stop := time.Date(2026, 1, 1, 13, 0, 0, 0, time.UTC)
	rec, c := newRecord(start)
	late := true
	c.onSleep = func(now time.Time, d time.Duration) (time.Duration, bool) {
		rec.settle(true)
		if late && !now.Add(d).Before(due) {
			// The first wake-up comes 10 s late.
			late = false
			return d + 10*time.Second, true
		}
		return d, now.Before(stop)
	}
	run(context.Background(), mustParse(t, "@every 1h", nil), func(context.Context) { rec.call(nil) }, c)
	sameTimes(t, rec.times(),
		time.Date(2026, 1, 1, 11, 0, 17, 0, time.UTC),
		time.Date(2026, 1, 1, 12, 0, 7, 0, time.UTC),
		time.Date(2026, 1, 1, 13, 0, 7, 0, time.UTC))
}

func TestRunWaitsForTheCallOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC)
	c := &fakeClock{now: start}
	started := make(chan struct{})
	var ended atomic.Bool
	c.onSleep = func(now time.Time, d time.Duration) (time.Duration, bool) {
		return d, true
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var once sync.Once
		run(ctx, mustParse(t, "* * * * *", nil), func(ctx context.Context) {
			once.Do(func() { close(started) })
			<-ctx.Done()
			time.Sleep(20 * time.Millisecond)
			ended.Store(true)
		}, c)
	}()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if !ended.Load() {
		t.Fatal("Run returned before the call did")
	}
}

func TestRunNeverDueWaitsForCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		Run(ctx, Schedule{}, func(context.Context) { t.Error("called") })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}
