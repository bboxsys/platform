package bm25

import (
	"math"
	"sort"
	"strings"
	"sync"
)

// Match says how records that match only some of a query's clauses rank.
type Match int

const (
	// AllFirst ranks records that match every positive clause ahead of
	// records that match some, each group by score. It is what
	// PostgreSQL-backed search with an AND query and an OR fallback does.
	AllFirst Match = iota
	// All returns only records that match every positive clause.
	All
	// Any ranks every record that matches a clause by score alone, as
	// plain BM25 does.
	Any
)

// SearchOptions narrows and shapes a search.
type SearchOptions struct {
	// Limit is the most hits returned; 0 or less returns every match.
	Limit int
	// Filter, when set, is asked once per matching record and drops the
	// records it refuses: a caller's scopes, sources or time range. It
	// runs while the index is read-locked and must not call the index.
	Filter func(id string) bool
	// Match is how partial matches rank; AllFirst by default.
	Match Match
	// ExpandBelow turns on misspelling expansion: when fewer than this
	// many records match and the query excludes nothing, every plain term
	// of four runes or more also matches the vocabulary words within
	// MaxEdits of it (at most eight per term, closest first), and the
	// search runs again. A record matched through such a word scores
	// 1/(1+edits) of what the word would score, so exact matches stay
	// ahead. 0 turns expansion off.
	ExpandBelow int
}

// Hit is one search result.
type Hit struct {
	ID string
	// Score is the BM25 score: the sum over matching clauses, a phrase
	// counted by its occurrences. It orders hits within a group and means
	// nothing across indexes.
	Score float64
	// All is true when the record matched every positive clause.
	All bool
}

// Result is what a search found.
type Result struct {
	// Hits are the best matches, best first: grouped as SearchOptions.Match
	// says, then by score, then by id.
	Hits []Hit
	// Total is the number of matching records before the limit.
	Total int
	// Expanded maps each query term that misspelling expansion widened to
	// the vocabulary words it added. Nil when expansion did not run or
	// found nothing.
	Expanded map[string][]string
}

type evalAlt struct {
	phrase Phrase
	factor float64
}

type evalClause []evalAlt

type candidate struct {
	slot  int32
	score float64
	all   bool
}

type slotTF struct {
	slot int32
	tf   float32
}

// scratch holds a search's per-record arrays, sized by slots and reused
// through a pool; only the touched entries are reset after use.
type scratch struct {
	score   []float64
	mask    []uint64
	excl    []bool
	filt    []int8 // 0 not asked, 1 kept, 2 refused
	touched []int32
	exclSet []int32
	filtSet []int32
	pairs   []slotTF
	pos     [][]uint32
}

var scratchPool = sync.Pool{New: func() any { return &scratch{} }}

func getScratch(n int) *scratch {
	s := scratchPool.Get().(*scratch)
	if cap(s.score) < n {
		s.score = make([]float64, n)
		s.mask = make([]uint64, n)
		s.excl = make([]bool, n)
		s.filt = make([]int8, n)
	}
	s.score, s.mask, s.excl, s.filt = s.score[:n], s.mask[:n], s.excl[:n], s.filt[:n]
	return s
}

func (s *scratch) resetTouched() {
	for _, t := range s.touched {
		s.score[t] = 0
		s.mask[t] = 0
	}
	s.touched = s.touched[:0]
}

func (s *scratch) release() {
	s.resetTouched()
	for _, t := range s.exclSet {
		s.excl[t] = false
	}
	for _, t := range s.filtSet {
		s.filt[t] = 0
	}
	s.exclSet, s.filtSet = s.exclSet[:0], s.filtSet[:0]
	scratchPool.Put(s)
}

// Search runs a query. A query without a positive clause matches nothing.
func (ix *Index) Search(q Query, o SearchOptions) Result {
	var pos []evalClause
	var neg []Phrase
	for _, c := range q.Clauses {
		var alts evalClause
		for _, p := range c.Any {
			if p = normalize(p); len(p) > 0 {
				alts = append(alts, evalAlt{phrase: p, factor: 1})
			}
		}
		if len(alts) == 0 {
			continue
		}
		if c.Not {
			for _, a := range alts {
				neg = append(neg, a.phrase)
			}
		} else if len(pos) < MaxClauses {
			pos = append(pos, alts)
		}
	}
	if len(pos) == 0 {
		return Result{}
	}

	ix.mu.RLock()
	defer ix.mu.RUnlock()
	if ix.live == 0 {
		return Result{}
	}
	s := getScratch(len(ix.docs))
	defer s.release()

	for _, p := range neg {
		s.pairs = ix.match(p, s.pairs[:0], s)
		for _, m := range s.pairs {
			if !s.excl[m.slot] {
				s.excl[m.slot] = true
				s.exclSet = append(s.exclSet, m.slot)
			}
		}
	}

	var res Result
	cands := ix.evaluate(pos, o, s)
	if o.ExpandBelow > 0 && len(cands) < o.ExpandBelow && len(neg) == 0 {
		if wider, expanded := ix.expand(pos); expanded != nil {
			s.resetTouched()
			cands = ix.evaluate(wider, o, s)
			res.Expanded = expanded
		}
	}
	res.Total = len(cands)
	cands = ix.top(cands, o)
	res.Hits = make([]Hit, len(cands))
	for i, c := range cands {
		res.Hits[i] = Hit{ID: ix.docs[c.slot].id, Score: c.score, All: c.all}
	}
	return res
}

// normalize drops empty terms and makes positions start at 0.
func normalize(p Phrase) Phrase {
	out := make(Phrase, 0, len(p))
	base := math.MaxInt
	for _, t := range p {
		if t.Term != "" {
			out = append(out, t)
			base = min(base, t.Pos)
		}
	}
	for i := range out {
		out[i].Pos -= base
	}
	return out
}

// evaluate scores every record matching a positive clause, drops excluded
// and filtered records, and returns the candidates the Match mode keeps.
func (ix *Index) evaluate(clauses []evalClause, o SearchOptions, s *scratch) []candidate {
	n := float64(ix.live)
	avg := ix.avgLen()
	for ci, c := range clauses {
		bit := uint64(1) << ci
		for _, a := range c {
			s.pairs = ix.match(a.phrase, s.pairs[:0], s)
			if len(s.pairs) == 0 {
				continue
			}
			df := float64(len(s.pairs))
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			for _, m := range s.pairs {
				if s.excl[m.slot] {
					continue
				}
				if s.mask[m.slot] == 0 {
					s.touched = append(s.touched, m.slot)
				}
				s.mask[m.slot] |= bit
				tf := float64(m.tf)
				norm := ix.k1 * (1 - ix.b + ix.b*ix.docs[m.slot].length/avg)
				s.score[m.slot] += a.factor * idf * tf * (ix.k1 + 1) / (tf + norm)
			}
		}
	}
	full := uint64(1)<<len(clauses) - 1
	if len(clauses) == 64 {
		full = math.MaxUint64
	}
	cands := make([]candidate, 0, len(s.touched))
	for _, slot := range s.touched {
		all := s.mask[slot] == full
		if o.Match == All && !all {
			continue
		}
		if o.Filter != nil {
			if s.filt[slot] == 0 {
				s.filt[slot] = 2
				if o.Filter(ix.docs[slot].id) {
					s.filt[slot] = 1
				}
				s.filtSet = append(s.filtSet, slot)
			}
			if s.filt[slot] == 2 {
				continue
			}
		}
		cands = append(cands, candidate{slot: slot, score: s.score[slot], all: all})
	}
	return cands
}

// match appends every live record containing the phrase, with the
// phrase's weighted frequency in it, in slot order. Its length is the
// phrase's document frequency.
func (ix *Index) match(p Phrase, out []slotTF, s *scratch) []slotTF {
	if len(p) == 1 {
		tid, ok := ix.termIDs[p[0].Term]
		if !ok {
			return out
		}
		l := &ix.terms[tid].list
		for i, slot := range l.slots {
			if ix.docs[slot].live {
				out = append(out, slotTF{slot: slot, tf: l.tf[i]})
			}
		}
		return out
	}

	// Distinct terms of the phrase, each with its list and a cursor.
	type src struct {
		l      *postings
		cursor int
		at     int // entry of the current record
	}
	var srcs []src
	which := make([]int, len(p)) // token -> source
	byTerm := map[string]int{}
	for i, t := range p {
		j, ok := byTerm[t.Term]
		if !ok {
			tid, ok := ix.termIDs[t.Term]
			if !ok {
				return out
			}
			j = len(srcs)
			byTerm[t.Term] = j
			srcs = append(srcs, src{l: &ix.terms[tid].list})
		}
		which[i] = j
	}
	driver := 0
	for j := range srcs {
		if len(srcs[j].l.slots) < len(srcs[driver].l.slots) {
			driver = j
		}
	}
	anchor := 0 // a token at relative position 0
	for i, t := range p {
		if t.Pos == 0 {
			anchor = i
			break
		}
	}
	for len(s.pos) < len(srcs) {
		s.pos = append(s.pos, nil)
	}

	dl := srcs[driver].l
next:
	for di, slot := range dl.slots {
		d := &ix.docs[slot]
		if !d.live {
			continue
		}
		for j := range srcs {
			if j == driver {
				srcs[j].at = di
				continue
			}
			sl := srcs[j].l.slots
			c := srcs[j].cursor
			k := c + sort.Search(len(sl)-c, func(k int) bool { return sl[c+k] >= slot })
			srcs[j].cursor = k
			if k == len(sl) || sl[k] != slot {
				continue next
			}
			srcs[j].at = k
		}
		for j := range srcs {
			s.pos[j] = srcs[j].l.positions(srcs[j].at, s.pos[j])
		}
		var tf float32
	anchors:
		for _, a := range s.pos[which[anchor]] {
			field := a >> posBits
			for i, t := range p {
				want := a + uint32(t.Pos)
				if want>>posBits != field {
					continue anchors
				}
				if _, found := sort.Find(len(s.pos[which[i]]), func(k int) int {
					v := s.pos[which[i]][k]
					switch {
					case want < v:
						return -1
					case want > v:
						return 1
					}
					return 0
				}); !found {
					continue anchors
				}
			}
			tf += d.weights[field]
		}
		if tf > 0 {
			out = append(out, slotTF{slot: slot, tf: tf})
		}
	}
	return out
}

// expand widens each plain term of the positive clauses with its
// vocabulary variants. It returns nil maps when nothing was added.
func (ix *Index) expand(clauses []evalClause) ([]evalClause, map[string][]string) {
	var expanded map[string][]string
	out := make([]evalClause, len(clauses))
	for ci, c := range clauses {
		out[ci] = append(evalClause(nil), c...)
		have := map[string]bool{}
		for _, a := range c {
			if len(a.phrase) == 1 {
				have[a.phrase[0].Term] = true
			}
		}
		for _, a := range c {
			if len(a.phrase) != 1 {
				continue
			}
			word := a.phrase[0].Term
			for _, v := range ix.variants(word) {
				text := ix.terms[v.tid].text
				if have[text] {
					continue
				}
				have[text] = true
				out[ci] = append(out[ci], evalAlt{phrase: Phrase{{Term: text}}, factor: a.factor / float64(1+v.dist)})
				if expanded == nil {
					expanded = map[string][]string{}
				}
				expanded[word] = append(expanded[word], text)
			}
		}
	}
	if expanded == nil {
		return nil, nil
	}
	return out, expanded
}

// top orders the candidates and keeps the limit, with a bounded heap when
// the limit is much smaller than the candidates.
func (ix *Index) top(cands []candidate, o SearchOptions) []candidate {
	better := func(a, b candidate) bool {
		if o.Match == AllFirst && a.all != b.all {
			return a.all
		}
		if a.score != b.score {
			return a.score > b.score
		}
		return strings.Compare(ix.docs[a.slot].id, ix.docs[b.slot].id) < 0
	}
	k := o.Limit
	if k <= 0 || k >= len(cands) {
		sort.Slice(cands, func(i, j int) bool { return better(cands[i], cands[j]) })
		return cands
	}
	// h is a heap whose root is the worst of the best k so far.
	h := make([]candidate, 0, k)
	worse := func(i, j int) bool { return better(h[j], h[i]) }
	down := func(i int) {
		for {
			l := 2*i + 1
			if l >= len(h) {
				return
			}
			w := l
			if r := l + 1; r < len(h) && worse(r, l) {
				w = r
			}
			if !worse(w, i) {
				return
			}
			h[i], h[w] = h[w], h[i]
			i = w
		}
	}
	for _, c := range cands {
		if len(h) < k {
			h = append(h, c)
			for i := len(h) - 1; i > 0; {
				p := (i - 1) / 2
				if !worse(i, p) {
					break
				}
				h[i], h[p] = h[p], h[i]
				i = p
			}
			continue
		}
		if better(c, h[0]) {
			h[0] = c
			down(0)
		}
	}
	sort.Slice(h, func(i, j int) bool { return better(h[i], h[j]) })
	return h
}
