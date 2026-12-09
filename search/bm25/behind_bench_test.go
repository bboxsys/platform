package bm25

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// BenchmarkBehindACostlySearch is the case of Brian's ixbench -mode
// phrases at 100,000 records: a costly search of four phrases of frequent
// words and many frequent words joined by or, then, while it runs, one
// write and, while the write may wait, one typical search. It reports how long the costly search
// takes alone, how long the write and the typical search take while it
// runs, and the typical search alone.
func BenchmarkBehindACostlySearch(b *testing.B) {
	recs := benchCorpus(100000)
	ix := New(Options{})
	for _, r := range recs {
		ix.Add(r)
	}
	// The most frequent words of the corpus, by document frequency.
	type wf struct {
		w  string
		df int
	}
	var freq []wf
	seen := map[string]bool{}
	for _, r := range recs[:2000] {
		for _, tok := range Tokenize(r.Fields[2].Text) {
			if !seen[tok.Term] {
				seen[tok.Term] = true
				freq = append(freq, wf{tok.Term, ix.DocFreq(tok.Term)})
			}
		}
	}
	slices.SortFunc(freq, func(a, b wf) int { return b.df - a.df })
	var parts []string
	for i := 0; i < 8; i += 2 {
		parts = append(parts, `"`+freq[i].w+" "+freq[i+1].w+`"`)
	}
	for _, f := range freq[:60] {
		parts = append(parts, f.w)
	}
	costly := ix.Parse(strings.Join(parts, " or "))
	toks := Tokenize(recs[123].Fields[2].Text)
	typical := Terms(toks[0].Term, toks[1].Term, toks[2].Term)
	o := SearchOptions{Limit: 200}
	ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

	start := time.Now()
	ix.Search(costly, o)
	alone := time.Since(start)
	start = time.Now()
	ix.Search(typical, o)
	typicalAlone := time.Since(start)
	var write, behind time.Duration
	n := 0
	for b.Loop() {
		var wg sync.WaitGroup
		wg.Go(func() { ix.Search(costly, o) })
		time.Sleep(alone / 5)
		wg.Go(func() {
			start := time.Now()
			ix.Add(Record{ID: fmt.Sprint("new", n), Fields: recs[n%len(recs)].Fields})
			write += time.Since(start)
		})
		time.Sleep(alone / 10)
		start := time.Now()
		ix.Search(typical, o)
		behind += time.Since(start)
		wg.Wait()
		n++
	}
	b.ReportMetric(ms(alone), "costly-ms")
	b.ReportMetric(ms(typicalAlone), "typical-alone-ms")
	b.ReportMetric(ms(write)/float64(n), "write-behind-ms")
	b.ReportMetric(ms(behind)/float64(n), "typical-behind-ms")
}
