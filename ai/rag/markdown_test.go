package rag

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func mdPaths(chunks []MarkdownChunk) string {
	paths := make([]string, len(chunks))
	for i, c := range chunks {
		paths[i] = c.HeadingPath()
	}
	return strings.Join(paths, "|")
}

func mdTexts(chunks []MarkdownChunk) []string {
	texts := make([]string, len(chunks))
	for i, c := range chunks {
		texts[i] = c.Text
	}
	return texts
}

func TestChunkMarkdownFollowsHeadings(t *testing.T) {
	doc := `Intro before any heading.

# Guide

Welcome to the guide.

## Install

Run the installer.

### Linux

Use the package.

## Usage

Start it.

# Appendix

Extra.
`
	chunks := ChunkMarkdown(doc, MarkdownOptions{})
	want := "|Guide|Guide > Install|Guide > Install > Linux|Guide > Usage|Appendix"
	if got := mdPaths(chunks); got != want {
		t.Fatalf("heading paths = %q, want %q", got, want)
	}
	for i, c := range chunks {
		if c.Seq != i {
			t.Errorf("chunk %d has Seq %d", i, c.Seq)
		}
	}
	if h := chunks[3].Headings; len(h) != 3 || h[0] != "Guide" || h[1] != "Install" || h[2] != "Linux" {
		t.Errorf("headings = %q", h)
	}
	if chunks[0].Headings != nil {
		t.Errorf("text before the first heading has headings %q", chunks[0].Headings)
	}
	if !strings.HasPrefix(chunks[2].Text, "## Install") || !strings.Contains(chunks[2].Text, "Run the installer.") {
		t.Errorf("section chunk should hold its heading line and body: %q", chunks[2].Text)
	}
	if got := chunks[3].Passage(); !strings.HasPrefix(got, "[Guide > Install > Linux]\n") {
		t.Errorf("passage should carry the heading path as a prefix: %q", got)
	}
	if got := chunks[0].Passage(); got != "Intro before any heading." {
		t.Errorf("passage without headings = %q", got)
	}
	// The text reassembles from its chunks, blank lines normalized.
	if got := strings.Join(mdTexts(chunks), "\n\n"); got != strings.TrimSpace(doc) {
		t.Errorf("reassembled text differs:\n%s", got)
	}
}

func TestChunkMarkdownIgnoresHeadingsInCode(t *testing.T) {
	doc := "# Setup\n\nSteps:\n\n```sh\n# not a heading\necho hi\n\n## also not a heading\n```\n\n~~~\n# still code\n~~~\n\nDone.\n"
	chunks := ChunkMarkdown(doc, MarkdownOptions{})
	if len(chunks) != 1 {
		t.Fatalf("got %d chunks, want 1: %+v", len(chunks), chunks)
	}
	if chunks[0].HeadingPath() != "Setup" {
		t.Errorf("heading path = %q", chunks[0].HeadingPath())
	}
	if !strings.Contains(chunks[0].Text, "echo hi\n\n## also not a heading\n```") {
		t.Errorf("code block was not kept verbatim: %q", chunks[0].Text)
	}
}

func TestChunkMarkdownNestedFences(t *testing.T) {
	// A longer fence holds a shorter one, and a ~~~ fence holds a ``` one:
	// neither inner line closes the outer block.
	doc := "# Outer\n\n````md\n```go\n# inside\n```\n## still inside\n````\n\n## After\n\n~~~\n```\n# tilde inside\n```\n~~~\n\n### Last\n\ntext\n"
	chunks := ChunkMarkdown(doc, MarkdownOptions{})
	if got, want := mdPaths(chunks), "Outer|Outer > After|Outer > After > Last"; got != want {
		t.Fatalf("heading paths = %q, want %q", got, want)
	}
	if !strings.Contains(chunks[0].Text, "```go\n# inside\n```\n## still inside\n````") {
		t.Errorf("outer backtick block not kept whole: %q", chunks[0].Text)
	}
	if !strings.Contains(chunks[1].Text, "~~~\n```\n# tilde inside\n```\n~~~") {
		t.Errorf("tilde block not kept whole: %q", chunks[1].Text)
	}
	// Inline code at the start of a line does not open a fence.
	chunks = ChunkMarkdown("# A\n\n```x``` is inline\n\n# B\n\ntext\n", MarkdownOptions{})
	if got := mdPaths(chunks); got != "A|B" {
		t.Errorf("inline code opened a fence: paths %q", got)
	}
}

func TestChunkMarkdownNeverSplitsAFittingCodeBlock(t *testing.T) {
	var code strings.Builder
	code.WriteString("```go\n")
	for code.Len() < 1500 {
		code.WriteString("fmt.Println(\"a line of code\")\n\n")
	}
	code.WriteString("```")
	block := code.String()
	if n := utf8.RuneCountInString(block); n <= defaultMarkdownTarget || n > defaultMarkdownMax {
		t.Fatalf("test block is %d runes; it must sit between target and max", n)
	}
	para := strings.Repeat("Some words of prose. ", 40) // about 840 runes
	doc := "# Code\n\n" + para + "\n\n" + block + "\n\n" + para

	found := false
	for _, c := range ChunkMarkdown(doc, MarkdownOptions{}) {
		if n := utf8.RuneCountInString(c.Text); n > defaultMarkdownMax {
			t.Errorf("chunk of %d runes exceeds the max", n)
		}
		if strings.Contains(c.Text, "```go") {
			found = true
			if !strings.Contains(c.Text, block) {
				t.Errorf("code block was split although it fits under the max")
			}
		}
	}
	if !found {
		t.Fatal("code block missing from chunks")
	}
}

func TestChunkMarkdownSplitsOversizedCodeBlock(t *testing.T) {
	var code strings.Builder
	code.WriteString("```python\n")
	lines := 0
	for code.Len() < 3*defaultMarkdownMax {
		code.WriteString("print('line number for the test')\n")
		lines++
	}
	code.WriteString("```")
	chunks := ChunkMarkdown("# Big\n\n"+code.String(), MarkdownOptions{})
	if len(chunks) < 3 {
		t.Fatalf("got %d chunks for an oversized code block", len(chunks))
	}
	got := 0
	for _, c := range chunks {
		if n := utf8.RuneCountInString(c.Text); n > defaultMarkdownMax {
			t.Errorf("chunk of %d runes exceeds the max", n)
		}
		if c.HeadingPath() != "Big" {
			t.Errorf("heading path = %q", c.HeadingPath())
		}
		// Every piece is fenced again, so it is still a code block.
		if strings.Count(c.Text, "```")%2 != 0 || !strings.Contains(c.Text, "```python") {
			t.Errorf("piece is not a well-formed fenced block: %q", c.Text[:min(len(c.Text), 80)])
		}
		got += strings.Count(c.Text, "print('line number for the test')")
	}
	if got != lines {
		t.Errorf("pieces hold %d code lines, want %d", got, lines)
	}
}

func TestChunkMarkdownOversizedCodeLine(t *testing.T) {
	// One line longer than the max is cut hard, and every piece is fenced.
	doc := "~~~\n" + strings.Repeat("y", 3*defaultMarkdownMax) + "\n~~~"
	chunks := ChunkMarkdown(doc, MarkdownOptions{})
	if len(chunks) < 3 {
		t.Fatalf("got %d chunks", len(chunks))
	}
	total := 0
	for _, c := range chunks {
		if n := utf8.RuneCountInString(c.Text); n > defaultMarkdownMax {
			t.Errorf("chunk of %d runes exceeds the max", n)
		}
		if !strings.HasPrefix(c.Text, "~~~\n") || !strings.HasSuffix(c.Text, "\n~~~") {
			t.Errorf("piece is not fenced: %q", c.Text[:20])
		}
		total += strings.Count(c.Text, "y")
	}
	if total != 3*defaultMarkdownMax {
		t.Errorf("pieces hold %d runes of the line, want %d", total, 3*defaultMarkdownMax)
	}
}

func TestChunkMarkdownLongParagraph(t *testing.T) {
	sentence := "The quick brown fox jumps over the lazy dog near the quiet river bank. "
	para := strings.TrimSpace(strings.Repeat(sentence, 80)) // about 5600 runes, no blank line
	chunks := ChunkMarkdown(para, MarkdownOptions{})
	if len(chunks) < 4 {
		t.Fatalf("got %d chunks for a %d rune paragraph", len(chunks), len(para))
	}
	var words int
	for _, c := range chunks {
		if n := utf8.RuneCountInString(c.Text); n > defaultMarkdownMax {
			t.Errorf("chunk of %d runes exceeds the max", n)
		}
		if !strings.HasSuffix(c.Text, ".") {
			t.Errorf("chunk should end at a sentence end: %q", c.Text[len(c.Text)-30:])
		}
		words += len(strings.Fields(c.Text))
	}
	if want := len(strings.Fields(para)); words != want {
		t.Errorf("chunks hold %d words, want %d", words, want)
	}
}

func TestChunkMarkdownPacksParagraphsToTarget(t *testing.T) {
	para := strings.TrimSpace(strings.Repeat("plain text paragraph. ", 18)) // about 400 runes
	var paras []string
	for i := 0; i < 12; i++ {
		paras = append(paras, para)
	}
	chunks := ChunkMarkdown(strings.Join(paras, "\n\n"), MarkdownOptions{})
	if len(chunks) < 4 || len(chunks) > 6 {
		t.Fatalf("got %d chunks for twelve 400 rune paragraphs", len(chunks))
	}
	for _, c := range chunks {
		if c.HeadingPath() != "" {
			t.Errorf("plain text has no heading path, got %q", c.HeadingPath())
		}
		if n := utf8.RuneCountInString(c.Text); n > defaultMarkdownTarget+defaultMarkdownMin {
			t.Errorf("chunk of %d runes is well past the target", n)
		}
		for _, p := range strings.Split(c.Text, "\n\n") {
			if p != para {
				t.Errorf("a paragraph was split although it fits")
			}
		}
	}
}

func TestChunkMarkdownJoinsShortHeading(t *testing.T) {
	// A heading line alone is under Min, so it joins a following paragraph
	// that takes the chunk past Target but not past Max.
	body := strings.Repeat("a", 1500)
	chunks := ChunkMarkdown("# H\n\n"+body, MarkdownOptions{})
	if len(chunks) != 1 || chunks[0].Text != "# H\n\n"+body {
		t.Fatalf("heading did not join its paragraph: %d chunks", len(chunks))
	}
	// With the minimum turned off it stands alone.
	chunks = ChunkMarkdown("# H\n\n"+body, MarkdownOptions{Min: -1})
	if len(chunks) != 2 || chunks[0].Text != "# H" {
		t.Fatalf("Min -1: got %d chunks", len(chunks))
	}
}

func TestChunkMarkdownOptions(t *testing.T) {
	if got := (MarkdownOptions{}).withDefaults(); got != (MarkdownOptions{Target: 1200, Max: 2000, Min: 300}) {
		t.Errorf("defaults = %+v", got)
	}
	if got := (MarkdownOptions{Target: 3000}).withDefaults(); got.Max != 3000 {
		t.Errorf("Max below Target was not raised: %+v", got)
	}
	// Small sizes are respected, and tiny ones do not loop.
	doc := "# T\n\n" + strings.Repeat("word ", 200) + "\n\n```\n" + strings.Repeat("code line\n", 50) + "```"
	for _, o := range []MarkdownOptions{{Target: 100, Max: 150, Min: 20}, {Target: 1, Max: 1, Min: -1}} {
		for _, c := range ChunkMarkdown(doc, o) {
			if n := utf8.RuneCountInString(c.Text); o.Target > 1 && n > o.Max {
				t.Errorf("%+v: chunk of %d runes", o, n)
			}
		}
	}
}

func TestChunkMarkdownEdgeCases(t *testing.T) {
	if got := ChunkMarkdown("", MarkdownOptions{}); got != nil {
		t.Errorf("empty text gave %d chunks", len(got))
	}
	if got := ChunkMarkdown("  \n\n \n", MarkdownOptions{}); got != nil {
		t.Errorf("blank text gave %d chunks", len(got))
	}
	// Setext headings, closing hashes, a tag that is not a heading, CRLF.
	chunks := ChunkMarkdown("Title\r\n=====\r\n\r\n#tag here\r\n\r\nSub ##\r\n---\r\n\r\ntext\r\n\r\n## Closed ##\r\n\r\nmore\r\n", MarkdownOptions{})
	if got, want := mdPaths(chunks), "Title|Title > Sub ##|Title > Closed"; got != want {
		t.Errorf("heading paths = %q, want %q", got, want)
	}
	for _, c := range chunks {
		if strings.Contains(c.Text, "\r") {
			t.Errorf("CRLF survived in %q", c.Text)
		}
	}
	// An unterminated fence runs to the end and hides the heading in it.
	chunks = ChunkMarkdown("# A\n\n```\ncode\n# B\n", MarkdownOptions{})
	if len(chunks) != 1 || chunks[0].HeadingPath() != "A" {
		t.Errorf("unterminated fence: %+v", chunks)
	}
	// A very long single word still respects the max.
	for _, c := range ChunkMarkdown(strings.Repeat("x", 3*defaultMarkdownMax), MarkdownOptions{}) {
		if utf8.RuneCountInString(c.Text) > defaultMarkdownMax {
			t.Errorf("unbreakable text exceeded the max")
		}
	}
	// A thematic break under a line without letters is not a heading, and
	// "---" under a two-line paragraph is not one either.
	chunks = ChunkMarkdown("# H\n\n123\n---\n\none\ntwo\n---\n", MarkdownOptions{})
	if got := mdPaths(chunks); got != "H" {
		t.Errorf("thematic breaks: paths %q", got)
	}
	// Seven hashes, and four spaces of indentation, are not headings.
	chunks = ChunkMarkdown("# H\n\n####### seven\n\n    # indented\n", MarkdownOptions{})
	if got := mdPaths(chunks); got != "H" {
		t.Errorf("non-headings: paths %q", got)
	}
	// A leading byte order mark does not hide the first heading.
	chunks = ChunkMarkdown("\ufeff# First\n\nbody\n", MarkdownOptions{})
	if got := mdPaths(chunks); got != "First" {
		t.Errorf("byte order mark: paths %q", got)
	}
	// An empty heading is on the stack but adds no prefix to the passage.
	chunks = ChunkMarkdown("#", MarkdownOptions{})
	if len(chunks) != 1 || len(chunks[0].Headings) != 1 || chunks[0].Passage() != "#" {
		t.Errorf("empty heading: %+v", chunks)
	}
	// A heading with nothing under it is still a chunk.
	chunks = ChunkMarkdown("# Only", MarkdownOptions{})
	if len(chunks) != 1 || chunks[0].Text != "# Only" || chunks[0].HeadingPath() != "Only" {
		t.Errorf("lone heading: %+v", chunks)
	}
}

func TestChunkMarkdownNoHeadings(t *testing.T) {
	chunks := ChunkMarkdown("first paragraph\n\n\n\nsecond paragraph\n", MarkdownOptions{})
	if len(chunks) != 1 || chunks[0].Text != "first paragraph\n\nsecond paragraph" || chunks[0].Headings != nil {
		t.Errorf("plain text: %+v", chunks)
	}
}

func TestChunkMarkdownFrontMatterIsText(t *testing.T) {
	// Front matter is the caller's to strip; left in, it is prose and its
	// closing "---" is not taken for a setext underline.
	chunks := ChunkMarkdown("---\ntitle: x\ntags: [a]\n---\n\n# Body\n\ntext\n", MarkdownOptions{})
	if got := mdPaths(chunks); got != "|Body" {
		t.Fatalf("paths = %q", got)
	}
	if chunks[0].Text != "---\ntitle: x\ntags: [a]\n---" {
		t.Errorf("front matter chunk = %q", chunks[0].Text)
	}
}

func TestChunkMarkdownUnicode(t *testing.T) {
	// Sizes count runes, so multi-byte text is not cut short, and no rune
	// is ever split.
	word := "été日本語\U0001F600 "
	para := strings.Repeat(word, 600) // 4200 runes, well over 4200 bytes
	chunks := ChunkMarkdown("# Überschrift 日本\n\n"+para, MarkdownOptions{})
	if chunks[0].HeadingPath() != "Überschrift 日本" {
		t.Errorf("heading path = %q", chunks[0].HeadingPath())
	}
	total := 0
	for _, c := range chunks {
		if !utf8.ValidString(c.Text) {
			t.Errorf("chunk is not valid UTF-8")
		}
		n := utf8.RuneCountInString(c.Text)
		if n > defaultMarkdownMax {
			t.Errorf("chunk of %d runes exceeds the max", n)
		}
		total += strings.Count(c.Text, "\U0001F600")
	}
	if total != 600 {
		t.Errorf("chunks hold %d of 600 words", total)
	}
	if len(chunks) < 3 {
		t.Errorf("got %d chunks; sizes should count runes, not bytes", len(chunks))
	}
}
