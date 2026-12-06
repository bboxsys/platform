package workqueue

import (
	"context"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/rs/zerolog"
)

// startServer starts an embedded NATS server with JetStream on storeDir and
// a random port. It is shut down with the test unless the test does it
// first.
func startServer(t *testing.T, storeDir string) *natsd.Server {
	t.Helper()
	srv, err := natsd.NewServer(&natsd.Options{
		Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		JetStream: true, StoreDir: storeDir,
	})
	if err != nil {
		t.Fatalf("nats server: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	return srv
}

func connect(t *testing.T, srv *natsd.Server) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatalf("nats connect: %v", err)
	}
	t.Cleanup(nc.Close)
	return nc
}

func quietLogger() *logger.Logger {
	l := logger.NewLogger("platform", "workqueue_test")
	l.SetLevel(zerolog.Disabled)
	return l
}

// newQueue starts a fresh server and returns a queue on stream WORK with
// subjects work.>.
func newQueue(t *testing.T) *Queue {
	t.Helper()
	srv := startServer(t, t.TempDir())
	return openQueue(t, connect(t, srv))
}

func openQueue(t *testing.T, nc *nats.Conn) *Queue {
	t.Helper()
	q, err := New(testContext(t), nc, Config{Stream: "WORK", Subjects: []string{"work.>"}, Logger: quietLogger()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return q
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// eventually polls cond every 10ms until it holds or d passes.
func eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// streamMsgs is how many messages the stream holds.
func streamMsgs(t *testing.T, q *Queue) uint64 {
	t.Helper()
	info, err := q.stream.Info(testContext(t))
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	return info.State.Msgs
}

func stopConsumer(t *testing.T, c *Consumer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
