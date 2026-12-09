package natsapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
)

// Options configures a Service.
type Options struct {
	// Service is the subject token and micro service name, for example
	// "admin_service". Required.
	Service string
	// Handler receives every bridged request, normally the service's
	// router with all of its middleware. Required.
	Handler http.Handler
	// Version is the micro service version (semver). Default "1.0.0".
	Version string
	// Description is published in the micro service info.
	Description string
	// QueueGroup is shared by every instance of the service so that each
	// request reaches exactly one of them. Default "api".
	QueueGroup string
	// ChunkSize bounds each body message; the connection's max payload
	// lowers it when needed. Default 256 KiB.
	ChunkSize int
	// Timeout bounds the wait for each request body chunk pulled from the
	// caller. Default 30s.
	Timeout time.Duration
	// Logger receives one line per request. Default: a new platform logger.
	Logger *logger.Logger
}

// Service bridges NATS requests to an http.Handler. One Service can serve
// any number of NATS connections, one per account, so a multi-tenant
// deployment serves every tenant with the same handler.
type Service struct {
	o  Options
	l  *logger.Logger
	mu sync.Mutex
	// accounts are the served connections by account ID. The empty string
	// is a valid key for a connection whose account is not known.
	accounts map[string]*served
	closed   bool
}

type served struct {
	accountID string
	nc        *nats.Conn
	chunk     int
	// subs are the endpoint and discovery subscriptions.
	subs []*nats.Subscription
	// id names this instance in the discovery answers.
	id      string
	started time.Time
	mu      sync.Mutex
	// stats are the endpoint statistics by method, in Methods order.
	stats []*micro.EndpointStats
	// inflight are the cancel functions of the requests being served, by
	// their reply token.
	inflight map[string]context.CancelFunc
	// early are the tokens of cancels no request in flight carried, with
	// the time each came, and earlyOrder the same oldest first. The
	// cancel and the request are delivered on different goroutines, so a
	// cancel can come before its request is tracked.
	early      map[string]time.Time
	earlyOrder []earlyCancel
}

type earlyCancel struct {
	token string
	at    time.Time
}

// earlyCancelTTL is how long a cancel that found no request is kept for
// its request; earlyCancelMax bounds how many are kept, oldest dropped
// first. Every instance hears every cancel, so most of them are for
// requests another instance serves.
const (
	earlyCancelTTL = 10 * time.Second
	earlyCancelMax = 4096
)

// track records the cancel function of a request with token, until the
// returned function is called. A request whose cancel came first is
// canceled at once. A token already in flight is not recorded again: its
// first request keeps it.
func (sv *served) track(token string, cancel context.CancelFunc) func() {
	sv.mu.Lock()
	defer sv.mu.Unlock()
	if token == "" {
		return func() {}
	}
	if at, ok := sv.early[token]; ok {
		delete(sv.early, token)
		if time.Since(at) <= earlyCancelTTL {
			cancel()
			return func() {}
		}
	}
	if _, taken := sv.inflight[token]; taken {
		return func() {}
	}
	sv.inflight[token] = cancel
	return func() {
		sv.mu.Lock()
		delete(sv.inflight, token)
		sv.mu.Unlock()
	}
}

// cancel ends the request whose token a cancel message carries. A token
// no request in flight carries is kept for a while, for a request still
// on its way, and never logged.
func (sv *served) cancel(m *nats.Msg) {
	token := headerValue(m.Header, HeaderReplyToken)
	if token == "" {
		return
	}
	sv.mu.Lock()
	cancel := sv.inflight[token]
	if cancel == nil {
		sv.rememberLocked(token, time.Now())
	}
	sv.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// rememberLocked keeps token as an early cancel, after dropping the
// expired ones and, at the bound, the oldest. sv.mu is held.
func (sv *served) rememberLocked(token string, now time.Time) {
	for len(sv.earlyOrder) > 0 {
		e := sv.earlyOrder[0]
		if now.Sub(e.at) <= earlyCancelTTL && len(sv.earlyOrder) < earlyCancelMax {
			break
		}
		if at, ok := sv.early[e.token]; ok && at.Equal(e.at) {
			delete(sv.early, e.token)
		}
		sv.earlyOrder[0] = earlyCancel{}
		sv.earlyOrder = sv.earlyOrder[1:]
	}
	if _, ok := sv.early[token]; ok {
		return
	}
	sv.early[token] = now
	sv.earlyOrder = append(sv.earlyOrder, earlyCancel{token: token, at: now})
}

// New validates the options and returns a Service that serves nothing until
// Serve is called.
func New(o Options) (*Service, error) {
	if !ValidService(o.Service) {
		return nil, fmt.Errorf("natsapi: invalid service name %q", o.Service)
	}
	if o.Handler == nil {
		return nil, errors.New("natsapi: Handler is required")
	}
	if o.Version == "" {
		o.Version = DefaultVersion
	}
	if o.QueueGroup == "" {
		o.QueueGroup = DefaultQueueGroup
	}
	if o.ChunkSize <= 0 {
		o.ChunkSize = DefaultChunkSize
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	l := o.Logger
	if l == nil {
		l = logger.NewLogger("platform", "natsapi")
	}
	return &Service{o: o, l: l, accounts: make(map[string]*served)}, nil
}

// Name returns the service token.
func (s *Service) Name() string { return s.o.Service }

// Serve starts answering requests on nc. accountID is the NATS account the
// connection belongs to; every request on it is pinned to that account (a
// mismatching X-Blackbox-AccountID is refused with 403) and the ID
// middleware sees it as the account header. Pass "" to skip the pin.
// Serving the same account twice is a no-op.
func (s *Service) Serve(accountID string, nc *nats.Conn) error {
	if nc == nil {
		return ErrNotConnected
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("natsapi: service is closed")
	}
	if _, ok := s.accounts[accountID]; ok {
		return nil
	}
	sv := &served{accountID: accountID, nc: nc, chunk: s.chunkSize(nc),
		id: NewToken(), started: time.Now().UTC(), inflight: make(map[string]context.CancelFunc),
		early: make(map[string]time.Time)}
	for _, method := range Methods {
		m := method
		subject := EndpointSubject(s.o.Service, m)
		st := &micro.EndpointStats{Name: m, Subject: subject, QueueGroup: s.o.QueueGroup}
		sv.stats = append(sv.stats, st)
		sub, err := nc.QueueSubscribe(subject, s.o.QueueGroup, func(msg *nats.Msg) {
			go s.handle(sv, st, msg)
		})
		if err != nil {
			sv.stop()
			return fmt.Errorf("natsapi: add endpoint %s: %w", m, err)
		}
		sv.subs = append(sv.subs, sub)
	}
	// Every instance hears a cancel: no queue group.
	cancelSub, err := nc.Subscribe(CancelSubject(s.o.Service), sv.cancel)
	if err != nil {
		sv.stop()
		return fmt.Errorf("natsapi: cancel subscription: %w", err)
	}
	sv.subs = append(sv.subs, cancelSub)
	if err := s.serveDiscovery(sv); err != nil {
		sv.stop()
		return fmt.Errorf("natsapi: discovery: %w", err)
	}
	// Flush so the subscriptions are registered server-side before Serve
	// returns; otherwise a request sent right away can find no responder.
	if err := nc.Flush(); err != nil {
		sv.stop()
		return fmt.Errorf("natsapi: flush: %w", err)
	}
	s.accounts[accountID] = sv
	s.l.InfoE().Str("service", s.o.Service).Str("accountID", accountID).Msg("natsapi: serving")
	return nil
}

// Stop stops serving one account's connection. The connection stays open.
func (s *Service) Stop(accountID string) error {
	s.mu.Lock()
	sv, ok := s.accounts[accountID]
	delete(s.accounts, accountID)
	s.mu.Unlock()
	if !ok {
		return nil
	}
	return sv.stop()
}

// Close stops serving every connection.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	all := s.accounts
	s.accounts = make(map[string]*served)
	s.mu.Unlock()
	for _, sv := range all {
		_ = sv.stop()
	}
}

// Accounts returns the IDs of the accounts currently served.
func (s *Service) Accounts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.accounts))
	for id := range s.accounts {
		ids = append(ids, id)
	}
	return ids
}

func (s *Service) chunkSize(nc *nats.Conn) int {
	chunk := s.o.ChunkSize
	if max := int(nc.MaxPayload()) - chunkHeadroom; max > 0 && max < chunk {
		chunk = max
	}
	if chunk <= 0 {
		chunk = 1024
	}
	return chunk
}

// handle bridges one request. It runs on its own goroutine.
func (s *Service) handle(sv *served, st *micro.EndpointStats, req *nats.Msg) {
	start := time.Now()
	hdr := requestHeader(req)
	// The reply subject must be an inbox; a request with any other is
	// dropped before anything is published.
	if !ValidInbox(req.Reply) {
		sv.count(st, start, false)
		s.log(sv, req.Subject, logger.LoggablePath(hdr.Get(HeaderPath)), http.StatusBadRequest, start, "reply")
		return
	}
	token := hdr.Get(HeaderReplyToken)
	// The request's context ends when its caller cancels it, or when the
	// request is done.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer sv.track(token, cancel)()
	w := newResponseWriter(ctx, sv.nc, req.Reply, token, sv.chunk)
	defer func() {
		sv.count(st, start, w.err != nil)
	}()
	defer func() {
		if r := recover(); r != nil {
			s.l.ErrorE().Str("service", s.o.Service).Str("panic", fmt.Sprint(r)).
				Str("stack", string(debug.Stack())).Msg("natsapi: handler panic")
			if !w.sent {
				w.header = http.Header{}
				w.wroteHeader = false
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}
		w.finish()
	}()

	r, body, code, reason := s.buildRequest(ctx, sv, req, hdr)
	if code != 0 {
		http.Error(w, reason, code)
		s.log(sv, req.Subject, logger.LoggablePath(hdr.Get(HeaderPath)), code, start, "")
		return
	}
	if body != nil {
		defer body.Close()
	}
	// A request its caller canceled before it got here runs no handler.
	if ctx.Err() != nil {
		s.logLine(sv, req.Subject, logger.LoggablePath(hdr.Get(HeaderPath)), statusCanceled, start, "canceled", true)
		return
	}
	// The line names the route's template when the handler gave one to
	// logger.LogPath: its path can hold a token.
	r, loggedPath := logger.TrackPath(r)
	s.o.Handler.ServeHTTP(w, r)
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	s.logLine(sv, req.Subject, loggedPath(), w.status, start, "", ctx.Err() != nil)
}

// statusCanceled is the request line's status for a request its caller
// canceled before the handler ran, as the gateway logs one.
const statusCanceled = 499

// log writes the request line. reason names why a request was dropped
// without an answer; it is empty otherwise.
func (s *Service) log(sv *served, subject, path string, status int, start time.Time, reason string) {
	s.logLine(sv, subject, path, status, start, reason, false)
}

// logLine is log with canceled, set for a request its caller canceled.
func (s *Service) logLine(sv *served, subject, path string, status int, start time.Time, reason string, canceled bool) {
	e := s.l.InfoE().Str("service", s.o.Service).Str("accountID", sv.accountID).
		Str("subject", subject).Str("path", path).Int("status", status)
	if reason != "" {
		e = e.Str("reason", reason)
	}
	if canceled {
		e = e.Bool("canceled", true)
	}
	e.Dur("duration", time.Since(start)).Msg("natsapi: request")
}

// requestHeader reads the message's headers into an http.Header: NATS
// headers are case-sensitive and HTTP headers are not, so a caller's
// spelling never matters.
func requestHeader(req *nats.Msg) http.Header {
	hdr := http.Header{}
	for key, values := range req.Header {
		for _, v := range values {
			hdr.Add(key, v)
		}
	}
	return hdr
}

// buildRequest turns the NATS message into an *http.Request. A non-zero
// code means the request was refused before reaching the handler.
func (s *Service) buildRequest(ctx context.Context, sv *served, req *nats.Msg, hdr http.Header) (r *http.Request, body io.ReadCloser, code int, reason string) {
	// Every reply and pull carries the caller's token; a request without
	// one is refused.
	if hdr.Get(HeaderReplyToken) == "" {
		return nil, nil, http.StatusBadRequest, "missing " + HeaderReplyToken
	}
	path := hdr.Get(HeaderPath)
	if path == "" {
		return nil, nil, http.StatusBadRequest, "missing " + HeaderPath + " header"
	}
	if !strings.HasPrefix(path, "/api/") {
		return nil, nil, http.StatusNotFound, "not found"
	}
	u, err := url.ParseRequestURI(path)
	if err != nil {
		return nil, nil, http.StatusBadRequest, "bad path"
	}
	_, method, resource, ok := parseSubject(req.Subject)
	if !ok {
		return nil, nil, http.StatusBadRequest, "bad subject"
	}
	if resource != ResourceToken(path) {
		return nil, nil, http.StatusBadRequest, "subject does not match path"
	}
	// The connection's account is authoritative. A caller may name it or
	// leave it out, but may not name another one.
	if sv.accountID != "" {
		if h := hdr.Get(HeaderAccountID); h != "" && h != sv.accountID {
			return nil, nil, http.StatusForbidden, "account does not match connection"
		}
	}

	// The body stream must be an inbox too.
	stream, hasStream := hdr[HeaderBodyStream]
	if hasStream && (len(stream) != 1 || !ValidInbox(stream[0])) {
		return nil, nil, http.StatusBadRequest, "bad body stream"
	}

	var rc io.ReadCloser
	var length int64 = -1
	if hasStream {
		inbox := NewInbox(sv.nc)
		sub, err := sv.nc.SubscribeSync(inbox)
		if err != nil {
			return nil, nil, http.StatusServiceUnavailable, "body stream unavailable"
		}
		rc = &pullReader{ctx: ctx, nc: sv.nc, sub: sub, inbox: inbox, subject: stream[0],
			token: hdr.Get(HeaderReplyToken), timeout: s.o.Timeout, first: req.Data}
	} else {
		data := req.Data
		rc = io.NopCloser(bytes.NewReader(data))
		length = int64(len(data))
	}

	r, err = http.NewRequestWithContext(ctx, method, u.String(), rc)
	if err != nil {
		_ = rc.Close()
		return nil, nil, http.StatusBadRequest, "bad request"
	}
	r.ContentLength = length
	r.RequestURI = path
	r.Host = s.o.Service
	r.RemoteAddr = TransportNATS + ":" + sv.accountID
	for key, values := range hdr {
		if isProtocolHeader(key) || key == "Content-Length" {
			continue
		}
		r.Header[key] = values
	}
	r.Header.Set(HeaderTransport, TransportNATS)
	if sv.accountID != "" {
		r.Header.Set(HeaderAccountID, sv.accountID)
	}
	return r, rc, 0, ""
}

// pullReader reads a request body the caller serves chunk by chunk. The
// first chunk arrived in the request message itself. Each pull goes out
// with the request's token, to the caller's body stream, with a reply to
// the reader's own inbox; a chunk that does not carry the token is
// dropped. The pulls end with the request's context.
type pullReader struct {
	ctx     context.Context
	nc      *nats.Conn
	sub     *nats.Subscription
	inbox   string
	subject string
	token   string
	timeout time.Duration
	first   []byte
	started bool
	seq     int
	buf     []byte
	done    bool
}

func (p *pullReader) Read(b []byte) (int, error) {
	if !p.started {
		p.started = true
		p.buf = p.first
		p.first = nil
	}
	for len(p.buf) == 0 {
		if p.done {
			return 0, io.EOF
		}
		msg, err := p.pull()
		if err != nil {
			p.done = true
			_ = p.Close()
			return 0, fmt.Errorf("natsapi: body chunk %d: %w", p.seq, err)
		}
		p.seq++
		p.buf = msg.Data
		if headerValue(msg.Header, HeaderEnd) != "" {
			p.done = true
			_ = p.Close()
		}
	}
	n := copy(b, p.buf)
	p.buf = p.buf[n:]
	return n, nil
}

// pull asks for the next chunk and waits for an answer with the request's
// token, at most the timeout in all.
func (p *pullReader) pull() (*nats.Msg, error) {
	req := &nats.Msg{Subject: p.subject, Reply: p.inbox, Header: nats.Header{}}
	req.Header.Set(HeaderSeq, strconv.Itoa(p.seq))
	if p.token != "" {
		req.Header.Set(HeaderReplyToken, p.token)
	}
	if err := p.nc.PublishMsg(req); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(p.ctx, p.timeout)
	defer cancel()
	for {
		msg, err := p.sub.NextMsgWithContext(ctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && p.ctx.Err() == nil {
				return nil, nats.ErrTimeout
			}
			return nil, err
		}
		if sameToken(headerValue(msg.Header, HeaderReplyToken), p.token) {
			return msg, nil
		}
	}
}

func (p *pullReader) Close() error {
	if p.sub != nil {
		_ = p.sub.Unsubscribe()
	}
	return nil
}

// responseWriter publishes the handler's response to the reply inbox in
// chunks. The first message carries the status and headers; the last
// carries HeaderEnd. Once the request's context ends (its caller canceled
// it) Write returns context.Canceled and nothing more is published.
type responseWriter struct {
	ctx         context.Context
	nc          *nats.Conn
	reply       string
	token       string
	chunk       int
	header      http.Header
	status      int
	wroteHeader bool
	buf         bytes.Buffer
	seq         int
	sent        bool
	err         error
}

func newResponseWriter(ctx context.Context, nc *nats.Conn, reply, token string, chunk int) *responseWriter {
	return &responseWriter{ctx: ctx, nc: nc, reply: reply, token: token, chunk: chunk, header: http.Header{}}
}

// canceled reports whether the caller canceled the request, and from then
// on keeps the writer from publishing.
func (w *responseWriter) canceled() bool {
	if w.err == nil && w.ctx.Err() != nil {
		w.err = context.Canceled
	}
	return errors.Is(w.err, context.Canceled)
}

func (w *responseWriter) Header() http.Header { return w.header }

func (w *responseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status = code
	w.wroteHeader = true
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	w.canceled()
	if w.err != nil {
		return 0, w.err
	}
	total := 0
	for len(p) > 0 {
		n := w.chunk - w.buf.Len()
		if n > len(p) {
			n = len(p)
		}
		w.buf.Write(p[:n])
		p = p[n:]
		total += n
		if w.buf.Len() >= w.chunk {
			if err := w.publish(false); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

// Flush sends what is buffered so far, so handlers that stream can push
// partial output without waiting for a full chunk.
func (w *responseWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.buf.Len() > 0 {
		_ = w.publish(false)
	}
}

// finish sends the remaining bytes with the end marker.
func (w *responseWriter) finish() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return
	}
	_ = w.publish(true)
}

func (w *responseWriter) publish(end bool) error {
	if w.canceled() {
		return w.err
	}
	msg := &nats.Msg{Subject: w.reply, Header: nats.Header{}}
	if !w.sent {
		for key, values := range w.header {
			if isProtocolHeader(key) {
				continue
			}
			for _, v := range values {
				msg.Header.Add(key, v)
			}
		}
		msg.Header.Set(HeaderStatus, strconv.Itoa(w.status))
	}
	msg.Header.Set(HeaderSeq, strconv.Itoa(w.seq))
	if w.token != "" {
		msg.Header.Set(HeaderReplyToken, w.token)
	}
	if end {
		msg.Header.Set(HeaderEnd, "1")
	}
	msg.Data = append([]byte(nil), w.buf.Bytes()...)
	w.buf.Reset()
	if err := w.nc.PublishMsg(msg); err != nil {
		w.err = err
		return err
	}
	w.sent = true
	w.seq++
	return nil
}
