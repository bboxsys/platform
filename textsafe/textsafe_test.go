package textsafe

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProseRemovesMarkupAndLinks(t *testing.T) {
	got := Prose("see <b>this</b> [link](http://example.com)\x00 and\nthat", ProseLimit)
	if want := "see &lt;b&gt;this&lt;/b&gt; [link] (http://example.com) and that"; got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestTruncateAndOneLine(t *testing.T) {
	cases := []struct{ got, want string }{
		{Truncate("abcdef", 5), "ab..."},
		{Truncate("abc", 5), "abc"},
		{Truncate("ab   cdef", 6), "ab..."},
		{Truncate("abc", 0), ""},
		{Truncate("abcdef", 3), "..."},
		{Truncate("abcdef", 2), "ab"},
		{Truncate("abcdef", 1), "a"},
		{Truncate("abcdef", -1), ""},
		{OneLine("  a \n\t b  ", OneLineLimit), "a b"},
		{OneLine("a\u00a0\u2028b", OneLineLimit), "a b"},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d: got %q want %q", i, c.got, c.want)
		}
	}
	if n := utf8.RuneCountInString(OneLine(strings.Repeat("x", 500), 300)); n != 300 {
		t.Errorf("length = %d", n)
	}
	if got := Truncate(strings.Repeat("é", 10), 5); got != "éé..." {
		t.Errorf("runes: %q", got)
	}
}

func TestCodeAndBlockCannotBreakOut(t *testing.T) {
	if strings.Contains(Code("kubectl get `whoami`", CodeLimit), "`") {
		t.Error("a backtick survived Code")
	}
	if strings.Contains(Block("before ``` after", BlockLimit), "```") {
		t.Error("a fence survived Block")
	}
	if got := Block("a\x01b\nc\td", BlockLimit); got != "ab\nc\td" {
		t.Errorf("block = %q", got)
	}
}

func TestCellEscapesPipes(t *testing.T) {
	if got := Cell("a | b <script>", CellLimit); got != `a \| b &lt;script&gt;` {
		t.Errorf("cell = %q", got)
	}
}

func TestParagraphsKeepBreaksAndCleanEachPart(t *testing.T) {
	got := Paragraphs("First <b>part</b>\nstill first.\n\n\nSecond [x](http://example.com) part.", ParagraphsLimit)
	want := "First &lt;b&gt;part&lt;/b&gt; still first.\n\nSecond [x] (http://example.com) part."
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	if got := Paragraphs("a  \n \t\n  b\n\n\n\nc", ParagraphsLimit); got != "a\n\nb\n\nc" {
		t.Errorf("runs of blank lines: %q", got)
	}
	if got := Paragraphs("\n\nonly\n\n", ParagraphsLimit); got != "only" {
		t.Errorf("empty parts: %q", got)
	}
}

func TestStripControlKeepsTabNewlineAndReturn(t *testing.T) {
	if got := StripControl("a\x00\x08\x0b\x0c\x0e\x1f\x7fb\t\n\r"); got != "ab\t\n\r" {
		t.Errorf("got %q", got)
	}
}

// Nothing that shows no mark of its own passes: C1 controls, the marks
// that turn the direction of the text around them, and those of no width.
func TestStripControlTakesOutWhatHides(t *testing.T) {
	for name, hidden := range map[string]string{
		"C1":            "\u0080\u0085\u009b\u009f",
		"bidirectional": "\u061c\u200e\u200f\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069",
		"zero width":    "\u200b\u200c\u200d\u2060\ufeff\u00ad\u180e",
		"tags":          "\U000e0001\U000e0041\U000e007f",
	} {
		if got := StripControl("a" + hidden + "b"); got != "ab" {
			t.Errorf("%s: %q", name, got)
		}
		if got := Prose(hidden+"a "+hidden+"b", ProseLimit); got != "a b" {
			t.Errorf("%s in prose: %q", name, got)
		}
	}
	if got := Block("a`\u200b``b", BlockLimit); got != "a'''b" {
		t.Errorf("a fence put together by the strip: %q", got)
	}
	const kept = "é\u00a0ü \u4f60\u597d \u0645\u0631 \U0001f600"
	if got := StripControl(kept); got != kept {
		t.Errorf("got %q, want %q", got, kept)
	}
}

func TestTruncateNeverAnswersMoreThanItsLimit(t *testing.T) {
	for _, s := range []string{"", "a", "ab  cd", "      ", strings.Repeat("é", 12)} {
		for limit := -1; limit < 15; limit++ {
			if n := utf8.RuneCountInString(Truncate(s, limit)); n > max(limit, 0) {
				t.Errorf("Truncate(%q, %d) has %d characters", s, limit, n)
			}
		}
	}
}

// Prose stays the one paragraph it is put in: nothing at its start makes a
// block, a definition or a check box of it, and no entity brings a hidden
// character back.
func TestProseStartsNoBlock(t *testing.T) {
	for in, want := range map[string]string{
		"# title":                        `\# title`,
		"- item":                         `\- item`,
		"* item":                         `\* item`,
		"---":                            `\---`,
		"* * *":                          `\* * *`,
		"===":                            `\===`,
		"~~~ sh":                         `\~~~ sh`,
		"```sh rm":                       "\\`\\`\\`sh rm",
		"1. first":                       `1\. first`,
		"12) twelfth":                    `12\) twelfth`,
		"[x]: http://example.com":        `\[x]: http://example.com`,
		"[^1]: a note":                   `\[^1]: a note`,
		"[x] done":                       `\[x] done`,
		"> quoted":                       "&gt; quoted",
		"&#x202e;drow &lt;b&gt; AT&T":    "&amp;#x202e;drow &amp;lt;b&amp;gt; AT&T",
		`C:\_tmp \](http://example.com)`: `C:\\_tmp \\] (http://example.com)`,
		"#1 of 3, -5 or 1.5 * 2":         "#1 of 3, -5 or 1.5 * 2",
		"*emphasis* and `code\\`":        "*emphasis* and `code\\`",
	} {
		if got := Prose(in, ProseLimit); got != want {
			t.Errorf("Prose(%q) = %q, want %q", in, got, want)
		}
	}
}

// A backtick that opens no inline code is escaped: it would take the
// markup after the text into code, and leave open the code that follows.
func TestProseLeavesNoBacktickOpen(t *testing.T) {
	for in, want := range map[string]string{
		"run `a` or `b":                  "run `a` or \\`b",
		"``a` b":                         "\\`\\`a\\` b",
		"``a`b``":                        "``a`b``",
		"http://example.com/` and `more": "http://example.com/\\` and \\`more",
	} {
		if got := Prose(in, ProseLimit); got != want {
			t.Errorf("Prose(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestACellIsNotEndedByItsText(t *testing.T) {
	for in, want := range map[string]string{
		`a \| b`:    `a \\\| b`,
		"`a \\| b`": "`a \\\\\\| b`",
		`end\`:      `end\\`,
		"# 1":       "# 1",
	} {
		if got := Cell(in, CellLimit); got != want {
			t.Errorf("Cell(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Block("a\n~~~\nb", BlockLimit); strings.Contains(got, "~~~") {
		t.Errorf("a tilde fence survived Block: %q", got)
	}
}

// What can carry a text of its own unseen goes too.
func TestStripControlTakesOutSelectorsAndFillers(t *testing.T) {
	for r := range map[rune]bool{0xfe00: true, 0xfe0f: true, 0xe0100: true, 0xe01ef: true, 0x115f: true, 0x1160: true,
		0x3164: true, 0xffa0: true, 0x17b4: true, 0x180b: true, 0xfff9: true, 0xfffb: true, 0x1d173: true} {
		if got := StripControl("a" + string(r) + "b"); got != "ab" {
			t.Errorf("%U stays: %q", r, got)
		}
	}
	if got := StripControl("a\xffb"); got != "a\ufffdb" {
		t.Errorf("not UTF-8: %q", got)
	}
}

// A cut falls between what a reader sees as characters.
func TestTruncateCutsNoCharacterInTwo(t *testing.T) {
	for _, c := range []struct {
		s     string
		limit int
		want  string
	}{
		{"abce\u0301def", 7, "abc..."},                                                  // e and its accent
		{"ab\U0001f44d\U0001f3ffcdef", 6, "ab..."},                                      // a thumb and its skin tone
		{"a\U0001f1e9\U0001f1ea\U0001f1eb\U0001f1f7bcd", 5, "a..."},                     // the first of two flags
		{"a\U0001f1e9\U0001f1ea\U0001f1eb\U0001f1f7bcd", 6, "a\U0001f1e9\U0001f1ea..."}, // between them
		{"e\u0301", 1, ""},
	} {
		if got := Truncate(c.s, c.limit); got != c.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", c.s, c.limit, got, c.want)
		}
	}
}

// A limit counts what is there before anything is escaped, and no escape
// is cut in half.
func TestParagraphsAreCutBeforeTheyAreEscaped(t *testing.T) {
	if got := Paragraphs("<<<<\n\n<<<<<<<<", 9); got != "&lt;&lt;&lt;&lt;..." {
		t.Errorf("got %q", got)
	}
	if got := Paragraphs("<a>\n\n# b", 8); got != "&lt;a&gt;\n\n\\# b" {
		t.Errorf("got %q", got)
	}
}
