package natsapi_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/nats-io/nats.go"
)

// waiting is a service whose handler waits up to 1.5 s on its context
// and reports whether the context ended.
type waiting struct {
	started atomic.Int32
	ended   chan bool
	log     *lines
}

func newWaiting(t *testing.T, nc *nats.Conn, service string) *waiting {
	t.Helper()
	wt := &waiting{ended: make(chan bool, 64), log: &lines{}}
	l := logger.NewLogger("natsapi", "test")
	l.AttachPublisher(wt.log, service, 1000)
	svc, err := natsapi.New(natsapi.Options{Service: service, Logger: l,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wt.started.Add(1)
			select {
			case <-r.Context().Done():
				wt.ended <- true
			case <-time.After(1500 * time.Millisecond):
				wt.ended <- false
			}
		})})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Serve("", nc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return wt
}

// TestCancelBeforeItsRequest: a cancel that reaches the service before
// its request does still ends the request: the handler does not run, and
// the request line says canceled.
func TestCancelBeforeItsRequest(t *testing.T) {
	srv := startNATS(t)
	wt := newWaiting(t, connect(t, srv), "early")
	replies := sniff(t, srv, "_INBOX.>")
	caller := connect(t, srv)
	token := natsapi.NewToken()

	cancelMsg := &nats.Msg{Subject: natsapi.CancelSubject("early"), Header: nats.Header{}}
	cancelMsg.Header.Set(natsapi.HeaderReplyToken, token)
	req := &nats.Msg{Subject: "api.early.GET.slow", Reply: caller.NewRespInbox(), Header: nats.Header{}}
	req.Header.Set(natsapi.HeaderPath, "/api/v1/slow")
	req.Header.Set(natsapi.HeaderReplyToken, token)
	if err := caller.PublishMsg(cancelMsg); err != nil {
		t.Fatal(err)
	}
	if err := caller.PublishMsg(req); err != nil {
		t.Fatal(err)
	}
	if err := caller.Flush(); err != nil {
		t.Fatal(err)
	}
	if line := wt.log.find(`"natsapi: request"`, `"canceled":true`); line == "" {
		t.Fatalf("no request line with canceled=true:\n%s", wt.log.text())
	}
	select {
	case ended := <-wt.ended:
		if !ended {
			t.Fatal("the handler ran to its end")
		}
	default:
	}
	select {
	case m := <-replies:
		t.Fatalf("the service answered a canceled request: status %q", m.Header.Get(natsapi.HeaderStatus))
	case <-time.After(200 * time.Millisecond):
	}
	if strings.Contains(wt.log.text(), token) {
		t.Fatal("a token was logged")
	}
}

// TestEarlyCancelReachesHandler: a caller that gives up right after its
// request went out ends the request on the service, whichever of the
// request and the cancel the service handles first.
func TestEarlyCancelReachesHandler(t *testing.T) {
	srv := startNATS(t)
	wt := newWaiting(t, connect(t, srv), "early")
	requests := sniff(t, srv, "api.early.GET.>")
	transport := &natsapi.Transport{Conn: connect(t, srv)}

	sent := 0
	for _, after := range []time.Duration{100 * time.Microsecond, 300 * time.Microsecond, time.Millisecond, 3 * time.Millisecond} {
		t.Run(after.String(), func(t *testing.T) {
			for i := 0; i < 10; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), after)
				req, _ := natsapi.NewRequest(ctx, "GET", "early", "/api/v1/slow", nil)
				resp, err := transport.RoundTrip(req)
				if err == nil {
					resp.Body.Close()
				}
				cancel()
				select {
				case <-requests:
					sent++
				case <-time.After(500 * time.Millisecond):
					continue // the deadline passed before the send
				}
				// The request is done within a second, its handler run
				// with its context ended or not at all.
				deadline := time.Now().Add(time.Second)
				for countLines(wt.log, `"natsapi: request"`) < sent {
					if time.Now().After(deadline) {
						t.Fatalf("run %d: the request was not done within a second", i)
					}
					time.Sleep(5 * time.Millisecond)
				}
				select {
				case ended := <-wt.ended:
					if !ended {
						t.Fatalf("run %d: the handler ran to its end", i)
					}
				default:
				}
			}
		})
	}
}

// countLines counts the lines holding part.
func countLines(l *lines, part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.all {
		if strings.Contains(line, part) {
			n++
		}
	}
	return n
}

// TestEndedContextSendsNothing: a request whose context ended before
// RoundTrip is not published.
func TestEndedContextSendsNothing(t *testing.T) {
	srv := startNATS(t)
	newWaiting(t, connect(t, srv), "early")
	requests := sniff(t, srv, "api.early.>")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := natsapi.NewRequest(ctx, "POST", "early", "/api/v1/slow", strings.NewReader("{}"))
	if _, err := (&natsapi.Transport{Conn: connect(t, srv)}).RoundTrip(req); !errors.Is(err, context.Canceled) {
		t.Fatalf("RoundTrip = %v, want context.Canceled", err)
	}
	select {
	case m := <-requests:
		t.Fatalf("published %s", m.Subject)
	case <-time.After(200 * time.Millisecond):
	}
}
