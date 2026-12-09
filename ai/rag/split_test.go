package rag

import (
	"math/rand"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
)

// mdSplitProseV038 is mdSplitProse as v0.38.0 had it, the reference the
// present one must match piece for piece.
func mdSplitProseV038(text string, limit int) []string {
	var out []string
	rest := []rune(strings.TrimSpace(text))
	for len(rest) > limit {
		cut := mdBreakBefore(rest, limit)
		out = append(out, strings.TrimSpace(string(rest[:cut])))
		rest = []rune(strings.TrimLeftFunc(string(rest[cut:]), unicode.IsSpace))
	}
	if len(rest) > 0 {
		out = append(out, string(rest))
	}
	return out
}

// randomProse joins words of every width with every kind of white space a
// cut can land on, sentence ends, long words with no break, and bytes that
// are not UTF-8.
func randomProse(r *rand.Rand, runes int) string {
	words := []string{"a", "word", "café", "naïve", "日本語", "текст", "😀🎉", "x.", "end!", "why?", "\xff\xfe", strings.Repeat("long", 40)}
	spaces := []string{" ", " ", " ", "\n", "\n", "\t", "  ", " \n ", "\u00a0", "\u0085", "\u2003", "\u3000", "\r\n", "\v", "\f"}
	var b strings.Builder
	if r.Intn(3) == 0 {
		b.WriteString(spaces[r.Intn(len(spaces))])
	}
	for n := 0; n < runes; {
		w := words[r.Intn(len(words))]
		s := spaces[r.Intn(len(spaces))]
		b.WriteString(w)
		b.WriteString(s)
		n += len([]rune(w)) + len([]rune(s))
	}
	return b.String()
}

func TestSplitProseMatchesV038(t *testing.T) {
	r := rand.New(rand.NewSource(73))
	limits := []int{1, 2, 3, 5, 17, 64, 300, 1200}
	for i := range 400 {
		limit := limits[i%len(limits)]
		text := randomProse(r, 1+r.Intn(limit*12+40))
		got, want := mdSplitProse(text, limit), mdSplitProseV038(text, limit)
		if !slices.Equal(got, want) {
			t.Fatalf("limit %d, text %q:\n got %q\nwant %q", limit, text, got, want)
		}
	}
	for _, text := range []string{"", " ", "\n\n\t", "one", " one ", strings.Repeat("x", 5000), strings.Repeat("\u3000", 3000) + "y"} {
		for _, limit := range []int{1, 7, 1200} {
			if got, want := mdSplitProse(text, limit), mdSplitProseV038(text, limit); !slices.Equal(got, want) {
				t.Fatalf("limit %d, text of %d bytes: got %d pieces, want %d", limit, len(text), len(got), len(want))
			}
		}
	}
}

// logParagraph is size bytes of log lines with single line breaks: one
// block of text with no blank line, as a log or a CSV file is.
func logParagraph(size int) string {
	r := rand.New(rand.NewSource(5))
	words := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel"}
	var b strings.Builder
	for i := 0; b.Len() < size-120; i++ {
		b.WriteString("2026-12-08T00:00:00Z host service level=info msg=\"")
		b.WriteString(words[r.Intn(len(words))] + " " + words[r.Intn(len(words))] + " " + words[r.Intn(len(words))])
		b.WriteString("\" n=" + strconv.Itoa(i) + "\n")
	}
	return b.String()
}

func TestSplitProseLogMatchesV038(t *testing.T) {
	text := logParagraph(256 << 10)
	got, want := mdSplitProse(text, defaultMarkdownTarget), mdSplitProseV038(text, defaultMarkdownTarget)
	if !slices.Equal(got, want) {
		t.Fatalf("got %d pieces, want %d", len(got), len(want))
	}
}

// A block of 2 MiB with no blank line is chunked in time and memory that
// follow its length: v0.38.0 took tens of seconds and 9 GiB.
func TestChunkMarkdownOneLongParagraph(t *testing.T) {
	text := logParagraph(2 << 20)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	chunks := ChunkMarkdown(text, MarkdownOptions{})
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	if len(chunks) < 1500 {
		t.Fatalf("%d chunks", len(chunks))
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 {
		t.Errorf("%d MiB allocated, want under 64 MiB", alloc>>20)
	}
	if !raceOn && took > time.Second {
		t.Errorf("took %v, want under 1 s", took)
	}
}

func BenchmarkChunkMarkdownOneLongParagraph(b *testing.B) {
	text := logParagraph(2 << 20)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		ChunkMarkdown(text, MarkdownOptions{})
	}
}
