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
// An Index is safe for concurrent use. A search reads the index as it was
// after the last write that returned before the search began, without a
// lock: searches never wait for one another, and a writer (Add, Remove)
// never waits for a search. Writers wait for one another.
package bm25

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
// See cow.go for how searches and writes share it.
type Index struct {
	tok Tokenizer
	k1  float64
	b   float64

	// cur is the state searches read; dirty is set while the writer's
	// state holds a write cur does not.
	cur   atomic.Pointer[state]
	dirty atomic.Bool

	wmu        sync.Mutex
	w          state            // the writer's state
	epoch      uint64           // what the writer made since cur was published
	ids        map[string]int32 // live record id -> slot
	termIDs    map[string]int32 // w.termIDs as a plain map, for the writer's lookups
	deadSlots  int
	freeGroups []uint16
}

// state is the index as one search reads it. Once published it is never
// written again; see cow.go.
type state struct {
	live     int
	totalLen lengthSum
	docs     []doc         // by slot; slots only grow until a rebuild
	dead     paged[uint64] // a bit per slot, set when its record is removed

	groups        paged[group] // by group id; an id is free while its group is empty
	groupIDs      map[string]uint16
	groupIDsEpoch uint64

	terms      paged[term] // by term id; a term no record holds has df 0
	termIDs    *sync.Map   // text -> int32 term id; only grows between rebuilds
	liveTerms  int         // terms with df > 0
	vocab      map[int]bucket
	vocabEpoch uint64
}

// doc is a record. Its fields never change once it is added: a removal
// sets its bit in the dead set.
type doc struct {
	id      string
	length  float64
	weights []float32 // per field
	terms   []int32   // distinct term ids; the writer's alone
	group   uint16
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
	runes int32 // rune count, the vocabulary bucket
	df    int   // live records holding the term, in every group
	lists []groupList
	owner uint64 // the epoch lists was made in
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

// postings is one term's records in slot order. Records are appended with
// a new slot, so the order holds without sorting; a removed record stays
// as a dead entry until the list or the index is compacted. The arrays
// are only appended to: a compaction writes new ones.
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
		tok:     o.Tokenizer,
		k1:      o.K1,
		b:       o.B,
		ids:     map[string]int32{},
		termIDs: map[string]int32{},
		w: state{
			termIDs:  &sync.Map{},
			vocab:    map[int]bucket{},
			groupIDs: map[string]uint16{},
		},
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
	ix.publish()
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

	ix.wmu.Lock()
	defer ix.wmu.Unlock()
	w := &ix.w
	old, replacing := ix.ids[r.ID]
	if _, ok := w.groupIDs[r.Group]; !ok && len(w.groupIDs) >= MaxGroups {
		// Only the removal of the record replaced, the last of its
		// group, makes room.
		if !replacing || w.groups.at(int(w.docs[old].group)).live > 1 {
			return fmt.Errorf("bm25: record %q would make more than %d groups", r.ID, MaxGroups)
		}
	}
	defer ix.dirty.Store(true)
	if replacing {
		ix.removeLocked(old)
	}
	// Looked up after the removal, which frees the group it emptied.
	gid := ix.groupLocked(r.Group)
	slot := int32(len(w.docs))
	d := doc{id: r.ID, length: length, weights: weights, group: gid, terms: make([]int32, 0, len(pending))}
	for i := range pending {
		pt := &pending[i]
		tid := ix.termLocked(pt.text)
		t := ix.termToWrite(tid)
		if t.df == 0 {
			w.liveTerms++
		}
		t.df++
		j, ok := t.find(gid)
		if !ok {
			t.lists = slices.Insert(t.lists, j, groupList{group: gid})
		}
		l := &t.lists[j].postings
		l.slots = append(l.slots, slot)
		l.tf = append(l.tf, pt.tf)
		l.pos = append(l.pos, pt.enc...)
		l.ends = append(l.ends, uint32(len(l.pos)))
		d.terms = append(d.terms, tid)
	}
	w.docs = append(w.docs, d)
	if int(slot>>6) == w.dead.n {
		w.dead.push(0, ix.epoch)
	}
	ix.ids[r.ID] = slot
	w.live++
	w.totalLen.add(length)
	g := w.groups.set(int(gid), ix.epoch)
	g.live++
	g.totalLen.add(length)
	return nil
}

// groupLocked returns the id of a group, adding it when it is new.
func (ix *Index) groupLocked(name string) uint16 {
	w := &ix.w
	if gid, ok := w.groupIDs[name]; ok {
		return gid
	}
	var gid uint16
	if n := len(ix.freeGroups); n > 0 {
		gid = ix.freeGroups[n-1]
		ix.freeGroups = ix.freeGroups[:n-1]
	} else {
		gid = uint16(w.groups.push(group{}, ix.epoch))
	}
	g := w.groups.set(int(gid), ix.epoch)
	*g = group{name: strings.Clone(name)}
	ix.groupIDsToWrite()
	w.groupIDs[g.name] = gid
	return gid
}

func (ix *Index) groupIDsToWrite() {
	if w := &ix.w; w.groupIDsEpoch != ix.epoch {
		w.groupIDs = maps.Clone(w.groupIDs)
		w.groupIDsEpoch = ix.epoch
	}
}

// termToWrite returns a term of the writer's state to change, with its
// own copy of its lists.
func (ix *Index) termToWrite(tid int32) *term {
	t := ix.w.terms.set(int(tid), ix.epoch)
	if t.owner != ix.epoch {
		t.lists = slices.Clone(t.lists)
		t.owner = ix.epoch
	}
	return t
}

// termID returns the id of a term this state holds or once held.
func (s *state) termID(text string) (int32, bool) {
	v, ok := s.termIDs.Load(text)
	if !ok {
		return 0, false
	}
	tid := v.(int32)
	return tid, int(tid) < s.terms.n
}

// Remove drops the record with the given id and reports whether there was
// one.
func (ix *Index) Remove(id string) bool {
	ix.wmu.Lock()
	defer ix.wmu.Unlock()
	slot, ok := ix.ids[id]
	if !ok {
		return false
	}
	ix.removeLocked(slot)
	ix.dirty.Store(true)
	return true
}

// Has reports whether a record with the id is indexed.
func (ix *Index) Has(id string) bool {
	ix.wmu.Lock()
	defer ix.wmu.Unlock()
	_, ok := ix.ids[id]
	return ok
}

// Len returns the number of records.
func (ix *Index) Len() int {
	return ix.read().live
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
	s := ix.read()
	return Stats{Records: s.live, Terms: s.liveTerms, AvgLength: s.avgLen()}
}

// StatsOf is Stats over the records of the groups (nil: every group).
// Terms counts the words held by at least one of those records.
func (ix *Index) StatsOf(groups []string) Stats {
	if groups == nil {
		return ix.Stats()
	}
	s := ix.read()
	v := s.view(groups, make([]bool, s.groups.n), nil)
	st := Stats{Records: v.live, AvgLength: v.avg}
	if v.live == 0 {
		return st
	}
	for i := range s.terms.n {
		if t := s.terms.at(i); t.df > 0 && v.docFreq(t) > 0 {
			st.Terms++
		}
	}
	return st
}

// DocFreq returns how many records contain the term (in the tokenizer's
// form).
func (ix *Index) DocFreq(term string) int {
	s := ix.read()
	tid, ok := s.termID(term)
	if !ok {
		return 0
	}
	return s.terms.at(int(tid)).df
}

// DocFreqIn is DocFreq over the records of the groups (nil: every group).
func (ix *Index) DocFreqIn(term string, groups []string) int {
	if groups == nil {
		return ix.DocFreq(term)
	}
	s := ix.read()
	tid, ok := s.termID(term)
	if !ok {
		return 0
	}
	v := s.view(groups, make([]bool, s.groups.n), nil)
	return v.docFreq(s.terms.at(int(tid)))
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
// as s.groups, and sums their statistics. Unknown names are ignored. set
// receives the visible ids.
func (s *state) view(groups []string, vis []bool, set []uint16) view {
	v := view{vis: vis, set: set}
	total := 0.0
	for _, name := range groups {
		gid, ok := s.groupIDs[name]
		if !ok || vis[gid] {
			continue
		}
		vis[gid] = true
		v.set = append(v.set, gid)
		g := s.groups.at(int(gid))
		v.live += g.live
		total += g.totalLen.value()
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

func (s *state) avgLen() float64 {
	if s.live == 0 {
		return 0
	}
	return s.totalLen.value() / float64(s.live)
}

// termLocked returns the id of a term, adding it to the vocabulary when it
// is new. A term no record holds keeps its id until a rebuild drops it.
func (ix *Index) termLocked(text string) int32 {
	w := &ix.w
	if tid, ok := ix.termIDs[text]; ok {
		return tid
	}
	// A tokenizer may return terms that are substrings of the record's
	// text; the vocabulary keeps its own copy so it does not hold every
	// record's text alive.
	text = strings.Clone(text)
	tid := int32(w.terms.push(term{text: text, runes: int32(utf8.RuneCountInString(text)), owner: ix.epoch}, ix.epoch))
	w.termIDs.Store(text, tid)
	ix.termIDs[text] = tid
	ix.vocabAdd(tid)
	return tid
}

func (ix *Index) removeLocked(slot int32) {
	w := &ix.w
	e := ix.epoch
	d := &w.docs[slot]
	*w.dead.set(int(slot>>6), e) |= 1 << (uint32(slot) & 63)
	delete(ix.ids, d.id)
	w.live--
	w.totalLen.add(-d.length)
	if w.live == 0 {
		w.totalLen = lengthSum{} // no drift carried into the next records
	}
	g := w.groups.set(int(d.group), e)
	g.live--
	g.totalLen.add(-d.length)
	if g.live == 0 {
		// Every list of the group empties with its last record below,
		// so nothing refers to the id any more.
		ix.groupIDsToWrite()
		delete(w.groupIDs, g.name)
		*g = group{}
		ix.freeGroups = append(ix.freeGroups, d.group)
	}
	for _, tid := range d.terms {
		t := ix.termToWrite(tid)
		t.df--
		if t.df == 0 {
			w.liveTerms--
		}
		i, _ := t.find(d.group)
		l := &t.lists[i].postings
		l.dead++
		switch {
		case l.docFreq() == 0:
			t.lists = slices.Delete(t.lists, i, i+1)
		case l.dead >= 8 && l.dead*2 > len(l.slots):
			*l = w.compacted(l, nil)
		}
	}
	ix.deadSlots++
	deadTerms := w.terms.n - w.liveTerms
	switch {
	case ix.deadSlots > 1024 && ix.deadSlots > w.live:
		ix.rebuild(deadTerms > 1024 && deadTerms > w.liveTerms)
	case deadTerms > 1024 && deadTerms > w.liveTerms:
		ix.rebuild(true)
	}
}

// compacted returns a list without its dead entries, renaming slots with
// renum when it is not nil. It writes new arrays.
func (s *state) compacted(l *postings, renum []int32) postings {
	out := postings{
		slots: make([]int32, 0, l.docFreq()),
		tf:    make([]float32, 0, l.docFreq()),
		ends:  make([]uint32, 0, l.docFreq()),
	}
	for i, slot := range l.slots {
		if s.isDead(slot) {
			continue
		}
		start := uint32(0)
		if i > 0 {
			start = l.ends[i-1]
		}
		if renum != nil {
			slot = renum[slot]
		}
		out.slots = append(out.slots, slot)
		out.tf = append(out.tf, l.tf[i])
		out.pos = append(out.pos, l.pos[start:l.ends[i]]...)
		out.ends = append(out.ends, uint32(len(out.pos)))
	}
	return out
}

// rebuild gives the live records consecutive slots, in their current
// order, so the per-search arrays stay the size of the index, and with
// dropTerms gives the terms some record holds consecutive ids, dropping
// the others from the vocabulary. It writes a new state; the states
// searches hold keep theirs.
func (ix *Index) rebuild(dropTerms bool) {
	w := &ix.w
	e := ix.epoch
	renum := make([]int32, len(w.docs))
	docs := make([]doc, 0, w.live)
	for s := range w.docs {
		if !w.isDead(int32(s)) {
			renum[s] = int32(len(docs))
			ix.ids[w.docs[s].id] = int32(len(docs))
			docs = append(docs, w.docs[s])
		}
	}
	var terms paged[term]
	terms.epoch = e
	compactLists := func(t *term) []groupList {
		lists := make([]groupList, len(t.lists))
		for i := range t.lists {
			lists[i] = groupList{group: t.lists[i].group, postings: w.compacted(&t.lists[i].postings, renum)}
		}
		return lists
	}
	if dropTerms {
		termIDs := &sync.Map{}
		ix.termIDs = make(map[string]int32, w.liveTerms)
		retid := make([]int32, w.terms.n)
		w.vocab, w.vocabEpoch = map[int]bucket{}, e
		for tid := range w.terms.n {
			t := w.terms.at(tid)
			if t.df == 0 {
				continue
			}
			nt := term{text: t.text, runes: t.runes, df: t.df, lists: compactLists(t), owner: e}
			retid[tid] = int32(terms.push(nt, e))
			termIDs.Store(t.text, retid[tid])
			ix.termIDs[t.text] = retid[tid]
		}
		// The term ids of a record are the writer's alone: no search
		// reads them, so they are renamed in place.
		for i := range docs {
			for j, tid := range docs[i].terms {
				docs[i].terms[j] = retid[tid]
			}
		}
		w.terms, w.termIDs = terms, termIDs
		for tid := range terms.n {
			ix.vocabAdd(int32(tid))
		}
	} else {
		for tid := range w.terms.n {
			t := *w.terms.at(tid)
			t.lists, t.owner = compactLists(&t), e
			terms.push(t, e)
		}
		w.terms = terms
	}
	var dead paged[uint64]
	dead.epoch = e
	for range (len(docs) + 63) / 64 {
		dead.push(0, e)
	}
	w.docs, w.dead = docs, dead
	w.liveTerms = 0
	for tid := range w.terms.n {
		if w.terms.at(tid).df > 0 {
			w.liveTerms++
		}
	}
	ix.deadSlots = 0
}
