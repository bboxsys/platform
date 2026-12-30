package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bboxsys/platform/ai"
)

// MaxPassThroughBytes bounds the body of a chat or messages call: Claude
// Code's requests carry whole conversations, images included. Anthropic's
// own limit is 32 MB.
const MaxPassThroughBytes = 32 << 20

// maxErrorBodyBytes bounds an upstream error body passed on to the caller.
const maxErrorBodyBytes = 1 << 20

// sendState is an upstream call whose answer headers have arrived.
type sendState struct {
	timer    *time.Timer
	cancel   context.CancelFunc
	timedOut *atomic.Bool
	parent   context.Context
	// unlink stops the caller's context from canceling the upstream
	// request (detach).
	unlink func() bool
}

// waitDone stops the timeout: for a stream, once the headers are in, the
// call runs as long as the upstream keeps sending and the caller stays.
func (st *sendState) waitDone() { st.timer.Stop() }

// detach makes the upstream request outlive the caller's context: from
// then on only the gateway ends it (relayStream), so that a stream whose
// caller left can be read to its usage or canceled at once, as the
// gateway decides.
func (st *sendState) detach() { st.unlink() }

// end releases the call.
func (st *sendState) end() {
	st.timer.Stop()
	st.unlink()
	st.cancel()
}

// transportError classifies a failed read or send: the caller went away,
// the upstream's timeout ran out, or the upstream could not be reached.
// Over NATS, no connection or no instance of the service is a 503, and
// natsapi's wait for a message running out is a timeout.
func (st *sendState) transportError(err error) *callError {
	switch {
	case st.parent.Err() != nil:
		return &callError{status: 499, kind: OutcomeCanceled}
	case st.timedOut.Load(), errors.Is(err, context.DeadlineExceeded):
		return &callError{status: http.StatusGatewayTimeout, kind: OutcomeTimeout}
	case natsUnavailable(err):
		return &callError{status: http.StatusServiceUnavailable, kind: OutcomeUnreachable}
	}
	return &callError{status: http.StatusBadGateway, kind: OutcomeUnreachable}
}

// outbound is one upstream request of a chat or messages call: where it
// goes, its body and its headers besides the key.
type outbound struct {
	url  string
	body []byte
	hdr  http.Header
}

// send posts a request to an upstream with the upstream's key: x-api-key
// for an anthropic upstream, a bearer or a SigV4 signature for a cloud
// (authorizeCloud), Authorization: Bearer otherwise. The upstream's
// timeout bounds the wait for the answer's headers; the caller decides how
// long the body may take (sendState.waitDone). Nothing from the request,
// the URL or the key goes into an error.
func (s *Server) send(ctx context.Context, up *upstream, ob *outbound) (*http.Response, *sendState, *callError) {
	key, reason := s.resolveKey(ctx, up)
	if reason != "" {
		up.noteResult(reason)
		return nil, nil, &callError{status: http.StatusServiceUnavailable, kind: reason}
	}
	// The upstream request ends with the caller's context until detach.
	cctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	st := &sendState{cancel: cancel, timedOut: &atomic.Bool{}, parent: ctx}
	st.unlink = context.AfterFunc(ctx, cancel)
	st.timer = time.AfterFunc(up.timeout, func() {
		st.timedOut.Store(true)
		cancel()
	})
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, ob.url, bytes.NewReader(ob.body))
	if err != nil {
		st.end()
		up.noteResult(OutcomeUnreachable)
		return nil, nil, &callError{status: http.StatusBadGateway, kind: OutcomeUnreachable}
	}
	for k, vs := range ob.hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	switch {
	case key == "":
	case cloudKind(up.cfg.Kind):
		if e := s.authorizeCloud(cctx, up, key, req, ob.body); e != nil {
			st.end()
			up.noteResult(e.kind)
			return nil, nil, e
		}
	case up.cfg.Kind == KindAnthropic:
		req.Header.Set("X-Api-Key", key)
	default:
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := up.http.Do(req)
	if err != nil {
		e := st.transportError(err)
		st.end()
		if e.kind != OutcomeCanceled {
			up.noteResult(e.kind)
		}
		return nil, nil, e
	}
	return resp, st, nil
}

// fallbackable reports whether a failed call may be tried again on the
// alias's fallback: retryable, judged by the upstream's own status when it
// answered one.
func fallbackable(e *callError) bool {
	if code, ok := strings.CutPrefix(e.kind, outcomeStatusPrefix); ok {
		if n, err := strconv.Atoi(code); err == nil {
			return retryable(n, e.kind)
		}
	}
	return retryable(e.status, e.kind)
}

// try is one alias a call may be served by: the one named or its
// fallback.
type try struct {
	name  string
	alias Alias
	// up is the alias's upstream, of the same catalog.
	up *upstream
}

// triesOf is the alias named and, when it has one, its fallback.
func (s *Server) triesOf(cat *catalog, name string, a Alias) []try {
	if cat == nil {
		cat = s.catalog()
	}
	tries := []try{{name, a, cat.upstreams[a.Upstream]}}
	if fb, ok := cat.cfg.Aliases[a.Fallback]; a.Fallback != "" && ok {
		tries = append(tries, try{a.Fallback, fb, cat.upstreams[fb.Upstream]})
	}
	return tries
}

// retryable reports whether a failure may be tried again on the alias's
// fallback: throttled, overloaded, a server error, a timeout, no usable
// key or an unreachable upstream. A request the upstream refused as
// malformed would fail there too, and a canceled one has no one waiting.
func retryable(status int, kind string) bool {
	switch kind {
	case OutcomeCanceled:
		return false
	case OutcomeTimeout, OutcomeUnreachable, OutcomeUpstreamAuth:
		return true
	}
	return status == http.StatusTooManyRequests || status >= 500
}

// meter reads the usage of an answer as it passes: a whole JSON body, or
// the data lines of a stream. complete reports whether the stream reached
// its end marker; final whether the answer's last usage was seen;
// pastContent whether the content seen so far has ended with none
// started after it; contentBytes how many bytes of generated content
// (text, thinking, tool arguments) passed, for an estimate; usageLine
// whether the last line carried the answer's usage (a message_delta, a
// chunk with usage), the line that gets usage.cost_micros.
type meter interface {
	body(raw []byte)
	line(data []byte)
	usageLine() bool
	complete() bool
	final() bool
	pastContent() bool
	contentBytes() int64
	counts() (TokenCounts, int64, bool)
}

// buildFunc makes the upstream request for one alias, the first or its
// fallback, on its upstream.
type buildFunc func(name string, a Alias, up *upstream) (*outbound, *callError)

// passThrough sends a chat or messages call to the alias's upstream, then
// once to its fallback when the first fails in a way another upstream may
// not, before anything has reached the caller. An upstream answer other
// than 200 that is not about the gateway's key or a redirect, from the
// last alias tried, goes to the caller as it came, status, body and retry
// headers: clients such as Claude Code recover by its wording. It is never
// logged. A redirect (3xx) is a 502.
func (s *Server) passThrough(w http.ResponseWriter, r *http.Request, c *call, tries []try, build buildFunc, newMeter func() meter) {
	for i, t := range tries {
		last := i == len(tries)-1
		up := t.up
		c.upstream, c.model, c.served = up, t.alias.Model, t.name
		ob, e := build(t.name, t.alias, up)
		if e != nil {
			s.failCall(w, c, e)
			return
		}
		resp, st, e := s.send(r.Context(), up, ob)
		if e != nil {
			if !last && retryable(e.status, e.kind) {
				c.fellBack = e.kind
				continue
			}
			s.failCall(w, c, e)
			return
		}
		if resp.StatusCode != http.StatusOK {
			kind := fmt.Sprintf("%s%d", outcomeStatusPrefix, resp.StatusCode)
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				kind = OutcomeUpstreamAuth
			}
			up.noteResult(kind)
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				// A redirect is not followed and not relayed: its body and
				// its Location are dropped, and no fallback is tried.
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				resp.Body.Close()
				st.end()
				s.failCall(w, c, &callError{status: http.StatusBadGateway, kind: kind})
				return
			}
			if !last && retryable(resp.StatusCode, kind) {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				resp.Body.Close()
				st.end()
				c.fellBack = kind
				continue
			}
			if kind == OutcomeUpstreamAuth {
				// About the gateway's key, never the caller's: a 401 would
				// sign the caller out.
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
				resp.Body.Close()
				st.end()
				s.failCall(w, c, &callError{status: http.StatusBadGateway, kind: kind})
				return
			}
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
			resp.Body.Close()
			st.end()
			if resp.StatusCode >= 400 && resp.StatusCode < 500 {
				c.refused = true
				c.errType, c.errField = refusalFacts(raw)
			}
			copyAnswerHeaders(w.Header(), resp.Header)
			if c.anthropic && cloudKind(up.cfg.Kind) {
				// Claude Code reads Anthropic's error shape; a cloud
				// answers its own.
				raw = anthropicErrorOf(resp.StatusCode, raw)
				w.Header().Set("Content-Type", "application/json")
			}
			c.status, c.outcome = resp.StatusCode, kind
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(raw)
			return
		}
		s.relay(w, r, c, t.alias, resp, st, newMeter())
		return
	}
}

// answerHeaders are the upstream answer headers a caller gets: the content
// type, the request id, and what a client needs to pace its retries.
func copyAnswerHeaders(dst, src http.Header) {
	for k, vs := range src {
		lk := strings.ToLower(k)
		switch {
		case lk == "content-type", lk == "retry-after", lk == "x-should-retry", lk == "request-id",
			strings.HasPrefix(lk, "anthropic-ratelimit-"), strings.HasPrefix(lk, "x-ratelimit-"):
			for _, v := range vs {
				dst.Add(k, v)
			}
		}
	}
}

// relay passes a 200 answer to the caller and meters it. A stream
// (text/event-stream) goes line by line (relayStream). A whole answer with
// its usage gets the call's cost (withAnswerCost). A call that ends,
// complete or not, without its usage is charged an estimate (estimate.go).
func (s *Server) relay(w http.ResponseWriter, r *http.Request, c *call, a Alias, resp *http.Response, st *sendState, m meter) {
	defer resp.Body.Close()
	defer st.end()
	up := c.upstream
	defer func() {
		t, cost, reported := m.counts()
		switch {
		case m.final() && reported:
			// The upstream's own cost: its rate prices an estimate of
			// this alias later.
			s.rates.note(c.served, cost, t.total())
		case !m.final() && (c.outcome != "" || m.complete()):
			// Cut short, or complete without the usage: content went to
			// the caller either way.
			t, cost = s.estimate(c, a, t, m.contentBytes())
			reported, c.estimated = true, true
		}
		c.counts = t
		c.tokens = t.Input + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h
		c.cost = meteredCost(a, t, cost, reported)
	}()
	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.HasPrefix(ctype, eventStreamType) {
		s.relayFrames(w, r, c, a, resp, st, m)
		return
	}
	stream := strings.HasPrefix(ctype, "text/event-stream")
	if !stream {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
		if err != nil {
			e := st.transportError(err)
			if e.kind != OutcomeCanceled {
				up.noteResult(e.kind)
			}
			s.failCall(w, c, e)
			return
		}
		if len(raw) > maxAnswerBytes {
			up.noteResult(OutcomeMalformed)
			s.failCall(w, c, &callError{status: http.StatusBadGateway, kind: OutcomeMalformed})
			return
		}
		m.body(raw)
		if m.final() {
			raw = withAnswerCost(c, a, m, raw)
		}
		up.noteResult("")
		copyAnswerHeaders(w.Header(), resp.Header)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return
	}
	s.relayStream(w, r, c, a, resp, st, m)
}

// meteredCost is the cost a call's usage record gets for its counts: the
// upstream's own when it reported one, else the alias's prices (0 without
// any).
func meteredCost(a Alias, t TokenCounts, cost int64, reported bool) int64 {
	if reported {
		return cost
	}
	return a.Prices.Rates().Cost(t)
}

// withAnswerCost puts the call's cost, as its usage record gets it for
// the counts metered so far (meteredCost), into the answer's usage object
// as cost_micros: the whole body, or the event that carries the usage.
// A call that leaves no usage record, or that neither the alias's prices
// nor the upstream price, gets no field; nor does an answer without a
// usage object. Nothing else of the answer changes.
func withAnswerCost(c *call, a Alias, m meter, raw []byte) []byte {
	t, cost, reported := m.counts()
	if !c.recorded || (!reported && !a.Prices.Rates().Known) {
		return raw
	}
	if out, ok := withCostMicros(raw, meteredCost(a, t, cost, reported)); ok {
		return out
	}
	return raw
}

// withCostMicros sets cost_micros in the top-level usage object of a JSON
// object, in place of one it holds or after its last member, and leaves
// every other byte as it was. False when there is no usage object.
func withCostMicros(raw []byte, cost int64) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, false
		}
		if k, _ := kt.(string); k != "usage" {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return nil, false
			}
			continue
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
			return nil, false
		}
		// at is where the field goes: after the opening brace, then after
		// each member.
		at, sep := dec.InputOffset(), ""
		for dec.More() {
			mk, err := dec.Token()
			if err != nil {
				return nil, false
			}
			var v json.RawMessage
			if dec.Decode(&v) != nil {
				return nil, false
			}
			end := dec.InputOffset()
			if k, _ := mk.(string); k == "cost_micros" {
				start := end - int64(len(bytes.TrimSpace(v)))
				return splice(raw, start, end, strconv.AppendInt(nil, cost, 10)), true
			}
			at, sep = end, ","
		}
		field := strconv.AppendInt([]byte(sep+`"cost_micros":`), cost, 10)
		return splice(raw, at, at, field), true
	}
	return nil, false
}

// splice is raw with the bytes from start to end replaced by ins.
func splice(raw []byte, start, end int64, ins []byte) []byte {
	out := make([]byte, 0, len(raw)-int(end-start)+len(ins))
	out = append(out, raw[:start]...)
	out = append(out, ins...)
	return append(out, raw[end:]...)
}

// maxStreamLineBytes bounds one line of a streamed answer. A longer line
// ends the call as malformed.
const maxStreamLineBytes = 8 << 20

// drainLimit bounds how long a stream whose caller left after its last
// content is read on for its usage. Tests shorten it.
var drainLimit = 60 * time.Second

var errLineTooLong = errors.New("gateway: a stream line is longer than the gateway accepts")

// readLine reads one line, through its newline or to the end of the
// answer, of at most limit bytes; past it the error is errLineTooLong. The
// line is valid until the next read; buf is reused for lines longer than
// the reader's buffer, and grows by doubling so that what it leaves
// behind is never more than it holds.
func readLine(br *bufio.Reader, buf []byte, limit int) (line, kept []byte, err error) {
	buf = buf[:0]
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return nil, buf, errLineTooLong
		}
		if len(buf) == 0 && !errors.Is(err, bufio.ErrBufferFull) {
			return frag, buf, err
		}
		if need := len(buf) + len(frag); need > cap(buf) {
			grown := make([]byte, len(buf), min(max(2*cap(buf), need, 256<<10), limit))
			copy(grown, buf)
			buf = grown
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf, buf, err
		}
	}
}

// relayStream passes a streamed answer to the caller line by line,
// flushed at the end of each event, pings included, and meters it. Each
// data line is metered before it is written: the one that carries the
// usage gets the call's cost (withAnswerCost).
//
// Once the headers are in, the upstream request no longer ends with the
// caller's context. When the caller leaves after the answer's last
// content (pastContent), the stream is read on, written nowhere, to its
// end marker, the upstream's end or drainLimit, so that the upstream's own
// usage is recorded; when it leaves at any other point, or content starts
// again while draining, the upstream request is canceled at once and the
// call is estimated. A line longer than maxStreamLineBytes ends the call
// as malformed; the caller's stream ends where it stands.
func (s *Server) relayStream(w http.ResponseWriter, r *http.Request, c *call, a Alias, resp *http.Response, st *sendState, m meter) {
	up := c.upstream
	st.waitDone()
	copyAnswerHeaders(w.Header(), resp.Header)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	flush()

	lw := watchLeave(r.Context(), st)
	defer lw.close()

	br := bufio.NewReaderSize(resp.Body, 64<<10)
	var buf []byte
	var readErr error
	tooLong := false
	for {
		line, kept, err := readLine(br, buf, maxStreamLineBytes)
		if buf = kept; cap(buf) > 1<<20 {
			// The line is used before the next read; a long line's
			// buffer is not kept for the rest of the stream.
			buf = nil
		}
		if errors.Is(err, errLineTooLong) {
			tooLong = true
			st.cancel()
			break
		}
		if len(line) > 0 {
			out := line
			rest, isData := bytes.CutPrefix(line, []byte("data:"))
			if isData {
				data := bytes.TrimSpace(rest)
				m.line(data)
				lw.past.Store(m.pastContent())
				if m.usageLine() {
					// The data is rewritten in place: the prefix and the
					// line's end stay as they came.
					lead := int64(len(line) - len(bytes.TrimLeft(rest, " \t")))
					out = splice(line, lead, lead+int64(len(data)), withAnswerCost(c, a, m, data))
				}
			}
			if !lw.left.Load() {
				if _, werr := w.Write(out); werr != nil {
					lw.leave()
				} else if len(bytes.TrimSpace(line)) == 0 {
					flush()
				}
			}
			if lw.done(m) {
				break
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}
	if !lw.left.Load() {
		flush()
	}
	switch {
	case tooLong:
		c.outcome = OutcomeMalformed
		up.noteResult(OutcomeMalformed)
	case lw.left.Load() || r.Context().Err() != nil:
		c.outcome = OutcomeCanceled
		if m.complete() {
			up.noteResult("")
		}
	case readErr != nil:
		c.outcome = OutcomeStreamBroken
		up.noteResult(OutcomeStreamBroken)
	case !m.complete():
		c.outcome = OutcomeStreamIncomplete
		up.noteResult(OutcomeStreamIncomplete)
	default:
		up.noteResult("")
	}
}

// leaveWatch follows a caller that may leave a streamed answer. Once the
// answer's headers are in, the upstream request no longer ends with the
// caller's context (detach): when the caller leaves after the answer's
// last content (past), the gateway reads on to the upstream's usage for
// at most drainLimit; when it leaves at any other point, the upstream
// request is canceled at once. past is set for an event before the event
// is written: a caller may leave as soon as it has the event.
type leaveWatch struct {
	st         *sendState
	left, past atomic.Bool
	leave      func()
	stop       func() bool
	mu         sync.Mutex
	drain      *time.Timer
}

// watchLeave detaches the upstream request from ctx and watches ctx.
func watchLeave(ctx context.Context, st *sendState) *leaveWatch {
	lw := &leaveWatch{st: st}
	lw.leave = sync.OnceFunc(func() {
		lw.left.Store(true)
		if !lw.past.Load() {
			st.cancel()
			return
		}
		lw.mu.Lock()
		lw.drain = time.AfterFunc(drainLimit, st.cancel)
		lw.mu.Unlock()
	})
	st.detach()
	lw.stop = context.AfterFunc(ctx, lw.leave)
	return lw
}

// done reports, after an event was metered, whether the relay stops
// reading: the caller left and content started again (the upstream
// request is canceled), or the caller left and the stream reached its
// end marker.
func (lw *leaveWatch) done(m meter) bool {
	if !lw.left.Load() {
		return false
	}
	if !lw.past.Load() {
		// Content after the caller left: stop the upstream.
		lw.st.cancel()
		return true
	}
	return m.complete()
}

// close stops the watch and the drain's timer.
func (lw *leaveWatch) close() {
	lw.stop()
	lw.mu.Lock()
	if lw.drain != nil {
		lw.drain.Stop()
	}
	lw.mu.Unlock()
}

// Outcomes of a stream that did not end as it should.
const (
	// OutcomeStreamBroken is a stream the upstream or the caller broke
	// off.
	OutcomeStreamBroken = "stream_broken"
	// OutcomeStreamIncomplete is a stream that ended cleanly but without
	// its end marker (message_stop, [DONE]).
	OutcomeStreamIncomplete = "stream_incomplete"
)

// readPassThroughBody reads a chat or messages body under the idle
// deadline. It answers 408, 413 or 400 itself in the call's dialect.
func (s *Server) readPassThroughBody(w http.ResponseWriter, r *http.Request, c *call) ([]byte, bool) {
	clear := withIdleDeadline(w, r)
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxPassThroughBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if bodyTimedOut(err) {
			s.bodyStalled(w, c)
			return nil, false
		}
		if errors.As(err, &tooLarge) {
			c.status, c.outcome = http.StatusRequestEntityTooLarge, "too_large"
			s.writeCallError(w, c, c.status, errTooLarge, "the request body is larger than the gateway accepts")
			return nil, false
		}
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		s.writeCallError(w, c, c.status, errInvalid, "the request body could not be read")
		return nil, false
	}
	clear()
	return raw, true
}

// clipHeader is a client's id header, cut to a length fit for a usage
// record.
func clipHeader(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 128 {
		v = v[:128]
	}
	return v
}

// readOnBehalf reads the headers in which a client that calls for its own
// users names the account, the user and the session of a call
// (ai.GatewayCallerHeaders). They are the key holder's claim: they go to
// the log line and the usage record, and authentication, grants, budgets
// and charges never see them. Claude Code's own session header, read
// before, wins. No request header but anthropicForward goes upstream, so
// neither do these.
func (c *call) readOnBehalf(r *http.Request) {
	c.onBehalfAccount = callerValue(r.Header.Get(ai.HeaderGatewayAccount))
	c.onBehalfUser = callerValue(r.Header.Get(ai.HeaderGatewayUser))
	if c.sessionID == "" {
		c.sessionID = callerValue(r.Header.Get(ai.HeaderGatewaySession))
	}
}

// callerValue is a value of ai.GatewayCallerHeaders without the blanks
// around it, or "" when it is not one a client may send: longer than
// ai.MaxGatewayCallerValue or not printable ASCII. It is never cut, since
// a cut id would name someone else.
func callerValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > ai.MaxGatewayCallerValue {
		return ""
	}
	for i := 0; i < len(v); i++ {
		if v[i] < ' ' || v[i] > '~' {
			return ""
		}
	}
	return v
}

// --- Anthropic Messages ---

// handleMessages serves POST /v1/messages.
func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	s.handleAnthropic(w, r, ai.OperationMessages, "/messages")
}

// handleCountTokens serves POST /v1/messages/count_tokens. It costs
// nothing upstream, so it is logged but leaves no usage record and is not
// held to a budget.
func (s *Server) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	s.handleAnthropic(w, r, ai.OperationCountTokens, "/messages/count_tokens")
}

// anthropicForward are the request headers passed to an anthropic
// upstream unchanged; beta values are never filtered, since clients add
// new ones release by release.
var anthropicForward = []string{"Anthropic-Version", "Anthropic-Beta"}

func (s *Server) handleAnthropic(w http.ResponseWriter, r *http.Request, op, route string) {
	c := &call{start: time.Now(), operation: op, status: http.StatusOK, anthropic: true}
	defer s.finish(r, c)
	c.sessionID = clipHeader(r.Header.Get("X-Claude-Code-Session-Id"))
	c.agentID = clipHeader(r.Header.Get("X-Claude-Code-Agent-Id"))
	c.readOnBehalf(r)
	acc, ok := s.authorize(w, r, c)
	if !ok || !s.admit(w, c) {
		return
	}
	raw, ok := s.readPassThroughBody(w, r, c)
	if !ok {
		return
	}
	var head struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
		// InferenceGeo "us" asks for US-only inference, which some models
		// charge more for (Prices.USFactor).
		InferenceGeo string `json:"inference_geo"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		s.writeCallError(w, c, c.status, errInvalid, "the request body is not a JSON object")
		return
	}
	if _, ok := s.checkModelKeys(w, c, raw); !ok {
		return
	}
	c.bodyBytes = promptBytes(raw)
	alias, ok := s.pick(w, c, acc, head.Model, TypeMessages)
	if !ok {
		return
	}
	hdr := http.Header{}
	for _, h := range anthropicForward {
		for _, v := range r.Header.Values(h) {
			hdr.Add(h, v)
		}
	}
	if hdr.Get("Anthropic-Version") == "" {
		hdr.Set("Anthropic-Version", "2023-06-01")
	}
	if r.URL.Query().Get("beta") == "true" {
		route += "?beta=true"
	}
	tries := s.triesOf(c.cat, c.alias, alias)
	if op == ai.OperationCountTokens {
		// The clouds count no tokens apart from a call.
		kept := tries[:0]
		for _, t := range tries {
			if !cloudKind(t.up.cfg.Kind) {
				kept = append(kept, t)
			}
		}
		tries = kept
		if len(tries) == 0 || tries[0].name != c.alias {
			c.status, c.outcome = http.StatusBadRequest, "not_offered"
			s.writeCallError(w, c, c.status, errInvalid, "count_tokens is not offered by this upstream")
			return
		}
	}
	c.recorded = op != ai.OperationCountTokens
	build := func(name string, a Alias, up *upstream) (*outbound, *callError) {
		if cloudKind(up.cfg.Kind) {
			return cloudMessages(up, a, raw, head.Stream, headerBetas(r.Header))
		}
		if a.Model == head.Model {
			return &outbound{url: up.base + route, body: raw, hdr: hdr}, nil
		}
		out, err := replaceTopLevelString(raw, "model", a.Model)
		if err != nil {
			return nil, &callError{status: http.StatusBadRequest, kind: "bad_request"}
		}
		return &outbound{url: up.base + route, body: out, hdr: hdr}, nil
	}
	usGeo := head.InferenceGeo == "us"
	s.passThrough(w, r, c, tries, build, func() meter { return &anthropicMeter{t: TokenCounts{USGeo: usGeo}} })
}

// replaceTopLevelString sets one top-level string field of a JSON object
// and leaves every other byte as it was: the body Claude Code sends must
// reach the model unchanged, its system array above all.
func replaceTopLevelString(raw []byte, key, value string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		start := dec.InputOffset()
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if k, _ := kt.(string); k != key {
			continue
		}
		end := dec.InputOffset()
		enc, _ := json.Marshal(value)
		// start is after the key; skip the colon and blanks before the value.
		valStart := start + int64(bytes.Index(raw[start:end], bytes.TrimSpace(v)))
		out := make([]byte, 0, len(raw)+len(enc))
		out = append(out, raw[:valStart]...)
		out = append(out, enc...)
		out = append(out, raw[valStart+int64(len(bytes.TrimSpace(v))):]...)
		return out, nil
	}
	return nil, errors.New("no such field")
}

// anthropicUsage is the usage object of a Messages answer and of its
// message_start and message_delta events. Counts in a later event replace
// earlier ones: they are running totals.
type anthropicUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreation            *struct {
		Ephemeral5m *int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	// Speed is "fast" for a call run in fast mode.
	Speed string `json:"speed"`
	// OutputTokensDetails carries the thinking part of the output.
	OutputTokensDetails *struct {
		ThinkingTokens *int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	// ServerToolUse counts the server tools the upstream ran.
	ServerToolUse *struct {
		WebSearchRequests *int64 `json:"web_search_requests"`
	} `json:"server_tool_use"`
}

// anthropicMeter meters a Messages answer.
type anthropicMeter struct {
	t       TokenCounts
	done    bool
	last    bool
	past    bool
	usage   bool
	content int64
}

func (m *anthropicMeter) apply(u *anthropicUsage) {
	if u == nil {
		return
	}
	set := func(dst *int64, v *int64) {
		if v != nil && *v >= 0 {
			*dst = *v
		}
	}
	set(&m.t.Input, u.InputTokens)
	set(&m.t.Output, u.OutputTokens)
	set(&m.t.CacheRead, u.CacheReadInputTokens)
	if u.Speed != "" {
		m.t.Fast = u.Speed == "fast"
	}
	if d := u.OutputTokensDetails; d != nil {
		set(&m.t.Thinking, d.ThinkingTokens)
	}
	if st := u.ServerToolUse; st != nil {
		set(&m.t.WebSearches, st.WebSearchRequests)
	}
	if u.CacheCreation != nil && (u.CacheCreation.Ephemeral5m != nil || u.CacheCreation.Ephemeral1h != nil) {
		set(&m.t.CacheWrite5m, u.CacheCreation.Ephemeral5m)
		set(&m.t.CacheWrite1h, u.CacheCreation.Ephemeral1h)
	} else if u.CacheCreationInputTokens != nil {
		set(&m.t.CacheWrite5m, u.CacheCreationInputTokens)
		m.t.CacheWrite1h = 0
	}
}

func (m *anthropicMeter) body(raw []byte) {
	var ans struct {
		Usage *anthropicUsage `json:"usage"`
	}
	if json.Unmarshal(raw, &ans) == nil && ans.Usage != nil {
		m.apply(ans.Usage)
		m.last = true
	}
	m.done = true
}

func (m *anthropicMeter) line(data []byte) {
	m.usage = false
	// Only the message and content block events matter; pings and errors
	// are skipped without being decoded.
	if !bytes.Contains(data, []byte(`"message_`)) && !bytes.Contains(data, []byte(`"content_block_`)) {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Message *struct {
			Usage *anthropicUsage `json:"usage"`
		} `json:"message"`
		Usage *anthropicUsage `json:"usage"`
		Delta *struct {
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
		} `json:"delta"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			m.apply(ev.Message.Usage)
		}
	case "content_block_start":
		m.past = false
	case "content_block_delta":
		if d := ev.Delta; d != nil {
			m.content += int64(len(d.Text) + len(d.Thinking) + len(d.PartialJSON))
		}
	case "content_block_stop":
		m.past = true
	case "message_delta":
		m.past = true
		if ev.Usage != nil {
			m.apply(ev.Usage)
			m.last, m.usage = true, true
		}
	case "message_stop":
		m.done = true
	}
}

func (m *anthropicMeter) complete() bool { return m.done }

func (m *anthropicMeter) final() bool { return m.last }

func (m *anthropicMeter) usageLine() bool { return m.usage }

func (m *anthropicMeter) pastContent() bool { return m.past }

func (m *anthropicMeter) contentBytes() int64 { return m.content }

func (m *anthropicMeter) counts() (TokenCounts, int64, bool) { return m.t, 0, false }

// --- OpenAI chat completions ---

// handleChat serves POST /v1/chat/completions.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	c := &call{start: time.Now(), operation: ai.OperationChat, status: http.StatusOK}
	defer s.finish(r, c)
	c.sessionID = clipHeader(r.Header.Get("X-Claude-Code-Session-Id"))
	c.readOnBehalf(r)
	acc, ok := s.authorize(w, r, c)
	if !ok || !s.admit(w, c) {
		return
	}
	raw, ok := s.readPassThroughBody(w, r, c)
	if !ok {
		return
	}
	var req map[string]json.RawMessage
	var head struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if json.Unmarshal(raw, &req) != nil || json.Unmarshal(raw, &head) != nil {
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		s.writeCallError(w, c, c.status, errInvalid, "the request body is not the expected JSON")
		return
	}
	keys, ok := s.checkModelKeys(w, c, raw)
	if !ok {
		return
	}
	c.bodyBytes = promptBytes(raw)
	alias, ok := s.pick(w, c, acc, head.Model, TypeChat)
	if !ok {
		return
	}
	if p, has := req["provider"]; has && !bytes.Equal(bytes.TrimSpace(p), []byte("null")) {
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		s.writeCallError(w, c, c.status, errInvalid, "provider is set by the gateway from the model's data policy")
		return
	}
	if k := routingKey(keys); k != "" && s.sendsPolicy(alias) {
		// They would choose another model or provider route than the
		// alias names.
		c.status, c.outcome = http.StatusBadRequest, "bad_request"
		s.writeCallError(w, c, c.status, errInvalid, "models and route are set by the gateway from the model's alias")
		return
	}
	c.recorded = true
	build := func(name string, a Alias, up *upstream) (*outbound, *callError) {
		out := make(map[string]any, len(req)+2)
		for k, v := range req {
			out[k] = v
		}
		out["model"] = cloudChatModel(up, a.Model)
		if head.Stream {
			opts := map[string]any{}
			if so, has := req["stream_options"]; has {
				_ = json.Unmarshal(so, &opts)
			}
			opts["include_usage"] = true
			out["stream_options"] = opts
		}
		if up.cfg.SendsProviderPolicy() {
			out["provider"] = policy(a)
			// OpenRouter reports the call's cost with the usage.
			out["usage"] = map[string]any{"include": true}
		}
		body, err := json.Marshal(out)
		if err != nil {
			return nil, &callError{status: http.StatusInternalServerError, kind: "encode"}
		}
		target := up.base + "/chat/completions"
		if cloudKind(up.cfg.Kind) {
			target = cloudChatURL(up)
		}
		return &outbound{url: target, body: body, hdr: http.Header{}}, nil
	}
	s.passThrough(w, r, c, s.triesOf(c.cat, c.alias, alias), build, func() meter { return &chatMeter{} })
}

// chatUsage is the usage of a chat completion: OpenAI's fields, and
// OpenRouter's cost in US dollars.
type chatUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	Cost json.RawMessage `json:"cost"`
}

// chatMeter meters a chat completion; the usage comes in the body, or in
// the last chunk of a stream (stream_options.include_usage).
type chatMeter struct {
	t        TokenCounts
	cost     int64
	reported bool
	done     bool
	last     bool
	past     bool
	usage    bool
	content  int64
}

func (m *chatMeter) apply(u *chatUsage) {
	if u == nil {
		return
	}
	m.last = true
	m.t = TokenCounts{Output: u.CompletionTokens}
	input := u.PromptTokens
	if d := u.PromptTokensDetails; d != nil {
		m.t.CacheRead = d.CachedTokens
		m.t.CacheWrite5m = d.CacheWriteTokens
		input -= d.CachedTokens + d.CacheWriteTokens
	}
	m.t.Input = max(input, 0)
	if d := u.CompletionTokensDetails; d != nil {
		m.t.Thinking = max(d.ReasoningTokens, 0)
	}
	if len(u.Cost) > 0 && !bytes.Equal(bytes.TrimSpace(u.Cost), []byte("null")) {
		raw := strings.Trim(strings.TrimSpace(string(u.Cost)), `"`)
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 && !math.IsInf(v, 0) {
			m.cost = int64(math.Round(v * 1e6))
			m.reported = true
		}
	}
}

func (m *chatMeter) body(raw []byte) {
	var ans struct {
		Usage *chatUsage `json:"usage"`
	}
	if json.Unmarshal(raw, &ans) == nil {
		m.apply(ans.Usage)
	}
	m.done = true
}

// chatChunk is what a stream's chunk tells the meter: the generated
// content of each choice, whether one finished, and the usage.
type chatChunk struct {
	Choices []struct {
		Delta *struct {
			Content   *string `json:"content"`
			Reasoning *string `json:"reasoning"`
			ToolCalls []struct {
				Function *struct {
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *chatUsage `json:"usage"`
}

func (m *chatMeter) line(data []byte) {
	m.usage = false
	if bytes.Equal(data, []byte("[DONE]")) {
		m.done = true
		return
	}
	var chunk chatChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		// A field of an unexpected type leaves the rest decoded.
		var te *json.UnmarshalTypeError
		if !errors.As(err, &te) {
			return
		}
	}
	for _, ch := range chunk.Choices {
		if d := ch.Delta; d != nil {
			n := 0
			if d.Content != nil {
				n += len(*d.Content)
			}
			if d.Reasoning != nil {
				n += len(*d.Reasoning)
			}
			for _, tc := range d.ToolCalls {
				if tc.Function != nil {
					n += len(tc.Function.Arguments)
				}
			}
			if n > 0 {
				m.content += int64(n)
				m.past = false
			}
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			m.past = true
		}
	}
	if chunk.Usage != nil {
		m.apply(chunk.Usage)
		m.usage = true
	}
}

func (m *chatMeter) complete() bool { return m.done }

func (m *chatMeter) final() bool { return m.last }

func (m *chatMeter) usageLine() bool { return m.usage }

func (m *chatMeter) pastContent() bool { return m.past }

func (m *chatMeter) contentBytes() int64 { return m.content }

func (m *chatMeter) counts() (TokenCounts, int64, bool) { return m.t, m.cost, m.reported }
