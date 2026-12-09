package usage

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dgraph-io/badger/v4"
)

// TestWritesAfterCloseKeepTheNewestValue: after Close, writes run on their
// callers' goroutines; a write that reads the host's newest value and
// another that commits meanwhile leave the newest value in the store.
func TestWritesAfterCloseKeepTheNewestValue(t *testing.T) {
	s := newStore(t)
	r, err := NewRecorder(RecorderOptions{Instance: "svc", Store: s, Local: &fakeLocal{}, HeartbeatInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	r.Close()

	// The host keeps the newest value of its counter, as the gateway's
	// spend counters do, and puts reads it.
	var mu sync.Mutex
	value := 0
	puts := func() []Put {
		mu.Lock()
		defer mu.Unlock()
		return []Put{{Key: "host:counter", Value: []byte(strconv.Itoa(value))}}
	}
	charge := func(n int) {
		mu.Lock()
		value += n
		mu.Unlock()
	}

	// The first caller's write is held before its commit (the hook stands
	// for the scheduler pausing it there).
	var calls atomic.Int32
	held, release := make(chan struct{}), make(chan struct{})
	r.beforeWrite = func() {
		if calls.Add(1) == 1 {
			close(held)
			<-release
		}
	}
	charge(1)
	first := make(chan struct{})
	go func() {
		defer close(first)
		r.Write(puts, nil)
	}()
	<-held

	// A second caller charges and writes; its commit carries 2.
	charge(1)
	r.Write(puts, nil)

	close(release)
	<-first

	var got string
	err = s.DB.View(func(txn *badger.Txn) error {
		item, err := txn.Get([]byte("host:counter"))
		if errors.Is(err, badger.ErrKeyNotFound) {
			got = "absent"
			return nil
		}
		if err != nil {
			return err
		}
		b, err := item.ValueCopy(nil)
		got = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "2" {
		t.Errorf("host:counter = %s after both writes, want the newest value 2", got)
	}
}
