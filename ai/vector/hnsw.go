package vector

import (
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
)

// HNSW is an index searched through a Hierarchical Navigable Small World
// graph: layers of links, sparse at the top and holding every vector at
// the bottom, walked greedily from the top toward the query. A search
// costs about the logarithm of the number of vectors; the result is
// approximate, and EfSearch trades time for recall.
//
// Below ExactBelow live vectors it keeps no graph and scans, which at that
// size is faster and exact. A removed or replaced vector stays in the
// graph as a tombstone that searches walk through but never return; when
// tombstones pass RebuildFraction of the graph it is built again from the
// live vectors.
//
// Writes are serialized. A write computes its links while searches go on
// and holds the lock only to apply them. A rebuild is built aside and
// swapped in, so searches never wait for it; the write that triggered it,
// and writes after it, do.
//
// A whole graph (at ExactBelow, on a rebuild, for a large AddBatch) is
// built on all cores, with hnswlib's per-node locking, about ten times
// faster than inserting one vector at a time. Its links then depend on
// scheduling; with Seed set it is built on one goroutine instead, so the
// same writes give the same graph.
type HNSW struct {
	o        Options
	wmu      sync.Mutex   // serializes writes and Save
	mu       sync.RWMutex // guards s, g and rebuilds against searches
	s        *store
	g        *graph // nil while searching by scan
	rng      *rand.Rand
	pcg      *rand.PCG // rng's source: a stopped build restores its state
	rebuilds int
	writes   uint64        // writes made, under wmu: BeginBulk's Finish checks it
	rate     atomic.Uint64 // float64 bits: vectors a walk compares per ef/share
	qbuf     []int8        // the writer's: a vector quantized to compare
}

var _ Index = (*HNSW)(nil)

// New returns an empty index with the defaults of Options: an HNSW graph
// that searches by exact scan below ExactBelow vectors.
func New(o Options) (Index, error) {
	return NewHNSW(o)
}

// NewHNSW returns an empty HNSW index.
func NewHNSW(o Options) (*HNSW, error) {
	o, err := o.withDefaults()
	if err != nil {
		return nil, err
	}
	h := &HNSW{o: o, s: newStore(o.Dim, o.Int8)}
	h.pcg, h.rng = newRand(o.Seed)
	if o.ExactBelow < 0 {
		h.g = newGraph(o.M, o.EfConstruction)
	}
	return h, nil
}

func newRand(seed uint64) (*rand.PCG, *rand.Rand) {
	if seed == 0 {
		seed = rand.Uint64()
	}
	pcg := rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)
	return pcg, rand.New(pcg)
}

// Add stores vec under id, replacing what id had.
func (h *HNSW) Add(id string, vec []float32) error {
	v, err := normalized(vec, h.o.Dim)
	if err != nil {
		return err
	}
	h.wmu.Lock()
	defer h.wmu.Unlock()
	h.writes++
	h.add(id, v)
	if h.g == nil {
		h.growGraph()
	} else {
		h.maintain()
	}
	return nil
}

// AddBatch stores many vectors, as Add would one by one, or not at all
// when one of them is invalid. A batch of at least a quarter of the index
// builds the graph again with every vector in it, on all cores, which is
// much faster than inserting one at a time; that is how to load an index
// from the caller's records.
func (h *HNSW) AddBatch(ids []string, vecs [][]float32) error {
	vs, err := normalizeBatch(ids, vecs, h.o.Dim)
	if err != nil {
		return err
	}
	h.wmu.Lock()
	defer h.wmu.Unlock()
	h.writes++
	if h.g != nil {
		ids, vs = h.changed(ids, vs)
	}
	if len(vs) == 0 {
		return nil
	}
	if h.g != nil && len(vs) >= h.s.live()/4 {
		c := h.s.compact()
		for i, v := range vs {
			if slot, ok := c.slots[ids[i]]; ok {
				c.set(slot, v)
			} else {
				c.append(ids[i], v)
			}
		}
		if h.o.ExactBelow > 0 && c.live() < h.o.ExactBelow {
			h.swap(c, nil, false)
			return nil
		}
		h.swap(c, buildGraph(c, h.o.M, h.o.EfConstruction, h.rng, h.o.Seed == 0), true)
		return nil
	}
	for i, v := range vs {
		h.add(ids[i], v)
	}
	if h.g == nil {
		h.growGraph()
	} else {
		h.maintain()
	}
	return nil
}

// changed drops from a batch the vectors that would change nothing: an
// id the batch names once, which holds the same vector already. An id
// named more than once is applied in order, as before. The caller holds
// wmu.
func (h *HNSW) changed(ids []string, vs [][]float32) ([]string, [][]float32) {
	times := make(map[string]int, len(ids))
	for _, id := range ids {
		times[id]++
	}
	var keepIDs []string
	var keepVs [][]float32
	for i, id := range ids {
		skip := times[id] == 1 && h.unchanged(id, vs[i])
		if skip && keepIDs == nil {
			keepIDs = append(make([]string, 0, len(ids)), ids[:i]...)
			keepVs = append(make([][]float32, 0, len(ids)), vs[:i]...)
		}
		if !skip && keepIDs != nil {
			keepIDs = append(keepIDs, id)
			keepVs = append(keepVs, vs[i])
		}
	}
	if keepIDs == nil {
		return ids, vs
	}
	return keepIDs, keepVs
}

// unchanged reports whether id holds v already. The caller holds wmu.
func (h *HNSW) unchanged(id string, v []float32) bool {
	slot, ok := h.s.slots[id]
	if !ok {
		return false
	}
	if h.o.Int8 && h.qbuf == nil {
		h.qbuf = make([]int8, h.o.Dim)
	}
	return h.s.same(slot, v, h.qbuf)
}

// add stores one normalized vector. A vector the id holds already
// changes nothing, so it leaves no tombstone. The caller holds wmu.
func (h *HNSW) add(id string, v []float32) {
	if h.unchanged(id, v) {
		return
	}
	old, replacing := h.s.slots[id]
	if h.g == nil {
		h.mu.Lock()
		if replacing {
			h.s.set(old, v)
		} else {
			h.s.append(id, v)
		}
		h.mu.Unlock()
		return
	}
	p := h.g.plan(h.s, uint32(h.s.n()), v, h.g.drawLevel(h.rng))
	h.mu.Lock()
	if replacing {
		h.s.kill(old)
	}
	h.s.append(id, v)
	h.g.apply(p)
	h.mu.Unlock()
}

// growGraph builds the graph once the index reaches ExactBelow. Only the
// writer changes the store, so the graph is built from it without a lock
// while searches keep scanning. The caller holds wmu.
func (h *HNSW) growGraph() {
	if h.s.live() >= h.o.ExactBelow {
		h.swap(h.s, buildGraph(h.s, h.o.M, h.o.EfConstruction, h.rng, h.o.Seed == 0), true)
	}
}

func (h *HNSW) swap(s *store, g *graph, built bool) {
	h.mu.Lock()
	h.s, h.g = s, g
	if built {
		h.rebuilds++
	}
	h.mu.Unlock()
}

// Remove deletes id.
func (h *HNSW) Remove(id string) bool {
	h.wmu.Lock()
	defer h.wmu.Unlock()
	slot, ok := h.s.slots[id]
	if !ok {
		return false
	}
	h.writes++
	h.mu.Lock()
	if h.g == nil {
		h.s.swapRemove(slot)
	} else {
		h.s.kill(slot)
	}
	h.mu.Unlock()
	if h.g != nil {
		h.maintain()
	}
	return true
}

// maintain drops the graph below half of ExactBelow and rebuilds it when
// tombstones pass RebuildFraction. The caller holds wmu.
func (h *HNSW) maintain() {
	if h.o.ExactBelow > 0 && h.s.live() < h.o.ExactBelow/2 {
		h.swap(h.s.compact(), nil, false)
		return
	}
	if h.o.RebuildFraction > 0 && h.s.ndead > 0 &&
		float64(h.s.ndead) > h.o.RebuildFraction*float64(h.s.n()) {
		h.rebuild()
	}
}

func (h *HNSW) rebuild() {
	c := h.s.compact()
	h.swap(c, buildGraph(c, h.o.M, h.o.EfConstruction, h.rng, h.o.Seed == 0), true)
}

// Rebuild builds the graph again from the live vectors, dropping every
// tombstone. Searches go on meanwhile; writes wait. Without a graph it
// does nothing.
func (h *HNSW) Rebuild() {
	h.wmu.Lock()
	defer h.wmu.Unlock()
	if h.g != nil {
		h.writes++
		h.rebuild()
	}
}

// filterSample is how many live slots a filtered search asks the filter
// about to estimate the share of ids it lets through.
const filterSample = 256

// A walk through the graph compares about rate*ef/share vectors, where
// share is the part of the index the filter lets through. With M 16 the
// rate measured 8 to 18 on clustered data of 32 and 384 dimensions, from
// 30,000 to 200,000 vectors and shares from 1 to 1/100. Each index
// measures its own, as a moving average over its last 64 or so searches,
// starting from initialWalkRate.
const initialWalkRate = 16

// visitCost is what comparing one vector in a walk costs against
// comparing one in a scan, which reads memory in order: measured at 4 for
// 384 dimensions and 2.2 for 1024.
const visitCost = 3

func (h *HNSW) walkRate() float64 {
	if r := math.Float64frombits(h.rate.Load()); r > 0 {
		return r
	}
	return initialWalkRate
}

func (h *HNSW) noteWalk(visits, ef int, share float64) {
	r := float64(visits) * share / float64(ef)
	old := h.walkRate()
	// Racing updates may drop one sample; the average does not care.
	h.rate.Store(math.Float64bits(old + (r-old)/64))
}

// Search returns about the k vectors most similar to query that filter
// allows.
//
// A filtered search walks the graph through the vectors the filter
// refuses, so it compares about rate*EfSearch/share vectors, where share
// is the part of the index the filter lets through, estimated from a
// random sample of 256, and rate (about 16) is measured from the index's
// own searches. A scan asks the filter about every vector and compares
// only those it lets through. The search takes whichever should cost
// less, counting a comparison in a walk as three in a scan and a filter
// call as a quarter of one, and a walk that runs past twice its estimate
// stops and scans instead. Either way a narrow filter keeps its recall:
// the walk's measured recall at 10 stays at or above 0.95, and the scan
// is exact.
func (h *HNSW) Search(query []float32, k int, filter func(id string) bool) ([]Hit, error) {
	q, err := normalized(query, h.o.Dim)
	if err != nil {
		return nil, err
	}
	if k <= 0 {
		return nil, nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, g := h.s, h.g
	live := s.live()
	if g == nil || live == 0 {
		return hits(s, scan(s, q, k, filter)), nil
	}
	var accept func(uint32) bool
	if s.ndead > 0 || filter != nil {
		accept = func(x uint32) bool {
			return !s.dead[x] && (filter == nil || filter(s.ids[x]))
		}
	}
	ef := max(h.o.EfSearch, k)
	budget, share := 0, 1.0
	if filter != nil {
		pass, seen := sampleFilter(s, filter)
		if pass == 0 {
			return hits(s, scan(s, q, k, filter)), nil
		}
		share = float64(pass) / float64(seen)
		walk := h.walkRate() * float64(ef) / share
		scanCost := float64(live) * (share + 0.25)
		if visitCost*walk > scanCost {
			return hits(s, scan(s, q, k, filter)), nil
		}
		budget = int(2*walk) + ef
	}
	res, visits, ok := g.search(s, q, k, ef, accept, budget)
	if ok {
		h.noteWalk(visits, ef, share)
	}
	if !ok || len(res) < min(k, live) {
		res = scan(s, q, k, filter)
	}
	return hits(s, res), nil
}

// sampleFilter asks filter about up to filterSample live slots picked at
// random. A fixed stride would alias with filters that follow insertion
// order or the arithmetic of the ids.
func sampleFilter(s *store, filter func(string) bool) (pass, seen int) {
	n := s.n()
	for range filterSample {
		i := rand.IntN(n)
		if s.dead[i] {
			continue
		}
		seen++
		if filter(s.ids[i]) {
			pass++
		}
	}
	return pass, seen
}

// Len is the number of live vectors.
func (h *HNSW) Len() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.s.live()
}

// Dim is the dimension of the index.
func (h *HNSW) Dim() int { return h.o.Dim }

// Stats describes the index.
func (h *HNSW) Stats() Stats {
	h.mu.RLock()
	defer h.mu.RUnlock()
	st := Stats{
		Kind: "hnsw", Dim: h.o.Dim, Len: h.s.live(), Tombstones: h.s.ndead,
		Rebuilds: h.rebuilds, Int8: h.o.Int8, Bytes: h.s.bytes(),
		M: h.o.M, EfConstruction: h.o.EfConstruction, EfSearch: h.o.EfSearch,
		ExactBelow: h.o.ExactBelow, RebuildFraction: h.o.RebuildFraction,
	}
	if h.g != nil {
		st.Graph = true
		st.Levels = h.g.top + 1
		st.Bytes += h.g.bytes()
	}
	return st
}

// saveCopyMax bounds the copy Save makes of a store without a graph:
// a larger one is written under the writer's lock instead.
const saveCopyMax = 64 << 20

// Save writes a snapshot of the index, graph included, so Load needs no
// rebuild. Searches go on meanwhile, and writes wait only while a piece
// is copied, never for the disk: the ids, vectors and tombstones are
// those of the moment Save began, and the links of a later piece may show
// a write made since, less any link to a vector added after that moment.
//
// Without a graph a write changes vectors in place, so Save copies the
// store, up to 64 MiB of it (5,000 vectors of 1,024 dimensions are
// 20 MiB), and writes the copy; writes wait for the copy alone. A larger
// store (an ExactBelow set high) is written under the writer's lock, so
// that a snapshot never doubles it in memory: writes then wait for the
// disk.
func (h *HNSW) Save(w io.Writer, seq uint64) error {
	h.wmu.Lock()
	s, g := h.s, h.g
	if g == nil {
		if s.bytes() > saveCopyMax {
			defer h.wmu.Unlock()
			return save(w, kindHNSW, h.o, seq, saveView{s: *s, n: s.n(), ndead: s.ndead})
		}
		c := s.clone()
		h.wmu.Unlock()
		return save(w, kindHNSW, h.o, seq, saveView{s: *c, n: c.n(), ndead: c.ndead})
	}
	// With a graph a write appends a slot or marks one dead and never
	// changes the vector of a slot, so the slots below n can be read
	// without the lock once their tombstones are copied.
	v := saveView{
		s: *s, n: s.n(), ndead: s.ndead, g: g, entry: g.entry, top: g.top,
		lock: h.wmu.Lock, unlock: h.wmu.Unlock,
	}
	v.s.dead = slices.Clone(s.dead)
	h.wmu.Unlock()
	return save(w, kindHNSW, h.o, seq, v)
}
