// Package textsafe makes text from outside safe to place in markdown and
// short messages.
//
// Two kinds of text need it: values collected from systems (names,
// reasons, messages) and prose a model wrote after reading them. Both can
// carry something a stranger typed, so neither is trusted with markup, nor
// with characters that make a line read differently from what it holds.
//
// Lengths are counted in characters (runes) of the text before markup is
// escaped: an angle bracket is one, however it is written out. White space
// is Unicode's.
package textsafe

import (
	"strings"
	"unicode"
)

// isControl is a control character (C0 and C1) other than tab, newline and
// carriage return.
func isControl(r rune) bool {
	return (r >= 0x00 && r <= 0x08) || r == 0x0b || r == 0x0c || (r >= 0x0e && r <= 0x1f) || (r >= 0x7f && r <= 0x9f)
}

// isHidden is a character that shows nothing itself: the marks that turn
// the direction of the text around them, and those of no width.
func isHidden(r rune) bool {
	switch {
	case r == 0x00ad, r == 0x034f, r == 0x061c, r == 0x180e, r == 0xfeff,
		r >= 0x200b && r <= 0x200f,   // zero-width space and joiners, direction marks
		r >= 0x202a && r <= 0x202e,   // embeddings and overrides
		r >= 0x2060 && r <= 0x206f,   // word joiner, invisible operators, isolates
		r >= 0xe0000 && r <= 0xe007f: // tags
		return true
	}
	return false
}

// isSpace is white space, the four separators of C0 among it.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// StripControl removes control characters (C0 and C1) other than tab,
// newline and carriage return, and the bidirectional and zero-width
// characters. A sequence joined by them, as some emoji are, falls into its
// parts.
func StripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if isControl(r) || isHidden(r) {
			return -1
		}
		return r
	}, s)
}

// Truncate cuts s to at most limit characters, marking a cut with an
// ellipsis of three dots where the limit has room for one.
func Truncate(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	if limit < 3 {
		return string(runes[:limit])
	}
	return strings.TrimRightFunc(string(runes[:limit-3]), isSpace) + "..."
}

// collapse replaces each run of whitespace with one space.
func collapse(s string) string {
	var b strings.Builder
	inSpace := false
	for _, r := range s {
		if isSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
			}
			inSpace = true
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return b.String()
}

// OneLine collapses s to a single line of at most limit characters.
func OneLine(s string, limit int) string {
	return Truncate(strings.TrimFunc(collapse(StripControl(s)), isSpace), limit)
}

// Prose is model-written prose for a markdown paragraph or list item: one
// line, angle brackets as entities so no HTML survives rendering, and the
// "](" of a link or image broken so the text cannot plant a link that was
// not in the data.
func Prose(s string, limit int) string {
	cleaned := OneLine(s, limit)
	cleaned = strings.ReplaceAll(cleaned, "<", "&lt;")
	cleaned = strings.ReplaceAll(cleaned, ">", "&gt;")
	return strings.ReplaceAll(cleaned, "](", "] (")
}

// Paragraphs is model-written prose that may run to several paragraphs:
// each is cleaned like Prose, and blank lines between them are kept.
func Paragraphs(s string, limit int) string {
	var parts []string
	for _, part := range splitParagraphs(StripControl(s)) {
		if p := Prose(part, limit); p != "" {
			parts = append(parts, p)
		}
	}
	return Truncate(strings.Join(parts, "\n\n"), limit)
}

// splitParagraphs splits at each newline that only white space parts from
// another, taking the longest such run, up to its last newline.
func splitParagraphs(s string) []string {
	runes := []rune(s)
	var parts []string
	start := 0
	for i := 0; i < len(runes); i++ {
		if runes[i] != '\n' {
			continue
		}
		j := i + 1
		last := -1
		for j < len(runes) && isSpace(runes[j]) {
			if runes[j] == '\n' {
				last = j
			}
			j++
		}
		if last < 0 {
			continue
		}
		parts = append(parts, string(runes[start:i]))
		start = last + 1
		i = last
	}
	return append(parts, string(runes[start:]))
}

// Cell is a value for a markdown table cell.
func Cell(s string, limit int) string {
	return strings.ReplaceAll(Prose(s, limit), "|", `\|`)
}

// Code is a value for inline code: one line with no backticks.
func Code(s string, limit int) string {
	return strings.ReplaceAll(OneLine(s, limit), "`", "'")
}

// Block is multi-line text for a fenced block: control characters and
// fences removed.
func Block(s string, limit int) string {
	return Truncate(strings.ReplaceAll(StripControl(s), "```", "'''"), limit)
}

// Limits that suit each function, for a caller without one of its own.
const (
	OneLineLimit    = 300
	ProseLimit      = 2000
	ParagraphsLimit = 2500
	CellLimit       = 120
	CodeLimit       = 300
	BlockLimit      = 4000
)
