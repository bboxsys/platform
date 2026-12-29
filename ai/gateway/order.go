package gateway

import (
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/ai"
)

// Every model route (embeddings, rerank, chat/completions, messages and
// messages/count_tokens, under /v1 and /api/v1, over HTTPS and over NATS)
// runs the same steps in this order:
//
//  1. authorize: the caller and its grant, before a byte of the body is
//     read (401, 503 identity_lookup, 500 grant_lookup, 403 no_grant);
//  2. admit: a slot among the caller's calls in flight (429 in_flight);
//  3. the body, read under an idle deadline (408 body_timeout, 413, 400);
//  4. pick: the alias, its type and the budget (404, 400, 429 budget_*).
//
// The slot is held until the call's log line and usage record are
// written, after the stream and any drain.

// DefaultMaxInFlight is the number of calls one identity may have in
// flight when the budget names none (Budget.MaxInFlight).
const DefaultMaxInFlight = 8

// MaxInFlightLimit is the largest max_in_flight a configuration may set.
const MaxInFlightLimit = 1024

// bodyIdleTimeout is how long a request body may send nothing before the
// call is answered 408. Tests shorten it.
var bodyIdleTimeout = 30 * time.Second

// errInFlight is the error type of a call refused for the calls the
// caller has in flight; on the messages routes it is rate_limit_error.
const errInFlight = "too_many_in_flight"

// errBodyTimeout is the error type of a body that stalled.
const errBodyTimeout = "request_timeout"

// inflight counts the calls in flight per identity.
type inflight struct {
	mu  sync.Mutex
	max int
	n   map[string]int
}

func newInflight(max int) *inflight {
	return &inflight{max: max, n: map[string]int{}}
}

// acquire takes a slot for identity and returns its release, or false
// when the identity already has max calls in flight.
func (l *inflight) acquire(identity string) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.n[identity] >= l.max {
		return nil, false
	}
	l.n[identity]++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.n[identity]--; l.n[identity] <= 0 {
				delete(l.n, identity)
			}
		})
	}, true
}

// authorize resolves the caller and its access: 401 without a caller, 503
// with Retry-After when who calls cannot be told now, 500 when the grants
// cannot be read, 403 for a caller with no grant. No byte of the body has
// been read.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request, c *call) (access, bool) {
	caller, err := resolveCaller(r.Context(), s.opts.IdentityStore)
	if errors.Is(err, admin.ErrIdentitiesUnavailable) {
		c.status, c.outcome = http.StatusServiceUnavailable, "identity_lookup"
		w.Header().Set("Retry-After", admin.UnavailableRetryAfter)
		s.writeCallError(w, c, c.status, errInternal, "sign-in cannot be checked now")
		return access{}, false
	}
	if err != nil {
		c.status = http.StatusUnauthorized
		s.writeCallError(w, c, c.status, errAuthentication, "authentication is required")
		return access{}, false
	}
	c.caller = caller
	acc, err := s.accessOf(caller)
	if err != nil {
		c.status, c.outcome = http.StatusInternalServerError, "grant_lookup"
		s.Logger.ErrorE().Err(err).Msg("gateway: reading grants")
		s.writeCallError(w, c, c.status, errInternal, "the gateway could not read its grants")
		return access{}, false
	}
	if !acc.granted {
		c.status, c.outcome = http.StatusForbidden, "no_grant"
		s.writeCallError(w, c, c.status, errPermission, "this identity has no grant on the gateway")
		return access{}, false
	}
	return acc, true
}

// admit takes the caller's slot for the call, released by finish. A
// caller past the bound gets 429 in_flight, which a client retries.
func (s *Server) admit(w http.ResponseWriter, c *call) bool {
	release, ok := s.inflight.acquire(c.caller.Identity)
	if !ok {
		w.Header().Set("Retry-After", "1")
		w.Header().Set("X-Should-Retry", "true")
		c.status, c.outcome = http.StatusTooManyRequests, "in_flight"
		s.writeCallError(w, c, c.status, errInFlight, "this identity has too many calls in flight on the gateway")
		return false
	}
	c.release = release
	return true
}

// pick checks the alias the body names: 404 for one that does not exist
// or that the caller may not call (the two answer alike), 400 for an
// alias of the other type, 429 when the caller's budget is spent.
func (s *Server) pick(w http.ResponseWriter, c *call, acc access, aliasName, typ string) (Alias, bool) {
	cat := s.catalog()
	c.cat = cat
	alias, exists := cat.cfg.Aliases[aliasName]
	if aliasName == "" || !exists || !acc.allows(aliasName) {
		c.status, c.outcome = http.StatusNotFound, "unknown_alias"
		s.writeCallError(w, c, c.status, errNotFound, "the model does not exist or this identity may not call it")
		return Alias{}, false
	}
	c.alias = aliasName
	if alias.Type != typ {
		c.status, c.outcome = http.StatusBadRequest, "wrong_type"
		s.writeCallError(w, c, c.status, errInvalid, "the model is not an "+typ+" model")
		return Alias{}, false
	}
	c.upstream = cat.upstreams[alias.Upstream]
	c.model = alias.Model
	if c.operation != ai.OperationCountTokens {
		if over, period, retry := s.budgetCheck(c.caller); over {
			secs := int(math.Ceil(retry.Seconds()))
			w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
			// A spent budget is not a throttle: clients should not retry.
			w.Header().Set("X-Should-Retry", "false")
			c.status, c.outcome = http.StatusTooManyRequests, "budget_"+period
			s.writeCallError(w, c, c.status, errBudget, "this identity has spent its "+period+" budget on the gateway")
			return Alias{}, false
		}
	}
	return alias, true
}

// idleBody is a request body read under an idle deadline: before each
// read the connection's read deadline is set bodyIdleTimeout ahead, so
// it moves forward as bytes arrive. Where the writer cannot set one (over
// NATS, where the body is already in memory) it reads as it is.
type idleBody struct {
	io.ReadCloser
	rc  *http.ResponseController
	set bool
	off bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	if !b.off {
		if err := b.rc.SetReadDeadline(time.Now().Add(bodyIdleTimeout)); err != nil {
			b.off = errors.Is(err, http.ErrNotSupported)
		} else {
			b.set = true
		}
	}
	return b.ReadCloser.Read(p)
}

// withIdleDeadline puts r's body under the idle deadline and returns the
// function that clears it once the body has been read. A body that
// stalled keeps its deadline: the server then closes the connection after
// the answer instead of waiting for the rest of the body.
func withIdleDeadline(w http.ResponseWriter, r *http.Request) func() {
	b := &idleBody{ReadCloser: r.Body, rc: http.NewResponseController(w)}
	r.Body = b
	return func() {
		if b.set {
			_ = b.rc.SetReadDeadline(time.Time{})
		}
	}
}

// bodyTimedOut reports whether a body read failed on the idle deadline.
func bodyTimedOut(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// bodyStalled answers a body that sent nothing for bodyIdleTimeout.
func (s *Server) bodyStalled(w http.ResponseWriter, c *call) {
	c.status, c.outcome = http.StatusRequestTimeout, "body_timeout"
	s.writeCallError(w, c, c.status, errBodyTimeout, "the request body stopped arriving")
}

// readModelBody decodes a JSON body of at most MaxRequestBytes under the
// idle deadline into v. It answers 408, 413 or 400 itself.
func (s *Server) readModelBody(w http.ResponseWriter, r *http.Request, c *call, v any) bool {
	clear := withIdleDeadline(w, r)
	st, err := decodeBodyErr(w, r, v)
	switch {
	case st == 0:
		clear()
		return true
	case bodyTimedOut(err):
		s.bodyStalled(w, c)
	case st == http.StatusRequestEntityTooLarge:
		c.status, c.outcome = st, "bad_request"
		writeError(w, st, errTooLarge, "the request body is larger than the gateway accepts")
	default:
		c.status, c.outcome = st, "bad_request"
		writeError(w, st, errInvalid, "the request body is not the expected JSON")
	}
	return false
}
