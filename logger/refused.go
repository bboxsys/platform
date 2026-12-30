package logger

import (
	"context"
	"maps"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/bboxsys/platform/clientip"
)

const (
	// refusedWritten is how many refused requests of one client address have
	// their lines at info in a refusedWindow. Those after it are counted.
	refusedWritten = 100
	refusedWindow  = time.Minute
	// refusedAddresses is how many addresses are counted on their own in a
	// window; the ones after it count together, as otherAddresses.
	refusedAddresses = 256
	otherAddresses   = "other addresses"
)

// refusals bounds the lines of refused requests, by client address.
type refusals struct {
	mu    sync.Mutex
	by    map[string]*refusedAddress
	timer *time.Timer // the end of the window; nil while nothing was refused
}

type refusedAddress struct {
	written int
	counted map[int]int64 // by status
}

// of returns what the window has of address. The first refusal begins the
// window, and end is called when it is over.
func (f *refusals) of(address string, end func()) *refusedAddress {
	if f.timer == nil {
		f.by = map[string]*refusedAddress{}
		f.timer = time.AfterFunc(refusedWindow, end)
	}
	a := f.by[address]
	if a == nil && len(f.by) >= refusedAddresses {
		address = otherAddresses
		a = f.by[address]
	}
	if a == nil {
		a = &refusedAddress{counted: map[int]int64{}}
		f.by[address] = a
	}
	return a
}

// write reports whether one more refused request of address has its lines.
func (f *refusals) write(address string, end func()) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.of(address, end)
	if a.written >= refusedWritten {
		return false
	}
	a.written++
	return true
}

func (f *refusals) count(address string, status int, end func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.of(address, end).counted[status]++
}

// WriteRefused writes what was counted of the refused requests whose lines
// were not written, one line for each address and status, and begins anew. It
// runs by itself a minute after the first refusal; a server that closes calls
// it for the rest.
func (l *Logger) WriteRefused() {
	l.refusals.mu.Lock()
	by := l.refusals.by
	l.refusals.by = nil
	if l.refusals.timer != nil {
		l.refusals.timer.Stop()
		l.refusals.timer = nil
	}
	l.refusals.mu.Unlock()
	for _, address := range slices.Sorted(maps.Keys(by)) {
		counted := by[address].counted
		for _, status := range slices.Sorted(maps.Keys(counted)) {
			l.WarnE().Str("clientIP", address).Int("status", status).Int64("count", counted[status]).
				Msg("refused requests counted, not written one by one")
		}
	}
}

// RefusedE starts the line that says why r is refused. It is at info, as
// InfoE's, until the client address of r has had its lines for the minute
// (LogRequest), and at debug from then on. Outside LogRequest, and for a
// request without an address, it is always at info.
func (l *Logger) RefusedE(r *http.Request) *Event {
	return l.RefusedLevelE(r.Context(), zerolog.InfoLevel)
}

// RefusedLevelE is RefusedE for a line of another level than info, and for
// code that has the request's context and not the request: a verifier that
// writes why a sign-in is refused.
func (l *Logger) RefusedLevelE(ctx context.Context, level zerolog.Level) *Event {
	if f, ok := ctx.Value(refusalKey{}).(*refusal); ok && !f.refuse() {
		level = zerolog.DebugLevel
	}
	return &Event{e: l.logger.Load().WithLevel(level)}
}

// LogCounted has LogRequest write the line of r at debug when it is answered
// without an error: for a handler that counts its requests and writes the
// counts. Outside LogRequest it does nothing.
func LogCounted(r *http.Request) {
	if f, ok := r.Context().Value(refusalKey{}).(*refusal); ok {
		f.mu.Lock()
		f.counted = true
		f.mu.Unlock()
	}
}

type refusalKey struct{}

// refusal is what one LogRequest knows of the refusal of its request. A
// request served inside another one (a tool's, through the service's own
// handler) has its own: what became of it says nothing of the other.
type refusal struct {
	l       *Logger
	address string

	mu sync.Mutex
	// unwritten is the bound's answer, asked once, when it is refused.
	refused, unwritten bool
	// counted is set by LogCounted.
	counted bool
}

// refuse says that the request is refused, and reports whether its lines are
// written. All of one request's lines have the one answer.
func (f *refusal) refuse() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.refused {
		f.refused = true
		f.unwritten = f.address != "" && !f.l.refusals.write(f.address, f.l.WriteRefused)
	}
	return !f.unwritten
}

// accessLine starts the access line of the request, answered with status. A
// 4xx is a refusal, and so is a 503 whose handler said so with RefusedE. Any
// other 5xx is a fault of the service, whoever asked.
func (f *refusal) accessLine(status int) *Event {
	f.mu.Lock()
	refused, counted := f.refused, f.counted
	f.mu.Unlock()
	switch {
	case status < 400 && counted:
		return f.l.DebugE()
	case status < 400, status >= 500 && !(refused && status == http.StatusServiceUnavailable), f.refuse():
		return f.l.InfoE()
	}
	f.l.refusals.count(f.address, status, f.l.WriteRefused)
	return f.l.DebugE()
}

// refusedAddressOf is the client address the refusals of r count under:
// clientip.FromRequest's, the /64 of an IPv6 address, which one host has to
// itself. It is "" for a request without an address, as those over NATS and
// those of a tool in this process are: their callers are identities on record,
// whom one count would mix.
func refusedAddressOf(r *http.Request) string {
	ip := clientip.FromRequest(r)
	switch {
	case ip == nil:
		return ""
	case ip.To4() == nil:
		return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
	}
	return ip.String()
}
