package vector

import (
	"io"
	"sync"
)

// Exact is an index searched by comparing the query with every vector.
// Its results are exact; its cost grows with the number of vectors.
type Exact struct {
	mu     sync.RWMutex
	o      Options
	s      *store
	writes uint64 // writes made, under mu: BeginBulk's Finish checks it
}

var _ Index = (*Exact)(nil)

// NewExact returns an empty exact index. Of the options it uses Dim and
// Int8.
func NewExact(o Options) (*Exact, error) {
	o, err := o.withDefaults()
	if err != nil {
		return nil, err
	}
	return &Exact{o: o, s: newStore(o.Dim, o.Int8)}, nil
}

// Add stores vec under id, replacing what id had.
func (e *Exact) Add(id string, vec []float32) error {
	v, err := normalized(vec, e.o.Dim)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.writes++
	if slot, ok := e.s.slots[id]; ok {
		e.s.set(slot, v)
		return nil
	}
	e.s.append(id, v)
	return nil
}

// AddBatch stores many vectors, or none when one of them is invalid.
func (e *Exact) AddBatch(ids []string, vecs [][]float32) error {
	vs, err := normalizeBatch(ids, vecs, e.o.Dim)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.writes++
	for i, v := range vs {
		if slot, ok := e.s.slots[ids[i]]; ok {
			e.s.set(slot, v)
		} else {
			e.s.append(ids[i], v)
		}
	}
	return nil
}

// Remove deletes id.
func (e *Exact) Remove(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	slot, ok := e.s.slots[id]
	if ok {
		e.writes++
		e.s.swapRemove(slot)
	}
	return ok
}

// Search returns the k vectors most similar to query that filter allows.
func (e *Exact) Search(query []float32, k int, filter func(id string) bool) ([]Hit, error) {
	q, err := normalized(query, e.o.Dim)
	if err != nil {
		return nil, err
	}
	if k <= 0 {
		return nil, nil
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return hits(e.s, scan(e.s, q, k, filter)), nil
}

// Len is the number of vectors.
func (e *Exact) Len() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.s.live()
}

// Dim is the dimension of the index.
func (e *Exact) Dim() int { return e.o.Dim }

// Stats describes the index.
func (e *Exact) Stats() Stats {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return Stats{
		Kind: "exact", Dim: e.o.Dim, Len: e.s.live(), Int8: e.o.Int8,
		Bytes: e.s.bytes(),
	}
}

// Save writes a snapshot of the index.
func (e *Exact) Save(w io.Writer, seq uint64) error {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return save(w, kindExact, e.o, seq, saveView{s: *e.s, n: e.s.n()})
}

// scan compares q with every live slot that filter allows.
func scan(s *store, q []float32, k int, filter func(string) bool) []cand {
	res := make(worstHeap, 0, k)
	for slot := range s.n() {
		if s.dead[slot] || (filter != nil && !filter(s.ids[slot])) {
			continue
		}
		res.offer(cand{s.simQ(q, uint32(slot)), uint32(slot)}, k)
	}
	return res.sorted()
}

func hits(s *store, cs []cand) []Hit {
	out := make([]Hit, len(cs))
	for i, c := range cs {
		out[i] = Hit{ID: s.ids[c.slot], Score: c.sim}
	}
	return out
}
