package vector

import "sync"

// cand is a slot and its similarity to the vector being searched for.
type cand struct {
	sim  float32
	slot uint32
}

// better orders by similarity, then by slot so results are stable.
func better(a, b cand) bool {
	if a.sim != b.sim {
		return a.sim > b.sim
	}
	return a.slot < b.slot
}

// bestHeap pops the most similar candidate first.
type bestHeap []cand

func (h *bestHeap) push(c cand) {
	*h = append(*h, c)
	a := *h
	i := len(a) - 1
	for i > 0 {
		p := (i - 1) / 2
		if !better(a[i], a[p]) {
			break
		}
		a[i], a[p] = a[p], a[i]
		i = p
	}
}

func (h *bestHeap) pop() cand {
	a := *h
	top := a[0]
	n := len(a) - 1
	a[0] = a[n]
	*h = a[:n]
	a = a[:n]
	i := 0
	for {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && better(a[l], a[m]) {
			m = l
		}
		if r < n && better(a[r], a[m]) {
			m = r
		}
		if m == i {
			break
		}
		a[i], a[m] = a[m], a[i]
		i = m
	}
	return top
}

// worstHeap keeps the best n candidates seen, with the worst on top.
type worstHeap []cand

func (h *worstHeap) push(c cand) {
	*h = append(*h, c)
	a := *h
	i := len(a) - 1
	for i > 0 {
		p := (i - 1) / 2
		if !better(a[p], a[i]) {
			break
		}
		a[i], a[p] = a[p], a[i]
		i = p
	}
}

func (h *worstHeap) pop() cand {
	a := *h
	top := a[0]
	n := len(a) - 1
	a[0] = a[n]
	*h = a[:n]
	a = a[:n]
	i := 0
	for {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && better(a[m], a[l]) {
			m = l
		}
		if r < n && better(a[m], a[r]) {
			m = r
		}
		if m == i {
			break
		}
		a[i], a[m] = a[m], a[i]
		i = m
	}
	return top
}

// offer adds c when the heap holds fewer than n or c beats the worst.
func (h *worstHeap) offer(c cand, n int) {
	if len(*h) < n {
		h.push(c)
		return
	}
	if better(c, (*h)[0]) {
		(*h)[0] = c
		h.fix()
	}
}

func (h *worstHeap) fix() {
	a := *h
	n := len(a)
	i := 0
	for {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && better(a[m], a[l]) {
			m = l
		}
		if r < n && better(a[m], a[r]) {
			m = r
		}
		if m == i {
			return
		}
		a[i], a[m] = a[m], a[i]
		i = m
	}
}

// sorted empties the heap into a slice, best first.
func (h *worstHeap) sorted() []cand {
	out := make([]cand, len(*h))
	for i := len(out) - 1; i >= 0; i-- {
		out[i] = h.pop()
	}
	return out
}

// visited marks slots seen by one search. A mark is the generation of
// the search, so starting another search costs nothing.
type visited struct {
	gen   uint32
	marks []uint32
}

func (v *visited) reset(n int) {
	if len(v.marks) < n {
		v.marks = make([]uint32, n+n/4)
		v.gen = 0
	}
	v.gen++
	if v.gen == 0 {
		clear(v.marks)
		v.gen = 1
	}
}

// visit marks slot and reports whether it was already marked.
func (v *visited) visit(slot uint32) bool {
	if v.marks[slot] == v.gen {
		return true
	}
	v.marks[slot] = v.gen
	return false
}

// scratch holds the buffers of one search.
type scratch struct {
	vis   *visited
	cands bestHeap
	res   worstHeap
	buf   []uint32 // links copied during a parallel build
}

var scratchPool = sync.Pool{New: func() any { return &scratch{vis: new(visited)} }}

func getScratch(n int) *scratch {
	sc := scratchPool.Get().(*scratch)
	sc.vis.reset(n)
	sc.cands = sc.cands[:0]
	sc.res = sc.res[:0]
	return sc
}

func putScratch(sc *scratch) {
	if cap(sc.vis.marks) > 1<<24 {
		// Keep the pool from pinning the marks of a very large index
		// forever; the next search allocates them again.
		sc.vis = new(visited)
	}
	scratchPool.Put(sc)
}
