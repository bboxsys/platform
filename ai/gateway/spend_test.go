package gateway

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBudgetChargeDoesNotWaitOnTheStore: a charge adds to the counters in
// memory and leaves their write to the recorder's writer. While the writer
// is held, charges return, and the spend, the check, the listing and the
// balance count them; once it goes on, the store holds them.
func TestBudgetChargeDoesNotWaitOnTheStore(t *testing.T) {
	f := newFixture(t, withBudget("1", ""))
	c := Caller{Identity: f.user.identity}
	now := time.Now().UTC()

	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	f.gw.rec.Write(func() []usage.Put { <-release; return nil }, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 5 {
					f.gw.budgetChargeAt(c, "anthropic", 10_000, now)
				}
			}()
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("budgetCharge waited on the store's commit")
	}

	stored := func(key string) (int64, bool) {
		var n int64
		found := true
		require.NoError(t, f.gw.st.View(func(tx *store.Tx) error {
			var err error
			n, err = readCounter(tx, key)
			if _, gerr := tx.Get(key); errors.Is(gerr, badger.ErrKeyNotFound) {
				found = false
			}
			return err
		}))
		return n, found
	}
	_, found := stored(dayKey(c.Identity, now))
	assert.False(t, found, "the day's counter is in the store before the writer went on")

	day, month, err := f.gw.spendOf(c.Identity, now)
	require.NoError(t, err)
	assert.EqualValues(t, 1_000_000, day)
	assert.EqualValues(t, 1_000_000, month)
	over, period, _ := f.gw.budgetCheckAt(c, now)
	assert.True(t, over)
	assert.Equal(t, "daily", period)
	ids, err := f.gw.spendIdentities(now)
	require.NoError(t, err)
	assert.Contains(t, ids, c.Identity)
	up, err := f.gw.counter(upstreamMonthKey("anthropic", now))
	require.NoError(t, err)
	assert.EqualValues(t, 1_000_000, up)

	once.Do(func() { close(release) })
	f.gw.rec.Flush()
	for _, key := range []string{dayKey(c.Identity, now), monthKey(c.Identity, now), upstreamMonthKey("anthropic", now)} {
		n, found := stored(key)
		assert.True(t, found, key)
		assert.EqualValues(t, 1_000_000, n, key)
	}
	f.gw.spend.mu.Lock()
	pending := len(f.gw.spend.pending)
	f.gw.spend.mu.Unlock()
	assert.Zero(t, pending, "a committed counter leaves pending")
}

// TestBudgetChargeAfterTheRecorderCloses: a charge after the recorder has
// closed is written at once.
func TestBudgetChargeAfterTheRecorderCloses(t *testing.T) {
	f := newFixture(t)
	c := Caller{Identity: f.user.identity}
	now := time.Now().UTC()
	require.NoError(t, f.gw.rec.Close())
	f.gw.budgetChargeAt(c, "", 7, now)
	var n int64
	require.NoError(t, f.gw.st.View(func(tx *store.Tx) error {
		var err error
		n, err = readCounter(tx, monthKey(c.Identity, now))
		return err
	}))
	assert.EqualValues(t, 7, n)
}
