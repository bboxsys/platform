package rag

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Default sizes for ChunkMarkdown, in runes.
const (
	defaultMarkdownTarget = 1200
	defaultMarkdownMax    = 2000
	defaultMarkdownMin    = 300
	// codeBudgetFloor is the least room for code lines in one piece of an
	// oversized fenced block, however long its fence lines are.
	codeBudgetFloor = 200
)

// MarkdownOptions sets the sizes ChunkMarkdown packs to, in runes. A zero
// field takes its default.
type MarkdownOptions struct {
	// Target is the size a chunk aims for. Default 1200.
	Target int
	// Max is the size no chunk exceeds, short of a fenced block whose
	// opening line alone is about Target long. A block between Target and Max (a long paragraph, a code
	// listing) stays whole because splitting it would cost more context
	// than the extra length. Default 2000; raised to Target when smaller.
	Max int
	// Min is the size below which a pending chunk is joined to the next
	// block even past Target (within Max), so a heading line rarely stands
	// alone. Default 300; a negative value turns the joining off.
	Min int
}

func (o MarkdownOptions) withDefaults() MarkdownOptions {
	if o.Target <= 0 {
		o.Target = defaultMarkdownTarget
	}
	if o.Max == 0 {
		o.Max = defaultMarkdownMax
	}
	if o.Max < o.Target {
		o.Max = o.Target
	}
	switch {
	case o.Min == 0:
		o.Min = defaultMarkdownMin
	case o.Min < 0:
		o.Min = 0
	}
	return o
}

// MarkdownChunk is one passage of a markdown text.
type MarkdownChunk struct {
	// Seq is the chunk's position in the text, 0 for the first.
	Seq int
	// Headings is the stack of headings the passage sits under, outermost
	// first. Empty for text before the first heading and for plain text.
	Headings []string
	// Text is the passage as it appears in the text, with line endings
	// normalized to "\n".
	Text string
}

// HeadingPath joins the headings with " > ", for example "Guide > Install".
func (c MarkdownChunk) HeadingPath() string {
	return strings.Join(c.Headings, " > ")
}

// Passage renders the chunk for a reader, with the heading path as a prefix
// so that a passage taken out of its text still says where it is from.
func (c MarkdownChunk) Passage() string {
	path := c.HeadingPath()
	if path == "" {
		return c.Text
	}
	return "[" + path + "]\n" + c.Text
}

// ChunkMarkdown splits markdown into chunks. Sections follow ATX ("## A")
// and setext (a line underlined with === or ---) headings; each section is
// packed from whole blocks (paragraphs, fenced code blocks) up to about
// opts.Target runes, and only a block that alone exceeds opts.Max is split:
// prose at line breaks, then sentence ends, then spaces; code on line
// boundaries. A '#' inside a fenced block is never taken for a heading.
// Text without headings is one section, so plain text falls back to
// paragraph splitting.
//
// Front matter is not recognized: strip it before calling. A leading byte
// order mark is dropped and CRLF line endings become "\n". Empty or blank
// input yields nil. Rejoining the chunks' texts with blank lines gives the
// input back with runs of blank lines collapsed, as long as no block was
// split.
//
// Chunk is the plain-text splitter with overlap; ChunkMarkdown has no
// overlap because every chunk carries its heading path instead.
func ChunkMarkdown(text string, opts MarkdownOptions) []MarkdownChunk {
	opts = opts.withDefaults()
	var out []MarkdownChunk
	for _, sec := range mdSections(text) {
		for _, body := range mdPack(sec.blocks, opts) {
			out = append(out, MarkdownChunk{Seq: len(out), Headings: sec.headings, Text: body})
		}
	}
	return out
}

type mdBlock struct {
	text string
	// fence is the opening fence line of a fenced code block ("```go"), or
	// empty for prose.
	fence string
}

type mdSection struct {
	headings []string
	blocks   []mdBlock
}

type mdHeading struct {
	level int
	title string
}

// mdSections walks the text line by line, tracking fenced code blocks so
// that a '#' inside code is never taken for a heading.
func mdSections(text string) []mdSection {
	text = strings.TrimPrefix(text, "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var (
		sections []mdSection
		cur      mdSection
		stack    []mdHeading // headings above the current position
		para     []string    // lines of the paragraph being collected
		code     []string    // lines of the open fenced block
		fence    string      // fence marker of the open block, "" when none
		fenceLn  string      // its full opening line
	)
	flushPara := func() {
		if len(para) > 0 {
			cur.blocks = append(cur.blocks, mdBlock{text: strings.Join(para, "\n")})
			para = nil
		}
	}
	flushSection := func() {
		flushPara()
		if len(cur.blocks) > 0 {
			sections = append(sections, cur)
		}
		cur = mdSection{}
	}
	startSection := func(level int, title string) {
		flushSection()
		for len(stack) > 0 && stack[len(stack)-1].level >= level {
			stack = stack[:len(stack)-1]
		}
		stack = append(stack, mdHeading{level: level, title: title})
		titles := make([]string, len(stack))
		for i, h := range stack {
			titles[i] = h.title
		}
		cur.headings = titles
	}

	for _, line := range lines {
		if fence != "" {
			code = append(code, line)
			if mdFenceClose(line, fence) {
				cur.blocks = append(cur.blocks, mdBlock{text: strings.Join(code, "\n"), fence: fenceLn})
				code, fence, fenceLn = nil, "", ""
			}
			continue
		}
		if marker := mdFenceOpen(line); marker != "" {
			flushPara()
			fence, fenceLn, code = marker, line, []string{line}
			continue
		}
		if level, title := mdATXHeading(line); level > 0 {
			startSection(level, title)
			para = append(para, line)
			flushPara()
			continue
		}
		// Setext heading: a one-line paragraph with a letter in it,
		// underlined with === or ---.
		if len(para) == 1 {
			if level := mdSetextUnderline(line); level > 0 && strings.IndexFunc(para[0], unicode.IsLetter) >= 0 {
				title := strings.TrimSpace(para[0])
				para = nil
				startSection(level, title)
				cur.blocks = append(cur.blocks, mdBlock{text: title + "\n" + line})
				continue
			}
		}
		if strings.TrimSpace(line) == "" {
			flushPara()
			continue
		}
		para = append(para, line)
	}
	if fence != "" {
		// An unterminated fence runs to the end of the text.
		cur.blocks = append(cur.blocks, mdBlock{text: strings.Join(code, "\n"), fence: fenceLn})
	}
	flushSection()
	return sections
}

// mdATXHeading recognizes "# Title" through "###### Title" with up to three
// spaces of indentation, as CommonMark does.
func mdATXHeading(line string) (int, string) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return 0, ""
	}
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level > 6 {
		return 0, ""
	}
	rest := trimmed[level:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return 0, "" // "#tag" is not a heading
	}
	title := strings.TrimSpace(rest)
	// Closing hashes ("## Title ##") are decoration.
	if stripped := strings.TrimRight(title, "#"); stripped != title && (stripped == "" || strings.HasSuffix(stripped, " ")) {
		title = strings.TrimSpace(stripped)
	}
	return level, title
}

// mdSetextUnderline returns 1 for a "===" line, 2 for a "---" line (three
// or more characters, up to three spaces of indentation), and 0 otherwise.
func mdSetextUnderline(line string) int {
	t := strings.TrimSpace(line)
	if len(t) < 3 || len(line)-len(strings.TrimLeft(line, " ")) > 3 {
		return 0
	}
	switch {
	case strings.Trim(t, "=") == "":
		return 1
	case strings.Trim(t, "-") == "":
		return 2
	}
	return 0
}

// mdFenceOpen returns the fence marker ("```", "~~~~", ...) when line opens
// a fenced code block.
func mdFenceOpen(line string) string {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || trimmed == "" {
		return ""
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return ""
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return ""
	}
	// A backtick fence's info string cannot contain backticks; that is what
	// tells it from inline code at the start of a line.
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return ""
	}
	return trimmed[:n]
}

// mdFenceClose reports whether line closes a block opened with marker: the
// same character, at least as many of them, and nothing else.
func mdFenceClose(line, marker string) bool {
	t := strings.TrimSpace(line)
	return len(t) >= len(marker) && strings.Trim(t, marker[:1]) == ""
}

// mdPack joins a section's blocks into chunk bodies.
func mdPack(blocks []mdBlock, opts MarkdownOptions) []string {
	var (
		out []string
		cur []string
		n   int // runes in cur, including separators
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.Join(cur, "\n\n"))
			cur, n = nil, 0
		}
	}
	add := func(piece string) {
		size := utf8.RuneCountInString(piece)
		if len(cur) > 0 {
			joined := n + 2 + size
			if joined > opts.Target && !(n < opts.Min && joined <= opts.Max) {
				flush()
			}
		}
		if len(cur) > 0 {
			n += 2
		}
		cur = append(cur, piece)
		n += size
	}
	for _, b := range blocks {
		if utf8.RuneCountInString(b.text) <= opts.Max {
			add(b.text)
			continue
		}
		// Oversized pieces are cut to the target, not the maximum, so that
		// a short pending chunk (a heading) can still join the first piece.
		var pieces []string
		if b.fence != "" {
			pieces = mdSplitCode(b, opts.Target)
		} else {
			pieces = mdSplitProse(b.text, opts.Target)
		}
		for _, p := range pieces {
			add(p)
		}
	}
	flush()
	return out
}

// mdSplitCode is the one place a fenced block is split: only a block longer
// than the maximum gets here. It cuts the block on line boundaries into
// pieces of about target runes and fences every piece again with the
// block's opening line and marker, so each chunk is still a well-formed
// code block. A single line longer than the room left by the fence lines
// is cut hard.
func mdSplitCode(b mdBlock, target int) []string {
	lines := strings.Split(b.text, "\n")
	open := lines[0]
	closing := mdFenceOpen(open)
	body := lines[1:]
	if len(body) > 0 && mdFenceClose(body[len(body)-1], closing) {
		body = body[:len(body)-1]
	}
	budget := target - utf8.RuneCountInString(open) - utf8.RuneCountInString(closing) - 2
	if floor := min(codeBudgetFloor, target); budget < floor {
		budget = max(floor, 1)
	}
	var (
		out  []string
		cur  []string
		size int
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, open+"\n"+strings.Join(cur, "\n")+"\n"+closing)
			cur, size = nil, 0
		}
	}
	for _, line := range body {
		for _, part := range mdHardCut(line, budget) {
			w := utf8.RuneCountInString(part) + 1
			if size+w > budget {
				flush()
			}
			cur = append(cur, part)
			size += w
		}
	}
	flush()
	return out
}

// mdSplitProse cuts text into pieces of at most limit runes, preferring
// line breaks, then sentence ends, then spaces. The text is read as runes
// once; each cut moves an index into them, so the work follows the text.
func mdSplitProse(text string, limit int) []string {
	var out []string
	runes := []rune(strings.TrimSpace(text))
	start := 0
	for len(runes)-start > limit {
		rest := runes[start:]
		cut := mdBreakBefore(rest, limit)
		out = append(out, string(mdTrimRunes(rest[:cut])))
		start += cut
		for start < len(runes) && unicode.IsSpace(runes[start]) {
			start++
		}
	}
	if start < len(runes) {
		out = append(out, string(runes[start:]))
	}
	return out
}

// mdTrimRunes drops the white space at both ends of r, as strings.TrimSpace
// does for its text.
func mdTrimRunes(r []rune) []rune {
	for len(r) > 0 && unicode.IsSpace(r[0]) {
		r = r[1:]
	}
	for len(r) > 0 && unicode.IsSpace(r[len(r)-1]) {
		r = r[:len(r)-1]
	}
	return r
}

// mdBreakBefore picks where to cut rest so the piece is at most limit
// runes. Boundaries in the second half of the window are preferred, so
// pieces do not become needlessly short.
func mdBreakBefore(rest []rune, limit int) int {
	floor := limit / 2
	for i := limit; i > floor; i-- {
		if rest[i-1] == '\n' {
			return i
		}
	}
	for i := limit; i > floor; i-- {
		if unicode.IsSpace(rest[i-1]) && i >= 2 && strings.ContainsRune(".!?", rest[i-2]) {
			return i
		}
	}
	for i := limit; i > floor; i-- {
		if unicode.IsSpace(rest[i-1]) {
			return i
		}
	}
	return limit
}

// mdHardCut cuts line into pieces of at most limit runes.
func mdHardCut(line string, limit int) []string {
	if utf8.RuneCountInString(line) <= limit {
		return []string{line}
	}
	var out []string
	r := []rune(line)
	for len(r) > limit {
		out = append(out, string(r[:limit]))
		r = r[limit:]
	}
	return append(out, string(r))
}
