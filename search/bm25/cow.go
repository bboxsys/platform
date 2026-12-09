package bm25

import "slices"

// How searches and writes share an index.
//
// A search reads a state: the records, the terms and their postings, the
// groups and the vocabulary as they were after some write. It takes the
// state with one atomic load and holds no lock while it runs, so it never
// waits for another search, and a write never waits for a search.
//
// The writer keeps its own state (Index.w) under Index.wmu and changes it
// in place until a reader asks for it. Then the writer's state is
// published as it is (a copy of the state's headers, Index.publish) and
// the epoch moves on, which freezes everything the state reaches: from
// then on the writer copies what it changes. What it copies is made in
// the new epoch and is its own to change in place until the next
// publication. The copies are per page of 64 terms, groups or words of
// the dead set, per term's lists of groups, and per map of group names
// and of vocabulary buckets, so a write after a search copies a few KiB
// per term it touches, and a bulk load with no search between its writes
// copies nothing.
//
// Some arrays are shared without a copy because the writer only appends
// to them: the records (state.docs), each posting list's arrays and each
// vocabulary bucket's. A state's slice headers end where that state
// ended, so a reader never reads what the writer appends after it, and
// the writer never writes below the end of any state's header: a list
// that is compacted is written to new arrays, and nothing is truncated
// and appended to again. The term ids map (state.termIDs) only grows
// between rebuilds; a reader ignores an id its state does not have.
//
// A rebuild (renumbering slots, dropping dead terms) writes a whole new
// state in the current epoch and shares nothing the old states hold but
// the records' immutable fields and the groups.

const (
	pageShift = 6
	pageLen   = 1 << pageShift
)

// page is pageLen elements of a paged array, owned by the writer while
// its epoch is the writer's.
type page[T any] struct {
	epoch uint64
	v     [pageLen]T
}

// paged is an array whose pages are copied on write: a state holds the
// directory, and a page or a directory of an earlier epoch is never
// written again.
type paged[T any] struct {
	dir   []*page[T]
	epoch uint64 // the epoch the directory was made in
	n     int
}

// at returns element i for reading.
func (p *paged[T]) at(i int) *T { return &p.dir[i>>pageShift].v[i&(pageLen-1)] }

// set returns element i for writing in epoch e, copying its page and the
// directory first when they belong to an earlier epoch.
func (p *paged[T]) set(i int, e uint64) *T {
	pi := i >> pageShift
	pg := p.dir[pi]
	if pg.epoch != e {
		p.ownDir(e)
		c := *pg
		c.epoch = e
		pg = &c
		p.dir[pi] = pg
	}
	return &pg.v[i&(pageLen-1)]
}

func (p *paged[T]) ownDir(e uint64) {
	if p.epoch != e {
		p.dir = slices.Clone(p.dir)
		p.epoch = e
	}
}

// push appends v in epoch e and returns its index. A new page is appended
// to the directory in place: no state's directory reaches that far.
func (p *paged[T]) push(v T, e uint64) int {
	i := p.n
	if i>>pageShift == len(p.dir) {
		p.dir = append(p.dir, &page[T]{epoch: e})
	}
	*p.set(i, e) = v
	p.n++
	return i
}

// isDead reports whether the record in the slot was removed in this state.
func (s *state) isDead(slot int32) bool {
	return *s.dead.at(int(slot >> 6))>>(uint32(slot)&63)&1 != 0
}

// publish gives readers the writer's state and moves the epoch on, which
// freezes what that state reaches. Called with wmu held.
func (ix *Index) publish() {
	s := ix.w
	ix.cur.Store(&s)
	ix.epoch++
	ix.dirty.Store(false)
}

// read returns the state a search reads: the last one published, after
// publishing the writer's when it holds a write readers have not seen.
// It waits only for a write in progress, never for a search.
func (ix *Index) read() *state {
	if ix.dirty.Load() {
		ix.wmu.Lock()
		if ix.dirty.Load() {
			ix.publish()
		}
		ix.wmu.Unlock()
	}
	return ix.cur.Load()
}
