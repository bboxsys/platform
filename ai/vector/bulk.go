package vector

import (
	"context"
	"errors"
	"fmt"
)

// Bulk loads an empty index one vector at a time, without holding the
// vectors anywhere but in the index's own arrays. It is the way to build
// an index from records read one by one: the caller decodes each vector
// into one buffer, appends it and reuses the buffer.
//
// The vectors are kept aside until Finish, which builds the graph once
// and puts them in the index; until then the index stays empty and
// searches find nothing new. A Bulk is used from one goroutine. Dropping
// it without Finish leaves the index as it was.
type Bulk interface {
	// Append stores vec under id, replacing what an earlier Append gave
	// id. It normalizes vec in place and copies it into the index's own
	// arrays; vec is the caller's again on return. A vector of the wrong
	// dimension or that cannot be normalized is refused with ErrDim or
	// ErrVector, left as it was, and the Bulk goes on.
	Append(id string, vec []float32) error
	// Finish builds the graph, when the index keeps one at this size, and
	// puts the vectors in the index. It fails when the index was written
	// since BeginBulk (an Add, AddBatch, a Remove that found its id, a
	// Rebuild or another Bulk's Finish), even by writes that left it
	// empty again, and leaves it as it is then. The Bulk is done after
	// it. Finish is FinishContext(context.Background()).
	Finish() error
	// FinishContext is Finish that stops when ctx ends: it checks ctx
	// before the build and between the graph's insertions, and once ctx
	// has ended it answers ctx.Err() and leaves the index as it was at
	// BeginBulk, empty and taking writes and a new BeginBulk. The Bulk is
	// done after it, whatever it answers; the vectors appended are
	// dropped.
	FinishContext(ctx context.Context) error
}

// ErrBulk is returned by BeginBulk for an index that is not empty or
// not of this package, by Finish for an index written meanwhile, and by
// a Bulk used after Finish.
var ErrBulk = errors.New("vector: bulk load needs an empty index of this package")

// BeginBulk starts a bulk load of idx, an empty index made by New,
// NewHNSW or NewExact. n is the number of vectors expected; it sizes the
// index's arrays and may be 0.
func BeginBulk(idx Index, n int) (Bulk, error) {
	switch ix := idx.(type) {
	case *HNSW:
		ix.wmu.Lock()
		defer ix.wmu.Unlock()
		if ix.s.n() != 0 {
			return nil, ErrBulk
		}
		return &bulk{dim: ix.o.Dim, s: newStoreCap(ix.o.Dim, ix.o.Int8, n), h: ix, writes: ix.writes}, nil
	case *Exact:
		ix.mu.RLock()
		defer ix.mu.RUnlock()
		if ix.s.n() != 0 {
			return nil, ErrBulk
		}
		return &bulk{dim: ix.o.Dim, s: newStoreCap(ix.o.Dim, ix.o.Int8, n), e: ix, writes: ix.writes}, nil
	}
	return nil, ErrBulk
}

type bulk struct {
	dim    int
	s      *store // nil after Finish
	h      *HNSW
	e      *Exact
	writes uint64 // the index's write count at BeginBulk
	done   bool
}

func (b *bulk) Append(id string, vec []float32) error {
	if b.done {
		return ErrBulk
	}
	if err := normalizeInto(vec, vec, b.dim); err != nil {
		return fmt.Errorf("vector %q: %w", id, err)
	}
	if slot, ok := b.s.slots[id]; ok {
		b.s.set(slot, vec)
	} else {
		b.s.append(id, vec)
	}
	return nil
}

func (b *bulk) Finish() error {
	return b.FinishContext(context.Background())
}

func (b *bulk) FinishContext(ctx context.Context) error {
	if b.done {
		return ErrBulk
	}
	b.done = true
	s := b.s
	b.s = nil
	if b.e != nil {
		b.e.mu.Lock()
		defer b.e.mu.Unlock()
		if b.e.writes != b.writes {
			return ErrBulk
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		b.e.writes++
		b.e.s = s
		return nil
	}
	h := b.h
	// The graph is built from the store no search can see yet, under the
	// writer's lock alone, so searches of the empty index go on meanwhile.
	// The write count moves only with the swap: a build that stops leaves
	// the index as BeginBulk found it.
	h.wmu.Lock()
	defer h.wmu.Unlock()
	if h.writes != b.writes {
		return ErrBulk
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.o.ExactBelow > 0 && s.live() < h.o.ExactBelow {
		h.writes++
		h.swap(s, nil, false)
		return nil
	}
	// The build draws a level for every slot before it inserts any; a
	// stop puts the draws back, so that with Seed set a later load gives
	// the graph a fresh index gives.
	drawn := *h.pcg
	g, err := buildGraphContext(ctx, s, h.o.M, h.o.EfConstruction, h.rng, h.o.Seed == 0)
	if err != nil {
		*h.pcg = drawn
		return err
	}
	h.writes++
	h.swap(s, g, s.n() > 0)
	return nil
}
