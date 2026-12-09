package vector

import (
	"bytes"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// gateWriter stops at every Write until the test lets it go, so the test
// can write to the index while Save waits on its writer.
type gateWriter struct {
	buf     bytes.Buffer
	waiting chan struct{}
	release chan struct{}
}

func (g *gateWriter) Write(p []byte) (int, error) {
	g.waiting <- struct{}{}
	<-g.release
	return g.buf.Write(p)
}

// sameSlots fails unless a and b hold the same slots: ids, tombstones and
// vectors.
func sameSlots(t *testing.T, a, b *HNSW) {
	t.Helper()
	if a.s.n() != b.s.n() || a.s.ndead != b.s.ndead {
		t.Fatalf("slots %d (%d dead), want %d (%d dead)", a.s.n(), a.s.ndead, b.s.n(), b.s.ndead)
	}
	for slot := range a.s.n() {
		u := uint32(slot)
		if a.s.ids[slot] != b.s.ids[slot] || a.s.dead[slot] != b.s.dead[slot] || !slices.Equal(a.s.vector(u), b.s.vector(u)) {
			t.Fatalf("slot %d: %q dead %v, want %q dead %v", slot, a.s.ids[slot], a.s.dead[slot], b.s.ids[slot], b.s.dead[slot])
		}
	}
}

// Save waits on its writer without holding the index: adds, replacements,
// removals, a batch that rebuilds and a Rebuild all finish while it does,
// and the snapshot holds the vectors of the moment Save began.
func TestSaveHoldsNoWrite(t *testing.T) {
	const dim = 32
	// n vectors, then a batch of n*3/10 that rebuilds the graph. Under the
	// race detector a build on one goroutine is slow: fewer, and longer to
	// wait for a write.
	n, wait := 2000, 10*time.Second
	if raceOn {
		n, wait = 600, 2*time.Minute
	}
	vecs, qs := dataset(51, n+n/2, 20, dim, true)
	for name, o := range map[string]Options{
		"graph":    {Dim: dim, ExactBelow: -1, Seed: 6},
		"int8":     {Dim: dim, ExactBelow: -1, Seed: 6, Int8: true},
		"no-graph": {Dim: dim, Seed: 6},
	} {
		t.Run(name, func(t *testing.T) {
			h := mustHNSW(t, o)
			fill(t, h, vecs[:n])
			for i := 0; i < n; i += 11 {
				h.Remove(id(i))
			}
			ref, _, err := Load(bytes.NewReader(snapshotBytes(t, h, 7)), o)
			if err != nil {
				t.Fatal(err)
			}
			writes := []func(){
				func() { h.Add("new-a", vecs[n]) },
				func() { h.Add(id(1), vecs[n+1]) },
				func() { h.Remove(id(2)) },
				func() {
					ids := make([]string, n*3/10)
					for i := range ids {
						ids[i] = fmt.Sprint("batch-", i)
					}
					h.AddBatch(ids, vecs[n+n/10:n+n/10+len(ids)])
				},
				func() { h.Remove(id(3)) },
				h.Rebuild,
				func() { h.Add("new-b", vecs[n+2]) },
			}
			g := &gateWriter{waiting: make(chan struct{}), release: make(chan struct{})}
			saved := make(chan error, 1)
			go func() { saved <- h.Save(g, 7) }()
			done := 0
			for {
				select {
				case err := <-saved:
					if err != nil {
						t.Fatal(err)
					}
				case <-g.waiting:
					// Save is in its writer: a write must not wait for it.
					w := writes[done%len(writes)]
					finished := make(chan struct{})
					go func() { w(); close(finished) }()
					select {
					case <-finished:
					case <-time.After(wait):
						t.Fatalf("write %d waited for Save", done)
					}
					done++
					g.release <- struct{}{}
					continue
				}
				break
			}
			if done < 2 {
				t.Fatalf("only %d writes while Save wrote", done)
			}
			got, seq, err := Load(bytes.NewReader(g.buf.Bytes()), o)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if seq != 7 {
				t.Errorf("seq %d", seq)
			}
			sameSlots(t, got.(*HNSW), ref.(*HNSW))
			ex := mustExact(t, Options{Dim: dim})
			for i := range n {
				if i%11 != 0 {
					ex.Add(id(i), vecs[i])
				}
			}
			if r := recallAt(t, got, ex, qs, 10, nil); r < 0.95 {
				t.Errorf("recall of the saved index %.3f", r)
			}
		})
	}
}

// Snapshots taken while a writer adds, replaces, removes and rebuilds all
// load, with no link to a vector they do not hold.
func TestSaveDuringWrites(t *testing.T) {
	const dim = 16
	n := 4000
	if raceOn {
		n = 1500
	}
	vecs, _ := dataset(52, n, 0, dim, true)
	for name, o := range map[string]Options{
		"graph":  {Dim: dim, ExactBelow: -1, RebuildFraction: 0.1},
		"switch": {Dim: dim, ExactBelow: 300, RebuildFraction: 0.1},
	} {
		t.Run(name, func(t *testing.T) {
			h := mustHNSW(t, o)
			fill(t, h, vecs[:n/4])
			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() {
				for i := n / 4; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					v := vecs[i%n]
					h.Add(id(i%n), v)
					if i%3 == 0 {
						h.Add(id((i*7)%n), vecs[(i*13)%n])
					}
					if i%4 == 0 {
						h.Remove(id((i * 5) % n))
					}
				}
			})
			for i := range 20 {
				var b bytes.Buffer
				if err := h.Save(&b, uint64(i)); err != nil {
					t.Fatal(err)
				}
				got, _, err := Load(bytes.NewReader(b.Bytes()), o)
				if err != nil {
					t.Fatalf("snapshot %d: %v", i, err)
				}
				if _, err := got.Search(vecs[i], 5, nil); err != nil {
					t.Fatal(err)
				}
			}
			close(stop)
			wg.Wait()
		})
	}
}
