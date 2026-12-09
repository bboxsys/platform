package vector

import (
	"bytes"
	"errors"
	"math"
	"slices"
	"testing"
)

// bulkLoad appends vecs through one reused buffer, as a caller decoding
// records does, and finishes.
func bulkLoad(t testing.TB, ix Index, ids []string, vecs [][]float32) {
	t.Helper()
	b, err := BeginBulk(ix, len(ids))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, len(vecs[0]))
	for i, v := range vecs {
		copy(buf, v)
		if err := b.Append(ids[i], buf); err != nil {
			t.Fatal(err)
		}
		clear(buf) // the index must not keep the caller's buffer
	}
	if err := b.Finish(); err != nil {
		t.Fatal(err)
	}
}

// A bulk load gives the index AddBatch gives, byte for byte in its
// snapshot, for each kind and both sides of ExactBelow.
func TestBulkMatchesAddBatch(t *testing.T) {
	vecs, qs := dataset(31, 1200, 10, 24, true)
	ids := make([]string, len(vecs))
	for i := range ids {
		ids[i] = id(i)
	}
	// A later duplicate wins, as in AddBatch.
	ids = append(ids, id(3), id(700))
	vecs = append(vecs, vecs[900], vecs[901])
	cases := map[string]func() Index{
		"exact":             func() Index { return mustExact(t, Options{Dim: 24}) },
		"exact-int8":        func() Index { return mustExact(t, Options{Dim: 24, Int8: true}) },
		"hnsw-scan":         func() Index { return mustHNSW(t, Options{Dim: 24, Seed: 5}) },
		"hnsw-graph":        func() Index { return mustHNSW(t, Options{Dim: 24, ExactBelow: 1000, Seed: 5}) },
		"hnsw-always-graph": func() Index { return mustHNSW(t, Options{Dim: 24, ExactBelow: -1, Seed: 5}) },
		"hnsw-int8":         func() Index { return mustHNSW(t, Options{Dim: 24, ExactBelow: -1, Int8: true, Seed: 5}) },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			want := mk()
			if err := want.AddBatch(ids, vecs); err != nil {
				t.Fatal(err)
			}
			got := mk()
			bulkLoad(t, got, ids, vecs)
			if !bytes.Equal(snapshotBytes(t, got, 1), snapshotBytes(t, want, 1)) {
				t.Errorf("bulk load differs from AddBatch\n got %+v\nwant %+v", got.Stats(), want.Stats())
			}
			if st := got.Stats(); st.Len != 1200 || st.Graph != want.Stats().Graph {
				t.Errorf("stats %+v", st)
			}
			for _, q := range qs {
				w, _ := want.Search(q, 5, nil)
				g, _ := got.Search(q, 5, nil)
				if !slices.Equal(w, g) {
					t.Fatalf("results differ\n got %v\nwant %v", g, w)
				}
			}
			// The index takes writes after the load.
			if err := got.Add("after", vecs[0]); err != nil || got.Len() != 1201 {
				t.Errorf("add after load: %v, len %d", err, got.Len())
			}
		})
	}
}

func TestBulkNormalizesInPlace(t *testing.T) {
	h := mustHNSW(t, Options{Dim: 3})
	b, err := BeginBulk(h, 0)
	if err != nil {
		t.Fatal(err)
	}
	v := []float32{3, 0, 4}
	if err := b.Append("a", v); err != nil {
		t.Fatal(err)
	}
	if !near(v[0], 0.6) || v[1] != 0 || !near(v[2], 0.8) {
		t.Errorf("buffer after Append %v, want it at unit length", v)
	}
	// A refused vector is left as it was and the load goes on.
	bad := []float32{1, float32(math.NaN()), 1}
	if err := b.Append("bad", bad); !errors.Is(err, ErrVector) || !math.IsNaN(float64(bad[1])) || bad[0] != 1 {
		t.Errorf("bad vector: %v, buffer %v", err, bad)
	}
	if err := b.Append("short", []float32{1}); !errors.Is(err, ErrDim) {
		t.Errorf("short vector: %v", err)
	}
	if h.Len() != 0 {
		t.Errorf("len %d before Finish", h.Len())
	}
	if err := b.Finish(); err != nil {
		t.Fatal(err)
	}
	if h.Len() != 1 {
		t.Errorf("len %d after Finish", h.Len())
	}
	if hits, _ := h.Search([]float32{3, 0, 4}, 1, nil); len(hits) != 1 || hits[0].ID != "a" || !near(hits[0].Score, 1) {
		t.Errorf("hits %v", hits)
	}
}

type otherIndex struct{ Index }

func TestBulkRefusals(t *testing.T) {
	vecs, _ := dataset(32, 10, 0, 8, false)
	for name, mk := range map[string]func() Index{
		"hnsw":  func() Index { return mustHNSW(t, Options{Dim: 8}) },
		"exact": func() Index { return mustExact(t, Options{Dim: 8}) },
	} {
		t.Run(name, func(t *testing.T) {
			full := mk()
			full.Add("x", vecs[0])
			if _, err := BeginBulk(full, 0); !errors.Is(err, ErrBulk) {
				t.Errorf("non-empty index: %v", err)
			}
			if _, err := BeginBulk(otherIndex{mk()}, 0); !errors.Is(err, ErrBulk) {
				t.Errorf("foreign index: %v", err)
			}
			// A write between BeginBulk and Finish wins; the load fails.
			ix := mk()
			b, err := BeginBulk(ix, 4)
			if err != nil {
				t.Fatal(err)
			}
			b.Append("a", slices.Clone(vecs[1]))
			ix.Add("live", vecs[2])
			if err := b.Finish(); !errors.Is(err, ErrBulk) {
				t.Errorf("finish after a write: %v", err)
			}
			if hits, _ := ix.Search(vecs[2], 5, nil); len(hits) != 1 || hits[0].ID != "live" {
				t.Errorf("index after a failed finish: %v", hits)
			}
			if err := b.Append("b", slices.Clone(vecs[3])); !errors.Is(err, ErrBulk) {
				t.Errorf("append after finish: %v", err)
			}
			if err := b.Finish(); !errors.Is(err, ErrBulk) {
				t.Errorf("second finish: %v", err)
			}
			// A load dropped without Finish leaves the index alone.
			ix = mk()
			b, _ = BeginBulk(ix, 0)
			b.Append("a", slices.Clone(vecs[1]))
			if ix.Len() != 0 {
				t.Errorf("len %d", ix.Len())
			}
		})
	}
}

// Append copies the vector into the index's arrays and nothing else: with
// the expected count given, it allocates only a chunk of slots now and
// then.
func TestBulkAppendAllocates(t *testing.T) {
	if raceOn {
		t.Skip("allocation counts under the race detector")
	}
	const n, dim = 8192, 64
	vecs, _ := dataset(33, 1, 0, dim, false)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = id(i)
	}
	for name, o := range map[string]Options{
		"float32": {Dim: dim},
		"int8":    {Dim: dim, Int8: true},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := BeginBulk(mustHNSW(t, o), n)
			if err != nil {
				t.Fatal(err)
			}
			buf := slices.Clone(vecs[0])
			i := 0
			allocs := testing.AllocsPerRun(n-1, func() {
				b.Append(ids[i], buf)
				i++
			})
			// One chunk of 1024 slots per 1024 appends.
			if allocs > 0.01 {
				t.Errorf("%.4f allocations per Append", allocs)
			}
		})
	}
}
