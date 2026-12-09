package vector

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func bulkKinds(dim int) map[string]Options {
	return map[string]Options{
		"scan":         {Dim: dim, Seed: 3},
		"graph-at-100": {Dim: dim, ExactBelow: 100, Seed: 3},
		"always-graph": {Dim: dim, ExactBelow: -1, Seed: 3},
		"always-int8":  {Dim: dim, ExactBelow: -1, Int8: true, Seed: 3},
	}
}

// A load that appends nothing, or only vectors it refuses, leaves an index
// that takes writes, searches, saves and loads like a new one.
func TestBulkEmptyFinish(t *testing.T) {
	const dim = 8
	vecs, _ := dataset(71, 300, 0, dim, true)
	for name, o := range bulkKinds(dim) {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprint(name, "-refused-", refused), func(t *testing.T) {
				h := mustHNSW(t, o)
				b, err := BeginBulk(h, 10)
				if err != nil {
					t.Fatal(err)
				}
				if refused {
					if err := b.Append("bad", make([]float32, dim)); !errors.Is(err, ErrVector) {
						t.Fatalf("zero vector: %v", err)
					}
					if err := b.Append("short", []float32{1}); !errors.Is(err, ErrDim) {
						t.Fatalf("short vector: %v", err)
					}
				}
				if err := b.Finish(); err != nil {
					t.Fatal(err)
				}
				if st := h.Stats(); st.Len != 0 || st.Tombstones != 0 {
					t.Fatalf("stats after an empty load %+v", st)
				}
				hits, err := h.Search(vecs[0], 3, nil)
				if err != nil || len(hits) != 0 {
					t.Fatalf("search of an empty load: %v %v", hits, err)
				}
				fill(t, h, vecs)
				hits, err = h.Search(vecs[7], 1, nil)
				if err != nil || len(hits) != 1 || hits[0].ID != id(7) {
					t.Fatalf("search after writes: %v %v", hits, err)
				}
				got, _, err := Load(bytes.NewReader(snapshotBytes(t, h, 1)), o)
				if err != nil {
					t.Fatal(err)
				}
				if got.Stats().Len != len(vecs) {
					t.Fatalf("loaded %d", got.Stats().Len)
				}
			})
		}
	}
}

// After a bulk load, the same vectors written again (a product's start, then
// the first apply of every document) leave no tombstone and set off no
// rebuild, one at a time or as a batch, through Add and AddBatch.
func TestBulkThenUnchanged(t *testing.T) {
	const dim = 16
	vecs, _ := dataset(72, 600, 0, dim, true)
	ids := make([]string, len(vecs))
	for i := range ids {
		ids[i] = id(i)
	}
	for name, o := range bulkKinds(dim) {
		t.Run(name, func(t *testing.T) {
			h := mustHNSW(t, o)
			bulkLoad(t, h, ids, vecs)
			before := h.Stats()
			snap := snapshotBytes(t, h, 1)
			if err := h.AddBatch(ids, vecs); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < len(vecs); i += 7 {
				if err := h.Add(ids[i], vecs[i]); err != nil {
					t.Fatal(err)
				}
			}
			// Scaled copies normalize to the same vector.
			scaled := make([]float32, dim)
			for i := range scaled {
				scaled[i] = vecs[5][i] * 4
			}
			if err := h.Add(ids[5], scaled); err != nil {
				t.Fatal(err)
			}
			after := h.Stats()
			if after.Tombstones != before.Tombstones || after.Rebuilds != before.Rebuilds || after.Len != before.Len {
				t.Errorf("stats %+v, before %+v", after, before)
			}
			if !bytes.Equal(snapshotBytes(t, h, 1), snap) {
				t.Errorf("snapshot changed by unchanged writes")
			}
		})
	}
}

// Searches run while Finish builds the graph: none fails, and each sees
// an empty index or the whole load.
func TestBulkSearchDuringFinish(t *testing.T) {
	const dim = 16
	n := 3000
	if raceOn {
		n = 800
	}
	vecs, qs := dataset(73, n, 20, dim, true)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = id(i)
	}
	h := mustHNSW(t, Options{Dim: dim, ExactBelow: 500})
	b, err := BeginBulk(h, n)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, dim)
	for i, v := range vecs {
		copy(buf, v)
		if err := b.Append(ids[i], buf); err != nil {
			t.Fatal(err)
		}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var bad []string
	for w := range 4 {
		wg.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				hits, err := h.Search(qs[(i+w)%len(qs)], 5, nil)
				st := h.Stats()
				if err != nil || (st.Len != 0 && st.Len != n) || (len(hits) != 0 && len(hits) != 5) {
					mu.Lock()
					bad = append(bad, fmt.Sprint(err, st.Len, len(hits)))
					mu.Unlock()
				}
			}
		})
	}
	if err := b.Finish(); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
	if len(bad) > 0 {
		t.Fatalf("%d bad searches, first %s", len(bad), bad[0])
	}
	if st := h.Stats(); st.Len != n || !st.Graph {
		t.Fatalf("stats %+v", st)
	}
}

// A write between BeginBulk and Finish makes Finish fail, whatever the
// write, even one that leaves the index empty again, and leaves the
// write's result in place.
func TestBulkWriteMeanwhile(t *testing.T) {
	const dim = 8
	vecs, _ := dataset(74, 50, 0, dim, true)
	kinds := map[string]func() Index{}
	for name, o := range bulkKinds(dim) {
		kinds[name] = func() Index { return mustHNSW(t, o) }
	}
	kinds["exact"] = func() Index { return mustExact(t, Options{Dim: dim}) }
	writes := map[string]func(ix Index){
		"add-remove": func(ix Index) {
			if err := ix.Add("other", vecs[0]); err != nil {
				t.Fatal(err)
			}
			ix.Remove("other")
		},
		"batch-remove": func(ix Index) {
			if err := ix.AddBatch([]string{"other"}, vecs[:1]); err != nil {
				t.Fatal(err)
			}
			ix.Remove("other")
		},
		"other-bulk": func(ix Index) {
			b, err := BeginBulk(ix, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Append("other", vecs[0]); err != nil {
				t.Fatal(err)
			}
			if err := b.Finish(); err != nil {
				t.Fatal(err)
			}
		},
	}
	for kind, mk := range kinds {
		for wname, write := range writes {
			t.Run(kind+"-"+wname, func(t *testing.T) {
				ix := mk()
				b, err := BeginBulk(ix, 0)
				if err != nil {
					t.Fatal(err)
				}
				for i, v := range vecs {
					if err := b.Append(id(i), v); err != nil {
						t.Fatal(err)
					}
				}
				write(ix)
				want := ix.Len()
				if err := b.Finish(); !errors.Is(err, ErrBulk) {
					t.Errorf("Finish after a write: %v, %d live", err, ix.Len())
				}
				if ix.Len() != want {
					t.Errorf("%d live after a failed Finish, want %d", ix.Len(), want)
				}
			})
		}
	}
	// A Rebuild of the empty graph is a write too.
	h := mustHNSW(t, Options{Dim: dim, ExactBelow: -1})
	b, err := BeginBulk(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	b.Append(id(0), vecs[0])
	h.Rebuild()
	if err := b.Finish(); !errors.Is(err, ErrBulk) {
		t.Errorf("Finish after a Rebuild: %v", err)
	}
	// A Remove that finds nothing is not.
	h = mustHNSW(t, Options{Dim: dim})
	b, err = BeginBulk(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	b.Append(id(0), vecs[0])
	h.Remove("absent")
	if err := b.Finish(); err != nil || h.Len() != 1 {
		t.Errorf("Finish after a Remove of nothing: %v, %d live", err, h.Len())
	}
}
