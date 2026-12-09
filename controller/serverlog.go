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
	// serverLogPerSecond caps the server's lines once it is ready; the
	// excess is counted and reported in one line every serverLogReport.
	serverLogPerSecond = 10
	serverLogReport    = time.Minute
	// serverLogMaxLine cuts each line, in bytes.
	serverLogMaxLine = 1024
)

// inboxSubject matches an inbox subject in a server line: _INBOX and the
// tokens that follow it.
var inboxSubject = regexp.MustCompile(`_INBOX(\.[^.\s"'` + "`" + `]+)+`)

// serverLogger is the nats-server Logger of a controller.
type serverLogger struct {
	l *logger.Logger
	// limited is set once the server is ready: its start-up lines are a
	// fixed set and are all written.
	limited   atomic.Bool
	perSecond int
	report    time.Duration

	mu sync.Mutex
	// window is the start of the current second, written the lines
	// written in it.
	window  time.Time
	written int
	// dropped counts the lines over the cap since the last report;
	// pending is set while a report is scheduled.
	dropped int
	pending bool
}

func newServerLogger(l *logger.Logger) *serverLogger {
	return &serverLogger{l: l, perSecond: serverLogPerSecond, report: serverLogReport}
}

func (s *serverLogger) Noticef(format string, v ...any) {
	if s.allow() {
		s.l.InfoE().Msg(serverLine(format, v))
	}
}

func (s *serverLogger) Warnf(format string, v ...any) {
	if s.allow() {
		s.l.WarnE().Msg(serverLine(format, v))
	}
}

func (s *serverLogger) Errorf(format string, v ...any) {
	if s.allow() {
		s.l.ErrorE().Msg(serverLine(format, v))
	}
}

// Fatalf is written as an error: the hosting process decides whether to
// end.
func (s *serverLogger) Fatalf(format string, v ...any) { s.Errorf(format, v...) }

func (s *serverLogger) Debugf(string, ...any) {}
func (s *serverLogger) Tracef(string, ...any) {}

// allow reports whether a line may be written now, and counts it when not.
func (s *serverLogger) allow() bool {
	if !s.limited.Load() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Sub(s.window) >= time.Second {
		s.window, s.written = now, 0
	}
	if s.written < s.perSecond {
		s.written++
		return true
	}
	s.dropped++
	if !s.pending {
		s.pending = true
		time.AfterFunc(s.report, s.reportDropped)
	}
	return false
}

// reportDropped writes the count of the lines dropped since the last
// report.
func (s *serverLogger) reportDropped() {
	s.mu.Lock()
	n := s.dropped
	s.dropped, s.pending = 0, false
	s.mu.Unlock()
	if n > 0 {
		s.l.WarnE().Int("dropped", n).Int("perSecond", s.perSecond).Msg("nats-server: lines over the rate cap dropped")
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
