package workqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// With Existing the stream is opened as it is: a missing one is an error to
// try again on and is not made, one with other limits is not changed, and
// one without the subjects asked for is not ready.
func TestAnExistingStreamIsNeitherMadeNorChanged(t *testing.T) {
	nc := connect(t, startServer(t, t.TempDir()))
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testContext(t)
	cfg := Config{Stream: "WORK", Subjects: []string{"work.>"}, MaxBytes: 1 << 20, Existing: true, Logger: quietLogger()}
	if _, err := New(ctx, nc, cfg); !errors.Is(err, ErrStreamNotReady) {
		t.Fatalf("without the stream: %v", err)
	}
	if _, err := js.Stream(ctx, "WORK"); !errors.Is(err, jetstream.ErrStreamNotFound) {
		t.Fatalf("the stream was made: %v", err)
	}

	made := cfg
	made.Existing, made.Subjects, made.MaxBytes = false, []string{"work.a.>"}, 2<<20
	if _, err := New(ctx, nc, made); err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, nc, cfg); !errors.Is(err, ErrStreamNotReady) {
		t.Fatalf("a stream that lacks a subject: %v", err)
	}
	made.Subjects = cfg.Subjects
	if _, err := New(ctx, nc, made); err != nil {
		t.Fatal(err)
	}
	q, err := New(ctx, nc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := js.Stream(ctx, "WORK")
	if err != nil || s.CachedInfo().Config.MaxBytes != 2<<20 {
		t.Fatalf("the stream was changed: %+v, %v", s, err)
	}

	done := make(chan string, 1)
	c, err := q.Consume(ctx, fast("a"), func(_ context.Context, m Message) error {
		done <- string(m.Data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Stop(context.Background())
	publish(t, q, "work.a", "1", "x")
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the work did not arrive")
	}

	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "PLAIN", Subjects: []string{"plain.>"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, nc, Config{Stream: "PLAIN", Subjects: []string{"plain.>"}, Existing: true, Logger: quietLogger()}); !errors.Is(err, ErrIncompatibleStream) {
		t.Fatalf("a stream that is no work queue: %v", err)
	}
}

func TestCovers(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"a.>", "a.>", true}, {"a.>", "a.b.c", true}, {"a.>", "a.*", true}, {">", "a", true}, {"a.*", "a.*", true}, {"a.*", "a.b", true},
		{"a.>", "a", false}, {"a.b.>", "a.>", false}, {"a.*", "a.>", false}, {"a.*", "a.b.c", false}, {"a.b", "a.*", false}, {"a.b.c", "a.b", false}, {"b.>", "a.>", false},
	} {
		if got := covers(c.a, c.b); got != c.want {
			t.Errorf("covers(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
