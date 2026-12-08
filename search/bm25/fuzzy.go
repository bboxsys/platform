package bm25

import (
	"math/bits"
	"slices"
	"strings"
)

// The vocabulary is kept in buckets by word length in runes, each a flat
// array of runes plus a 64-bit mask of the runes a word contains (rune
// mod 64). Finding the words within k edits of a query word scans the
// buckets of lengths n-k to n+k, skips a word whose mask differs from the
// query's in more than 2k bits (one edit changes at most two bits, so the
// test never skips a true match), and runs a bounded edit distance on the
// rest, stopping as soon as a row exceeds k.
//
// This was chosen over a BK-tree because the distance is optimal string
// alignment (a transposition is one edit: "recieve" is one edit from
// "receive"), which is not a metric and so breaks a BK-tree's pruning, and
// because a word leaves the vocabulary when its last record is removed:
// a bucket removes by swapping in its last word, which a tree cannot do
// cheaply. It was chosen over a deletion index (SymSpell) for memory: two
// edits on a ten-letter word means 55 deletion keys per word. The scan
// reads contiguous memory, and the mask rejects most words with one XOR;
// BenchmarkVariants measures it against a vocabulary of 300,000 words.

type bucket struct {
	n     int // runes per word
	ids   []int32
	masks []uint64
	runes []rune // len(ids)*n
}

func runeMask(rs []rune) uint64 {
	var m uint64
	for _, r := range rs {
		m |= 1 << (uint32(r) % 64)
	}
	return m
}

func (ix *Index) vocabAdd(tid int32) {
	t := &ix.terms[tid]
	b := ix.vocab[t.runes]
	if b == nil {
		b = &bucket{n: t.runes}
		ix.vocab[t.runes] = b
	}
	rs := []rune(t.text)
	t.bpos = int32(len(b.ids))
	b.ids = append(b.ids, tid)
	b.masks = append(b.masks, runeMask(rs))
	b.runes = append(b.runes, rs...)
}

func (ix *Index) vocabRemove(tid int32) {
	t := &ix.terms[tid]
	b := ix.vocab[t.runes]
	at := int(t.bpos)
	last := len(b.ids) - 1
	if at != last {
		moved := b.ids[last]
		b.ids[at] = moved
		b.masks[at] = b.masks[last]
		copy(b.runes[at*b.n:(at+1)*b.n], b.runes[last*b.n:])
		ix.terms[moved].bpos = int32(at)
	}
	b.ids = b.ids[:last]
	b.masks = b.masks[:last]
	b.runes = b.runes[:last*b.n]
	if last == 0 {
		delete(ix.vocab, t.runes)
	}
}

// MaxEdits is how far a query word may be from a vocabulary word for
// misspelling expansion: none under 4 runes (too many short words are one
// edit apart), one edit up to 7 runes, two from 8.
func MaxEdits(runes int) int {
	switch {
	case runes < 4:
		return 0
	case runes < 8:
		return 1
	}
	return 2
}

// maxVariants bounds the vocabulary words one query word expands to.
const maxVariants = 8

type variant struct {
	tid  int32
	dist int
	df   int
}

// variants returns up to maxVariants vocabulary words within MaxEdits of
// word, other than word itself, held by a visible record: closest first,
// then most frequent among the visible records, then by text.
func (ix *Index) variants(word string, v *view) []variant {
	q := []rune(word)
	k := MaxEdits(len(q))
	if k == 0 {
		return nil
	}
	qm := runeMask(q)
	var out []variant
	d := newDistance(len(q) + k)
	for n := len(q) - k; n <= len(q)+k; n++ {
		b := ix.vocab[n]
		if b == nil {
			continue
		}
		for i, m := range b.masks {
			if bits.OnesCount64(m^qm) > 2*k {
				continue
			}
			w := b.runes[i*n : (i+1)*n]
			dist := d.within(q, w, k)
			if dist == 0 || dist > k {
				continue
			}
			tid := b.ids[i]
			df := v.docFreq(&ix.terms[tid])
			if df == 0 {
				continue
			}
			out = append(out, variant{tid: tid, dist: dist, df: df})
		}
	}
	slices.SortFunc(out, func(a, b variant) int {
		if a.dist != b.dist {
			return a.dist - b.dist
		}
		if a.df != b.df {
			return b.df - a.df
		}
		return strings.Compare(ix.terms[a.tid].text, ix.terms[b.tid].text)
	})
	if len(out) > maxVariants {
		out = out[:maxVariants]
	}
	return out
}

// distance holds the rows of an optimal string alignment distance.
type distance struct{ r0, r1, r2 []int }

func newDistance(n int) *distance {
	return &distance{make([]int, n+1), make([]int, n+1), make([]int, n+1)}
}

// within returns the optimal string alignment distance between a and b
// (insertions, deletions, substitutions and transpositions of neighbours,
// each one edit), or k+1 once it is certain to exceed k. A row whose
// smallest value exceeds k ends the computation: no later row can be
// smaller, the transposition step included, since a transposition from
// two rows back is never cheaper than the substitution in the row between.
func (d *distance) within(a, b []rune, k int) int {
	if abs(len(a)-len(b)) > k {
		return k + 1
	}
	if len(b)+1 > len(d.r0) {
		*d = *newDistance(len(b))
	}
	prev2, prev, cur := d.r2[:len(b)+1], d.r1[:len(b)+1], d.r0[:len(b)+1]
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		rowMin := i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			v := min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				v = min(v, prev2[j-2]+1)
			}
			cur[j] = v
			rowMin = min(rowMin, v)
		}
		if rowMin > k {
			return k + 1
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return min(prev[len(b)], k+1)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
