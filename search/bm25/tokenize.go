package bm25

import (
	"strings"
	"unicode"
)

// Token is one term of a text and its position. Positions count words:
// the parts of a compound identifier take one position each, and the
// compound itself shares the position of its first part, so a phrase
// matches whether it is written as the identifier or as its parts.
type Token struct {
	Term string
	Pos  int
}

// Tokenizer turns text into tokens. It must be deterministic, and an index
// must use the same tokenizer for its records and its queries.
type Tokenizer func(text string) []Token

// Tokenize is the default tokenizer. It lowercases the text and splits it
// at white space into words; each word is trimmed of the punctuation
// around it, and its letter and digit runs become terms, lightly stemmed.
// A word with more than one run (a dotted configuration key, a path, a
// hyphenated word) is also a term whole, unstemmed, so an exact
// identifier matches literally while a word from it still matches. Letters
// and digits are Unicode letters and numbers.
func Tokenize(text string) []Token {
	var out []Token
	pos := 0
	for _, f := range strings.Fields(strings.ToLower(text)) {
		f = strings.TrimFunc(f, notWordRune)
		if f == "" {
			continue
		}
		parts := strings.FieldsFunc(f, notWordRune)
		if len(parts) > 1 {
			out = append(out, Token{Term: f, Pos: pos})
		}
		for _, p := range parts {
			out = append(out, Token{Term: stem(p), Pos: pos})
			pos++
		}
	}
	return out
}

func notWordRune(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }

// stem folds simple plurals so "portfolios" matches "portfolio". It is
// applied to records and queries alike, so it only has to be consistent.
func stem(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us"):
		return w[:len(w)-1]
	}
	return w
}

// WithoutStopWords wraps a tokenizer so that it drops the given words. The
// words are put through the tokenizer first, so they are compared in the
// form the tokenizer gives them (stemmed). Dropped words keep their
// positions: "cat in the hat" still needs one word between "cat" and
// "hat" to match a phrase, as in PostgreSQL full text search.
func WithoutStopWords(t Tokenizer, words []string) Tokenizer {
	if t == nil {
		t = Tokenize
	}
	stop := map[string]bool{}
	for _, w := range words {
		for _, tok := range t(w) {
			stop[tok.Term] = true
		}
	}
	return func(text string) []Token {
		toks := t(text)
		out := toks[:0]
		for _, tok := range toks {
			if !stop[tok.Term] {
				out = append(out, tok)
			}
		}
		return out
	}
}

// EnglishStopWords is the Snowball English stop word list, the one
// PostgreSQL's "english" text search configuration uses. Pass it to
// WithoutStopWords for an index whose results should line up with
// PostgreSQL's.
var EnglishStopWords = []string{
	"i", "me", "my", "myself", "we", "our", "ours", "ourselves", "you",
	"your", "yours", "yourself", "yourselves", "he", "him", "his",
	"himself", "she", "her", "hers", "herself", "it", "its", "itself",
	"they", "them", "their", "theirs", "themselves", "what", "which", "who",
	"whom", "this", "that", "these", "those", "am", "is", "are", "was",
	"were", "be", "been", "being", "have", "has", "had", "having", "do",
	"does", "did", "doing", "a", "an", "the", "and", "but", "if", "or",
	"because", "as", "until", "while", "of", "at", "by", "for", "with",
	"about", "against", "between", "into", "through", "during", "before",
	"after", "above", "below", "to", "from", "up", "down", "in", "out", "on",
	"off", "over", "under", "again", "further", "then", "once", "here",
	"there", "when", "where", "why", "how", "all", "any", "both", "each",
	"few", "more", "most", "other", "some", "such", "no", "nor", "not",
	"only", "own", "same", "so", "than", "too", "very", "s", "t", "can",
	"will", "just", "don", "should", "now",
}
