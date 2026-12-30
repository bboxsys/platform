package logger

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"

	"github.com/bboxsys/platform/clientip"
	"github.com/bboxsys/platform/logentry"
)

const countedRefusals = "refused requests counted, not written one by one"

// refusing is a server whose handler answers the status the path names and
// says why as an authentication does, with the lines it writes.
type refusing struct {
	t   *testing.T
	l   *Logger
	h   http.Handler
	pub *fakePublisher
}

func newRefusing(t *testing.T) *refusing {
	s := &refusing{t: t, l: NewLogger("test", "refusing"), pub: &fakePublisher{connected: true}}
	s.l.SetLevel(zerolog.InfoLevel)
	s.l.AttachPublisher(s.pub, "refusing", 1<<40)
	why := NewLogger("test", "auth") // another logger than the server's
	why.SetLevel(zerolog.InfoLevel)
	why.AttachPublisher(s.pub, "refusing", 1<<40)
	s.h = s.l.LogRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var status int
		var said string
		_, _ = fmt.Sscanf(r.URL.Path, "/%d/%s", &status, &said)
		switch said {
		case "why":
			why.RefusedE(r).Msg("authorization failed: api key")
		case "counted":
			LogCounted(r)
		}
		w.WriteHeader(status)
	}))
	return s
}

func (s *refusing) ask(from, path string, forwarded ...string) {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = from
	for _, f := range forwarded {
		r.Header.Add("X-Forwarded-For", f)
	}
	s.h.ServeHTTP(httptest.NewRecorder(), r)
}

// lines are the lines with the message written since the last call of drop.
func (s *refusing) lines(message string) (out []logentry.LogEntry) {
	synctest.Wait()
	for _, e := range s.pub.entries() {
		if e.Message == message {
			out = append(out, e)
		}
	}
	return out
}

func (s *refusing) drop() {
	synctest.Wait()
	s.pub.mu.Lock()
	defer s.pub.mu.Unlock()
	s.pub.published = nil
}

// A thousand refused requests a second write a bounded number of lines a
// minute, and none of them goes uncounted.
func TestAFloodOfRefusedRequestsWritesABoundedNumberOfLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefusing(t)
		const seconds, each = 120, 1000
		for range seconds {
			for range each {
				s.ask("192.0.2.7:4000", "/401/why")
			}
			time.Sleep(time.Second)
		}
		time.Sleep(refusedWindow)
		access, why, counted := s.lines("http request"), s.lines("authorization failed: api key"), s.lines(countedRefusals)
		minutes := len(counted)
		assert.InDelta(t, seconds/60, minutes, 1)
		assert.Len(t, access, minutes*refusedWritten)
		assert.Len(t, why, minutes*refusedWritten)
		total := len(access)
		for _, e := range counted {
			assert.Equal(t, "warn", e.Level)
			assert.Equal(t, "192.0.2.7", e.Fields["clientIP"])
			assert.EqualValues(t, http.StatusUnauthorized, e.Fields["status"])
			total += int(e.Fields["count"].(float64))
		}
		assert.Equal(t, seconds*each, total, "written and counted together are all")
	})
}

// Up to the bound a refusal is written as ever; what is no refusal always is,
// and what one address did takes nothing from another.
func TestOnlyRefusalsPastTheBoundAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefusing(t)
		for range refusedWritten {
			s.ask("192.0.2.7:4000", "/404")
		}
		assert.Len(t, s.lines("http request"), refusedWritten)
		s.drop()

		s.ask("192.0.2.7:4001", "/404")
		s.ask("192.0.2.7:4001", "/429/why")
		s.ask("192.0.2.7:4001", "/429")
		s.ask("192.0.2.7:4001", "/503/why") // whose the bearer is could not be told
		assert.Empty(t, s.lines("http request"))
		assert.Empty(t, s.lines("authorization failed: api key"))
		for _, path := range []string{"/200", "/302", "/500", "/503"} {
			s.ask("192.0.2.7:4001", path)
		}
		s.ask("192.0.2.8:4000", "/401/why")
		assert.Len(t, s.lines("http request"), 5)
		assert.Len(t, s.lines("authorization failed: api key"), 1)
		s.drop()

		time.Sleep(refusedWindow)
		counts := map[any]any{}
		for _, e := range s.lines(countedRefusals) {
			assert.Equal(t, "192.0.2.7", e.Fields["clientIP"])
			counts[e.Fields["status"]] = e.Fields["count"]
		}
		assert.Equal(t, map[any]any{404.0: 1.0, 429.0: 2.0, 503.0: 1.0}, counts)
		s.drop()

		// The next minute begins anew, and a quiet one says nothing.
		s.ask("192.0.2.7:4000", "/401")
		assert.Len(t, s.lines("http request"), 1)
		time.Sleep(3 * refusedWindow)
		assert.Empty(t, s.lines(countedRefusals))
	})
}

// A fault of the service is written as a fault, whatever was said of the
// caller before: only a 503 can be the answer to one who cannot be told.
func TestAFaultIsNoRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefusing(t)
		for range refusedWritten {
			s.ask("192.0.2.7:4000", "/401")
		}
		s.drop()
		s.ask("192.0.2.7:4000", "/500/why")
		s.ask("192.0.2.7:4000", "/502/why")
		assert.Len(t, s.lines("http request"), 2)
		s.ask("192.0.2.7:4000", "/503/why")
		assert.Len(t, s.lines("http request"), 2)
		s.drop()
		s.l.WriteRefused()
		counted := s.lines(countedRefusals)
		if assert.Len(t, counted, 1) {
			assert.EqualValues(t, http.StatusServiceUnavailable, counted[0].Fields["status"])
		}
	})
}

// A request served inside another one, as a tool's is through the service's
// own handler, is refused on its own: its line is written or counted, and it
// makes no refusal of the one around it.
func TestARequestInsideAnotherIsRefusedOnItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefusing(t)
		for range refusedWritten {
			s.ask("192.0.2.7:4000", "/401")
			s.ask("127.0.0.1:0", "/401")
		}
		s.drop()
		around := s.l.LogRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, from := range []string{"ai:ACCOUNT", "127.0.0.1:0"} {
				in := httptest.NewRequest(http.MethodGet, "/404/why", nil).WithContext(r.Context())
				in.RemoteAddr = from
				s.h.ServeHTTP(httptest.NewRecorder(), in)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.RemoteAddr = "192.0.2.7:4000"
		around.ServeHTTP(httptest.NewRecorder(), r)

		var written []any
		for _, e := range s.lines("http request") {
			written = append(written, e.Fields["status"])
		}
		assert.Equal(t, []any{404.0, 503.0}, written, "the tool's, which has no address, and the one around it")
		assert.Len(t, s.lines("authorization failed: api key"), 1)
		s.drop()
		s.l.WriteRefused()
		counted := s.lines(countedRefusals)
		if assert.Len(t, counted, 1) {
			assert.Equal(t, "127.0.0.1", counted[0].Fields["clientIP"])
			assert.EqualValues(t, 1, counted[0].Fields["count"])
		}
	})
}

// The address is the trusted proxies' word, an IPv6 one counts by its /64, and
// a request over NATS, which has none, is written always.
func TestTheAddressARefusalCountsUnder(t *testing.T) {
	clientip.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	t.Cleanup(func() { clientip.SetTrustedProxies(nil) })
	synctest.Test(t, func(t *testing.T) {
		s := newRefusing(t)
		for n := range refusedWritten + 1 {
			s.ask("10.1.2.3:443", "/401", "203.0.113.9")
			s.ask(fmt.Sprintf("[2001:db8::%x]:443", n+1), "/401")
			s.ask("nats:ACCOUNT", "/401/why")
		}
		s.ask("10.1.2.3:443", "/401", "203.0.113.10")
		assert.Len(t, s.lines("http request"), 3*refusedWritten+2)
		assert.Len(t, s.lines("authorization failed: api key"), refusedWritten+1)
		s.l.WriteRefused() // as a server that closes
		var of []any
		for _, e := range s.lines(countedRefusals) {
			of = append(of, e.Fields["clientIP"])
			assert.EqualValues(t, 1, e.Fields["count"])
		}
		assert.ElementsMatch(t, []any{"2001:db8::/64", "203.0.113.9"}, of)
		time.Sleep(2 * refusedWindow)
		assert.Len(t, s.lines(countedRefusals), 2, "nothing is counted twice")
	})
}

// A sender with many addresses is bounded too.
func TestTheAddressesOfRefusalsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefusing(t)
		const more = 50
		for n := range refusedAddresses + refusedWritten + more {
			s.ask(fmt.Sprintf("192.0.%d.%d:443", n>>8, n&255), "/401")
		}
		assert.Len(t, s.lines("http request"), refusedAddresses+refusedWritten)
		time.Sleep(refusedWindow)
		counted := s.lines(countedRefusals)
		if assert.Len(t, counted, 1) {
			assert.Equal(t, otherAddresses, counted[0].Fields["clientIP"])
			assert.EqualValues(t, more, counted[0].Fields["count"])
		}
	})
}

// At debug every line is there, and LogCounted has an answered request
// written at debug alone, never a refused one.
func TestTheCountedLinesAreWrittenAtDebug(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newRefusing(t)
		s.ask("192.0.2.7:4000", "/200/counted")
		assert.Empty(t, s.lines("http request"))
		s.ask("192.0.2.7:4000", "/400/counted")
		s.ask("192.0.2.7:4000", "/500/counted")
		assert.Len(t, s.lines("http request"), 2)
		s.drop()

		s.l.SetLevel(zerolog.DebugLevel)
		s.ask("192.0.2.7:4000", "/200/counted")
		for range refusedWritten + 20 {
			s.ask("192.0.2.7:4000", "/401")
		}
		levels := map[string]int{}
		for _, e := range s.lines("http request") {
			levels[e.Level]++
		}
		assert.Equal(t, map[string]int{"info": refusedWritten - 1, "debug": 22}, levels)
		s.l.WriteRefused()
	})

	// Outside LogRequest they do nothing.
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.Background())
	LogCounted(r)
	pub := &fakePublisher{connected: true}
	l := NewLogger("test", "outside").AttachPublisher(pub, "outside", 1000)
	l.RefusedLevelE(r.Context(), zerolog.WarnLevel).Msg("refused")
	assert.Equal(t, "warn", pub.waitForEntries(1)[0].Level)
	for range refusedWritten + 1 {
		l.RefusedE(r).Msg("refused")
	}
	assert.Len(t, pub.waitForEntries(refusedWritten+2), refusedWritten+2)
}
