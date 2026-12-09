package natsapi

import (
	"sync"
	"testing"
	"time"

	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// TestOneStatusListenerPerConnection: the reads in flight on a connection
// share one nats.go status listener, removed with the last of them.
func TestOneStatusListenerPerConnection(t *testing.T) {
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(srv.Shutdown)
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)

	const n = 1000
	watches := make([]*reconnectWatch, n)
	var wg sync.WaitGroup
	for i := range watches {
		wg.Add(1)
		go func() {
			defer wg.Done()
			watches[i] = watchReconnects(nc)
		}()
	}
	wg.Wait()
	connWatches.mu.Lock()
	cw := connWatches.m[nc]
	connWatches.mu.Unlock()
	if cw == nil || cw.refs != n {
		t.Fatalf("shared watch %+v, want one with %d references", cw, n)
	}
	for _, w := range watches {
		if w.cw != cw {
			t.Fatal("a read has a listener of its own")
		}
	}

	// A status reaches every watcher.
	cw.ch <- nats.CONNECTED
	for i, w := range watches {
		select {
		case <-w.ch:
		case <-time.After(time.Second):
			t.Fatalf("watch %d heard nothing", i)
		}
	}

	for _, w := range watches {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.stop()
			w.stop()
		}()
	}
	wg.Wait()
	connWatches.mu.Lock()
	_, still := connWatches.m[nc]
	connWatches.mu.Unlock()
	if still {
		t.Fatal("the shared watch outlived its last read")
	}
	select {
	case _, ok := <-cw.ch:
		if ok {
			t.Fatal("the listener was not removed")
		}
	case <-time.After(time.Second):
		t.Fatal("the listener was not removed")
	}
}
