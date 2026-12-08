// Package bm25 is an in-memory keyword index over generic records: an id
// and a few weighted text fields. It ranks by BM25 (Okapi, with field
// weights applied to term frequencies and record lengths, as BM25F does),
// keeps term positions so quoted phrases match, reads queries the way
// PostgreSQL's websearch_to_tsquery does (terms, "phrases", -exclusions,
// "or"), ranks records that match every term ahead of records that match
// some, and expands a misspelled query word to the words of the index
// within one or two edits when few records match.
//
// The package knows nothing about what a record is. A caller keeps its
// own map from record id to whatever the record stands for, and narrows a
// search with a filter callback.
//
// A record may name a group. The index keeps its statistics (record
// counts, lengths, document frequencies) per group, and a search given a
// set of groups sees only their records: it scores, counts, filters and
// corrects spelling as an index of those records alone would. A caller
// whose readers may see only part of an index (Brian: the scopes of an
// account) puts each part in its own group.
//
// An Index is safe for concurrent use: searches run in parallel and a
// writer (Add, Remove) waits for them.
package bm25

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// Field is one weighted text of a record. A heavier field counts its terms
// more and its length more, so a title weighted 3 is like the title
// written three times. Weight 0 or less counts as 1.
type Field struct {
	Text   string
	Weight float64
}

// Record is what an index holds: an id and its fields. Positions are kept
// per field, so a phrase never spans two fields.
type Record struct {
	ID     string
	Fields []Field
	// Group is the set of records whose statistics a search may see
	// together (Brian: the scope). "" is a group like any other.
	Group string
}

// MaxFields is the most fields a record may have.
const MaxFields = 256

// MaxGroups is the most distinct groups an index holds; Add fails past it.
// A group whose last record is removed no longer counts.
const MaxGroups = 65535

// Options configures an index. The zero value is the default tokenizer and
// the usual BM25 constants.
type Options struct {
	// Tokenizer splits records and queries into terms; Tokenize when nil.
	Tokenizer Tokenizer
	// K1 is the term frequency saturation, 1.2 when 0.
	K1 float64
	// B is the length normalization, 0.75 when 0. Use a tiny positive
	// value to turn it off.
	B float64
}

// Positions are packed as field<<posBits | position, so one sorted list
// holds every field and consecutive positions of one field differ by one.
const (
	posBits = 24
	posMax  = 1<<posBits - 1
)

// Index is an in-memory BM25 index. The zero value is not usable; call New.
type Index struct {
	mu  sync.RWMutex
	tok Tokenizer
	k1  float64
	b   float64

	ids       map[string]int32 // live record id -> slot
	docs      []doc            // by slot; slots only grow until renumber
	live      int
	deadSlots int
	totalLen  lengthSum

	groups     []group // by group id; an id is free while its group is empty
	groupIDs   map[string]uint16
	freeGroups []uint16

	terms     []term // by term id
	termIDs   map[string]int32
	freeTerms []int32
	vocab     map[int]*bucket // rune length -> words of that length
}

type doc struct {
	id      string
	length  float64
	weights []float32 // per field
	terms   []int32   // distinct term ids
	group   uint16
	live    bool
}

// group is the statistics of one group's live records.
type group struct {
	name     string
	live     int
	totalLen lengthSum
}

// lengthSum is a running total of record lengths, kept with Neumaier's
// compensation so that a long record added and removed again leaves the
// total of the others as an index of those records alone would have it,
// not short of the bits the long one's addition rounded away.
type lengthSum struct {
	sum, comp float64
}

func (s *lengthSum) add(v float64) {
	t := s.sum + v
	if math.Abs(s.sum) >= math.Abs(v) {
		s.comp += (s.sum - t) + v
	} else {
		s.comp += (v - t) + s.sum
	}
	s.sum = t
}

func (s lengthSum) value() float64 { return s.sum + s.comp }

type term struct {
	text  string
	runes int   // rune count, the vocabulary bucket
	bpos  int32 // position in the bucket
	used  bool
	df    int         // live records holding the term, in every group
	lists []groupList // one per group holding the term, by group id
}

// groupList is a term's postings in one group.
type groupList struct {
	group uint16
	postings
}

// find returns the position of the group's list in t.lists, or where it
// would go.
func (t *term) find(g uint16) (int, bool) {
	if len(t.lists) == 1 && t.lists[0].group == g {
		return 0, true // most terms are in one group
	}
	return slices.BinarySearchFunc(t.lists, g, func(l groupList, g uint16) int { return int(l.group) - int(g) })
}

// listLocked returns the term's list of the group, adding an empty one
// when there is none.
func (t *term) listLocked(g uint16) *postings {
	i, ok := t.find(g)
	if !ok {
		t.lists = slices.Insert(t.lists, i, groupList{group: g})
	}
	return &t.lists[i].postings
}

// postings is one term's records in slot order. Records are appended with
// a new slot, so the order holds without sorting; a removed record stays
// as a dead entry until the list or the index is compacted.
type postings struct {
	slots []int32
	tf    []float32 // weighted term frequency
	ends  []uint32  // end offset of each entry's positions in pos
	pos   []byte    // uvarint deltas of packed positions
	dead  int
}

func (p *postings) docFreq() int { return len(p.slots) - p.dead }

func (p *postings) positions(i int, buf []uint32) []uint32 {
	start := uint32(0)
	if i > 0 {
		start = p.ends[i-1]
	}
	b := p.pos[start:p.ends[i]]
	buf = buf[:0]
	prev := uint32(0)
	for len(b) > 0 {
		v, n := binary.Uvarint(b)
		b = b[n:]
		prev += uint32(v)
		buf = append(buf, prev)
	}
	return buf
}

// New returns an empty index.
func New(o Options) *Index {
	ix := &Index{
		tok:      o.Tokenizer,
		k1:       o.K1,
		b:        o.B,
		ids:      map[string]int32{},
		termIDs:  map[string]int32{},
		vocab:    map[int]*bucket{},
		groupIDs: map[string]uint16{},
	}
	if ix.tok == nil {
		ix.tok = Tokenize
	}
	if ix.k1 == 0 {
		ix.k1 = 1.2
	}
	if ix.b == 0 {
		ix.b = 0.75
	}
	return ix
}

// Parse reads a query with the index's tokenizer; see the package-level
// Parse.
func (ix *Index) Parse(text string) Query { return Parse(text, ix.tok) }

// Tokenize splits text with the index's tokenizer.
func (ix *Index) Tokenize(text string) []Token { return ix.tok(text) }

type pendingTerm struct {
	text string
	tf   float32
	pos  []uint32
	enc  []byte
}

// Add indexes a record, replacing the record with the same id if there is
// one, its group included: a record that moves to another group takes its
// statistics with it. Tokenizing happens before the index is locked. Add
// fails, changing nothing, when the record's group would be one more than
// MaxGroups.
func (ix *Index) Add(r Record) error {
	if r.ID == "" {
		return errors.New("bm25: record id is empty")
	}
	if len(r.Fields) > MaxFields {
		return fmt.Errorf("bm25: record %q has %d fields, more than %d", r.ID, len(r.Fields), MaxFields)
	}
	weights := make([]float32, len(r.Fields))
	byText := map[string]int{}
	var pending []pendingTerm
	length := 0.0
	for f, field := range r.Fields {
		w := field.Weight
		if w <= 0 {
			w = 1
		}
		weights[f] = float32(w)
		for _, t := range ix.tok(field.Text) {
			if t.Term == "" {
				continue
			}
			p := t.Pos
			if p < 0 {
				p = 0
			} else if p > posMax {
				p = posMax
			}
			i, ok := byText[t.Term]
			if !ok {
				i = len(pending)
				byText[t.Term] = i
				pending = append(pending, pendingTerm{text: t.Term})
			}
			pending[i].tf += float32(w)
			pending[i].pos = append(pending[i].pos, uint32(f)<<posBits|uint32(p))
			length += w
		}
	}
	for i := range pending {
		pt := &pending[i]
		slices.Sort(pt.pos)
		pt.pos = slices.Compact(pt.pos)
		prev := uint32(0)
		for _, p := range pt.pos {
			pt.enc = binary.AppendUvarint(pt.enc, uint64(p-prev))
			prev = p
		}
	}

	ix.mu.Lock()
	defer ix.mu.Unlock()
	old, replacing := ix.ids[r.ID]
	if _, ok := ix.groupIDs[r.Group]; !ok && len(ix.groupIDs) >= MaxGroups {
		// Only the removal of the record replaced, the last of its
		// group, makes room.
		if !replacing || ix.groups[ix.docs[old].group].live > 1 {
			return fmt.Errorf("bm25: record %q would make more than %d groups", r.ID, MaxGroups)
		}
	}
	if replacing {
		ix.removeLocked(old)
	}
	// Looked up after the removal, which frees the group it emptied.
	gid := ix.groupLocked(r.Group)
	slot := int32(len(ix.docs))
	d := doc{id: r.ID, length: length, weights: weights, live: true, group: gid, terms: make([]int32, 0, len(pending))}
	for i := range pending {
		pt := &pending[i]
		tid := ix.termLocked(pt.text)
		t := &ix.terms[tid]
		t.df++
		l := t.listLocked(gid)
		l.slots = append(l.slots, slot)
		l.tf = append(l.tf, pt.tf)
		l.pos = append(l.pos, pt.enc...)
		l.ends = append(l.ends, uint32(len(l.pos)))
		d.terms = append(d.terms, tid)
	}
	ix.docs = append(ix.docs, d)
	ix.ids[r.ID] = slot
	ix.live++
	ix.totalLen.add(length)
	g := &ix.groups[gid]
	g.live++
	g.totalLen.add(length)
	return nil
}

// groupLocked returns the id of a group, adding it when it is new.
func (ix *Index) groupLocked(name string) uint16 {
	if gid, ok := ix.groupIDs[name]; ok {
		return gid
	}
	var gid uint16
	if n := len(ix.freeGroups); n > 0 {
		gid = ix.freeGroups[n-1]
		ix.freeGroups = ix.freeGroups[:n-1]
	} else {
		gid = uint16(len(ix.groups))
		ix.groups = append(ix.groups, group{})
	}
	ix.groups[gid] = group{name: strings.Clone(name)}
	ix.groupIDs[ix.groups[gid].name] = gid
	return gid
}

// Remove drops the record with the given id and reports whether there was
// one.
func (ix *Index) Remove(id string) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	slot, ok := ix.ids[id]
	if !ok {
		return false
	}
	ix.removeLocked(slot)
	return true
}

// Has reports whether a record with the id is indexed.
func (ix *Index) Has(id string) bool {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	_, ok := ix.ids[id]
	return ok
}

// Len returns the number of records.
func (ix *Index) Len() int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.live
}

// Stats describes an index.
type Stats struct {
	// Records is the number of records.
	Records int
	// Terms is the size of the vocabulary: distinct terms in at least one
	// record.
	Terms int
	// AvgLength is the mean weighted record length, in tokens.
	AvgLength float64
}

// Stats returns the index's counts.
func (ix *Index) Stats() Stats {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return Stats{Records: ix.live, Terms: len(ix.termIDs), AvgLength: ix.avgLen()}
}

// StatsOf is Stats over the records of the groups (nil: every group).
// Terms counts the words held by at least one of those records.
func (ix *Index) StatsOf(groups []string) Stats {
	if groups == nil {
		return ix.Stats()
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	v := ix.view(groups, make([]bool, len(ix.groups)), nil)
	st := Stats{Records: v.live, AvgLength: v.avg}
	if v.live == 0 {
		return st
	}
	for i := range ix.terms {
		if t := &ix.terms[i]; t.used && v.docFreq(t) > 0 {
			st.Terms++
		}
	}
	return st
}

// DocFreq returns how many records contain the term (in the tokenizer's
// form).
func (ix *Index) DocFreq(term string) int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	tid, ok := ix.termIDs[term]
	if !ok {
		return 0
	}
	return ix.terms[tid].df
}

// DocFreqIn is DocFreq over the records of the groups (nil: every group).
func (ix *Index) DocFreqIn(term string, groups []string) int {
	if groups == nil {
		return ix.DocFreq(term)
	}
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	tid, ok := ix.termIDs[term]
	if !ok {
		return 0
	}
	v := ix.view(groups, make([]bool, len(ix.groups)), nil)
	return v.docFreq(&ix.terms[tid])
}

// view is the part of the index one search sees: every group, or the
// groups marked in vis.
type view struct {
	vis  []bool   // by group id; nil sees every group
	set  []uint16 // the visible group ids, in the order given
	live int
	avg  float64
}

// view marks the named groups in vis, which must be all false and as long
// as ix.groups, and sums their statistics. Unknown names are ignored. set
// receives the visible ids.
func (ix *Index) view(groups []string, vis []bool, set []uint16) view {
	v := view{vis: vis, set: set}
	total := 0.0
	for _, name := range groups {
		gid, ok := ix.groupIDs[name]
		if !ok || vis[gid] {
			continue
		}
		vis[gid] = true
		v.set = append(v.set, gid)
		v.live += ix.groups[gid].live
		total += ix.groups[gid].totalLen.value()
	}
	if v.live > 0 {
		v.avg = total / float64(v.live)
	}
	return v
}

// lists appends the term's lists of the visible groups to out.
func (v *view) lists(t *term, out []*groupList) []*groupList {
	switch {
	case v.vis == nil:
		for i := range t.lists {
			out = append(out, &t.lists[i])
		}
	case len(v.set)*8 < len(t.lists):
		// Few groups visible among many: look each one up.
		for _, g := range v.set {
			if i, ok := t.find(g); ok {
				out = append(out, &t.lists[i])
			}
		}
	default:
		for i := range t.lists {
			if v.vis[t.lists[i].group] {
				out = append(out, &t.lists[i])
			}
		}
	}
	return out
}

// docFreq is the number of visible records holding the term.
func (v *view) docFreq(t *term) int {
	if v.vis == nil {
		return t.df
	}
	n := 0
	if len(v.set)*8 < len(t.lists) {
		for _, g := range v.set {
			if i, ok := t.find(g); ok {
				n += t.lists[i].docFreq()
			}
		}
		return n
	}
	for i := range t.lists {
		if v.vis[t.lists[i].group] {
			n += t.lists[i].docFreq()
		}
	}
	return n
}

// list returns the term's postings of one group, nil when it has none.
func (t *term) list(g uint16) *postings {
	if i, ok := t.find(g); ok {
		return &t.lists[i].postings
	}
	return nil
}

func (ix *Index) avgLen() float64 {
	if ix.live == 0 {
		return 0
	}
	return ix.totalLen.value() / float64(ix.live)
}

// termLocked returns the id of a term, adding it to the vocabulary when it
// is new.
func (ix *Index) termLocked(text string) int32 {
	if tid, ok := ix.termIDs[text]; ok {
		return tid
	}
	// A tokenizer may return terms that are substrings of the record's
	// text; the vocabulary keeps its own copy so it does not hold every
	// record's text alive.
	text = strings.Clone(text)
	var tid int32
	if n := len(ix.freeTerms); n > 0 {
		tid = ix.freeTerms[n-1]
		ix.freeTerms = ix.freeTerms[:n-1]
	} else {
		tid = int32(len(ix.terms))
		ix.terms = append(ix.terms, term{})
	}
	ix.terms[tid] = term{text: text, runes: utf8.RuneCountInString(text), used: true}
	ix.termIDs[text] = tid
	ix.vocabAdd(tid)
	return tid
}

func (ix *Index) removeLocked(slot int32) {
	d := &ix.docs[slot]
	d.live = false
	delete(ix.ids, d.id)
	ix.live--
	ix.totalLen.add(-d.length)
	if ix.live == 0 {
		ix.totalLen = lengthSum{} // no drift carried into the next records
	}
	g := &ix.groups[d.group]
	g.live--
	g.totalLen.add(-d.length)
	if g.live == 0 {
		// Every list of the group emptied with its last record below,
		// so nothing refers to the id any more.
		delete(ix.groupIDs, g.name)
		*g = group{}
		ix.freeGroups = append(ix.freeGroups, d.group)
	}
	for _, tid := range d.terms {
		t := &ix.terms[tid]
		t.df--
		i, _ := t.find(d.group)
		l := &t.lists[i].postings
		l.dead++
		switch {
		case t.df == 0:
			ix.vocabRemove(tid)
			delete(ix.termIDs, t.text)
			ix.terms[tid] = term{}
			ix.freeTerms = append(ix.freeTerms, tid)
		case l.docFreq() == 0:
			t.lists = slices.Delete(t.lists, i, i+1)
		case l.dead >= 8 && l.dead*2 > len(l.slots):
			ix.compactList(l, nil)
		}
	}
	d.terms = nil
	d.weights = nil
	ix.deadSlots++
	if ix.deadSlots > 1024 && ix.deadSlots > ix.live {
		ix.renumber()
	}
}

// compactList drops a list's dead entries, renaming slots with renum when
// it is not nil.
func (ix *Index) compactList(l *postings, renum []int32) {
	out := postings{
		slots: make([]int32, 0, l.docFreq()),
		tf:    make([]float32, 0, l.docFreq()),
		ends:  make([]uint32, 0, l.docFreq()),
	}
	for i, s := range l.slots {
		if !ix.docs[s].live {
			continue
		}
		start := uint32(0)
		if i > 0 {
			start = l.ends[i-1]
		}
		if renum != nil {
			s = renum[s]
		}
		out.slots = append(out.slots, s)
		out.tf = append(out.tf, l.tf[i])
		out.pos = append(out.pos, l.pos[start:l.ends[i]]...)
		out.ends = append(out.ends, uint32(len(out.pos)))
	}
	*l = out
}

// renumber gives the live records consecutive slots, in their current
// order, so the per-search arrays stay the size of the index.
func (ix *Index) renumber() {
	renum := make([]int32, len(ix.docs))
	docs := make([]doc, 0, ix.live)
	for s, d := range ix.docs {
		if d.live {
			renum[s] = int32(len(docs))
			ix.ids[d.id] = int32(len(docs))
			docs = append(docs, d)
		}
	}
	for tid := range ix.terms {
		t := &ix.terms[tid]
		for i := range t.lists {
			ix.compactList(&t.lists[i].postings, renum)
		}
	}
	ix.docs = docs
	ix.deadSlots = 0
}
