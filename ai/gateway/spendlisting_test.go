package gateway

import (
	"testing"
	"time"

	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTheSpendListingDoesNotHoldUpACallsBudgetCheck: the admin's spend
// listing scans every spend counter, 40 day and 13 month counters per
// identity; a call's budget check (spendOf) made during the scan does not
// wait for it.
func TestTheSpendListingDoesNotHoldUpACallsBudgetCheck(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC()
	const identities = 1000
	require.NoError(t, f.gw.st.Update(func(tx *store.Tx) error {
		for i := range identities {
			id := "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOPQRSTUV" + time.Duration(i).String()
			for d := range 40 {
				if err := tx.Put(dayKey(id, now.AddDate(0, 0, -d)), []byte("5")); err != nil {
					return err
				}
			}
			for m := range 13 {
				if err := tx.Put(monthKey(id, now.AddDate(0, -m, 0)), []byte("5")); err != nil {
					return err
				}
			}
		}
		return nil
	}))
	c := Caller{Identity: f.user.identity}
	start := make(chan struct{})
	listed := make(chan time.Duration)
	go func() {
		<-start
		t0 := time.Now()
		_, err := f.gw.spendIdentities(now)
		assert.NoError(t, err)
		listed <- time.Since(t0)
	}()
	close(start)
	time.Sleep(time.Millisecond)
	t0 := time.Now()
	_, _, err := f.gw.spendOf(c.Identity, now)
	require.NoError(t, err)
	wait := time.Since(t0)
	scan := <-listed
	t.Logf("listing %v, a call's spend read during it %v", scan, wait)
	assert.Less(t, wait, 5*time.Millisecond, "a call's budget check waited on the spend listing's scan")
}
