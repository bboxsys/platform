package controller

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bboxsys/platform/logger"
)

// The embedded NATS server's own lines (refused clients, permission
// violations, slow consumers, leaf links) go through the controller's
// logger: notices at info, warnings at warn, errors and fatals at error.
// Debug and trace stay off, so no line ever holds a payload.
const (
	// serverLogPerSecond caps the server's lines of each kind
	// (serverLineKind) once it is ready; the excess is counted and
	// reported, per kind, every serverLogReport.
	serverLogPerSecond = 10
	serverLogReport    = time.Minute
	// serverLogMaxLine cuts each line, in bytes.
	serverLogMaxLine = 1024
)

// inboxSubject matches an inbox subject in a server line: _INBOX and the
// tokens that follow it.
var inboxSubject = regexp.MustCompile(`_INBOX(\.[^.\s"'` + "`" + `]+)+`)

// A server line's kind: each has its own cap, so lines one kind of peer
// can cause at will (a TLS handshake that fails needs no credentials, a
// refused JWT none that work) never crowd out another's.
const (
	// kindPermission is a publish or subscription an authenticated client
	// was refused.
	kindPermission = iota
	// kindAuthentication is a client refused at its connect.
	kindAuthentication
	// kindConnection is a connection that failed before its connect:
	// TLS handshakes, parse and read errors.
	kindConnection
	// kindOther is every other line: slow consumers, leaf links, the
	// server's own state.
	kindOther
	serverLineKinds
)

var serverLineKindNames = [serverLineKinds]string{"permission", "authentication", "connection", "other"}

// serverLineKind classifies a formatted line by the server's own words.
func serverLineKind(line string) int {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "publish violation"), strings.Contains(lower, "subscription violation"),
		strings.Contains(lower, "permissions violation"), strings.Contains(lower, "- not authorized"):
		return kindPermission
	case strings.Contains(lower, "authentication"), strings.Contains(lower, "authorization"):
		return kindAuthentication
	case strings.Contains(lower, "handshake"), strings.Contains(lower, "tls "), strings.Contains(lower, "parser error"),
		strings.Contains(lower, "parse error"), strings.Contains(lower, "read error"):
		return kindConnection
	}
	return kindOther
}

// serverLogger is the nats-server Logger of a controller.
type serverLogger struct {
	l *logger.Logger
	// limited is set once the server is ready: its start-up lines are a
	// fixed set and are all written.
	limited   atomic.Bool
	perSecond int
	report    time.Duration

	mu    sync.Mutex
	kinds [serverLineKinds]lineBudget
	// pending is set while a report is scheduled.
	pending bool
}

// lineBudget is one kind's cap: window is the start of the current
// second, written the lines written in it, dropped the lines over the cap
// since the last report.
type lineBudget struct {
	window  time.Time
	written int
	dropped int
}

func newServerLogger(l *logger.Logger) *serverLogger {
	return &serverLogger{l: l, perSecond: serverLogPerSecond, report: serverLogReport}
}

func (s *serverLogger) Noticef(format string, v ...any) {
	if line := serverLine(format, v); s.allow(line) {
		s.l.InfoE().Msg(line)
	}
}

func (s *serverLogger) Warnf(format string, v ...any) {
	if line := serverLine(format, v); s.allow(line) {
		s.l.WarnE().Msg(line)
	}
}

func (s *serverLogger) Errorf(format string, v ...any) {
	if line := serverLine(format, v); s.allow(line) {
		s.l.ErrorE().Msg(line)
	}
}

// Fatalf is written as an error: the hosting process decides whether to
// end.
func (s *serverLogger) Fatalf(format string, v ...any) { s.Errorf(format, v...) }

func (s *serverLogger) Debugf(string, ...any) {}
func (s *serverLogger) Tracef(string, ...any) {}

// allow reports whether a line may be written now, under its kind's cap,
// and counts it when not.
func (s *serverLogger) allow(line string) bool {
	if !s.limited.Load() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := &s.kinds[serverLineKind(line)]
	now := time.Now()
	if now.Sub(b.window) >= time.Second {
		b.window, b.written = now, 0
	}
	if b.written < s.perSecond {
		b.written++
		return true
	}
	b.dropped++
	if !s.pending {
		s.pending = true
		time.AfterFunc(s.report, s.reportDropped)
	}
	return false
}

// reportDropped writes, for each kind, the count of its lines dropped
// since the last report.
func (s *serverLogger) reportDropped() {
	s.mu.Lock()
	var dropped [serverLineKinds]int
	for k := range s.kinds {
		dropped[k], s.kinds[k].dropped = s.kinds[k].dropped, 0
	}
	s.pending = false
	s.mu.Unlock()
	for k, n := range dropped {
		if n > 0 {
			s.l.WarnE().Str("kind", serverLineKindNames[k]).Int("dropped", n).Int("perSecond", s.perSecond).
				Msg("nats-server: lines over the rate cap dropped")
		}
	}
}

// serverLine formats one of the server's lines: every inbox subject keeps
// _INBOX and, when more follows, the token after it (an agent's public
// key), the rest replaced by *; the line is cut to serverLogMaxLine bytes.
func serverLine(format string, v []any) string {
	line := fmt.Sprintf(format, v...)
	line = inboxSubject.ReplaceAllStringFunc(line, func(subject string) string {
		tokens := strings.Split(subject, ".")
		if len(tokens) > 2 {
			return tokens[0] + "." + tokens[1] + ".*"
		}
		return tokens[0] + ".*"
	})
	if len(line) > serverLogMaxLine {
		line = strings.ToValidUTF8(line[:serverLogMaxLine], "")
	}
	return line
}
