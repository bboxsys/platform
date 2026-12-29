// Package textsafe makes text from outside safe to place in markdown and
// short messages.
//
// Two kinds of text need it: values collected from systems (names,
// reasons, messages) and prose a model wrote after reading them. Both can
// carry something a stranger typed, so neither is trusted with markup, nor
// with characters that make a line read differently from what it holds.
//
// What Prose, Paragraphs, Cell, Code and Block answer is for the place in a
// markdown document (CommonMark, with GitHub's tables) their comments name,
// and for no other: not for an HTML attribute, a link's address, a shell or
// a query. Emphasis and inline code in prose stay markup, and a bare
// address stays an address, which some renderers link, showing where it
// leads.
//
// Lengths are counted in characters (runes) of the text before markup is
// escaped: an angle bracket is one, however it is written out. White space
// is Unicode's.
package textsafe

import (
	"regexp"
	"strings"
	"unicode"
)

// isControl is a control character (C0 and C1) other than tab, newline and
// carriage return.
func isControl(r rune) bool {
	return (r >= 0x00 && r <= 0x08) || r == 0x0b || r == 0x0c || (r >= 0x0e && r <= 0x1f) || (r >= 0x7f && r <= 0x9f)
}

// isHidden is a character that shows nothing itself: the marks that turn
// the direction of the text around them, those of no width, and the
// selectors and tags that can carry a text of their own unseen (Unicode's
// Default_Ignorable_Code_Point, and the interlinear annotation marks).
func isHidden(r rune) bool {
	switch {
	case r == 0x00ad, r == 0x034f, r == 0x061c, r == 0x3164, r == 0xfeff, r == 0xffa0,
		r == 0x115f || r == 0x1160,   // Hangul fillers, as the two above
		r == 0x17b4 || r == 0x17b5,   // Khmer inherent vowels
		r >= 0x180b && r <= 0x180f,   // Mongolian selectors and separator
		r >= 0x200b && r <= 0x200f,   // zero-width space and joiners, direction marks
		r >= 0x202a && r <= 0x202e,   // embeddings and overrides
		r >= 0x2060 && r <= 0x206f,   // word joiner, invisible operators, isolates
		r >= 0xfe00 && r <= 0xfe0f,   // variation selectors
		r >= 0xfff0 && r <= 0xfffb,   // unassigned, interlinear annotation
		r >= 0x1bca0 && r <= 0x1bca3, // shorthand format controls
		r >= 0x1d173 && r <= 0x1d17a, // musical format controls
		r >= 0xe0000 && r <= 0xe0fff: // tags, more variation selectors
		return true
	}
	return false
}

// isSpace is white space, the four separators of C0 among it.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// StripControl removes control characters (C0 and C1) other than tab,
// newline and carriage return, and the characters that show nothing
// themselves: bidirectional marks, zero-width characters, variation
// selectors and tags. A sequence joined by them, as some emoji are, falls
// into its parts. What is not UTF-8 becomes U+FFFD.
func StripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if isControl(r) || isHidden(r) {
			return -1
		}
		return r
	}, s)
}

// Truncate cuts s to at most limit characters, marking a cut with an
// ellipsis of three dots where the limit has room for one. It cuts between
// what a reader sees as characters: never a letter from its accents, an
// emoji from its modifiers or a flag in half.
func Truncate(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	if limit < 3 {
		return string(runes[:boundary(runes, limit)])
	}
	return strings.TrimRightFunc(string(runes[:boundary(runes, limit-3)]), isSpace) + "..."
}

// boundary is the last place at or before n where runes may be cut.
func boundary(runes []rune, n int) int {
	for n > 0 && joined(runes, n) {
		n--
	}
	return n
}

// joined reports whether the characters before and at n are one to a
// reader.
func joined(runes []rune, n int) bool {
	const joiner = 0x200d
	before, at := runes[n-1], runes[n]
	switch {
	case unicode.Is(unicode.M, at), at >= 0x1f3fb && at <= 0x1f3ff, at >= 0xe0020 && at <= 0xe007f:
		return true // a mark, a skin tone, a tag
	case at == joiner, before == joiner, before == '\r' && at == '\n':
		return true
	case isRegional(at):
		// A flag is two regional indicators.
		odd := false
		for i := n - 1; i >= 0 && isRegional(runes[i]); i-- {
			odd = !odd
		}
		return odd
	}
	return false
}

func isRegional(r rune) bool { return r >= 0x1f1e6 && r <= 0x1f1ff }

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
// line that stays the paragraph it is put in. No HTML survives rendering,
// no link or image whose text hides where it leads, no character written
// as an entity, no heading, list, rule, fence or link definition at its
// start, and no backtick is left open to take what follows it into code.
func Prose(s string, limit int) string {
	return unblock(escapeInline(OneLine(s, limit)))
}

// entity is a character written as an HTML entity, which markdown decodes:
// a hidden one could come back in that way.
var entity = regexp.MustCompile(`&(#?[0-9A-Za-z]+;)`)

// escapeInline escapes one line for a place inside a markdown block: angle
// brackets as entities, the "](" of a link or image broken, entities and,
// outside inline code, backslashes shown as they are, and each backtick
// that opens no inline code escaped.
func escapeInline(s string) string {
	s = entity.ReplaceAllString(s, "&amp;$1")
	s = strings.NewReplacer("<", "&lt;", ">", "&gt;", "](", "] (").Replace(s)
	var b strings.Builder
	for at := 0; at < len(s); {
		i := strings.IndexByte(s[at:], '`')
		if i < 0 {
			i = len(s) - at
		}
		b.WriteString(strings.ReplaceAll(s[at:at+i], `\`, `\\`))
		at += i
		n := ticks(s[at:])
		if end := closing(s[at:], n); end > 0 && !inAddress(s[:at]) {
			b.WriteString(s[at : at+end])
			at += end
			continue
		}
		b.WriteString(strings.Repeat("\\`", n))
		at += n
	}
	return b.String()
}

// inAddress reports whether what follows s may be read as part of a bare
// address: renderers that link one take a backtick into it.
func inAddress(s string) bool {
	word := s[strings.LastIndexByte(s, ' ')+1:]
	return strings.Contains(word, "://") || strings.Contains(word, "www.")
}

// ticks counts the backticks s begins with.
func ticks(s string) int { return len(s) - len(strings.TrimLeft(s, "`")) }

// closing is the end of the inline code that s opens with n backticks: past
// the next run of just as many. 0 when there is none.
func closing(s string, n int) int {
	for i := n; n > 0 && i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		run := ticks(s[i:])
		i += run
		if run == n {
			return i
		}
	}
	return 0
}

// What makes a block of its own of a line: a heading, a bullet, a rule or
// an underline of dashes or the like, a tilde fence, a check box, a link
// definition; and a number of a list.
var (
	blockStart  = regexp.MustCompile(`^(#{1,6}( |$)|[-+*]( |$)|=+$|-+$|([-*_] ?){3,}$|~~~|\[[ xX]\]|\[[^\]]*\]:)`)
	numberStart = regexp.MustCompile(`^([0-9]{1,9})([.)])( |$)`)
)

// unblock escapes what would make a block of its own of a line.
func unblock(s string) string {
	if blockStart.MatchString(s) {
		return `\` + s
	}
	return numberStart.ReplaceAllString(s, `$1\$2$3`)
}

// Paragraphs is model-written prose that may run to several paragraphs:
// each is cleaned like Prose, and blank lines between them are kept.
func Paragraphs(s string, limit int) string {
	var parts []string
	for _, part := range splitParagraphs(StripControl(s)) {
		if p := OneLine(part, limit); p != "" {
			parts = append(parts, p)
		}
	}
	// Cut before anything is escaped, so that no escape is cut in half.
	parts = strings.Split(Truncate(strings.Join(parts, "\n\n"), limit), "\n\n")
	for i, p := range parts {
		parts[i] = unblock(escapeInline(p))
	}
	return strings.Join(parts, "\n\n")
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

// Cell is a value for a cell of a markdown table, with a space at each
// side: as Prose, and with its pipes escaped. Nothing in a cell starts a
// block.
func Cell(s string, limit int) string {
	return cellPipe.ReplaceAllStringFunc(escapeInline(OneLine(s, limit)), func(m string) string {
		// Renderers count the backslashes before a pipe: an odd number
		// escapes it.
		if len(m)%2 == 0 {
			return m[:len(m)-1] + `\\|`
		}
		return m[:len(m)-1] + `\|`
	})
}

var cellPipe = regexp.MustCompile(`\\*\|`)

// Code is a value for inline code: one line with no backticks.
func Code(s string, limit int) string {
	return strings.ReplaceAll(OneLine(s, limit), "`", "'")
}

// Block is multi-line text for a fenced block: control characters and
// fences, of backticks or tildes, removed.
func Block(s string, limit int) string {
	return Truncate(strings.NewReplacer("```", "'''", "~~~", "'''").Replace(StripControl(s)), limit)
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
