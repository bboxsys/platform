package natsapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// Transport is an http.RoundTripper that sends requests over NATS. Request
// URLs have the form nats://{service}/api/v1/..., so any code written
// against *http.Client works unchanged:
//
//	client := natsapi.NewClient(nc)
//	resp, err := client.Get(natsapi.URL("admin_service", "/api/v1/users"))
//
// Authentication is the same as over HTTPS: set the Authorization bearer
// and, optionally, X-Blackbox-AccountID on the request.
type Transport struct {
	// Conn is the NATS connection. Required.
	Conn *nats.Conn
	// Timeout bounds the wait for each response message. Default 30s.
	Timeout time.Duration
	// ChunkSize bounds each request body message; the connection's max
	// payload lowers it when needed. Default 256 KiB.
	ChunkSize int
}

// NewClient returns an *http.Client whose transport speaks NATS.
func NewClient(nc *nats.Conn) *http.Client {
	return &http.Client{Transport: &Transport{Conn: nc}}
}

// NewRequest builds a request for the Transport: method, service, and the
// path and query under /api/.
func NewRequest(ctx context.Context, method, service, path string, body io.Reader) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, method, URL(service, path), body)
}

func (t *Transport) timeout() time.Duration {
	if t.Timeout > 0 {
		return t.Timeout
	}
	return DefaultTimeout
}

func (t *Transport) chunkSize() int {
	chunk := t.ChunkSize
	if chunk <= 0 {
		chunk = DefaultChunkSize
	}
	if max := int(t.Conn.MaxPayload()) - chunkHeadroom; max > 0 && max < chunk {
		chunk = max
	}
	if chunk <= 0 {
		chunk = 1024
	}
	return chunk
}

// resendAfter is how long after its connection reopened a GET or HEAD
// waits for its first reply message before it is sent again.
const resendAfter = 250 * time.Millisecond

// errResend ends the wait for the first reply message of a request that is
// to be sent again.
var errResend = errors.New("natsapi: connection reopened; sending again")

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.Conn == nil {
		return nil, ErrNotConnected
	}
	service, path, err := splitURL(req.URL)
	if err != nil {
		return nil, err
	}
	subject, err := Subject(service, req.Method, path)
	if err != nil {
		return nil, err
	}
	ctx := req.Context()
	// A request whose context already ended is not sent, as net/http
	// sends none.
	if err := ctx.Err(); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}

	header := nats.Header{}
	for key, values := range req.Header {
		if isProtocolHeader(key) {
			continue
		}
		for _, v := range values {
			header.Add(key, v)
		}
	}
	header.Set(HeaderPath, path)

	// Read the first chunk of the body. If the body ends inside it, the
	// request is a single message; otherwise the service pulls the rest.
	var data []byte
	var rest io.Reader
	if req.Body != nil {
		first, more, err := readChunk(req.Body, t.chunkSize())
		if err != nil {
			return nil, err
		}
		data = first
		if more {
			rest = req.Body
		}
	}

	// A GET or HEAD whose body fit in the message is sent again when the
	// connection reopens under it and its answer does not come.
	var watch *reconnectWatch
	if (req.Method == "" || req.Method == http.MethodGet || req.Method == http.MethodHead) && rest == nil {
		watch = watchReconnects(t.Conn)
		defer watch.stop()
	}

	body, err := t.send(ctx, service, subject, header, data, rest)
	if err != nil {
		return nil, err
	}
	first, err := body.first(watch)
	if errors.Is(err, errResend) {
		// The answer was published, if at all, while the connection was
		// down. The first request is canceled, and the second has new
		// inboxes and a new token.
		body.Close()
		watch.stop()
		body, err = t.send(ctx, service, subject, header, data, nil)
		if err != nil {
			return nil, err
		}
		first, err = body.first(nil)
	}
	if err != nil {
		if errors.Is(err, nats.ErrNoResponders) {
			body.release()
			return nil, ErrNoService
		}
		body.Close()
		return nil, err
	}
	// Reply headers are read through an http.Header for case-insensitivity.
	hdr := http.Header{}
	for key, values := range first.Header {
		for _, v := range values {
			hdr.Add(key, v)
		}
	}
	if hdr.Get("Status") == "503" && len(first.Data) == 0 {
		body.release()
		return nil, ErrNoService
	}
	status, err := strconv.Atoi(hdr.Get(HeaderStatus))
	if err != nil {
		body.Close()
		return nil, fmt.Errorf("natsapi: reply without %s header", HeaderStatus)
	}
	resp := &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{},
		Body:          body,
		Request:       req,
		ContentLength: -1,
	}
	for key, values := range hdr {
		if isProtocolHeader(key) || key == "Status" || key == "Description" {
			continue
		}
		resp.Header[key] = values
	}
	body.buf = first.Data
	if hdr.Get(HeaderEnd) != "" {
		body.end()
		resp.ContentLength = int64(len(first.Data))
	}
	return resp, nil
}

// send publishes one request: a fresh token and reply inbox, and a body
// inbox when rest is not nil. The reply inbox, the body inbox and the
// token are three separate draws.
func (t *Transport) send(ctx context.Context, service, subject string, header nats.Header, data []byte, rest io.Reader) (*chunkBody, error) {
	token := NewToken()
	msg := &nats.Msg{Subject: subject, Header: nats.Header{}, Data: data}
	for key, values := range header {
		msg.Header[key] = append([]string(nil), values...)
	}
	msg.Header.Set(HeaderReplyToken, token)

	var bodySub *nats.Subscription
	if rest != nil {
		server := &bodyServer{body: rest, chunk: t.chunkSize(), token: token}
		bodySubject := NewInbox(t.Conn)
		if !ValidInbox(bodySubject) {
			return nil, errInboxPrefix
		}
		var err error
		bodySub, err = t.Conn.Subscribe(bodySubject, server.serve)
		if err != nil {
			return nil, fmt.Errorf("natsapi: body subscription: %w", err)
		}
		msg.Header.Set(HeaderBodyStream, bodySubject)
	}

	inbox := NewInbox(t.Conn)
	if !ValidInbox(inbox) {
		unsubscribe(bodySub)
		return nil, errInboxPrefix
	}
	sub, err := t.Conn.SubscribeSync(inbox)
	if err != nil {
		unsubscribe(bodySub)
		return nil, fmt.Errorf("natsapi: reply subscription: %w", err)
	}
	msg.Reply = inbox
	if err := t.Conn.PublishMsg(msg); err != nil {
		unsubscribe(sub, bodySub)
		return nil, fmt.Errorf("natsapi: publish: %w", err)
	}
	body := &chunkBody{nc: t.Conn, service: service, sub: sub, bodySub: bodySub, token: token,
		timeout: t.timeout(), ctx: ctx}
	// A caller whose context ends before the answer does cancels it.
	body.stopAfter = context.AfterFunc(ctx, body.cancel)
	return body, nil
}

// reconnectWatch follows a connection's reopenings from before a request
// is sent.
type reconnectWatch struct {
	nc   *nats.Conn
	cw   *connWatch
	ch   chan nats.Status
	base uint64
	once sync.Once
}

// connWatch is the one status listener of a connection, shared by every
// request in flight on it: a listener of nats.go's own costs each
// removal a walk of all of them, under the connection's lock.
type connWatch struct {
	nc   *nats.Conn
	ch   chan nats.Status
	mu   sync.Mutex
	refs int
	subs map[chan nats.Status]struct{}
}

// connWatches are the connections' shared listeners while any request
// watches them.
var connWatches = struct {
	mu sync.Mutex
	m  map[*nats.Conn]*connWatch
}{m: make(map[*nats.Conn]*connWatch)}

// watchReconnects starts following nc's reopenings; any after this call
// counts.
func watchReconnects(nc *nats.Conn) *reconnectWatch {
	connWatches.mu.Lock()
	cw := connWatches.m[nc]
	if cw == nil {
		cw = &connWatch{nc: nc, ch: nc.StatusChanged(nats.CONNECTED), subs: make(map[chan nats.Status]struct{})}
		connWatches.m[nc] = cw
		go cw.fanOut()
	}
	cw.refs++
	connWatches.mu.Unlock()

	w := &reconnectWatch{nc: nc, cw: cw, ch: make(chan nats.Status, 1)}
	cw.mu.Lock()
	cw.subs[w.ch] = struct{}{}
	cw.mu.Unlock()
	w.base = nc.Stats().Reconnects
	return w
}

// fanOut hands each status of the connection to every request watching
// it, until the listener is removed.
func (cw *connWatch) fanOut() {
	for st := range cw.ch {
		cw.mu.Lock()
		for ch := range cw.subs {
			select {
			case ch <- st:
			default:
			}
		}
		cw.mu.Unlock()
	}
}

// reopened reports whether the connection reopened since the watch began.
func (w *reconnectWatch) reopened() bool { return w.nc.Stats().Reconnects > w.base }

func (w *reconnectWatch) stop() {
	if w == nil {
		return
	}
	w.once.Do(func() {
		w.cw.mu.Lock()
		delete(w.cw.subs, w.ch)
		w.cw.mu.Unlock()
		connWatches.mu.Lock()
		w.cw.refs--
		last := w.cw.refs == 0
		if last {
			delete(connWatches.m, w.nc)
		}
		connWatches.mu.Unlock()
		if last {
			// The connection's listener goes with the last request.
			w.nc.RemoveStatusListener(w.cw.ch)
		}
	})
}

// readChunk reads up to chunk bytes and reports whether more may follow.
func readChunk(r io.Reader, chunk int) (data []byte, more bool, err error) {
	buf := make([]byte, chunk)
	n, err := io.ReadFull(r, buf)
	switch {
	case err == nil:
		// The chunk filled; the body may continue. When it ends exactly
		// here the service's next pull answers with an empty final chunk.
		return buf[:n], true, nil
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return buf[:n], false, nil
	default:
		return nil, false, fmt.Errorf("natsapi: read body: %w", err)
	}
}

// bodyServer answers the service's chunk requests from the request body.
// A pull is answered only to an inbox, and only when it carries the
// request's token; every chunk carries the token.
type bodyServer struct {
	mu    sync.Mutex
	body  io.Reader
	chunk int
	token string
	done  bool
}

func (b *bodyServer) serve(m *nats.Msg) {
	if !ValidInbox(m.Reply) {
		return
	}
	if !sameToken(headerValue(m.Header, HeaderReplyToken), b.token) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	reply := &nats.Msg{Subject: m.Reply, Header: nats.Header{}}
	reply.Header.Set(HeaderReplyToken, b.token)
	if b.done {
		reply.Header.Set(HeaderEnd, "1")
		_ = m.RespondMsg(reply)
		return
	}
	data, more, err := readChunk(b.body, b.chunk)
	if err != nil || !more {
		b.done = true
		reply.Header.Set(HeaderEnd, "1")
	}
	reply.Data = data
	_ = m.RespondMsg(reply)
}

// chunkBody is the response body: a stream of reply messages until one
// carries HeaderEnd. When the caller stops reading before that, it cancels
// the request on the service once (CancelSubject).
type chunkBody struct {
	nc      *nats.Conn
	service string
	sub     *nats.Subscription
	bodySub *nats.Subscription
	token   string
	timeout time.Duration
	ctx     context.Context
	// seq is the X-Seq the next message must carry.
	seq int
	buf []byte
	// done is set once nothing more is read: the end, or an error.
	done bool
	// stopAfter stops the cancel on the context's end.
	stopAfter func() bool

	mu sync.Mutex
	// ended is set once the message with HeaderEnd arrived; canceled
	// once the cancel went out; closed once the subscriptions went.
	ended, canceled, closed bool
}

// first waits for the first message of the answer. With a watch, a wait
// during which the connection reopened, and after which nothing arrived
// for resendAfter, ends with errResend.
func (c *chunkBody) first(w *reconnectWatch) (*nats.Msg, error) {
	if w == nil {
		return c.next()
	}
	ctx, cancel := context.WithCancelCause(c.ctx)
	defer cancel(nil)
	go func() {
		ch := w.ch
		var resend <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-ch:
				if !ok {
					ch = nil
					continue
				}
				if resend == nil && w.reopened() {
					timer := time.NewTimer(resendAfter)
					defer timer.Stop()
					resend = timer.C
				}
			case <-resend:
				cancel(errResend)
				return
			}
		}
	}()
	msg, err := c.nextIn(ctx)
	if err != nil && errors.Is(context.Cause(ctx), errResend) && c.ctx.Err() == nil {
		return nil, errResend
	}
	return msg, err
}

// next waits for the next message of the answer, at most the timeout in
// all. A message with another token is dropped and the wait goes on; one
// without a token, or out of sequence, ends the answer.
func (c *chunkBody) next() (*nats.Msg, error) { return c.nextIn(c.ctx) }

func (c *chunkBody) nextIn(parent context.Context) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	for {
		msg, err := c.sub.NextMsgWithContext(ctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && parent.Err() == nil {
				return nil, fmt.Errorf("natsapi: timed out waiting for the service: %w", err)
			}
			return nil, err
		}
		got := headerValue(msg.Header, HeaderReplyToken)
		if got == "" {
			return nil, ErrReplyToken
		}
		if !sameToken(got, c.token) {
			continue
		}
		if seq, err := strconv.Atoi(headerValue(msg.Header, HeaderSeq)); err != nil || seq != c.seq {
			return nil, ErrSequence
		}
		c.seq++
		return msg, nil
	}
}

func (c *chunkBody) Read(p []byte) (int, error) {
	for len(c.buf) == 0 {
		if c.done {
			return 0, io.EOF
		}
		msg, err := c.next()
		if err != nil {
			c.done = true
			c.cancel()
			return 0, err
		}
		c.buf = msg.Data
		if headerValue(msg.Header, HeaderEnd) != "" {
			c.end()
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

// end records that the message with HeaderEnd arrived: nothing is
// canceled from then on.
func (c *chunkBody) end() {
	c.done = true
	c.mu.Lock()
	c.ended = true
	c.mu.Unlock()
	c.stopAfter()
}

// cancel tells the service once that the caller stopped reading, unless
// the answer ended. A failed publish is ignored.
func (c *chunkBody) cancel() {
	c.mu.Lock()
	if c.ended || c.canceled {
		c.mu.Unlock()
		return
	}
	c.canceled = true
	c.mu.Unlock()
	msg := &nats.Msg{Subject: CancelSubject(c.service), Header: nats.Header{}}
	msg.Header.Set(HeaderReplyToken, c.token)
	_ = c.nc.PublishMsg(msg)
}

// Close cancels an answer that did not end and drops the subscriptions.
func (c *chunkBody) Close() error {
	c.cancel()
	c.release()
	return nil
}

// release drops the subscriptions and the cancel on the context's end,
// and cancels nothing.
func (c *chunkBody) release() {
	c.stopAfter()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	unsubscribe(c.sub, c.bodySub)
}

func unsubscribe(subs ...*nats.Subscription) {
	for _, s := range subs {
		if s != nil {
			_ = s.Unsubscribe()
		}
	}
}
