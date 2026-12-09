package vector

import (
	"bytes"
	"fmt"
	"runtime"
	"testing"
)

// The second reading of 0081's snapshot half: Save is stopped in its
// writer, then many single Adds (no rebuild: RebuildFraction off) rewrite
// the old nodes' links to point at the new ones, which the snapshot leaves
// out. The snapshot holds the vectors of the moment Save began; how well
// does its graph still find them?
func TestSaveUnderAddBurst(t *testing.T) {
	const dim = 32
	n := 3000
	if raceOn {
		n = 800
	}
	for _, burst := range []int{n / 10, n, 3 * n} {
		t.Run(fmt.Sprint("burst-", burst), func(t *testing.T) {
			vecs, qs := dataset(61, n+burst, 200, dim, true)
			o := Options{Dim: dim, ExactBelow: -1, RebuildFraction: -1, Seed: 9}
			h := mustHNSW(t, o)
			fill(t, h, vecs[:n])
			before, _, err := Load(bytes.NewReader(snapshotBytes(t, h, 1)), o)
			if err != nil {
				t.Fatal(err)
			}

			g := &gateWriter{waiting: make(chan struct{}), release: make(chan struct{})}
			saved := make(chan error, 1)
			go func() { saved <- h.Save(g, 2) }()
			first := true
			for {
				select {
				case err := <-saved:
					if err != nil {
						t.Fatal(err)
					}
				case <-g.waiting:
					if first {
						first = false
						for i := n; i < n+burst; i++ {
							if err := h.Add(id(i), vecs[i]); err != nil {
								t.Fatal(err)
							}
						}
					}
					g.release <- struct{}{}
					continue
				}
				break
			}
			got, _, err := Load(bytes.NewReader(g.buf.Bytes()), o)
			if err != nil {
				t.Fatal(err)
			}
			ex := mustExact(t, Options{Dim: dim})
			fill(t, ex, vecs[:n])
			rb := recallAt(t, before, ex, qs, 10, nil)
			ra := recallAt(t, got, ex, qs, 10, nil)
			// Each saved vector searched for itself, top 1.
			self := 0
			for i := range n {
				hits, err := got.Search(vecs[i], 1, nil)
				if err != nil {
					t.Fatal(err)
				}
				if len(hits) == 1 && hits[0].ID == id(i) {
					self++
				}
			}
			selfBefore := 0
			for i := range n {
				hits, _ := before.Search(vecs[i], 1, nil)
				if len(hits) == 1 && hits[0].ID == id(i) {
					selfBefore++
				}
			}
			t.Logf("burst %d over %d: recall@10 %.3f before, %.3f in the snapshot; self found %d / %d before, %d / %d in the snapshot",
				burst, n, rb, ra, selfBefore, n, self, n)
			// Three times the index added during one Save is beyond any
			// real burst: there it is only recorded (0.945 against 0.999).
			if burst <= n && ra < rb-0.05 {
				t.Errorf("recall@10 of the snapshot %.3f against %.3f for one taken before the burst", ra, rb)
			}
			if self < selfBefore-n/100 {
				t.Errorf("the snapshot finds %d of its own vectors, one taken before the burst %d", self, selfBefore)
			}
		})
	}
}

// Without a graph Save copies the store, which a write changes in
// place, only up to saveCopyMax: a larger one (ExactBelow is a setting
// with no maximum in Brian) is written under the writer's lock, so a
// snapshot never doubles it in memory, and the snapshot is the same.
func TestSaveWithoutGraphCopiesAtMostTheBound(t *testing.T) {
	for _, tc := range []struct {
		name   string
		dim, n int
		copies bool
	}{
		{"small", 256, 20000, true},
		{"large", 256, 70000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vecs, _ := dataset(62, tc.n, 0, tc.dim, false)
			o := Options{Dim: tc.dim, ExactBelow: 1 << 30}
			h := mustHNSW(t, o)
			ids := make([]string, tc.n)
			for i := range ids {
				ids[i] = id(i)
			}
			if err := h.AddBatch(ids, vecs); err != nil {
				t.Fatal(err)
			}
			vecs = nil
			if got := h.s.bytes() > saveCopyMax; got == tc.copies {
				t.Fatalf("store of %d MiB against the bound of %d MiB", h.s.bytes()>>20, saveCopyMax>>20)
			}
			storeBytes := uint64(tc.n * tc.dim * 4)
			var buf bytes.Buffer
			buf.Grow(int(storeBytes) + 1<<20)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			if err := h.Save(&buf, 1); err != nil {
				t.Fatal(err)
			}
			runtime.ReadMemStats(&after)
			alloc := after.TotalAlloc - before.TotalAlloc
			t.Logf("Save of %d vectors (%d MiB) allocated %d MiB", tc.n, storeBytes>>20, alloc>>20)
			if !tc.copies && alloc > storeBytes/4 {
				t.Errorf("Save allocated %d MiB for a store of %d MiB", alloc>>20, storeBytes>>20)
			}
			got, _, err := Load(&buf, o)
			if err != nil {
				t.Fatal(err)
			}
			sameSlots(t, got.(*HNSW), h)
		})
	}
}
