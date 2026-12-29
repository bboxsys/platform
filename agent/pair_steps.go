package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// Each step of pairing that waits for something outside this process is
// bounded, says after a moment what it waits for, and ends with an error that
// names it. The bounds add up to less than 30 s.
const (
	// pairHostnameWait bounds the look-up of the host's full name. The
	// look-up gives the resolver up by itself, after two seconds
	// (host.ErrHostnameTimeout); this one is for what else can hold it.
	pairHostnameWait = 3 * time.Second
	// pairHostIDWait bounds reading the host's id.
	pairHostIDWait = 2 * time.Second
	// pairTrustWait bounds reading --ca-file and the system roots.
	pairTrustWait = 3 * time.Second
	// pairRequestWait bounds the request: the look-up of the admin server's
	// name, the connection, the TLS handshake and the answer.
	pairRequestWait = 20 * time.Second
	// pairSayAfter is how long a step waits before it says so.
	pairSayAfter = 2 * time.Second
)

// pairWaits are the bounds and the outside of pairing's steps; tests replace
// them.
type pairWaits struct {
	hostname, hostID, trust, request time.Duration
	sayAfter                         time.Duration
	getHostname, getHostID           func() (string, error)
	client                           func() (*http.Client, error)
}

// stepTimeoutError is a step that was not done within its bound.
type stepTimeoutError struct {
	step  string
	limit time.Duration
}

func (e *stepTimeoutError) Error() string {
	return fmt.Sprintf("gave up after %s while %s", e.limit, e.step)
}

func isStepTimeout(err error) bool {
	var e *stepTimeoutError
	return errors.As(err, &e)
}

// bounded runs f and answers what it does, or a stepTimeoutError after limit
// (0: none), or the end of ctx. After sayAfter it tells say what step it is at, and again
// when that is another one. f may go on after bounded has returned: it takes
// no context where the system gives none.
func bounded[T any](ctx context.Context, limit, sayAfter time.Duration, say func(string), step func() string, f func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	done := make(chan answer, 1)
	go func() {
		v, err := f()
		done <- answer{v, err}
	}()
	var none T
	var end <-chan time.Time
	if limit > 0 {
		t := time.NewTimer(limit)
		defer t.Stop()
		end = t.C
	}
	tell := time.NewTicker(sayAfter)
	defer tell.Stop()
	said := ""
	for {
		select {
		case a := <-done:
			return a.v, a.err
		case <-tell.C:
			if now := step(); now != said {
				say("still " + now)
				said = now
			}
		case <-end:
			return none, &stepTimeoutError{step(), limit}
		case <-ctx.Done():
			return none, fmt.Errorf("stopped while %s: %w", step(), ctx.Err())
		}
	}
}

// fixedStep is the step of a call that has one.
func fixedStep(s string) func() string { return func() string { return s } }

// requestStep follows a request to host through its trace.
type requestStep struct {
	host string
	mu   sync.Mutex
	now  string
	// sent is set once the request was written: the server may have acted
	// on it.
	sent bool
}

func (r *requestStep) set(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = s
}

func (r *requestStep) step() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *requestStep) wasSent() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sent
}

func (r *requestStep) trace(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { r.set("looking up the admin server's name for " + r.host) },
		ConnectStart:      func(_, _ string) { r.set("connecting to the admin server at " + r.host) },
		TLSHandshakeStart: func() { r.set("waiting for the TLS handshake of the admin server at " + r.host) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			if err == nil {
				r.set("sending the request to the admin server at " + r.host)
			}
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			r.set("waiting for the answer of the admin server at " + r.host)
			if info.Err == nil {
				r.mu.Lock()
				r.sent = true
				r.mu.Unlock()
			}
		},
	})
}

// pairAnswer is what the admin server answered.
type pairAnswer struct {
	status int
	data   []byte
}

// sendPairing sends req within the bound of the request.
func (a *app) sendPairing(req *http.Request, client *http.Client, say func(string)) (pairAnswer, error) {
	r := &requestStep{host: req.URL.Host, now: "connecting to the admin server at " + req.URL.Host}
	ctx, cancel := context.WithCancel(r.trace(req.Context()))
	defer cancel()
	ans, err := bounded(req.Context(), a.pairing.request, a.pairing.sayAfter, say, r.step, func() (pairAnswer, error) {
		resp, err := client.Do(req.WithContext(ctx))
		if err != nil {
			return pairAnswer{}, fmt.Errorf("error reaching the admin server: %s", errReason(err))
		}
		defer resp.Body.Close()
		r.set("reading the answer of the admin server at " + r.host)
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return pairAnswer{}, fmt.Errorf("error reading the admin server's answer: %w", err)
		}
		return pairAnswer{resp.StatusCode, data}, nil
	})
	if isStepTimeout(err) && r.wasSent() {
		err = fmt.Errorf("%w; the token may be spent, so pair again with a new one", err)
	}
	return ans, err
}
