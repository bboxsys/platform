package vector

import (
	"context"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"sync"
)

// graph is the HNSW structure over a store's slots (Malkov and Yashunin,
// arXiv:1603.09320), with the neighbour selection heuristic of hnswlib.
// The bottom layer's links are in chunked arenas of 2*M+1 words per slot
// (a count, then the links); the upper layers, which hold about one node
// in M, are in a map. Dead slots stay linked and are routed through, but
// never returned.
type graph struct {
	m, m0, efc int
	ml         float64
	levels     []uint8
	l0         [][]uint32
	up         map[uint32][]uint32
	entry      uint32
	top        int // highest layer, -1 while empty

	// locks guard link lists while several goroutines build a graph no
	// search can see yet (buildGraph); nil otherwise, when the index's
	// own locks are enough.
	locks []sync.Mutex
}

const lockStripes = 1 << 12

const maxLevel = 31

func newGraph(m, efc int) *graph {
	return &graph{
		m: m, m0: 2 * m, efc: efc,
		ml:  1 / math.Log(float64(m)),
		up:  map[uint32][]uint32{},
		top: -1,
	}
}

// drawLevel picks a new node's top layer: level l with probability
// about M^-l.
func (g *graph) drawLevel(rng *rand.Rand) int {
	l := int(-math.Log(1-rng.Float64()) * g.ml)
	return min(l, maxLevel)
}

func (g *graph) links(slot uint32, lvl int) []uint32 {
	if lvl == 0 {
		w := g.m0 + 1
		off := int(slot&chunkMask) * w
		b := g.l0[slot>>chunkBits][off : off+w]
		return b[1 : 1+b[0]]
	}
	u := g.up[slot]
	off := (lvl - 1) * (g.m + 1)
	return u[off+1 : off+1+int(u[off])]
}

func (g *graph) setLinks(slot uint32, lvl int, ns []uint32) {
	var b []uint32
	if lvl == 0 {
		w := g.m0 + 1
		off := int(slot&chunkMask) * w
		b = g.l0[slot>>chunkBits][off : off+w]
	} else {
		off := (lvl - 1) * (g.m + 1)
		b = g.up[slot][off : off+g.m+1]
	}
	b[0] = uint32(len(ns))
	copy(b[1:], ns)
}

// readLinks returns a slot's links: the graph's own slice, or while a
// parallel build runs a copy made into *buf under the slot's lock.
func (g *graph) readLinks(slot uint32, lvl int, buf *[]uint32) []uint32 {
	if g.locks == nil {
		return g.links(slot, lvl)
	}
	mu := &g.locks[slot&(lockStripes-1)]
	mu.Lock()
	*buf = append((*buf)[:0], g.links(slot, lvl)...)
	mu.Unlock()
	return *buf
}

// addNode makes room for slot, which must be the next slot, at level.
func (g *graph) addNode(slot uint32, level int) {
	if int(slot) != len(g.levels) {
		panic("vector: graph slots out of order")
	}
	if int(slot)&chunkMask == 0 {
		g.l0 = append(g.l0, make([]uint32, chunkSize*(g.m0+1)))
	}
	g.levels = append(g.levels, uint8(level))
	if level > 0 {
		g.up[slot] = make([]uint32, level*(g.m+1))
	}
}

// greedy walks one layer toward the target until no link is closer.
func (g *graph) greedy(sc *scratch, simTo func(uint32) float32, cur cand, lvl int) cand {
	for changed := true; changed; {
		changed = false
		for _, nb := range g.readLinks(cur.slot, lvl, &sc.buf) {
			if s := simTo(nb); s > cur.sim {
				cur = cand{s, nb}
				changed = true
			}
		}
	}
	return cur
}

// searchLayer is the beam search of one layer from ep, keeping the ef best
// slots that accept allows (all when nil). Slots accept refuses are still
// walked through. With budget > 0 it gives up after visiting that many
// slots and reports false. It returns the number of slots it compared.
func (g *graph) searchLayer(sc *scratch, n int, simTo func(uint32) float32, ep cand, ef, lvl int, accept func(uint32) bool, budget int) ([]cand, int, bool) {
	sc.vis.reset(n)
	sc.cands = sc.cands[:0]
	sc.res = sc.res[:0]
	sc.vis.visit(ep.slot)
	sc.cands.push(ep)
	if accept == nil || accept(ep.slot) {
		sc.res.push(ep)
	}
	visits := 1
	for len(sc.cands) > 0 {
		c := sc.cands.pop()
		if len(sc.res) >= ef && c.sim < sc.res[0].sim {
			break
		}
		for _, nb := range g.readLinks(c.slot, lvl, &sc.buf) {
			if sc.vis.visit(nb) {
				continue
			}
			visits++
			s := simTo(nb)
			if len(sc.res) < ef || s > sc.res[0].sim {
				sc.cands.push(cand{s, nb})
				if accept == nil || accept(nb) {
					sc.res.offer(cand{s, nb}, ef)
				}
			}
		}
		if budget > 0 && visits > budget {
			return nil, visits, false
		}
	}
	return sc.res.sorted(), visits, true
}

// search finds the k best slots for a normalized query, and says how
// many slots the bottom layer compared.
func (g *graph) search(s *store, q []float32, k, ef int, accept func(uint32) bool, budget int) ([]cand, int, bool) {
	if g.top < 0 {
		return nil, 0, true
	}
	simTo := func(x uint32) float32 { return s.simQ(q, x) }
	sc := getScratch(s.n())
	defer putScratch(sc)
	cur := cand{simTo(g.entry), g.entry}
	for l := g.top; l > 0; l-- {
		cur = g.greedy(sc, simTo, cur, l)
	}
	res, visits, ok := g.searchLayer(sc, s.n(), simTo, cur, max(ef, k), 0, accept, budget)
	if len(res) > k {
		res = res[:k]
	}
	return res, visits, ok
}

// selectNeighbors is hnswlib's heuristic: walking candidates from the
// closest, keep one only if it is closer to the base than to every one
// kept so far. It spreads the links over directions instead of spending
// them all inside one cluster. cs is sorted best first.
func selectNeighbors(cs []cand, m int, pair func(a, b uint32) float32) []uint32 {
	out := make([]uint32, 0, min(m, len(cs)))
	if len(cs) <= m {
		for _, c := range cs {
			out = append(out, c.slot)
		}
		return out
	}
	for _, c := range cs {
		if len(out) >= m {
			break
		}
		keep := true
		for _, r := range out {
			if pair(c.slot, r) > c.sim {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, c.slot)
		}
	}
	return out
}

// linkUpdate is a new link list for one slot in one layer.
type linkUpdate struct {
	slot  uint32
	lvl   int
	links []uint32
}

// insertPlan is everything a live insert changes, computed without
// touching the graph so searches can go on meanwhile.
type insertPlan struct {
	slot    uint32
	level   int
	own     [][]uint32 // the new node's links per layer
	updates []linkUpdate
}

// pairSim is the similarity of two slots, one of which may be the slot
// being inserted, whose vector v is not in the store yet.
func pairSim(s *store, slot uint32, v []float32) func(a, b uint32) float32 {
	return func(a, b uint32) float32 {
		switch slot {
		case a:
			return s.simQ(v, b)
		case b:
			return s.simQ(v, a)
		}
		return s.sim(a, b)
	}
}

// prune returns e's links with slot added, cut back to mmax by the
// heuristic when full. simE is the similarity of e and slot.
func prune(s *store, e uint32, old []uint32, slot uint32, simE float32, mmax int, pair func(a, b uint32) float32, cs []cand) ([]uint32, []cand) {
	if len(old) < mmax {
		return append(slices.Clip(old), slot), cs
	}
	cs = append(cs[:0], cand{simE, slot})
	for _, x := range old {
		cs = append(cs, cand{s.sim(e, x), x})
	}
	slices.SortFunc(cs, func(a, b cand) int {
		if better(a, b) {
			return -1
		}
		if better(b, a) {
			return 1
		}
		return 0
	})
	return selectNeighbors(cs, mmax, pair), cs
}

// descend walks from the entry point down to layer level+1 and returns
// the closest slot found there.
func (g *graph) descend(sc *scratch, simTo func(uint32) float32, entry uint32, top, level int) cand {
	cur := cand{simTo(entry), entry}
	for l := top; l > level; l-- {
		cur = g.greedy(sc, simTo, cur, l)
	}
	return cur
}

// plan computes the live insert of slot, the next slot to be appended to
// the store, with normalized vector v at level. Only the index's single
// writer changes the graph, so the state it reads cannot move before
// apply.
func (g *graph) plan(s *store, slot uint32, v []float32, level int) insertPlan {
	p := insertPlan{slot: slot, level: level, own: make([][]uint32, level+1)}
	if g.top < 0 {
		return p
	}
	simTo := func(x uint32) float32 { return s.simQ(v, x) }
	pair := pairSim(s, slot, v)
	n := max(s.n(), int(slot)+1)
	sc := getScratch(n)
	defer putScratch(sc)
	cur := g.descend(sc, simTo, g.entry, g.top, level)
	var cs []cand
	for l := min(level, g.top); l >= 0; l-- {
		w, _, _ := g.searchLayer(sc, n, simTo, cur, g.efc, l, nil, 0)
		sel := selectNeighbors(w, g.m, pair)
		p.own[l] = sel
		mmax := g.mmax(l)
		for _, e := range sel {
			var nl []uint32
			nl, cs = prune(s, e, g.links(e, l), slot, simIn(w, e), mmax, pair, cs)
			p.updates = append(p.updates, linkUpdate{e, l, nl})
		}
		cur = w[0]
	}
	return p
}

func (g *graph) mmax(l int) int {
	if l == 0 {
		return g.m0
	}
	return g.m
}

// simIn finds e's similarity in a search result that holds it.
func simIn(w []cand, e uint32) float32 {
	for _, c := range w {
		if c.slot == e {
			return c.sim
		}
	}
	panic("vector: selected neighbour missing from its search")
}

// apply writes a plan into the graph.
func (g *graph) apply(p insertPlan) {
	g.addNode(p.slot, p.level)
	for l, ns := range p.own {
		if len(ns) > 0 {
			g.setLinks(p.slot, l, ns)
		}
	}
	for _, u := range p.updates {
		g.setLinks(u.slot, u.lvl, u.links)
	}
	if p.level > g.top {
		g.top = p.level
		g.entry = p.slot
	}
}

// builder links the slots of a store into a graph whose nodes already
// exist (addNode was called for every slot), from one goroutine or
// several. With several, g.locks guard the link lists and epMu the entry
// point, as in hnswlib.
type builder struct {
	g    *graph
	s    *store
	epMu sync.Mutex
}

func (b *builder) insert(slot uint32, sc *scratch, cs []cand) []cand {
	g, s := b.g, b.s
	v := s.vector(slot)
	level := int(g.levels[slot])
	simTo := func(x uint32) float32 { return s.simQ(v, x) }
	pair := pairSim(s, slot, v)

	b.epMu.Lock()
	entry, top := g.entry, g.top
	if level <= top {
		b.epMu.Unlock()
	} else {
		// A new top layer: hold the entry point until this node is linked,
		// as hnswlib does; it happens about once per M^level inserts.
		defer b.epMu.Unlock()
	}
	if top >= 0 {
		cur := g.descend(sc, simTo, entry, top, level)
		for l := min(level, top); l >= 0; l-- {
			w, _, _ := g.searchLayer(sc, s.n(), simTo, cur, g.efc, l, nil, 0)
			sel := selectNeighbors(w, g.m, pair)
			b.lock(slot)
			g.setLinks(slot, l, sel)
			b.unlock(slot)
			for _, e := range sel {
				b.lock(e)
				var nl []uint32
				nl, cs = prune(s, e, g.links(e, l), slot, simIn(w, e), g.mmax(l), pair, cs)
				g.setLinks(e, l, nl)
				b.unlock(e)
			}
			cur = w[0]
		}
	}
	if level > top {
		g.entry, g.top = slot, level
	}
	return cs
}

func (b *builder) lock(slot uint32) {
	if b.g.locks != nil {
		b.g.locks[slot&(lockStripes-1)].Lock()
	}
}

func (b *builder) unlock(slot uint32) {
	if b.g.locks != nil {
		b.g.locks[slot&(lockStripes-1)].Unlock()
	}
}

// parallelBelow is the size under which a build stays on one goroutine.
const parallelBelow = 2048

// buildGraph links every live slot of s. Levels are drawn in slot order
// from rng. With parallel set and enough slots the inserts run on
// GOMAXPROCS goroutines, which is several times faster but makes the
// links depend on scheduling; otherwise they run in slot order and the
// graph is the same for the same rng. Dead slots get an empty node, so
// slots and nodes stay aligned.
func buildGraph(s *store, m, efc int, rng *rand.Rand, parallel bool) *graph {
	g, _ := buildGraphContext(context.Background(), s, m, efc, rng, parallel)
	return g
}

// buildGraphContext is buildGraph that checks ctx before each insert and
// gives up once it ends: it returns nil and ctx's error, and the store is
// untouched. A context that cannot end costs no check.
func buildGraphContext(ctx context.Context, s *store, m, efc int, rng *rand.Rand, parallel bool) (*graph, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	check := ctx.Done() != nil
	ended := func() bool { return check && ctx.Err() != nil }
	g := newGraph(m, efc)
	n := s.n()
	for slot := range n {
		level := 0
		if !s.dead[slot] {
			level = g.drawLevel(rng)
		}
		g.addNode(uint32(slot), level)
	}
	b := &builder{g: g, s: s}
	workers := runtime.GOMAXPROCS(0)
	if !parallel || workers < 2 || n < parallelBelow {
		sc := getScratch(n)
		defer putScratch(sc)
		var cs []cand
		for slot := range n {
			if s.dead[slot] {
				continue
			}
			if ended() {
				return nil, ctx.Err()
			}
			cs = b.insert(uint32(slot), sc, cs)
		}
		return g, nil
	}
	// The first slots go in alone, so the workers start from a graph and
	// not from one node they would all crowd around.
	next := 0
	sc := getScratch(n)
	var cs []cand
	for ; next < n && next < 256; next++ {
		if s.dead[next] {
			continue
		}
		if ended() {
			putScratch(sc)
			return nil, ctx.Err()
		}
		cs = b.insert(uint32(next), sc, cs)
	}
	putScratch(sc)
	g.locks = make([]sync.Mutex, lockStripes)
	var mu sync.Mutex
	take := func() (int, int) {
		mu.Lock()
		defer mu.Unlock()
		from := next
		next = min(next+64, n)
		return from, next
	}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			sc := getScratch(n)
			defer putScratch(sc)
			var cs []cand
			for {
				from, to := take()
				if from >= to {
					return
				}
				for slot := from; slot < to; slot++ {
					if s.dead[slot] {
						continue
					}
					if ended() {
						return
					}
					cs = b.insert(uint32(slot), sc, cs)
				}
			}
		})
	}
	wg.Wait()
	g.locks = nil
	if err := ctx.Err(); check && err != nil {
		return nil, err
	}
	return g, nil
}

// bytes estimates the memory the graph holds.
func (g *graph) bytes() int64 {
	b := int64(cap(g.levels)) + int64(len(g.l0))*chunkSize*int64(g.m0+1)*4
	for _, u := range g.up {
		b += int64(cap(u))*4 + 60
	}
	return b
}
