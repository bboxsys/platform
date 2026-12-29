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
