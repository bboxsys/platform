package admin

import (
	"crypto/rand"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/ai/usage"
	"github.com/oklog/ulid/v2"
)

// BenchmarkUsageIndexAtItsBound fills a store with the calls of gateway
// callers that name a new user in each, until each has had more than an
// eighth of the default limit takes, and opens it again. It reports what
// the index holds: the combinations that keep their user (kept) and what
// the callers have of the limit (claims-%), the index as estimated (est-MB)
// and in the heap (heap-MB), and what one combination costs there
// (heap-B/combo), with the time of the open and of a summary by user. Run
// it with -benchtime=1x: one pass stores up to 320,000 records.
func BenchmarkUsageIndexAtItsBound(b *testing.B) {
	const each = 20000
	for _, bc := range []struct {
		callers  int
		together bool // the callers call in turns, not one after the other
		long     bool // names of 128 bytes, the most the gateway takes
	}{{1, false, false}, {4, false, false}, {8, false, false}, {8, true, false}, {8, false, true}, {8, true, true}, {16, false, false}, {16, true, false}, {16, true, true}} {
		b.Run(fmt.Sprintf("callers=%d/together=%v/long=%v", bc.callers, bc.together, bc.long), func(b *testing.B) {
			for b.Loop() {
				dir := b.TempDir() + "/ai_usage.db"
				us, err := NewAIUsageStore(dir, 0, nil)
				if err != nil {
					b.Fatal(err)
				}
				<-us.fillDone
				start := time.Now().UTC().Truncate(time.Hour).Add(-30 * 24 * time.Hour)
				batch := make([]usage.Record, 0, 1000)
				store := func() {
					us.mu.Lock()
					defer us.mu.Unlock()
					for _, err := range us.storeRecords(batch) {
						if err != nil {
							b.Fatal(err)
						}
					}
					batch = batch[:0]
				}
				for i := range bc.callers * each {
					caller, n := i/each, i%each
					if bc.together {
						caller, n = i%bc.callers, i/bc.callers
					}
					at := start.Add(time.Duration(n%(29*24)) * time.Hour).Add(time.Duration(i) * time.Millisecond)
					user := fmt.Sprintf("person-%d-%d@example.com", caller, n)
					if bc.long {
						user += strings.Repeat("x", 128-len(user))
					}
					batch = append(batch, usage.Record{
						ID: ulid.MustNew(ulid.Timestamp(at), rand.Reader).String(), Instance: gateway.UsageInstance,
						Service: "gateway_server", Host: "hub.example.com", At: at,
						RunRecord: ai.RunRecord{AccountID: "0197a3f0-0000-7000-8000-000000000001", UserID: fmt.Sprintf("U%055d", caller),
							Model: "vendor/large-model-1", Alias: "large", Operation: "messages", Provider: "vendor",
							OnBehalfAccount: "tenant", OnBehalfUser: user, Turns: 1, Usage: ai.Usage{InputTokens: 10, OutputTokens: 10}},
					})
					if len(batch) == cap(batch) {
						store()
					}
				}
				store()
				if err := us.Close(); err != nil {
					b.Fatal(err)
				}

				opened := time.Now()
				if us, err = NewAIUsageStore(dir, 0, nil); err != nil {
					b.Fatal(err)
				}
				<-us.fillDone
				openTime := time.Since(opened)
				asked := time.Now()
				if _, err := us.Summary(start, "day,identity,"+AIUsageGroupOnBehalfUser); err != nil {
					b.Fatal(err)
				}
				summaryTime := time.Since(asked)

				us.mu.Lock()
				combos, kept, claims := us.index.hours.aggs, 0, int64(0)
				for _, m := range us.index.hours.hours {
					for c := range m {
						if c.claims() {
							kept++
						}
					}
				}
				for payer, n := range us.index.hours.senderBytes {
					if strings.HasPrefix(payer, "on behalf:") {
						claims += n
					}
				}
				size := us.index.counts.size() + us.index.hours.size()
				us.mu.Unlock()
				held := heapHeld()
				us.mu.Lock()
				us.index = newUsageIndex()
				us.mu.Unlock()
				held -= heapHeld()
				if err := us.Close(); err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(kept), "kept")
				b.ReportMetric(100*float64(claims)/usageIndexMaxBytes, "claims-%")
				b.ReportMetric(float64(size)/(1<<20), "est-MB")
				b.ReportMetric(float64(held)/(1<<20), "heap-MB")
				b.ReportMetric(float64(held)/float64(combos), "heap-B/combo")
				b.ReportMetric(float64(openTime.Milliseconds()), "open-ms")
				b.ReportMetric(float64(summaryTime.Milliseconds()), "summary-ms")
			}
		})
	}
}

// heapHeld is the bytes of the heap in use after a collection.
func heapHeld() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}
