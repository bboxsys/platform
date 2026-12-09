package bm25

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

// The pooled per-record arrays have room for a quarter more records, so
// a search after a write reuses them rather than making them again.
func TestScratchOutlastsWrites(t *testing.T) {
	if raceOn {
		t.Skip("sync.Pool drops items at random under the race detector")
	}
	const n, writes = 20000, 200
	ix := New(Options{})
	for i := range n {
		mustAdd(t, ix, fmt.Sprint("r", i), fmt.Sprintf("common word%d", i%500))
	}
	mustAdd(t, ix, "rare", "quokka zebu")
	q := ix.Parse("quokka zebu")
	if got := ix.Search(q, SearchOptions{Limit: 10}); len(got.Hits) != 1 {
		t.Fatalf("hits %v", ids(got))
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := range writes {
		mustAdd(t, ix, fmt.Sprint("new", i), "common other")
		if got := ix.Search(q, SearchOptions{Limit: 10}); len(got.Hits) != 1 {
			t.Fatalf("hits %v", ids(got))
		}
	}
	runtime.ReadMemStats(&after)
	// A set made again is 18 bytes a record, 360 KB here; a write and a
	// search that reuse it allocate a few KB.
	per := (after.TotalAlloc - before.TotalAlloc) / writes
	if per > 64<<10 {
		t.Errorf("%d bytes allocated per write and search, want under 64 KiB", per)
	}
}

// BenchmarkSearchAfterAdd adds one record before each search for two
// rare words, the case where the per-record arrays are most of the cost.
// 1,000,000 records run only with BM25_BENCH_1M=1.
func BenchmarkSearchAfterAdd(b *testing.B) {
	sizes := []int{100_000}
	if os.Getenv("BM25_BENCH_1M") != "" {
		sizes = append(sizes, 1_000_000)
	}
	for _, n := range sizes {
		b.Run(fmt.Sprint("n=", n), func(b *testing.B) {
			ix := New(Options{})
			for i := range n {
				ix.Add(Record{ID: fmt.Sprint("r", i), Fields: []Field{{Text: fmt.Sprintf("common word%d", i%5000)}}})
			}
			ix.Add(Record{ID: "rare", Fields: []Field{{Text: "quokka zebu"}}})
			q := ix.Parse("quokka zebu")
			for _, add := range []bool{false, true} {
				b.Run(fmt.Sprint("add=", add), func(b *testing.B) {
					b.ReportAllocs()
					i := 0
					for b.Loop() {
						if add {
							ix.Add(Record{ID: fmt.Sprint("new", i), Fields: []Field{{Text: "common other"}}})
						}
						ix.Search(q, SearchOptions{Limit: 10})
						i++
					}
				})
			}
		})
	}
}
