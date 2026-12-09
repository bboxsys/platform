package vector

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// signalAfter is a context that says when the build has asked it n times
// whether it ended, so a test can cancel partway through a build.
type signalAfter struct {
	context.Context
	n     atomic.Int64
	after int64
	once  sync.Once
	ready chan struct{}
}

func (c *signalAfter) Err() error {
	if c.n.Add(1) >= c.after {
		c.once.Do(func() { close(c.ready) })
	}
	return c.Context.Err()
}

// A build of 50,000 vectors canceled partway answers the cancel within
// 100 ms and leaves the index empty and ready for another load.
func TestFinishContextStops(t *testing.T) {
	const n = 50000
	vecs, qs := dataset(41, n, 3, 32, true)
	for name, seed := range map[string]uint64{"parallel": 0, "one goroutine": 9} {
		t.Run(name, func(t *testing.T) {
			h := mustHNSW(t, Options{Dim: 32, Seed: seed})
			b, err := BeginBulk(h, n)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]float32, 32)
			for i, v := range vecs {
				copy(buf, v)
				if err := b.Append(id(i), buf); err != nil {
					t.Fatal(err)
				}
			}
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := &signalAfter{Context: parent, after: 2000, ready: make(chan struct{})}
			done := make(chan error, 1)
			go func() { done <- b.FinishContext(ctx) }()

			select {
			case <-ctx.ready:
			case err := <-done:
				t.Fatalf("the build ended before it was canceled: %v", err)
			case <-time.After(time.Minute):
				t.Fatal("the build never reached 2000 checks")
			}
			canceled := time.Now()
			cancel()
			select {
			case err := <-done:
				took := time.Since(canceled)
				t.Logf("answered %v after the cancel, %d checks", took, ctx.n.Load())
				if took > 100*time.Millisecond {
					t.Errorf("FinishContext answered %v after the cancel", took)
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("FinishContext: %v, want context.Canceled", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("FinishContext did not answer the cancel")
			}
			if checks := ctx.n.Load(); checks >= n {
				t.Errorf("%d checks: the build was not stopped partway", checks)
			}

			st := h.Stats()
			if st.Len != 0 || st.Graph || st.Rebuilds != 0 || h.Len() != 0 {
				t.Errorf("index after the cancel: %+v", st)
			}
			if hits, err := h.Search(qs[0], 5, nil); err != nil || len(hits) != 0 {
				t.Errorf("search after the cancel: %v, %v", hits, err)
			}
			if err := b.Finish(); !errors.Is(err, ErrBulk) {
				t.Errorf("Finish after FinishContext: %v, want ErrBulk", err)
			}
			// The index is as BeginBulk found it: another load succeeds.
			bulkLoad(t, h, []string{"a", "b"}, vecs[:2])
			if h.Len() != 2 {
				t.Errorf("len %d after a new load", h.Len())
			}
		})
	}
}

// A context already ended stops every kind of load before it puts
// anything in the index; one that never ends changes nothing.
func TestFinishContextEnded(t *testing.T) {
	vecs, _ := dataset(43, 300, 0, 8, false)
	ids := make([]string, len(vecs))
	for i := range ids {
		ids[i] = id(i)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	late, cancelLate := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelLate()
	for name, mk := range map[string]func() Index{
		"exact":      func() Index { return mustExact(t, Options{Dim: 8}) },
		"hnsw-scan":  func() Index { return mustHNSW(t, Options{Dim: 8}) },
		"hnsw-graph": func() Index { return mustHNSW(t, Options{Dim: 8, ExactBelow: -1}) },
	} {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct {
				ctx  context.Context
				want error
			}{{ended, context.Canceled}, {late, context.DeadlineExceeded}} {
				ix := mk()
				b, err := BeginBulk(ix, len(vecs))
				if err != nil {
					t.Fatal(err)
				}
				for i, v := range vecs {
					if err := b.Append(ids[i], slices.Clone(v)); err != nil {
						t.Fatal(err)
					}
				}
				if err := b.FinishContext(c.ctx); !errors.Is(err, c.want) {
					t.Errorf("FinishContext: %v, want %v", err, c.want)
				}
				if ix.Len() != 0 {
					t.Errorf("len %d after an ended context", ix.Len())
				}
				// Neither a load nor a write finds the index written.
				bulkLoad(t, ix, ids, vecs)
				if ix.Len() != len(vecs) {
					t.Errorf("len %d after a new load", ix.Len())
				}
			}
			ix := mk()
			b, err := BeginBulk(ix, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Append("a", slices.Clone(vecs[0])); err != nil {
				t.Fatal(err)
			}
			if err := b.FinishContext(context.Background()); err != nil || ix.Len() != 1 {
				t.Errorf("FinishContext(Background): %v, len %d", err, ix.Len())
			}
		})
	}
}
