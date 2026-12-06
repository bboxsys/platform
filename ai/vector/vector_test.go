package vector

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

func TestOptions(t *testing.T) {
	o, err := Options{Dim: 8}.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	if o.M != 16 || o.EfConstruction != 200 || o.EfSearch != 100 || o.RebuildFraction != 0.2 || o.ExactBelow != 5000 || o.Int8 {
		t.Errorf("defaults: %+v", o)
	}
	for _, bad := range []Options{{}, {Dim: -1}, {Dim: MaxDim + 1}, {Dim: 8, M: 1}, {Dim: 8, M: 128}} {
		if _, err := NewHNSW(bad); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
}

// Both kinds, the HNSW one at every stage: scanning, with a graph built at
// the threshold, and always with a graph.
func kinds(t *testing.T, dim int) map[string]Index {
	return map[string]Index{
		"exact":       mustExact(t, Options{Dim: dim}),
		"exact-int8":  mustExact(t, Options{Dim: dim, Int8: true}),
		"hnsw-scan":   mustHNSW(t, Options{Dim: dim, Seed: 1}),
		"hnsw-graph":  mustHNSW(t, Options{Dim: dim, ExactBelow: -1, Seed: 1}),
		"hnsw-switch": mustHNSW(t, Options{Dim: dim, ExactBelow: 50, Seed: 1}),
		"hnsw-int8":   mustHNSW(t, Options{Dim: dim, ExactBelow: -1, Int8: true, Seed: 1}),
	}
}

func TestBasics(t *testing.T) {
	for name, ix := range kinds(t, 4) {
		t.Run(name, func(t *testing.T) {
			tol := float32(1e-5)
			if ix.Stats().Int8 {
				tol = 0.02
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(ix.Add("x", []float32{2, 0, 0, 0}))
			must(ix.Add("y", []float32{0, 3, 0, 0}))
			must(ix.Add("xy", []float32{1, 1, 0, 0}))
			if ix.Len() != 3 || ix.Dim() != 4 {
				t.Fatalf("len %d dim %d", ix.Len(), ix.Dim())
			}
			hits, err := ix.Search([]float32{5, 0, 0, 0}, 10, nil)
			must(err)
			if len(hits) != 3 || hits[0].ID != "x" || hits[1].ID != "xy" || hits[2].ID != "y" {
				t.Fatalf("hits %v", hits)
			}
			// Scores are cosine similarity, whatever the lengths.
			for i, want := range []float32{1, float32(1 / math.Sqrt2), 0} {
				if d := hits[i].Score - want; d > tol || d < -tol {
					t.Errorf("score %d: %v, want %v", i, hits[i].Score, want)
				}
			}
			// Replace moves the vector; Len stays.
			must(ix.Add("x", []float32{0, 0, 1, 0}))
			if ix.Len() != 3 {
				t.Errorf("len after replace %d", ix.Len())
			}
			hits, _ = ix.Search([]float32{0, 0, 1, 0}, 1, nil)
			if hits[0].ID != "x" {
				t.Errorf("replaced vector not found: %v", hits)
			}
			hits, _ = ix.Search([]float32{1, 0, 0, 0}, 3, nil)
			if hits[0].ID != "xy" {
				t.Errorf("old vector still answers: %v", hits)
			}
			if !ix.Remove("xy") || ix.Remove("xy") || ix.Remove("none") {
				t.Error("remove reports")
			}
			hits, _ = ix.Search([]float32{1, 1, 0, 0}, 10, nil)
			if len(hits) != 2 || slices.ContainsFunc(hits, func(h Hit) bool { return h.ID == "xy" }) {
				t.Errorf("after remove: %v", hits)
			}
			if ix.Len() != 2 {
				t.Errorf("len after remove %d", ix.Len())
			}
			if _, err := ix.Search([]float32{1, 0, 0}, 1, nil); !errors.Is(err, ErrDim) {
				t.Errorf("short query: %v", err)
			}
			if err := ix.Add("z", []float32{1, 0}); !errors.Is(err, ErrDim) {
				t.Errorf("short vector: %v", err)
			}
			for _, v := range [][]float32{{0, 0, 0, 0}, {float32(math.NaN()), 0, 0, 0}, {float32(math.Inf(1)), 0, 0, 0}} {
				if err := ix.Add("z", v); !errors.Is(err, ErrVector) {
					t.Errorf("%v: %v", v, err)
				}
			}
			if h, err := ix.Search([]float32{1, 0, 0, 0}, 0, nil); err != nil || h != nil {
				t.Errorf("k 0: %v %v", h, err)
			}
			// The caller's slice is copied.
			v := []float32{0, 0, 0, 1}
			must(ix.Add("w", v))
			v[3], v[0] = 0, 1
			hits, _ = ix.Search([]float32{0, 0, 0, 1}, 1, nil)
			if hits[0].ID != "w" {
				t.Errorf("index aliases the caller's slice: %v", hits)
			}
		})
	}
}

func TestAddBatch(t *testing.T) {
	vecs, qs := dataset(3, 3000, 20, 16, true)
	ids := make([]string, len(vecs))
	for i := range ids {
		ids[i] = id(i)
	}
	for name, ix := range kinds(t, 16) {
		t.Run(name, func(t *testing.T) {
			bad := slices.Clone(vecs[:10])
			bad[7] = make([]float32, 16)
			if err := ix.AddBatch(ids[:10], bad); !errors.Is(err, ErrVector) || ix.Len() != 0 {
				t.Fatalf("invalid batch: %v, len %d", err, ix.Len())
			}
			if err := ix.AddBatch(ids[:2], vecs[:1]); err == nil {
				t.Fatal("mismatched batch accepted")
			}
			// A small batch, then a large one (the rebuild path), then a
			// small one into the graph, with replacements and a duplicate.
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(ix.AddBatch(ids[:100], vecs[:100]))
			must(ix.AddBatch(ids[50:2500], vecs[50:2500]))
			tail := append(slices.Clone(ids[2500:]), ids[2999])
			must(ix.AddBatch(tail, append(slices.Clone(vecs[2500:]), vecs[2999])))
			if ix.Len() != 3000 {
				t.Fatalf("len %d", ix.Len())
			}
			ex := mustExact(t, Options{Dim: 16})
			fill(t, ex, vecs)
			if r := recallAt(t, ix, ex, qs, 10, nil); r < 0.95 {
				t.Errorf("recall %.3f", r)
			}
		})
	}
}

func TestSwitchAtExactBelow(t *testing.T) {
	vecs, qs := dataset(4, 400, 20, 16, true)
	h := mustHNSW(t, Options{Dim: 16, ExactBelow: 200, Seed: 1})
	ex := mustExact(t, Options{Dim: 16})
	for i, v := range vecs {
		if err := h.Add(id(i), v); err != nil {
			t.Fatal(err)
		}
		ex.Add(id(i), v)
		if got, want := h.Stats().Graph, i+1 >= 200; got != want {
			t.Fatalf("after %d adds graph=%v", i+1, got)
		}
	}
	if r := recallAt(t, h, ex, qs, 10, nil); r < 0.95 {
		t.Errorf("recall with graph %.3f", r)
	}
	// Removing down to half the threshold keeps the graph, below it drops
	// it and compacts.
	for i := 0; i < 301; i++ {
		h.Remove(id(i))
		ex.Remove(id(i))
		if got, want := h.Stats().Graph, 400-(i+1) >= 100; got != want {
			t.Fatalf("after %d removes graph=%v", i+1, got)
		}
	}
	st := h.Stats()
	if st.Len != 99 || st.Tombstones != 0 || st.Graph {
		t.Errorf("after drop: %+v", st)
	}
	if r := recallAt(t, h, ex, qs, 10, nil); r != 1 {
		t.Errorf("recall by scan %.3f", r)
	}
}

func TestTombstonesAndRebuild(t *testing.T) {
	const n = 3000
	vecs, qs := dataset(5, n, 50, 32, true)
	h := mustHNSW(t, Options{Dim: 32, ExactBelow: -1, Seed: 2})
	fill(t, h, vecs)
	ex := mustExact(t, Options{Dim: 32})
	fill(t, ex, vecs)
	// Replace a tenth with other vectors and remove a tenth: tombstones,
	// under the 20 percent that rebuilds.
	for i := 0; i < n/10; i++ {
		v := vecs[(i+n/2)%n]
		h.Add(id(i), v)
		ex.Add(id(i), v)
	}
	for i := n / 10; i < n/5-5; i++ {
		h.Remove(id(i))
		ex.Remove(id(i))
	}
	st := h.Stats()
	if st.Tombstones != n/5-5 || st.Rebuilds != 0 || st.Len != n-(n/10-5) {
		t.Fatalf("before rebuild: %+v", st)
	}
	removed := func(id string) bool {
		var k int
		fmt.Sscanf(id, "v%d", &k)
		return k >= n/10 && k < n/5-5
	}
	for _, q := range qs {
		hits, _ := h.Search(q, 50, nil)
		for _, x := range hits {
			if removed(x.ID) {
				t.Fatalf("removed %s returned", x.ID)
			}
		}
	}
	if r := recallAt(t, h, ex, qs, 10, nil); r < 0.95 {
		t.Errorf("recall with tombstones %.3f", r)
	}
	// Passing 20 percent rebuilds and drops every tombstone.
	for i := n/5 - 5; i < n/5+100; i++ {
		h.Remove(id(i))
		ex.Remove(id(i))
	}
	st = h.Stats()
	if st.Rebuilds != 1 || st.Tombstones > 100 || st.Len != ex.Len() {
		t.Fatalf("after rebuild: %+v", st)
	}
	if r := recallAt(t, h, ex, qs, 10, nil); r < 0.95 {
		t.Errorf("recall after rebuild %.3f", r)
	}
	h.Rebuild()
	if st := h.Stats(); st.Tombstones != 0 || st.Rebuilds != 2 {
		t.Errorf("after Rebuild: %+v", st)
	}
}

// The plan's bar for K2: recall at 10 of at least 0.95 against Exact on
// clustered data at 50,000 vectors. Under -race the dimension is cut so
// the test still runs in time; the race run is about safety.
func TestRecallClustered50k(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	dim := 384
	if raceOn {
		dim = 48
	}
	vecs, qs := dataset(6, 50000, 200, dim, true)
	ids := make([]string, len(vecs))
	for i := range ids {
		ids[i] = id(i)
	}
	ex := mustExact(t, Options{Dim: dim})
	ex.AddBatch(ids, vecs)
	for _, q8 := range []bool{false, true} {
		if q8 && raceOn {
			break
		}
		h := mustHNSW(t, Options{Dim: dim, Int8: q8})
		if err := h.AddBatch(ids, vecs); err != nil {
			t.Fatal(err)
		}
		r := recallAt(t, h, ex, qs, 10, nil)
		t.Logf("dim %d int8 %v: recall@10 %.4f, %d bytes per vector", dim, q8, r, h.Stats().Bytes/int64(h.Len()))
		bar := 0.95
		if q8 {
			bar = 0.90
		}
		if r < bar {
			t.Errorf("int8 %v: recall@10 %.4f under %.2f", q8, r, bar)
		}
	}
}

// Inserting one at a time (the live path, plan then apply) builds as good
// a graph as the batch build.
func TestRecallIncremental(t *testing.T) {
	n, dim := 8000, 64
	if raceOn {
		n = 3000
	}
	vecs, qs := dataset(7, n, 100, dim, true)
	ex := mustExact(t, Options{Dim: dim})
	fill(t, ex, vecs)
	h := mustHNSW(t, Options{Dim: dim, ExactBelow: -1, Seed: 3})
	fill(t, h, vecs)
	if r := recallAt(t, h, ex, qs, 10, nil); r < 0.97 {
		t.Errorf("recall %.4f", r)
	}
}

func TestDeterministic(t *testing.T) {
	vecs, qs := dataset(8, 2000, 20, 24, true)
	run := func() ([]byte, [][]Hit) {
		h := mustHNSW(t, Options{Dim: 24, ExactBelow: 500, Seed: 42})
		fill(t, h, vecs[:1500])
		for i := 0; i < 350; i++ {
			h.Remove(id(i * 3))
		}
		fill(t, h, vecs[1500:])
		var out [][]Hit
		for _, q := range qs {
			hits, _ := h.Search(q, 10, nil)
			out = append(out, hits)
		}
		return snapshotBytes(t, h, 1), out
	}
	b1, r1 := run()
	b2, r2 := run()
	if !slices.Equal(b1, b2) {
		t.Error("same seed and writes, different graphs")
	}
	for i := range r1 {
		if !slices.Equal(r1[i], r2[i]) {
			t.Fatalf("query %d: %v vs %v", i, r1[i], r2[i])
		}
	}
}

func TestFilter(t *testing.T) {
	n, dim := 30000, 32
	if raceOn {
		n = 12000
	}
	vecs, qs := dataset(9, n, 100, dim, true)
	ids := make([]string, n)
	num := map[string]int{}
	for i := range ids {
		ids[i] = id(i)
		num[ids[i]] = i
	}
	// At this size a filter passing half walks the graph and narrower ones
	// scan; TestFilterWalk checks the walk itself at narrow shares.
	h := mustHNSW(t, Options{Dim: dim})
	h.AddBatch(ids, vecs)
	ex := mustExact(t, Options{Dim: dim})
	ex.AddBatch(ids, vecs)
	// Some removed, so filters meet tombstones too.
	for i := 0; i < n; i += 50 {
		h.Remove(ids[i])
		ex.Remove(ids[i])
	}
	for _, every := range []int{1, 2, 5, 10, 70, 770, n + 1} {
		// Filters keyed on a hash of the id, so passing ids are spread
		// over the clusters; and one keyed on the cluster-blind low
		// numbers, contiguous in insertion order.
		for _, shape := range []string{"spread", "prefix"} {
			var calls atomic.Int64
			filter := func(s string) bool {
				calls.Add(1)
				k := num[s]
				if shape == "prefix" {
					return k < n/every
				}
				return (k*2654435761)%every == 0
			}
			if every <= n {
				// Make sure the filter leaves something to find.
				if h, _ := ex.Search(qs[0], 1, filter); len(h) == 0 {
					t.Fatalf("filter 1/%d %s passes nothing", every, shape)
				}
			}
			r := recallAt(t, h, ex, qs, 10, filter)
			calls.Store(0)
			for _, q := range qs {
				hits, err := h.Search(q, 10, filter)
				if err != nil {
					t.Fatal(err)
				}
				for _, x := range hits {
					if !filter(x.ID) || num[x.ID]%50 == 0 {
						t.Fatalf("1/%d %s: %s returned", every, shape, x.ID)
					}
				}
			}
			// A scan asks about every live vector; a walk through the graph
			// asks about the vectors it visits.
			t.Logf("filter 1/%d %s: recall@10 %.4f, %d filter calls per search", every, shape, r, calls.Load()/int64(len(qs)))
			if r < 0.95 {
				t.Errorf("filter 1/%d %s: recall@10 %.4f", every, shape, r)
			}
		}
	}
	// The walk itself, which larger indexes take at narrow shares, keeps
	// its recall and never returns a refused or removed id.
	for _, every := range []int{10, 20, 70} {
		filter := func(x string) bool { return (num[x]*2654435761)%every == 0 }
		found, total := 0, 0
		s := h.s
		accept := func(x uint32) bool { return !s.dead[x] && filter(s.ids[x]) }
		for _, q := range qs {
			want, _ := ex.Search(q, 10, filter)
			nq, _ := normalized(q, dim)
			got, _, ok := h.g.search(s, nq, 10, 100, accept, 0)
			if !ok {
				t.Fatal("walk without a budget gave up")
			}
			in := map[string]bool{}
			for _, w := range want {
				in[w.ID] = true
			}
			for _, c := range got {
				if !accept(c.slot) {
					t.Fatalf("walk 1/%d returned %s", every, s.ids[c.slot])
				}
				if in[s.ids[c.slot]] {
					found++
				}
			}
			total += len(want)
		}
		r := float64(found) / float64(total)
		t.Logf("walk 1/%d: recall@10 %.4f", every, r)
		if r < 0.95 {
			t.Errorf("walk 1/%d: recall@10 %.4f", every, r)
		}
	}
	// A filter that refuses everything returns nothing.
	hits, _ := h.Search(qs[0], 10, func(string) bool { return false })
	if len(hits) != 0 {
		t.Errorf("refuse all: %v", hits)
	}
}

func TestConcurrent(t *testing.T) {
	const dim = 16
	n := 6000
	if raceOn {
		n = 2500
	}
	vecs, qs := dataset(10, n, 50, dim, true)
	h := mustHNSW(t, Options{Dim: dim, ExactBelow: 500, RebuildFraction: 0.1})
	e := mustExact(t, Options{Dim: dim})
	var ever sync.Map // ids ever added
	for i := range vecs {
		ever.Store(id(i), true)
	}
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	for _, ix := range []Index{h, e} {
		for r := range 4 {
			readers.Go(func() {
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					filter := func(s string) bool { return true }
					if i%2 == 0 {
						filter = nil
					}
					hits, err := ix.Search(qs[(i+r)%len(qs)], 10, filter)
					if err != nil {
						t.Error(err)
						return
					}
					for _, x := range hits {
						if _, ok := ever.Load(x.ID); !ok {
							t.Errorf("unknown id %s", x.ID)
							return
						}
					}
					if i%50 == 0 {
						_ = ix.Stats()
						_ = ix.Save(discard{}, uint64(i))
					}
				}
			})
		}
	}
	// One writer per index: adds, replacements, removals, rebuilds, the
	// switch up at 500 and back down, and a batch.
	for _, ix := range []Index{h, e} {
		writers.Go(func() {
			for i, v := range vecs {
				if err := ix.Add(id(i), v); err != nil {
					t.Error(err)
				}
				if i%3 == 0 {
					ix.Add(id(i/2), vecs[(i*7)%n])
				}
				if i%5 == 0 {
					ix.Remove(id(i / 3))
				}
			}
			for i := 0; i < n; i++ {
				ix.Remove(id(i))
			}
			ids := make([]string, n/2)
			for i := range ids {
				ids[i] = id(i)
			}
			if err := ix.AddBatch(ids, vecs[:n/2]); err != nil {
				t.Error(err)
			}
		})
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	if st := h.Stats(); st.Rebuilds == 0 || st.Len != n/2 {
		t.Errorf("hnsw: %+v", st)
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
