package natsapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/natsapi"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// lines collects the logger's published lines.
type lines struct {
	mu  sync.Mutex
	all []string
}

func (l *lines) PublishRaw(_ string, data []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, string(data))
	return nil
}

func (l *lines) IsConnected() bool { return true }

// find waits up to a second for a line holding every part.
func (l *lines) find(parts ...string) string {
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		l.mu.Lock()
		for _, line := range l.all {
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(line, p)
			}
			if ok {
				l.mu.Unlock()
				return line
			}
		}
		l.mu.Unlock()
	}
	return ""
}

func (l *lines) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.all, "\n")
}

// jsWorld is a JetStream server with a stream named KG_WORK holding three
// messages, a natsapi service whose handler counts its calls, a caller and
// a witness that sees everything published under $JS.API.STREAM.
type jsWorld struct {
	srv      *natsd.Server
	serverNC *nats.Conn
	clientNC *nats.Conn
	stream   jetstream.Stream
	calls    atomic.Int32
	witness  *nats.Subscription
	log      *lines
}

func newJSWorld(t *testing.T) *jsWorld {
	t.Helper()
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true,
		JetStream: true, StoreDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(srv.Shutdown)
	w := &jsWorld{srv: srv, serverNC: connect(t, srv), clientNC: connect(t, srv), log: &lines{}}
	router := newRouter(t, nil)
	l := logger.NewLogger("natsapi", "test")
	l.AttachPublisher(w.log, "test_service", 1000)
	svc, err := natsapi.New(natsapi.Options{Service: "test_service", Logger: l,
		Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			w.calls.Add(1)
			router.ServeHTTP(rw, r)
		})})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Serve("", w.serverNC); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	js, err := jetstream.New(w.serverNC)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w.stream, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: "KG_WORK", Subjects: []string{"kg.work.>"}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := js.Publish(ctx, "kg.work.a.embed", []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	witnessNC := connect(t, srv)
	if w.witness, err = witnessNC.SubscribeSync("$JS.API.STREAM.>"); err != nil {
		t.Fatal(err)
	}
	if err := witnessNC.Flush(); err != nil {
		t.Fatal(err)
	}
	return w
}

// intact fails unless the stream still holds its three messages and
// nothing reached the JetStream API since the world was built.
func (w *jsWorld) intact(t *testing.T, what string) {
	t.Helper()
	if m, err := w.witness.NextMsg(300 * time.Millisecond); err == nil {
		t.Errorf("%s: a message reached %s", what, m.Subject)
	}
	info, err := w.stream.Info(context.Background())
	if err != nil {
		t.Fatalf("%s: stream: %v", what, err)
	}
	if info.State.Msgs != 3 {
		t.Errorf("%s: stream holds %d messages, want 3", what, info.State.Msgs)
	}
}

func TestReplyOutsideInboxRefused(t *testing.T) {
	w := newJSWorld(t)
	// A HEAD on a GET route, whose answer has no body.
	for _, reply := range []string{
		"$JS.API.STREAM.DELETE.KG_WORK",
		"$JS.API.STREAM.PURGE.KG_WORK",
		"_INBOX",
		"_INBOXES.x",
		"_INBOX..x",
		"events.x",
		"_INBOX." + strings.Repeat("a", 250),
	} {
		msg := &nats.Msg{Subject: "api.test_service.HEAD.echo", Reply: reply, Header: nats.Header{}}
		msg.Header.Set(natsapi.HeaderPath, "/api/v1/echo/1")
		if err := w.clientNC.PublishMsg(msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.clientNC.Flush(); err != nil {
		t.Fatal(err)
	}
	w.intact(t, "reply")
	if line := w.log.find(`"reason":"reply"`, `"status":400`); line == "" {
		t.Errorf("no request line with status 400 and reason=reply:\n%s", w.log.text())
	}
	if n := w.calls.Load(); n != 0 {
		t.Errorf("the handler ran %d times", n)
	}
}

func TestBodyStreamOutsideInboxRefused(t *testing.T) {
	w := newJSWorld(t)
	for _, stream := range []string{
		"$JS.API.STREAM.PURGE.KG_WORK",
		"$JS.API.STREAM.DELETE.KG_WORK",
		"",
		"_INBOX.*",
	} {
		msg := &nats.Msg{Subject: "api.test_service.POST.size", Header: nats.Header{}, Data: []byte("x")}
		msg.Header.Set(natsapi.HeaderPath, "/api/v1/size")
		msg.Header.Set(natsapi.HeaderReplyToken, natsapi.NewToken())
		msg.Header.Set(natsapi.HeaderBodyStream, stream)
		reply, err := w.clientNC.RequestMsg(msg, 2*time.Second)
		if err != nil {
			t.Fatalf("%q: %v", stream, err)
		}
		if got := reply.Header.Get(natsapi.HeaderStatus); got != "400" || !strings.Contains(string(reply.Data), "bad body stream") {
			t.Errorf("%q: status %s body %q, want 400 bad body stream", stream, got, reply.Data)
		}
	}
	w.intact(t, "body stream")
	if n := w.calls.Load(); n != 0 {
		t.Errorf("the handler ran %d times", n)
	}
}

// sniff subscribes a third connection to a service's request subjects and
// hands each request on.
func sniff(t *testing.T, srv *natsd.Server, subject string) <-chan *nats.Msg {
	t.Helper()
	nc := connect(t, srv)
	ch := make(chan *nats.Msg, 16)
	if _, err := nc.ChanSubscribe(subject, ch); err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return ch
}

// gated is a service whose one route waits for release before it answers
// "the real answer" and reports how much body it read.
type gated struct {
	release chan struct{}
	read    chan int
}

func newGated(t *testing.T, nc *nats.Conn) *gated {
	t.Helper()
	g := &gated{release: make(chan struct{}), read: make(chan int, 1)}
	svc, err := natsapi.New(natsapi.Options{Service: "test_b", ChunkSize: 4096,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-g.release
			n, _ := io.Copy(io.Discard, r.Body)
			g.read <- int(n)
			if r.Header.Get(natsapi.HeaderReplyToken) != "" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			w.Header().Set(natsapi.HeaderReplyToken, "from-the-handler")
			w.Write([]byte("the real answer"))
		})})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Serve("", nc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return g
}

func TestForgedReplyDropped(t *testing.T) {
	srv := startNATS(t)
	g := newGated(t, connect(t, srv))
	requests := sniff(t, srv, "api.test_b.>")
	other := connect(t, srv)
	caller := connect(t, srv)

	type result struct {
		body   string
		status int
		header http.Header
		err    error
	}
	done := make(chan result, 1)
	go func() {
		req, _ := natsapi.NewRequest(context.Background(), "POST", "test_b", "/api/v1/chat/completions", strings.NewReader("{}"))
		resp, err := natsapi.NewClient(caller).Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		done <- result{body: string(b), status: resp.StatusCode, header: resp.Header}
	}()

	var seen *nats.Msg
	select {
	case seen = <-requests:
	case <-time.After(2 * time.Second):
		t.Fatal("the request was not seen")
	}
	// Another connection names the reply inbox with another token.
	for _, token := range []string{"wrong", strings.Repeat("A", 22)} {
		forged := &nats.Msg{Subject: seen.Reply, Header: nats.Header{}, Data: []byte("another answer")}
		forged.Header.Set(natsapi.HeaderStatus, "200")
		forged.Header.Set(natsapi.HeaderSeq, "0")
		forged.Header.Set(natsapi.HeaderEnd, "1")
		forged.Header.Set(natsapi.HeaderReplyToken, token)
		if err := other.PublishMsg(forged); err != nil {
			t.Fatal(err)
		}
	}
	if err := other.Flush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	close(g.release)
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.body != "the real answer" || r.status != http.StatusOK {
		t.Fatalf("got %d %q, want 200 the real answer", r.status, r.body)
	}
	if v := r.header.Get(natsapi.HeaderReplyToken); v != "" {
		t.Errorf("the token reached the caller's response headers: %q", v)
	}
}

func TestBodyPullWithWrongTokenIgnored(t *testing.T) {
	srv := startNATS(t)
	g := newGated(t, connect(t, srv))
	requests := sniff(t, srv, "api.test_b.>")
	other := connect(t, srv)
	caller := connect(t, srv)

	payload := bytes.Repeat([]byte("p"), 716800)
	done := make(chan error, 1)
	go func() {
		req, _ := natsapi.NewRequest(context.Background(), "POST", "test_b", "/api/v1/chat/completions", bytes.NewReader(payload))
		resp, err := (&http.Client{Transport: &natsapi.Transport{Conn: caller, ChunkSize: 4096}}).Do(req)
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	var seen *nats.Msg
	select {
	case seen = <-requests:
	case <-time.After(2 * time.Second):
		t.Fatal("the request was not seen")
	}
	stream := seen.Header.Get(natsapi.HeaderBodyStream)
	if stream == "" {
		t.Fatal("the request has no body stream")
	}
	mine := other.NewInbox()
	got, err := other.SubscribeSync(mine)
	if err != nil {
		t.Fatal(err)
	}
	// A wrong token and no token to another connection's own inbox, and no
	// token to a subject outside any inbox: none is answered.
	for i := 0; i < 32; i++ {
		pull := &nats.Msg{Subject: stream, Reply: mine, Header: nats.Header{}}
		pull.Header.Set(natsapi.HeaderSeq, strconv.Itoa(i))
		pull.Header.Set(natsapi.HeaderReplyToken, "wrong")
		if err := other.PublishMsg(pull); err != nil {
			t.Fatal(err)
		}
		bare := &nats.Msg{Subject: stream, Reply: mine, Header: nats.Header{}}
		bare.Header.Set(natsapi.HeaderSeq, strconv.Itoa(i))
		if err := other.PublishMsg(bare); err != nil {
			t.Fatal(err)
		}
		if err := other.PublishMsg(&nats.Msg{Subject: stream, Reply: "events.x"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := other.Flush(); err != nil {
		t.Fatal(err)
	}
	if m, err := got.NextMsg(300 * time.Millisecond); err == nil {
		t.Fatalf("another connection was sent %d bytes", len(m.Data))
	}
	close(g.release)
	if n := <-g.read; n != len(payload) {
		t.Fatalf("the service read %d bytes, want %d", n, len(payload))
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestRepliesAndPullsCarryTheToken plays the caller by hand: every reply
// message and every pull carries the request's token, and a chunk with
// another token is dropped while the service waits for the right one.
func TestRepliesAndPullsCarryTheToken(t *testing.T) {
	f := newFixture(t, natsapi.Options{ChunkSize: 1024})
	const token = "tok3n0123456789abcdefg"
	bodyInbox := natsapi.NewInbox(f.clientNC)
	var pulls atomic.Int32
	var badPull atomic.Value
	_, err := f.clientNC.Subscribe(bodyInbox, func(m *nats.Msg) {
		pulls.Add(1)
		if got := m.Header.Get(natsapi.HeaderReplyToken); got != token {
			badPull.Store(got)
		}
		forged := &nats.Msg{Subject: m.Reply, Header: nats.Header{}, Data: []byte("forged")}
		forged.Header.Set(natsapi.HeaderReplyToken, "wrong")
		forged.Header.Set(natsapi.HeaderEnd, "1")
		_ = f.clientNC.PublishMsg(forged)
		real := &nats.Msg{Subject: m.Reply, Header: nats.Header{}, Data: []byte(`"}`)}
		real.Header.Set(natsapi.HeaderReplyToken, token)
		real.Header.Set(natsapi.HeaderEnd, "1")
		_ = f.clientNC.PublishMsg(real)
	})
	if err != nil {
		t.Fatal(err)
	}
	inbox := natsapi.NewInbox(f.clientNC)
	sub, err := f.clientNC.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	msg := &nats.Msg{Subject: "api.test_service.POST.echo", Reply: inbox, Header: nats.Header{},
		Data: []byte(`{"pad":"` + strings.Repeat("x", 2000))}
	msg.Header.Set(natsapi.HeaderPath, "/api/v1/echo/1")
	msg.Header.Set("Authorization", "Bearer "+f.token)
	msg.Header.Set(natsapi.HeaderBodyStream, bodyInbox)
	msg.Header.Set(natsapi.HeaderReplyToken, token)
	if err := f.clientNC.PublishMsg(msg); err != nil {
		t.Fatal(err)
	}
	var body []byte
	n := 0
	for {
		m, err := sub.NextMsg(2 * time.Second)
		if err != nil {
			t.Fatal(err)
		}
		n++
		if got := m.Header.Get(natsapi.HeaderReplyToken); got != token {
			t.Fatalf("reply message %d carries token %q", n, got)
		}
		body = append(body, m.Data...)
		if m.Header.Get(natsapi.HeaderEnd) != "" {
			break
		}
	}
	if n < 2 {
		t.Errorf("%d reply messages, want the answer in chunks", n)
	}
	if pulls.Load() != 1 {
		t.Errorf("%d pulls, want 1", pulls.Load())
	}
	if v := badPull.Load(); v != nil {
		t.Errorf("a pull carried token %q", v)
	}
	if !strings.Contains(string(body), `"body":"{\"pad\":\"`+strings.Repeat("x", 2000)+`\"}"`) {
		t.Errorf("the service did not read the real body: %.200s", body)
	}
	if strings.Contains(string(body), "forged") {
		t.Error("the service read the forged chunk")
	}
}

func TestInboxesShareNoSequence(t *testing.T) {
	srv := startNATS(t)
	nc := connect(t, srv)
	agent, err := nats.Connect(srv.ClientURL(), nats.CustomInboxPrefix("_INBOX.UAGENT"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)

	common := func(a, b string) int {
		i := 0
		for i < len(a) && i < len(b) && a[i] == b[i] {
			i++
		}
		return i
	}
	seen := map[string]bool{}
	prev := ""
	for i := 0; i < 2000; i++ {
		tok := natsapi.NewToken()
		if len(tok) != 22 || strings.Trim(tok, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz") != "" {
			t.Fatalf("token %q is not 22 base62 characters", tok)
		}
		if seen[tok] {
			t.Fatalf("token %q drawn twice", tok)
		}
		seen[tok] = true
		// Six shared leading characters happen once in 62^6 pairs.
		if c := common(prev, tok); c >= 6 {
			t.Fatalf("consecutive tokens %q and %q share %d characters", prev, tok, c)
		}
		prev = tok
	}
	for _, c := range []struct {
		nc     *nats.Conn
		prefix string
	}{{nc, "_INBOX."}, {agent, "_INBOX.UAGENT."}} {
		a, b := natsapi.NewInbox(c.nc), natsapi.NewInbox(c.nc)
		for _, in := range []string{a, b} {
			rest, ok := strings.CutPrefix(in, c.prefix)
			if !ok || len(rest) != 22 || !natsapi.ValidInbox(in) {
				t.Errorf("inbox %q, want %s and a token", in, c.prefix)
			}
		}
		if common(a, b) >= len(c.prefix)+6 {
			t.Errorf("inboxes %q and %q share a sequence", a, b)
		}
	}

	// The Transport's three draws, over two requests: no two share more
	// than the prefix.
	f := newFixture(t, natsapi.Options{ChunkSize: 4096})
	requests := sniff(t, f.srv, "api.test_service.>")
	client := &http.Client{Transport: &natsapi.Transport{Conn: f.clientNC, ChunkSize: 4096}}
	var draws []string
	for i := 0; i < 2; i++ {
		resp, err := client.Do(f.request(t, "POST", "/api/v1/size", bytes.NewReader(make([]byte, 10000))))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		m := <-requests
		token := m.Header.Get(natsapi.HeaderReplyToken)
		if len(token) != 22 {
			t.Fatalf("request token %q", token)
		}
		draws = append(draws,
			strings.TrimPrefix(m.Reply, "_INBOX."),
			strings.TrimPrefix(m.Header.Get(natsapi.HeaderBodyStream), "_INBOX."),
			token)
	}
	for i := range draws {
		for j := i + 1; j < len(draws); j++ {
			if c := common(draws[i], draws[j]); c >= 6 {
				t.Errorf("draws %q and %q share %d characters", draws[i], draws[j], c)
			}
		}
	}
}

func TestValidInbox(t *testing.T) {
	for subject, want := range map[string]bool{
		"_INBOX.abc":                         true,
		"_INBOX.UAGENT.abc":                  true,
		"_INBOX.abc.def":                     true,
		"_INBOX":                             false,
		"_INBOX.":                            false,
		"_INBOX..abc":                        false,
		"_INBOX.abc.":                        false,
		"_INBOX.*":                           false,
		"_INBOX.>":                           false,
		"_INBOX.a*":                          false,
		"_INBOX.a b":                         false,
		"_INBOX.a\tb":                        false,
		"_INBOX.a\x00b":                      false,
		"_INBOX.a\x7fb":                      false,
		"_INBOX.\xff":                        false,
		"_inbox.abc":                         false,
		"_INBOXES.abc":                       false,
		"$JS.API.STREAM.DELETE.KG_WORK":      false,
		"x._INBOX.abc":                       false,
		"":                                   false,
		"_INBOX." + strings.Repeat("a", 248): true,
		"_INBOX." + strings.Repeat("a", 249): false,
	} {
		if got := natsapi.ValidInbox(subject); got != want {
			t.Errorf("ValidInbox(%q) = %v, want %v", subject, got, want)
		}
	}
}

// TestOlderServiceRefused: a service from before the token replies
// without one; from v0.40.0 the call ends at once with ErrReplyToken.
func TestOlderServiceRefused(t *testing.T) {
	srv := startNATS(t)
	old := connect(t, srv)
	_, err := old.Subscribe("api.old_service.POST.>", func(m *nats.Msg) {
		reply := &nats.Msg{Subject: m.Reply, Header: nats.Header{}, Data: []byte(fmt.Sprint(len(m.Data)))}
		reply.Header.Set(natsapi.HeaderStatus, "200")
		reply.Header.Set(natsapi.HeaderSeq, "0")
		reply.Header.Set(natsapi.HeaderEnd, "1")
		_ = old.PublishMsg(reply)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Flush(); err != nil {
		t.Fatal(err)
	}
	caller := connect(t, srv)
	req, _ := natsapi.NewRequest(context.Background(), "POST", "old_service", "/api/v1/size", bytes.NewReader(make([]byte, 100)))
	start := time.Now()
	resp, err := natsapi.NewClient(caller).Do(req)
	took := time.Since(start)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("an answer without the token was accepted: %d", resp.StatusCode)
	}
	if !errors.Is(err, natsapi.ErrReplyToken) {
		t.Fatalf("err = %v, want ErrReplyToken", err)
	}
	if took > time.Second {
		t.Fatalf("the call took %s, want under 1s", took)
	}
}

// TestReplyTokenNeverLogged: the request line names no token.
func TestReplyTokenNeverLogged(t *testing.T) {
	w := newJSWorld(t)
	const token = "n0tInAnyLog0123456789A"
	msg := &nats.Msg{Subject: "api.test_service.GET.echo", Header: nats.Header{}}
	msg.Header.Set(natsapi.HeaderPath, "/api/v1/echo/1")
	msg.Header.Set(natsapi.HeaderReplyToken, token)
	if _, err := w.clientNC.RequestMsg(msg, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if w.log.find(`"natsapi: request"`) == "" {
		t.Fatalf("no request line:\n%s", w.log.text())
	}
	if strings.Contains(w.log.text(), token) {
		t.Error("a log line holds the token")
	}
}

// TestForgedTailDropped: a message with another token after the first is
// dropped; one without a token ends the answer with ErrReplyToken.
func TestForgedTailDropped(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token string
		want  error
	}{
		{"wrong token", "wrong", nil},
		{"no token", "", natsapi.ErrReplyToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startNATS(t)
			release := make(chan struct{})
			svc, err := natsapi.New(natsapi.Options{Service: "test_b",
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Write([]byte("the real "))
					w.(http.Flusher).Flush()
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					w.Write([]byte("answer"))
				})})
			if err != nil {
				t.Fatal(err)
			}
			if err := svc.Serve("", connect(t, srv)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Close)
			requests := sniff(t, srv, "api.test_b.GET.>")
			other := connect(t, srv)

			req, _ := natsapi.NewRequest(context.Background(), "GET", "test_b", "/api/v1/models", nil)
			resp, err := natsapi.NewClient(connect(t, srv)).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			seen := <-requests
			tail := &nats.Msg{Subject: seen.Reply, Header: nats.Header{}, Data: []byte("another tail")}
			tail.Header.Set(natsapi.HeaderSeq, "1")
			tail.Header.Set(natsapi.HeaderEnd, "1")
			if tc.token != "" {
				tail.Header.Set(natsapi.HeaderReplyToken, tc.token)
			}
			if err := other.PublishMsg(tail); err != nil {
				t.Fatal(err)
			}
			if err := other.Flush(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
			close(release)
			b, err := io.ReadAll(resp.Body)
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatalf("err = %v, want %v", err, tc.want)
				}
				if strings.Contains(string(b), "another tail") {
					t.Fatal("the forged tail was read")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != "the real answer" {
				t.Fatalf("got %q, want the real answer", b)
			}
		})
	}
}
