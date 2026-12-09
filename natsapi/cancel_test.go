package natsapi_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/nats-io/nats.go"
)

// TestRequestWithoutTokenRefused: from v0.40.0 a request without
// X-Reply-Token is answered 400 and runs no handler.
func TestRequestWithoutTokenRefused(t *testing.T) {
	w := newJSWorld(t)
	msg := &nats.Msg{Subject: "api.test_service.GET.echo", Header: nats.Header{}}
	msg.Header.Set(natsapi.HeaderPath, "/api/v1/echo/1")
	reply, err := w.clientNC.RequestMsg(msg, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := reply.Header.Get(natsapi.HeaderStatus); got != "400" || !strings.Contains(string(reply.Data), "missing X-Reply-Token") {
		t.Fatalf("status %s body %q, want 400 missing X-Reply-Token", got, reply.Data)
	}
	if n := w.calls.Load(); n != 0 {
		t.Fatalf("the handler ran %d times", n)
	}
}

// blocking is a service whose handler writes a first chunk, then waits for
// its context to end, and reports when it ended and what a Write after it
// returned.
type blocking struct {
	ended    chan time.Time
	writeErr chan error
	log      *lines
}

func newBlocking(t *testing.T, nc *nats.Conn) *blocking {
	t.Helper()
	b := &blocking{ended: make(chan time.Time, 1), writeErr: make(chan error, 1), log: &lines{}}
	l := logger.NewLogger("natsapi", "test")
	l.AttachPublisher(b.log, "test_b", 1000)
	svc, err := natsapi.New(natsapi.Options{Service: "test_b", Logger: l,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("first chunk"))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				b.ended <- time.Now()
			case <-time.After(5 * time.Second):
				b.writeErr <- errors.New("not canceled")
				return
			}
			_, err := w.Write([]byte("after the cancel"))
			w.(http.Flusher).Flush()
			b.writeErr <- err
		})})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Serve("", nc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return b
}

// TestCancelReachesHandler: a caller that stops reading before the end
// (its context ends, it closes the body, its wait times out) cancels the
// handler's context within a second; the writer then publishes nothing
// more and the request line says canceled.
func TestCancelReachesHandler(t *testing.T) {
	for _, how := range []string{"context", "close", "timeout"} {
		t.Run(how, func(t *testing.T) {
			srv := startNATS(t)
			b := newBlocking(t, connect(t, srv))
			inboxes := sniff(t, srv, "_INBOX.>")
			caller := connect(t, srv)
			transport := &natsapi.Transport{Conn: caller}
			if how == "timeout" {
				transport.Timeout = 300 * time.Millisecond
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := natsapi.NewRequest(ctx, "GET", "test_b", "/api/v1/stream", nil)
			resp, err := (&http.Client{Transport: transport}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, len("first chunk"))
			if _, err := io.ReadFull(resp.Body, buf); err != nil {
				t.Fatal(err)
			}
			var gaveUp time.Time
			switch how {
			case "context":
				gaveUp = time.Now()
				cancel()
			case "close":
				gaveUp = time.Now()
				resp.Body.Close()
			case "timeout":
				gaveUp = time.Now()
				if _, err := resp.Body.Read(buf); err == nil {
					t.Fatal("the read did not time out")
				}
			}
			select {
			case at := <-b.ended:
				limit := time.Second
				if how == "timeout" {
					limit += transport.Timeout
				}
				if d := at.Sub(gaveUp); d > limit {
					t.Fatalf("the handler's context ended %s after the caller gave up", d)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the handler's context did not end")
			}
			if err := <-b.writeErr; !errors.Is(err, context.Canceled) {
				t.Fatalf("Write after the cancel returned %v, want context.Canceled", err)
			}
			resp.Body.Close()
			if line := b.log.find(`"natsapi: request"`, `"canceled":true`); line == "" {
				t.Fatalf("no request line with canceled=true:\n%s", b.log.text())
			}
			// Nothing after the first chunk reached the reply inbox.
			for {
				select {
				case m := <-inboxes:
					if m.Header.Get(natsapi.HeaderEnd) != "" || strings.Contains(string(m.Data), "after the cancel") {
						t.Fatalf("the writer published after the cancel: end %q", m.Header.Get(natsapi.HeaderEnd))
					}
					continue
				case <-time.After(200 * time.Millisecond):
				}
				break
			}
		})
	}
}

// TestCancelWrongTokenIgnored: a cancel with another token, or none,
// leaves the request running.
func TestCancelWrongTokenIgnored(t *testing.T) {
	srv := startNATS(t)
	b := newBlocking(t, connect(t, srv))
	other := connect(t, srv)
	caller := connect(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := natsapi.NewRequest(ctx, "GET", "test_b", "/api/v1/stream", nil)
	resp, err := natsapi.NewClient(caller).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	for _, token := range []string{"", "wrong", natsapi.NewToken()} {
		m := &nats.Msg{Subject: natsapi.CancelSubject("test_b"), Header: nats.Header{}}
		if token != "" {
			m.Header.Set(natsapi.HeaderReplyToken, token)
		}
		if err := other.PublishMsg(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := other.Flush(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.ended:
		t.Fatal("a cancel with another token ended the request")
	case <-time.After(300 * time.Millisecond):
	}
	if strings.Contains(b.log.text(), "wrong") {
		t.Fatal("an unknown token was logged")
	}
	cancel()
	select {
	case <-b.ended:
	case <-time.After(2 * time.Second):
		t.Fatal("the caller's own cancel did not end the request")
	}
}

// TestNoCancelAfterTheEnd: an answer read to its end, then closed, and
// its context canceled, sends no cancel.
func TestNoCancelAfterTheEnd(t *testing.T) {
	f := newFixture(t, natsapi.Options{})
	cancels := sniff(t, f.srv, natsapi.CancelSubject("test_service"))
	ctx, cancel := context.WithCancel(context.Background())
	req := f.request(t, "GET", "/api/v1/echo/1", nil).WithContext(ctx)
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cancel()
	select {
	case <-cancels:
		t.Fatal("a cancel was sent after the end")
	case <-time.After(300 * time.Millisecond):
	}
}

// TestReplyOutOfSequenceEndsTheBody: a message with the request's token
// whose X-Seq skips one ends the body with ErrSequence.
func TestReplyOutOfSequenceEndsTheBody(t *testing.T) {
	srv := startNATS(t)
	requests := sniff(t, srv, "api.gapped.GET.>")
	nc := connect(t, srv)
	_, err := nc.Subscribe("api.gapped.GET.>", func(m *nats.Msg) {
		token := m.Header.Get(natsapi.HeaderReplyToken)
		for _, seq := range []string{"0", "2"} {
			reply := &nats.Msg{Subject: m.Reply, Header: nats.Header{}, Data: []byte("chunk " + seq)}
			if seq == "0" {
				reply.Header.Set(natsapi.HeaderStatus, "200")
			} else {
				reply.Header.Set(natsapi.HeaderEnd, "1")
			}
			reply.Header.Set(natsapi.HeaderSeq, seq)
			reply.Header.Set(natsapi.HeaderReplyToken, token)
			_ = nc.PublishMsg(reply)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	cancels := sniff(t, srv, natsapi.CancelSubject("gapped"))
	req, _ := natsapi.NewRequest(context.Background(), "GET", "gapped", "/api/v1/x", nil)
	resp, err := natsapi.NewClient(connect(t, srv)).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-requests
	b, err := io.ReadAll(resp.Body)
	if !errors.Is(err, natsapi.ErrSequence) {
		t.Fatalf("err = %v, want ErrSequence", err)
	}
	if string(b) != "chunk 0" {
		t.Fatalf("read %q", b)
	}
	select {
	case <-cancels:
	case <-time.After(time.Second):
		t.Fatal("no cancel after the gap")
	}
}

// heldDialer holds a dial for the time set in hold.
type heldDialer struct{ hold atomic.Int64 }

func (d *heldDialer) Dial(network, address string) (net.Conn, error) {
	if h := time.Duration(d.hold.Load()); h > 0 {
		time.Sleep(h)
	}
	return net.DialTimeout(network, address, 5*time.Second)
}

// TestRequestAcrossReconnect: the service answers while the caller's
// connection is down, so the answer is lost. A GET is sent once more
// shortly after the connection is back (the first one canceled) and
// answered; a POST waits for its timeout as before.
func TestRequestAcrossReconnect(t *testing.T) {
	srv := startNATS(t)
	var served atomic.Int32
	svc, err := natsapi.New(natsapi.Options{Service: "slow", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		time.Sleep(300 * time.Millisecond)
		w.Write([]byte(`{"ok":true}`))
	})})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Serve("", connect(t, srv)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	cancels := sniff(t, srv, natsapi.CancelSubject("slow"))

	dialer := &heldDialer{}
	reconnected := make(chan time.Time, 8)
	nc, err := nats.Connect(srv.ClientURL(), nats.SetCustomDialer(dialer),
		nats.ReconnectHandler(func(*nats.Conn) { reconnected <- time.Now() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	const timeout = 2 * time.Second
	client := &http.Client{Transport: &natsapi.Transport{Conn: nc, Timeout: timeout}}

	across := func(method string) (status int, err error, back time.Time, done time.Time) {
		dialer.hold.Store(int64(500 * time.Millisecond))
		defer dialer.hold.Store(0)
		type result struct {
			status int
			err    error
			at     time.Time
		}
		out := make(chan result, 1)
		go func() {
			var body io.Reader
			if method == "POST" {
				body = strings.NewReader("{}")
			}
			req, _ := natsapi.NewRequest(context.Background(), method, "slow", "/api/v1/thing", body)
			resp, err := client.Do(req)
			if err != nil {
				out <- result{err: err, at: time.Now()}
				return
			}
			_, err = io.ReadAll(resp.Body)
			resp.Body.Close()
			out <- result{status: resp.StatusCode, err: err, at: time.Now()}
		}()
		time.Sleep(100 * time.Millisecond)
		if err := nc.ForceReconnect(); err != nil {
			t.Fatal(err)
		}
		select {
		case back = <-reconnected:
		case <-time.After(5 * time.Second):
			t.Fatal("the connection did not come back")
		}
		r := <-out
		return r.status, r.err, back, r.at
	}

	status, err, back, done := across("GET")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET across the reconnect: status %d, %v", status, err)
	}
	if d := done.Sub(back); d > time.Second {
		t.Fatalf("GET answered %s after the reconnect, want under 1s", d)
	}
	if n := served.Load(); n != 2 {
		t.Fatalf("the GET was served %d times, want 2", n)
	}
	select {
	case <-cancels:
	case <-time.After(time.Second):
		t.Fatal("the first GET was not canceled")
	}

	served.Store(0)
	_, err, back, done = across("POST")
	if err == nil {
		t.Fatal("a POST whose answer was lost succeeded")
	}
	if n := served.Load(); n != 1 {
		t.Fatalf("the POST was served %d times, want 1", n)
	}
	if d := done.Sub(back); d < timeout-time.Second {
		t.Fatalf("the POST ended %s after the reconnect, before its timeout", d)
	}
}
