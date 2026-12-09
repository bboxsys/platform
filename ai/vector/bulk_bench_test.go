package vector

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkLoad builds an index of n vectors of 1024 dimensions read one
// by one from a source, as a caller loads its records: by AddBatch, which
// needs every vector held first, and by a bulk load through one reused
// buffer. It reports the heap the index keeps, the highest heap seen
// during the load (sampled every 2 ms with GOGC at 20, so it stays near
// the live heap) and their ratio. n is VECTOR_LOAD_N, 100,000 by default:
//
//	VECTOR_LOAD_N=5000 go test -run - -bench Load -benchtime 1x ./ai/vector/
func BenchmarkLoad(b *testing.B) {
	n := 100_000
	if s := os.Getenv("VECTOR_LOAD_N"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil {
			b.Fatal(err)
		}
		n = v
	}
	const dim = 1024
	ids := make([]string, n)
	for i := range ids {
		ids[i] = id(i)
	}
	// source fills buf with the i-th vector, as a decoder would.
	source := func(i int, buf []float32) {
		r := rand.New(rand.NewPCG(uint64(i), 9))
		for j := range buf {
			buf[j] = float32(r.NormFloat64())
		}
	}
	loads := map[string]func(Index){
		"addbatch": func(ix Index) {
			vecs := make([][]float32, 0, n)
			for i := range n {
				v := make([]float32, dim)
				source(i, v)
				vecs = append(vecs, v)
			}
			if err := ix.AddBatch(ids, vecs); err != nil {
				b.Fatal(err)
			}
		},
		"bulk": func(ix Index) {
			bl, err := BeginBulk(ix, n)
			if err != nil {
				b.Fatal(err)
			}
			buf := make([]float32, dim)
			for i := range n {
				source(i, buf)
				if err := bl.Append(ids[i], buf); err != nil {
					b.Fatal(err)
				}
			}
			if err := bl.Finish(); err != nil {
				b.Fatal(err)
			}
		},
	}
	for _, name := range []string{"addbatch", "bulk"} {
		b.Run(fmt.Sprintf("%s/n=%d/dim=%d", name, n, dim), func(b *testing.B) {
			old := debug.SetGCPercent(20)
			defer debug.SetGCPercent(old)
			var kept, peak float64
			for b.Loop() {
				base := heapNow()
				var top atomic.Uint64
				stop := make(chan struct{})
				sampled := make(chan struct{})
				go func() {
					defer close(sampled)
					var m runtime.MemStats
					t := time.NewTicker(2 * time.Millisecond)
					defer t.Stop()
					for {
						runtime.ReadMemStats(&m)
						if m.HeapAlloc > top.Load() {
							top.Store(m.HeapAlloc)
						}
						select {
						case <-stop:
							return
						case <-t.C:
						}
					}
				}()
				ix := mustHNSW(b, Options{Dim: dim})
				loads[name](ix)
				close(stop)
				<-sampled
				after := heapNow()
				runtime.KeepAlive(ix)
				kept = float64(after-base) / (1 << 20)
				peak = float64(top.Load()-min(top.Load(), base)) / (1 << 20)
			}
			b.ReportMetric(kept, "kept-MiB")
			b.ReportMetric(peak, "peak-MiB")
			b.ReportMetric(peak/kept, "peak/kept")
		})
	}
}
