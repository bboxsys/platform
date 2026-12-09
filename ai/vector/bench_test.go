package vector

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"
)

// The benchmarks build each index once per process and share it between
// sub-benchmarks. 1,000,000 vectors run only with VECTOR_BENCH_1M=1; they
// take minutes and several GB:
//
//	go test -run - -bench 'Search|Filter|Insert' -benchtime 2000x ./ai/vector/
//	go test -run - -bench Build -benchtime 1x ./ai/vector/
//	VECTOR_BENCH_1M=1 go test -run - -bench 'Search$|Build' -benchtime 1x -timeout 2h ./ai/vector/
//
// Every search benchmark reports its recall at 10 against Exact over the
// same queries, and every build the heap it took per vector.

type benchSet struct {
	vecs, queries [][]float32
	ids           []string
	exact         *Exact
	truth         [][]Hit
	indexes       map[string]Index
	heap          map[string]float64
}

var (
	benchMu   sync.Mutex
	benchSets = map[string]*benchSet{}
)

func benchSizes() []int {
	if os.Getenv("VECTOR_BENCH_1M") != "" {
		return []int{100_000, 1_000_000}
	}
	return []int{100_000}
}

func heapNow() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func getSet(b *testing.B, n, dim int) *benchSet {
	benchMu.Lock()
	defer benchMu.Unlock()
	key := fmt.Sprint(n, "/", dim)
	if s, ok := benchSets[key]; ok {
		return s
	}
	vecs, queries := dataset(21, n, 200, dim, true)
	s := &benchSet{vecs: vecs, queries: queries, indexes: map[string]Index{}, heap: map[string]float64{}}
	s.ids = make([]string, n)
	for i := range s.ids {
		s.ids[i] = id(i)
	}
	s.exact = mustExact(b, Options{Dim: dim})
	s.exact.AddBatch(s.ids, vecs)
	for _, q := range queries {
		h, _ := s.exact.Search(q, 10, nil)
		s.truth = append(s.truth, h)
	}
	benchSets[key] = s
	return s
}

// index builds kind over the set with AddBatch and records its heap.
func (s *benchSet) index(b *testing.B, kind string) Index {
	benchMu.Lock()
	defer benchMu.Unlock()
	if ix, ok := s.indexes[kind]; ok {
		return ix
	}
	dim := len(s.vecs[0])
	before := heapNow()
	var ix Index
	switch kind {
	case "exact":
		ix = mustExact(b, Options{Dim: dim})
	case "exact-int8":
		ix = mustExact(b, Options{Dim: dim, Int8: true})
	case "hnsw":
		ix = mustHNSW(b, Options{Dim: dim})
	case "hnsw-int8":
		ix = mustHNSW(b, Options{Dim: dim, Int8: true})
	}
	start := time.Now()
	if err := ix.AddBatch(s.ids, s.vecs); err != nil {
		b.Fatal(err)
	}
	b.Logf("%s n=%d dim=%d: built in %v", kind, len(s.vecs), dim, time.Since(start).Round(time.Millisecond))
	s.heap[kind] = float64(heapNow()-before) / float64(len(s.vecs))
	s.indexes[kind] = ix
	return ix
}

func (s *benchSet) recall(ix Index) float64 {
	found, total := 0, 0
	for i, q := range s.queries {
		got, _ := ix.Search(q, 10, nil)
		in := map[string]bool{}
		for _, h := range s.truth[i] {
			in[h.ID] = true
		}
		for _, h := range got {
			if in[h.ID] {
				found++
			}
		}
		total += len(s.truth[i])
	}
	return float64(found) / float64(total)
}

func BenchmarkSearch(b *testing.B) {
	for _, n := range benchSizes() {
		for _, dim := range []int{384, 1024} {
			for _, kind := range []string{"exact", "hnsw", "hnsw-int8"} {
				b.Run(fmt.Sprintf("%s/n=%d/dim=%d", kind, n, dim), func(b *testing.B) {
					s := getSet(b, n, dim)
					ix := s.index(b, kind)
					r := s.recall(ix)
					i := 0
					for b.Loop() {
						ix.Search(s.queries[i%len(s.queries)], 10, nil)
						i++
					}
					// After the loop: b.Loop resets the timer, which drops
					// metrics reported before it.
					b.ReportMetric(r, "recall@10")
					b.ReportMetric(s.heap[kind], "heap-B/vec")
					b.ReportMetric(float64(ix.Stats().Bytes)/float64(n), "est-B/vec")
				})
			}
		}
	}
}

// BenchmarkSearchEf shows what ef_search buys.
func BenchmarkSearchEf(b *testing.B) {
	for _, n := range benchSizes() {
		for _, dim := range []int{384, 1024} {
			for _, ef := range []int{10, 25, 50, 100, 200, 400} {
				b.Run(fmt.Sprintf("n=%d/dim=%d/ef=%d", n, dim, ef), func(b *testing.B) {
					s := getSet(b, n, dim)
					h := s.index(b, "hnsw").(*HNSW)
					defer func() { h.o.EfSearch = DefaultEfSearch }()
					h.o.EfSearch = ef
					r := s.recall(h)
					i := 0
					for b.Loop() {
						h.Search(s.queries[i%len(s.queries)], 10, nil)
						i++
					}
					b.ReportMetric(r, "recall@10")
				})
			}
		}
	}
}

// BenchmarkFilter searches with a filter letting through 1/every of the
// ids, spread over the clusters.
func BenchmarkFilter(b *testing.B) {
	s := getSet(b, 100_000, 384)
	h := s.index(b, "hnsw")
	num := make(map[string]int, len(s.ids))
	for i, x := range s.ids {
		num[x] = i
	}
	for _, every := range []int{2, 10, 50, 1000} {
		b.Run(fmt.Sprint("share=1/", every), func(b *testing.B) {
			f := func(x string) bool { return (num[x]*2654435761)%every == 0 }
			found, total := 0, 0
			for _, q := range s.queries {
				want, _ := s.exact.Search(q, 10, f)
				got, _ := h.Search(q, 10, f)
				in := map[string]bool{}
				for _, w := range want {
					in[w.ID] = true
				}
				for _, g := range got {
					if in[g.ID] {
						found++
					}
				}
				total += len(want)
			}
			i := 0
			for b.Loop() {
				h.Search(s.queries[i%len(s.queries)], 10, f)
				i++
			}
			b.ReportMetric(float64(found)/float64(total), "recall@10")
		})
	}
}

// BenchmarkBuild loads n vectors with AddBatch, the parallel build.
func BenchmarkBuild(b *testing.B) {
	for _, n := range benchSizes() {
		for _, dim := range []int{384, 1024} {
			for _, q8 := range []bool{false, true} {
				b.Run(fmt.Sprintf("int8=%v/n=%d/dim=%d", q8, n, dim), func(b *testing.B) {
					s := getSet(b, n, dim)
					for b.Loop() {
						h := mustHNSW(b, Options{Dim: dim, Int8: q8})
						if err := h.AddBatch(s.ids, s.vecs); err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(b.Elapsed().Microseconds())/float64(b.N*n), "us/vector")
				})
			}
		}
	}
}

// BenchmarkInsert adds one vector at a time to a graph of n, the live
// path: links computed while searches run, applied under the lock.
func BenchmarkInsert(b *testing.B) {
	for _, dim := range []int{384, 1024} {
		b.Run(fmt.Sprintf("n=100000/dim=%d", dim), func(b *testing.B) {
			s := getSet(b, 100_000, dim)
			h := mustHNSW(b, Options{Dim: dim})
			if err := h.AddBatch(s.ids, s.vecs); err != nil {
				b.Fatal(err)
			}
			extra, _ := dataset(22, 1000, 0, dim, true)
			i := 0
			for b.Loop() {
				h.Add(fmt.Sprint("extra", i), extra[i%len(extra)])
				i++
			}
		})
	}
}

// BenchmarkSaveWhileAdding saves a graph of 100,000 to a file while a
// writer adds a vector every 10 ms, and reports the save's time and the
// longest Add during it: a write waits for a piece of the copy, never for
// the disk.
func BenchmarkSaveWhileAdding(b *testing.B) {
	for _, dim := range []int{1024} {
		b.Run(fmt.Sprintf("n=100000/dim=%d", dim), func(b *testing.B) {
			s := getSet(b, 100_000, dim)
			h := s.index(b, "hnsw")
			extra, _ := dataset(23, 1000, 0, dim, true)
			path := b.TempDir() + "/snapshot"
			var saveMs, worstMs float64
			adds, k := 0, 0
			for b.Loop() {
				f, err := os.Create(path)
				if err != nil {
					b.Fatal(err)
				}
				stop := make(chan struct{})
				worst := make(chan time.Duration)
				go func() {
					var w time.Duration
					t := time.NewTicker(10 * time.Millisecond)
					defer t.Stop()
					for {
						select {
						case <-stop:
							worst <- w
							return
						case <-t.C:
						}
						start := time.Now()
						h.Add(fmt.Sprint("save-extra", k), extra[k%len(extra)])
						w = max(w, time.Since(start))
						k++
						adds++
					}
				}()
				start := time.Now()
				if err := h.Save(f, 1); err != nil {
					b.Fatal(err)
				}
				if err := f.Sync(); err != nil {
					b.Fatal(err)
				}
				saveMs = float64(time.Since(start).Microseconds()) / 1000
				close(stop)
				worstMs = float64((<-worst).Microseconds()) / 1000
				f.Close()
			}
			b.ReportMetric(saveMs, "save-ms")
			b.ReportMetric(worstMs, "longest-add-ms")
			b.ReportMetric(float64(adds)/float64(b.N), "adds/save")
		})
	}
}
