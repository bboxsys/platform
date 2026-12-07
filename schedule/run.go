package schedule

import (
	"context"
	"sync"
	"time"
)

// lateLimit is how late a run may start. A run found later than that (the
// host was asleep, or the process stalled) is skipped: missed runs are not
// caught up.
const lateLimit = time.Minute

// maxWait bounds one wait, so the wall clock is read again at least once a
// minute: a monotonic timer may not count the time a host sleeps.
const maxWait = time.Minute

// clock is time, replaced in tests.
type clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and reports whether d passed.
	Sleep(ctx context.Context, d time.Duration) bool
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().Round(0) }

func (realClock) Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Run calls fn at each instant of s until ctx ends, then waits for a call
// that is still going and returns. Calls never overlap: a run that comes
// due while the previous is still going is skipped. Missed runs (the host
// asleep, the process stopped) are not caught up; the first run is the
// first instant after Run is called. fn gets ctx.
func Run(ctx context.Context, s Schedule, fn func(context.Context)) {
	run(ctx, s, fn, realClock{})
}

func run(ctx context.Context, s Schedule, fn func(context.Context), c clock) {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		running bool
	)
	defer wg.Wait()
	last := c.Now()
	for ctx.Err() == nil {
		next := s.Next(last)
		if next.IsZero() {
			<-ctx.Done()
			return
		}
		// Wait for next, reading the wall clock again at least once a
		// minute.
		for {
			d := next.Sub(c.Now())
			if d <= 0 {
				break
			}
			if !c.Sleep(ctx, min(d, maxWait)) {
				return
			}
		}
		now := c.Now()
		if now.Sub(next) <= lateLimit {
			mu.Lock()
			busy := running
			running = true
			mu.Unlock()
			if !busy {
				if h, ok := c.(interface{ launched() }); ok {
					h.launched()
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() {
						mu.Lock()
						running = false
						mu.Unlock()
					}()
					fn(ctx)
				}()
			}
		}
		// The next run counts from this one, unless the one after it is
		// already past: then from now, so nothing missed is caught up.
		last = next
		if f := s.Next(next); !f.IsZero() && !f.After(now) {
			last = now
		}
	}
}
