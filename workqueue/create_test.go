package workqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// failingCreate is a JetStream whose CreateStream fails a number of times
// before it succeeds. No other method is called by createStream.
type failingCreate struct {
	jetstream.JetStream
	fail  int
	err   error
	calls int
}

func (f *failingCreate) CreateStream(context.Context, jetstream.StreamConfig) (jetstream.Stream, error) {
	f.calls++
	if f.calls <= f.fail {
		return nil, f.err
	}
	return nil, nil
}

func TestCreateStreamTriesAgainWhenTheStoreCouldNotBeMade(t *testing.T) {
	old := createWaits
	createWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { createWaits = old })
	store := &jetstream.APIError{Code: 500, ErrorCode: storeFailed, Description: "error creating store for stream"}

	// The store error passes: the next try succeeds.
	f := &failingCreate{fail: 2, err: store}
	if _, err := createStream(context.Background(), f, jetstream.StreamConfig{Name: "S"}); err != nil {
		t.Fatalf("a store error that passes: %v", err)
	}
	if f.calls != 3 {
		t.Fatalf("calls: got %d, want 3", f.calls)
	}

	// It stays: the error is returned after the last try.
	f = &failingCreate{fail: 10, err: store}
	if _, err := createStream(context.Background(), f, jetstream.StreamConfig{Name: "S"}); !errors.Is(err, store) {
		t.Fatalf("a store error that stays: got %v", err)
	}
	if f.calls != len(createWaits)+1 {
		t.Fatalf("calls: got %d, want %d", f.calls, len(createWaits)+1)
	}

	// Another error is returned at once.
	other := &jetstream.APIError{Code: 400, ErrorCode: 10058, Description: "stream name already in use"}
	f = &failingCreate{fail: 10, err: other}
	if _, err := createStream(context.Background(), f, jetstream.StreamConfig{Name: "S"}); !errors.Is(err, other) || f.calls != 1 {
		t.Fatalf("another error: got %v after %d calls, want it after 1", err, f.calls)
	}

	// A cancelled context ends the waiting.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	createWaits = []time.Duration{time.Hour}
	f = &failingCreate{fail: 10, err: store}
	if _, err := createStream(ctx, f, jetstream.StreamConfig{Name: "S"}); err == nil || f.calls != 1 {
		t.Fatalf("a cancelled context: got %v after %d calls", err, f.calls)
	}
}
