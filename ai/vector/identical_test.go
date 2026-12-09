package vector

import (
	"slices"
	"testing"
)

// A vector added again unchanged leaves no tombstone and no rebuild, by
// Add, by a small AddBatch and by one large enough to rebuild the graph;
// one that changed leaves one tombstone.
func TestIdenticalVectorLeavesNoTombstone(t *testing.T) {
	const n = 400
	vecs, _ := dataset(41, n+10, 0, 16, true)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = id(i)
	}
	for name, o := range map[string]Options{
		"float32":  {Dim: 16, ExactBelow: -1, RebuildFraction: -1, Seed: 3},
		"int8":     {Dim: 16, ExactBelow: -1, RebuildFraction: -1, Seed: 3, Int8: true},
		"no-graph": {Dim: 16, Seed: 3},
	} {
		t.Run(name, func(t *testing.T) {
			h := mustHNSW(t, o)
			if err := h.AddBatch(ids, vecs[:n]); err != nil {
				t.Fatal(err)
			}
			base := h.Stats()
			before := snapshotBytes(t, h, 1)
			check := func(what string) {
				t.Helper()
				if st := h.Stats(); st.Tombstones != base.Tombstones || st.Rebuilds != base.Rebuilds || st.Len != n {
					t.Fatalf("%s: %+v, was %+v", what, st, base)
				}
				if !slices.Equal(snapshotBytes(t, h, 1), before) {
					t.Fatalf("%s changed the index", what)
				}
			}
			for i := range 8 {
				if err := h.Add(id(i), vecs[i]); err != nil {
					t.Fatal(err)
				}
			}
			check("Add")
			// The vector as the caller holds it, not normalized.
			if err := h.AddBatch(ids[8:16], vecs[8:16]); err != nil {
				t.Fatal(err)
			}
			check("a small AddBatch")
			if err := h.AddBatch(ids[:n/2], vecs[:n/2]); err != nil {
				t.Fatal(err)
			}
			check("a large AddBatch")

			if err := h.Add(id(20), vecs[n]); err != nil {
				t.Fatal(err)
			}
			want := 0
			if h.Stats().Graph {
				want = 1
			}
			if st := h.Stats(); st.Tombstones != want {
				t.Errorf("a changed vector: %d tombstones, want %d", st.Tombstones, want)
			}
			if hits, _ := h.Search(vecs[n], 1, nil); len(hits) != 1 || hits[0].ID != id(20) {
				t.Errorf("changed vector not found: %v", hits)
			}
		})
	}
}

// An id named twice in one batch is applied in order, whether or not one
// of its vectors is the one it holds.
func TestBatchDuplicateOfAnUnchangedVector(t *testing.T) {
	vecs, _ := dataset(42, 102, 0, 16, true)
	ids := make([]string, 100)
	for i := range ids {
		ids[i] = id(i)
	}
	h := mustHNSW(t, Options{Dim: 16, ExactBelow: -1, RebuildFraction: -1, Seed: 4})
	if err := h.AddBatch(ids, vecs[:100]); err != nil {
		t.Fatal(err)
	}
	// Changed, then back to what it held: it holds its own vector.
	if err := h.AddBatch([]string{id(1), id(1)}, [][]float32{vecs[100], vecs[1]}); err != nil {
		t.Fatal(err)
	}
	// Unchanged, then changed: it holds the new one.
	if err := h.AddBatch([]string{id(2), id(2)}, [][]float32{vecs[2], vecs[101]}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		q    []float32
		want string
	}{{vecs[1], id(1)}, {vecs[101], id(2)}} {
		hits, _ := h.Search(c.q, 1, nil)
		if len(hits) != 1 || hits[0].ID != c.want || !near(hits[0].Score, 1) {
			t.Errorf("search for %s: %v", c.want, hits)
		}
	}
	if h.Len() != 100 {
		t.Errorf("len %d", h.Len())
	}
}
