package bm25

import (
	"fmt"
	"math/rand"
	"os"
	"testing"
)

// scopeCorpus is benchCorpus in five groups of about 60, 25, 10, 4 and 1
// percent, as the knowledge service's scopes of the M2 corpora are, with
// queries of three words of four letters or more from one record.
func scopeCorpus(n int) (*Index, []Query, map[string]string) {
	recs := benchCorpus(n)
	ix := New(Options{})
	groupOf := make(map[string]string, n)
	for i, r := range recs {
		switch p := i % 100; {
		case p < 60:
			r.Group = "a"
		case p < 85:
			r.Group = "b"
		case p < 95:
			r.Group = "c"
		case p < 99:
			r.Group = "d"
		default:
			r.Group = "e"
		}
		groupOf[r.ID] = r.Group
		ix.Add(r)
	}
	rng := rand.New(rand.NewSource(9))
	var qs []Query
	for len(qs) < 400 {
		var words []string
		for _, t := range Tokenize(recs[rng.Intn(n)].Fields[2].Text) {
			if len(t.Term) >= 4 && len(words) < 3 {
				words = append(words, t.Term)
			}
		}
		if len(words) == 3 {
			qs = append(qs, Terms(words...))
		}
	}
	return ix, qs, groupOf
}

// BenchmarkScopedSearch is the first keyword pass of a knowledge search
// (AllFirst, limit 50) by what the caller sees: every group, the
// smallest group through Groups, and the smallest group through a
// filter alone, which scores every group first. 1,000,000 records run
// only with BM25_BENCH_1M=1.
func BenchmarkScopedSearch(b *testing.B) {
	sizes := []int{100_000}
	if os.Getenv("BM25_BENCH_1M") != "" {
		sizes = append(sizes, 1_000_000)
	}
	for _, n := range sizes {
		ix, qs, groupOf := scopeCorpus(n)
		onlyE := func(id string) bool { return groupOf[id] == "e" }
		variants := []struct {
			name string
			o    SearchOptions
		}{
			{"every", SearchOptions{}},
			{"every-filter", SearchOptions{Filter: func(id string) bool { return groupOf[id] != "" }}},
			{"five-groups", SearchOptions{Groups: []string{"a", "b", "c", "d", "e"}}},
			{"e-groups", SearchOptions{Groups: []string{"e"}}},
			{"e-filter", SearchOptions{Filter: onlyE}},
		}
		for _, v := range variants {
			o := v.o
			o.Match, o.Limit = AllFirst, 50
			b.Run(fmt.Sprintf("n=%d/%s", n, v.name), func(b *testing.B) {
				b.ReportAllocs()
				i := 0
				for b.Loop() {
					ix.Search(qs[i%len(qs)], o)
					i++
				}
			})
			b.Run(fmt.Sprintf("n=%d/%s/parallel", n, v.name), func(b *testing.B) {
				b.ReportAllocs()
				b.SetParallelism(2)
				b.RunParallel(func(pb *testing.PB) {
					i := 0
					for pb.Next() {
						ix.Search(qs[i%len(qs)], o)
						i++
					}
				})
			})
		}
	}
}
