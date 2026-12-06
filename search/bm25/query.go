package bm25

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Query is a keyword query: clauses that are all required (AND), each
// matched by any one of its phrases (OR). A clause with Not set is an
// exclusion: a record matching it is never returned. Parse builds one from
// text; callers may also build one in code, with terms in the form the
// index's tokenizer gives them.
type Query struct {
	Clauses []Clause
}

// Clause is one required part of a query.
type Clause struct {
	// Any are the alternatives; the clause matches a record when one of
	// them does.
	Any []Phrase
	// Not makes the clause an exclusion.
	Not bool
}

// Phrase is a sequence of tokens that must occur in one field of a record
// at the same distances from each other as their positions say. A phrase
// of one token is a plain term. Positions are relative; the first is
// usually 0.
type Phrase []Token

// MaxClauses bounds the positive clauses of a query; Parse and Search
// ignore the ones after it.
const MaxClauses = 64

// Terms returns a query of plain terms, one clause each, without
// duplicates. The terms must already be in the tokenizer's form.
func Terms(terms ...string) Query {
	var q Query
	seen := map[string]bool{}
	for _, t := range terms {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		q.Clauses = append(q.Clauses, Clause{Any: []Phrase{{{Term: t}}}})
	}
	return q
}

// Parse reads a query the way PostgreSQL's websearch_to_tsquery does:
//
//   - words are terms, and every one is required;
//   - "quoted words" are a phrase;
//   - a word or quoted phrase with a leading - is excluded;
//   - "or" between two words or phrases makes them alternatives.
//
// Each word and phrase goes through tok (Tokenize when nil). A word that
// gives more than one token, such as "ai.allow_writes", is matched as a
// phrase of them; one that gives none (punctuation, a stop word) is
// dropped. An "or" next to an excluded item, or with nothing on one side,
// is ignored. Repeated clauses count once.
func Parse(text string, tok Tokenizer) Query {
	if tok == nil {
		tok = Tokenize
	}
	type item struct {
		text   string
		not    bool
		or     bool
		quoted bool
	}
	var items []item
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(r) {
			i += size
			continue
		}
		not := false
		if r == '-' {
			// A leading minus negates what follows it directly; a lone
			// minus is punctuation.
			j := i
			for j < len(text) && text[j] == '-' {
				j++
			}
			if j < len(text) {
				next, _ := utf8.DecodeRuneInString(text[j:])
				if !unicode.IsSpace(next) {
					not = true
					i = j
					r, size = next, utf8.RuneLen(next)
				}
			}
		}
		if r == '"' {
			end := strings.IndexByte(text[i+1:], '"')
			var body string
			if end < 0 {
				body = text[i+1:]
				i = len(text)
			} else {
				body = text[i+1 : i+1+end]
				i += end + 2
			}
			items = append(items, item{text: body, not: not, quoted: true})
			continue
		}
		j := i
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if unicode.IsSpace(r) || r == '"' {
				break
			}
			j += size
		}
		word := text[i:j]
		i = j
		if !not && strings.EqualFold(word, "or") {
			items = append(items, item{or: true})
			continue
		}
		items = append(items, item{text: word, not: not})
	}

	var q Query
	seen := map[string]int{} // rendered clause -> index in q.Clauses
	positives := 0
	pendingOr := false
	lastPositive := -1 // index in q.Clauses of the clause an "or" may extend
	for _, it := range items {
		if it.or {
			pendingOr = lastPositive >= 0
			continue
		}
		p := phraseOf(tok(it.text))
		if len(p) == 0 {
			continue
		}
		if it.not {
			pendingOr = false
			lastPositive = -1
			key := "-" + p.String()
			if _, ok := seen[key]; !ok {
				seen[key] = len(q.Clauses)
				q.Clauses = append(q.Clauses, Clause{Any: []Phrase{p}, Not: true})
			}
			continue
		}
		if pendingOr {
			pendingOr = false
			c := &q.Clauses[lastPositive]
			dup := false
			for _, a := range c.Any {
				if a.String() == p.String() {
					dup = true
				}
			}
			if !dup {
				c.Any = append(c.Any, p)
			}
			continue
		}
		key := p.String()
		if at, ok := seen[key]; ok {
			lastPositive = at
			continue
		}
		if positives >= MaxClauses {
			lastPositive = -1
			continue
		}
		seen[key] = len(q.Clauses)
		positives++
		q.Clauses = append(q.Clauses, Clause{Any: []Phrase{p}})
		lastPositive = len(q.Clauses) - 1
	}
	return q
}

// phraseOf makes tokens relative to the first one's position.
func phraseOf(toks []Token) Phrase {
	if len(toks) == 0 {
		return nil
	}
	base := toks[0].Pos
	for _, t := range toks {
		if t.Pos < base {
			base = t.Pos
		}
	}
	p := make(Phrase, len(toks))
	for i, t := range toks {
		p[i] = Token{Term: t.Term, Pos: t.Pos - base}
	}
	return p
}

// HasExclusion reports whether the query excludes anything.
func (q Query) HasExclusion() bool {
	for _, c := range q.Clauses {
		if c.Not && len(c.Any) > 0 {
			return true
		}
	}
	return false
}

// String renders the query in the style of a PostgreSQL tsquery, for logs
// and tests: & between clauses, | between alternatives, ! before an
// exclusion, and a phrase in double quotes.
func (q Query) String() string {
	var b strings.Builder
	for i, c := range q.Clauses {
		if i > 0 {
			b.WriteString(" & ")
		}
		if c.Not {
			b.WriteByte('!')
		}
		if len(c.Any) > 1 {
			b.WriteByte('(')
		}
		for j, p := range c.Any {
			if j > 0 {
				b.WriteString(" | ")
			}
			b.WriteString(p.String())
		}
		if len(c.Any) > 1 {
			b.WriteByte(')')
		}
	}
	return b.String()
}

// String renders a phrase: a term alone, or its terms in double quotes,
// with _ for each skipped position.
func (p Phrase) String() string {
	if len(p) == 1 {
		return p[0].Term
	}
	var b strings.Builder
	b.WriteByte('"')
	last := 0
	for i, t := range p {
		if i > 0 {
			b.WriteByte(' ')
			for k := last + 1; k < t.Pos; k++ {
				b.WriteString("_ ")
			}
		}
		if t.Pos > last {
			last = t.Pos
		}
		b.WriteString(t.Term)
	}
	b.WriteByte('"')
	return b.String()
}
