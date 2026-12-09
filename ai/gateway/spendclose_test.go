package gateway

import (
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestChargesAfterTheRecorderClosesAreAllKept: calls that end after the
// gateway's Close has closed the recorder charge on their own goroutines,
// concurrently; the store ends with every charge.
func TestChargesAfterTheRecorderClosesAreAllKept(t *testing.T) {
	f := newFixture(t)
	c := Caller{Identity: f.user.identity}
	now := time.Now().UTC()
	require.NoError(t, f.gw.rec.Close())

	const callers, each = 50, 20
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				f.gw.budgetChargeAt(c, "anthropic", 1, now)
			}
		}()
	}
	wg.Wait()

	for _, key := range []string{dayKey(c.Identity, now), monthKey(c.Identity, now), upstreamMonthKey("anthropic", now)} {
		var n int64
		require.NoError(t, f.gw.st.View(func(tx *store.Tx) error {
			var err error
			n, err = readCounter(tx, key)
			return err
		}))
		assert.EqualValues(t, callers*each, n, "%s: the store keeps an older value than the last charge", key)
	}
}
