package logger

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// TestNewLoggerWritesNothing (0108): building a logger writes no line, at
// whatever level, so a package-level logger built before the level is set
// leaves the console alone.
func TestNewLoggerWritesNothing(t *testing.T) {
	prev := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(prev) })

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	_ = NewLogger("test", "unit")
	os.Stderr = stderr
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Fatalf("NewLogger wrote %d bytes", len(out))
	}
}

// TestStatusRecorderUnwraps (0032): behind LogRequest's writer,
// http.ResponseController still reaches the connection's deadlines and
// the underlying writer's Flush.
func TestStatusRecorderUnwraps(t *testing.T) {
	l := NewLogger("test", "unit")
	type result struct{ readDeadline, writeDeadline, flush error }
	got := make(chan result, 1)
	srv := httptest.NewServer(l.LogRequest(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, ok := w.(*statusRecorder); !ok {
			t.Errorf("the handler's writer is %T, not the access log's", w)
		}
		rc := http.NewResponseController(w)
		var res result
		res.readDeadline = rc.SetReadDeadline(time.Now().Add(time.Minute))
		res.writeDeadline = rc.SetWriteDeadline(time.Now().Add(time.Minute))
		_, _ = w.Write([]byte("x"))
		res.flush = rc.Flush()
		got <- res
	})))
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	res := <-got
	if res.readDeadline != nil || res.writeDeadline != nil || res.flush != nil {
		t.Fatalf("through the access log's writer: read deadline %v, write deadline %v, flush %v", res.readDeadline, res.writeDeadline, res.flush)
	}

	// The recorder's own Flush reaches the writer underneath.
	rec := httptest.NewRecorder()
	sr := &statusRecorder{ResponseWriter: rec}
	sr.Flush()
	if !rec.Flushed {
		t.Fatal("Flush did not reach the underlying writer")
	}
	if sr.Unwrap() != rec {
		t.Fatal("Unwrap does not answer the underlying writer")
	}
}
