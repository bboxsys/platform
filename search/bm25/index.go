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
// An Index is safe for concurrent use: searches run in parallel and a
// writer (Add, Remove) waits for them.
package bm25

import (
	"encoding/binary"
	"errors"
	"fmt"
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
}

// MaxFields is the most fields a record may have.
const MaxFields = 256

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
	totalLen  float64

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
	live    bool
}

type term struct {
	text  string
	runes int   // rune count, the vocabulary bucket
	bpos  int32 // position in the bucket
	used  bool
	list  postings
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
		tok:     o.Tokenizer,
		k1:      o.K1,
		b:       o.B,
		ids:     map[string]int32{},
		termIDs: map[string]int32{},
		vocab:   map[int]*bucket{},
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
// one. Tokenizing happens before the index is locked.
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
	if slot, ok := ix.ids[r.ID]; ok {
		ix.removeLocked(slot)
	}
	slot := int32(len(ix.docs))
	d := doc{id: r.ID, length: length, weights: weights, live: true, terms: make([]int32, 0, len(pending))}
	for i := range pending {
		pt := &pending[i]
		tid := ix.termLocked(pt.text)
		l := &ix.terms[tid].list
		l.slots = append(l.slots, slot)
		l.tf = append(l.tf, pt.tf)
		l.pos = append(l.pos, pt.enc...)
		l.ends = append(l.ends, uint32(len(l.pos)))
		d.terms = append(d.terms, tid)
	}
	ix.docs = append(ix.docs, d)
	ix.ids[r.ID] = slot
	ix.live++
	ix.totalLen += length
	return nil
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

// DocFreq returns how many records contain the term (in the tokenizer's
// form).
func (ix *Index) DocFreq(term string) int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	tid, ok := ix.termIDs[term]
	if !ok {
		return 0
	}
	return ix.terms[tid].list.docFreq()
}

func (ix *Index) avgLen() float64 {
	if ix.live == 0 {
		return 0
	}
	return ix.totalLen / float64(ix.live)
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
	ix.totalLen -= d.length
	if ix.live == 0 {
		ix.totalLen = 0 // no drift carried into the next records
	}
	for _, tid := range d.terms {
		t := &ix.terms[tid]
		t.list.dead++
		switch {
		case t.list.docFreq() == 0:
			ix.vocabRemove(tid)
			delete(ix.termIDs, t.text)
			ix.terms[tid] = term{}
			ix.freeTerms = append(ix.freeTerms, tid)
		case t.list.dead >= 8 && t.list.dead*2 > len(t.list.slots):
			ix.compactList(&t.list, nil)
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
		if ix.terms[tid].used {
			ix.compactList(&ix.terms[tid].list, renum)
		}
	}
	ix.docs = docs
	ix.deadSlots = 0
}
