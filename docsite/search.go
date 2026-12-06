package docsite

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/bboxsys/platform/search/bm25"
)

// Hit is one keyword search result.
type Hit struct {
	Section *Section
	// Score is the BM25 score; only hits above zero are returned.
	Score float64
	// Snippet is a window of the section text around the first query term
	// found, or the start of the text.
	Snippet string
}

// SnippetRunes is the length of a Hit's snippet.
const SnippetRunes = 320

// Search ranks sections by keyword relevance (BM25 over the section text,
// with the heading path counted twice; package search/bm25) and returns at most n hits, best
// first. Commands, configuration keys, and paths are indexed both whole
// ("ai.allow_writes", "api/v1/queue") and by their parts, so an exact
// identifier finds its section and so does a word from it. It needs no
// embedding credential.
func (s *Site) Search(query string, n int) []Hit {
	if s == nil || s.index == nil {
		return nil
	}
	terms := tokenize(query)
	if len(terms) == 0 || n <= 0 {
		return nil
	}
	// Every term is its own clause and partial matches rank by score
	// alone (bm25.Any): plain BM25, as the docs search has always been.
	res := s.index.Search(bm25.Terms(terms...), bm25.SearchOptions{Limit: n, Match: bm25.Any})
	hits := make([]Hit, 0, len(res.Hits))
	for _, h := range res.Hits {
		i, err := strconv.Atoi(h.ID)
		if err != nil || i < 0 || i >= len(s.Sections) {
			continue
		}
		sec := s.Sections[i]
		hits = append(hits, Hit{Section: sec, Score: h.Score, Snippet: snippet(sec.Text, terms)})
	}
	return hits
}

// newKeywordIndex indexes sections by their position in docs, written
// zero-padded so that equal scores keep the sections' order.
func newKeywordIndex(docs []*Section) *bm25.Index {
	ix := bm25.New(bm25.Options{})
	for i, d := range docs {
		// The heading path weighs twice: a query naming a section should
		// find it ahead of a section that merely mentions the words.
		_ = ix.Add(bm25.Record{ID: sectionKey(i, len(docs)), Fields: []bm25.Field{
			{Text: d.HeadingPath(), Weight: 2},
			{Text: d.Text, Weight: 1},
		}})
	}
	return ix
}

func sectionKey(i, n int) string {
	return fmt.Sprintf("%0*d", len(strconv.Itoa(n)), i)
}

// tokenize returns the terms of s: each word's alphanumeric parts
// (lightly stemmed), plus the word itself when it is a compound
// identifier such as a dotted configuration key or a path (bm25.Tokenize).
func tokenize(s string) []string {
	toks := bm25.Tokenize(s)
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.Term
	}
	return out
}

// snippet returns a window of text around the first query term found,
// trying longer terms first so a compound identifier wins over its parts.
func snippet(text string, terms []string) string {
	lower := strings.ToLower(text)
	sorted := append([]string(nil), terms...)
	sort.SliceStable(sorted, func(a, b int) bool { return len(sorted[a]) > len(sorted[b]) })
	at := -1
	for _, t := range sorted {
		// Short terms are mostly stopwords; a window around "the" says
		// nothing about why the section matched.
		if len(t) < 4 {
			continue
		}
		if i := strings.Index(lower, t); i >= 0 {
			at = i
			break
		}
	}
	if at <= 0 {
		return trimRunes(text, SnippetRunes)
	}
	r := []rune(text)
	pos := len([]rune(text[:at]))
	start := pos - SnippetRunes/3
	if start < 0 {
		start = 0
	}
	for start > 0 && !unicode.IsSpace(r[start]) {
		start--
	}
	window := strings.TrimSpace(string(r[start:]))
	if start > 0 {
		return "... " + trimRunes(window, SnippetRunes)
	}
	return trimRunes(window, SnippetRunes)
}

// Excerpt returns a window of text around the first term of query found
// in it, or its start: the snippet Search attaches to a hit, for callers
// ranking sections another way.
func Excerpt(text, query string) string {
	return snippet(text, tokenize(query))
}
