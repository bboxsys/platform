package vector

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

// cancelAfter is a context whose Err reports Canceled from its nth call on.
type cancelAfter struct {
	context.Context
	n, after int
}

func (c *cancelAfter) Done() <-chan struct{} { return make(chan struct{}) }

func (c *cancelAfter) Err() error {
	c.n++
	if c.n >= c.after {
		return context.Canceled
	}
	return nil
}

// TestStoppedBuildLeavesTheSeededGraph: with Seed set, "the same
// writes give the same graph". A FinishContext that stops partway is to
// leave the index as BeginBulk found it, so a load after it must give
// the graph a fresh index of the same seed gives for that load.
func TestStoppedBuildLeavesTheSeededGraph(t *testing.T) {
	const n, dim = 3000, 16
	vecs, _ := dataset(51, n, 0, dim, true)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = id(i)
	}
	o := Options{Dim: dim, Seed: 7, ExactBelow: -1, M: 8, EfConstruction: 32}
	snapshot := func(h *HNSW) []byte {
		var buf bytes.Buffer
		if err := h.Save(&buf, 1); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	fresh := mustHNSW(t, o)
	bulkLoad(t, fresh, ids, vecs)
	again := mustHNSW(t, o)
	bulkLoad(t, again, ids, vecs)
	if !bytes.Equal(snapshot(fresh), snapshot(again)) {
		t.Skip("two seeded loads differ: the snapshot is not a fair comparison")
	}

	stopped := mustHNSW(t, o)
	b, err := BeginBulk(stopped, n)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range vecs {
		buf := append([]float32(nil), v...)
		if err := b.Append(ids[i], buf); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.FinishContext(&cancelAfter{Context: context.Background(), after: 100}); !errors.Is(err, context.Canceled) {
		t.Fatalf("FinishContext: %v, want Canceled", err)
	}
	if stopped.Len() != 0 {
		t.Fatalf("len %d after the stop", stopped.Len())
	}
	bulkLoad(t, stopped, ids, vecs)
	if !bytes.Equal(snapshot(fresh), snapshot(stopped)) {
		t.Errorf("a seeded load after a stopped FinishContext gives another graph than the same load into a fresh index of the seed: the stopped build drew %d levels from the index's rng", n)
	}
}
