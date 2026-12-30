// Logging package for unified JSON logging.  Will look like this:
// {"time": xxx, "level": xxx, "component": xxx, "message": xxx, "key": xxx}
package logger

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/bboxsys/platform/clientip"
)

// Levels are:
// - Debug 0
// - Info  1
// - Warn  2
// - Error 3
// - Panic 4
// - Fatal 5

type LoggerConfig struct {
	LogLevel *zerolog.Level
	Outputs  []interface{}
}

type Logger struct {
	logger atomic.Pointer[zerolog.Logger]
	// capture receives the raw JSON for every event (via a MultiLevelWriter)
	// so structured fields can be published to NATS. It survives SetLevel
	// because .Level() returns a copy that keeps the same output writer.
	capture *captureWriter
	// refusals bounds the lines of refused requests (refused.go).
	refusals refusals
}

// Will start with console output and go from there
func NewLogger(application string, component string) *Logger {
	cw := newCaptureWriter(component)
	// Human-readable console output for stderr, plus the capture writer that
	// receives the raw JSON event so structured fields can be lifted out.
	mw := zerolog.MultiLevelWriter(zerolog.ConsoleWriter{Out: os.Stderr}, cw)
	// Every event passes redactingWriter first: a platform key in any field
	// of any line is cut to its prefix before a writer, the capture or a
	// hook's publisher sees it.
	l := zerolog.New(redactingWriter{mw}).
		With().
		Timestamp().
		Str("application", application).
		Str("component", component).
		Logger()
	logger := &Logger{capture: cw}
	logger.logger.Store(&l)
	return logger
}

// Event wraps a *zerolog.Event with a small chainable, typed-field API so
// callers can attach structured fields instead of interpolating them into the
// message string, e.g. l.WarnE().Str("email", email).Str("clientIP", ip).
// Msg("login: invalid credentials"). The terminal Msg call emits the log line.
type Event struct{ e *zerolog.Event }

// DebugE/InfoE/WarnE/ErrorE start a structured event at the given level.
func (l *Logger) DebugE() *Event { return &Event{e: l.logger.Load().Debug()} }
func (l *Logger) InfoE() *Event  { return &Event{e: l.logger.Load().Info()} }
func (l *Logger) WarnE() *Event  { return &Event{e: l.logger.Load().Warn()} }
func (l *Logger) ErrorE() *Event { return &Event{e: l.logger.Load().Error()} }

func (ev *Event) Str(key, val string) *Event            { ev.e = ev.e.Str(key, val); return ev }
func (ev *Event) Strs(key string, vals []string) *Event { ev.e = ev.e.Strs(key, vals); return ev }
func (ev *Event) Int(key string, val int) *Event        { ev.e = ev.e.Int(key, val); return ev }
func (ev *Event) Int64(key string, v int64) *Event      { ev.e = ev.e.Int64(key, v); return ev }
func (ev *Event) Uint64(key string, v uint64) *Event    { ev.e = ev.e.Uint64(key, v); return ev }
func (ev *Event) Float64(key string, v float64) *Event  { ev.e = ev.e.Float64(key, v); return ev }
func (ev *Event) Bool(key string, val bool) *Event      { ev.e = ev.e.Bool(key, val); return ev }
func (ev *Event) Time(key string, t time.Time) *Event   { ev.e = ev.e.Time(key, t); return ev }

// Any adds an arbitrary value under key, reflected into structured fields.
// Use it for the %v/%+v cases where the value is not an error and has no
// dedicated typed method above.
func (ev *Event) Any(key string, val interface{}) *Event { ev.e = ev.e.Interface(key, val); return ev }

// Dur adds a duration in milliseconds under key+"Ms".
func (ev *Event) Dur(key string, d time.Duration) *Event {
	ev.e = ev.e.Int64(key+"Ms", d.Milliseconds())
	return ev
}

// Err adds the error under the standard "error" field (no-op for a nil error).
func (ev *Event) Err(err error) *Event {
	if err != nil {
		ev.e = ev.e.Err(err)
	}
	return ev
}

// Fields adds an arbitrary set of fields.
func (ev *Event) Fields(fields map[string]interface{}) *Event {
	ev.e = ev.e.Fields(fields)
	return ev
}

// Msg emits the event with the given message. The Event must not be reused.
func (ev *Event) Msg(msg string) { ev.e.Msg(msg) }

func (l *Logger) Debug(msg string) {
	l.logger.Load().Debug().Msg(msg)
}
func (l *Logger) Info(msg string) {
	l.logger.Load().Info().Msg(msg)
}
func (l *Logger) Warn(msg string) {
	l.logger.Load().Warn().Msg(msg)
}
func (l *Logger) Error(msg string) {
	l.logger.Load().Error().Msg(msg)
}
func (l *Logger) Panic(msg string) {
	l.logger.Load().Panic().Msg(msg)
}
func (l *Logger) Fatal(msg string) {
	l.logger.Load().Fatal().Msg(msg)
}

// statusRecorder wraps http.ResponseWriter to capture the status code written
// so the access log can report it. It defaults to 200 when WriteHeader is
// never called explicitly.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// Hijack forwards to the underlying ResponseWriter so connection hijacking
// (WebSocket upgrades) keeps working through this wrapper. Without it,
// gorilla/websocket's Upgrade fails with "response does not implement
// http.Hijacker" because the embedded interface value does not expose Hijack.
func (sr *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := sr.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("underlying ResponseWriter does not support hijacking")
}

// Flush forwards to the underlying ResponseWriter so streaming/SSE responses
// are not buffered by this wrapper.
func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap gives http.ResponseController the writer underneath, so a handler
// behind the access log can still set its connection's read and write
// deadlines.
func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (sr *statusRecorder) Write(b []byte) (int, error) {
	if sr.status == 0 {
		sr.status = http.StatusOK
	}
	return sr.ResponseWriter.Write(b)
}

// newRequestID returns a short random hex identifier for correlating logs.
func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

// MaxRequestIDLength is the longest X-Request-Id LogRequest keeps.
const MaxRequestIDLength = 64

// MaxLoggedPathBytes is the longest path an access line carries; a longer
// one is cut there.
const MaxLoggedPathBytes = 2048

// validRequestID reports whether an inbound X-Request-Id may be kept: 1 to
// MaxRequestIDLength characters of [A-Za-z0-9._-].
func validRequestID(id string) bool {
	// A platform key fits the alphabet; one sent as a request id is not
	// kept, so no line or answer repeats it.
	if id == "" || len(id) > MaxRequestIDLength || platformKey.MatchString(id) {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// platformKey matches the secret of a platform API key (bbk_, package
// admin/client) or of a model gateway key (bgw_, package ai/gateway), or a
// part of one: a prefix of the two and at least eight characters of base64url.
var platformKey = regexp.MustCompile(`(bbk|bgw)_[A-Za-z0-9_-]{8,}`)

// RedactKeys returns s with every platform key in it cut to its prefix
// ("bbk_...", "bgw_..."), for a caller's own words on their way to a log:
// a secret pasted where a name or an id belongs.
func RedactKeys(s string) string {
	if !strings.Contains(s, "bbk_") && !strings.Contains(s, "bgw_") {
		return s
	}
	return platformKey.ReplaceAllString(s, "${1}_...")
}

// redactingWriter cuts the platform keys out of each event (RedactKeys)
// on its way to the writers below it. It is the net under every log line:
// a handler that logs a caller's own words (a name, an id, a header) need
// not know that a key may have been put there.
type redactingWriter struct{ w zerolog.LevelWriter }

func (r redactingWriter) Write(p []byte) (int, error) {
	if _, err := r.w.Write(redactKeyBytes(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (r redactingWriter) WriteLevel(level zerolog.Level, p []byte) (int, error) {
	if _, err := r.w.WriteLevel(level, redactKeyBytes(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// redactKeyBytes is RedactKeys for an encoded event.
func redactKeyBytes(p []byte) []byte {
	if !bytes.Contains(p, []byte("bbk_")) && !bytes.Contains(p, []byte("bgw_")) {
		return p
	}
	return platformKey.ReplaceAll(p, []byte("${1}_..."))
}

// LoggablePath returns path as a log line may carry it: its query dropped,
// a platform key in it cut to its prefix (RedactKeys),
// every byte that JSON would escape or that is not printable ASCII
// percent-encoded (so the line's JSON is as long as the path), and cut to
// MaxLoggedPathBytes without splitting an escape. A path from
// URL.EscapedPath changes only where it holds '&', written %26.
func LoggablePath(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	// A key whose prefix is percent-encoded (%62bk_...) is a key to the
	// handler that unescapes the path, so it is one here too.
	if un, err := url.PathUnescape(path); err == nil && un != path {
		if red := RedactKeys(un); red != un {
			path = red
		}
	}
	path = RedactKeys(path)
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(path) && b.Len() < MaxLoggedPathBytes; i++ {
		c := path[i]
		switch {
		case c <= ' ' || c >= 0x7f, c == '"', c == '\\', c == '&', c == '<', c == '>':
			if b.Len()+3 > MaxLoggedPathBytes {
				return b.String()
			}
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&15])
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// TrackPath returns r with a place for LogPath to name its path, and a
// function that answers, once the handler has run, the path a log line
// may carry: the one named with LogPath, else r's own, through
// LoggablePath. It is for a server that writes a request line of its own
// beside LogRequest's (natsapi); a LogRequest inside the handler shares
// the place.
func TrackPath(r *http.Request) (*http.Request, func() string) {
	state, ok := r.Context().Value(requestLogKey{}).(*requestLogState)
	if !ok {
		state = &requestLogState{}
		r = r.WithContext(context.WithValue(r.Context(), requestLogKey{}, state))
	}
	return r, func() string { return state.loggedPath(r) }
}

// requestLogState is what a handler tells LogRequest about its request.
type requestLogState struct {
	path atomic.Pointer[string]

	mu sync.Mutex
	// refusedBy is the logger that decides whether the lines of a refusal are
	// written, for the client address; unwritten is its answer, once refused.
	refusedBy          *Logger
	address            string
	refused, unwritten bool
	// counted is set by LogCounted.
	counted bool
}

type requestLogKey struct{}

// loggedPath is the path a log line of r carries.
func (s *requestLogState) loggedPath(r *http.Request) string {
	if p := s.path.Load(); p != nil {
		return LoggablePath(*p)
	}
	return LoggablePath(r.URL.EscapedPath())
}

// OmitQuery is kept for callers written before the access line named the
// path alone. It does nothing: LogRequest never writes a query.
//
// Deprecated: the access line never carries the query.
func OmitQuery(r *http.Request) {}

// LogPath has the access line LogRequest writes for r name path instead of
// the request's own path. A handler whose path can carry what must not be
// logged (a token) calls it with its route's template, such as
// "/api/v1/invitations/{invitation}". A query in path is dropped. Outside
// LogRequest it does nothing.
func LogPath(r *http.Request, path string) {
	if state, ok := r.Context().Value(requestLogKey{}).(*requestLogState); ok {
		if i := strings.IndexByte(path, '?'); i >= 0 {
			path = path[:i]
		}
		state.path.Store(&path)
	}
}

// LogRequest is HTTP middleware that emits a structured access log for each
// request with typed fields (method, uri, status, clientIP, latencyMs,
// requestID) instead of an interpolated string. The uri is the request's
// path alone, never its query, or what the handler named with LogPath,
// through LoggablePath. An inbound X-Request-Id is kept only when
// validRequestID accepts it; otherwise a new id replaces it on the request.
// The id is echoed back on the response so it can be correlated across
// services and in the admin Logs UI.
//
// The refused requests of one client address (a 4xx, or a 5xx whose handler
// calls RefusedE) have their lines at info up to a hundred a minute. The ones
// after are written at debug and counted: one warning a minute for each
// address and status says how many (WriteRefused).
func (l *Logger) LogRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := r.Header.Get("X-Request-Id")
		if !validRequestID(requestID) {
			requestID = newRequestID()
			r.Header.Set("X-Request-Id", requestID)
		}
		w.Header().Set("X-Request-Id", requestID)

		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		r, path := TrackPath(r)
		state := r.Context().Value(requestLogKey{}).(*requestLogState)
		counts := state.begin(l, r)
		start := time.Now()
		next.ServeHTTP(sr, r)
		latency := time.Since(start)

		state.accessLine(l, sr.status, counts).
			Str("method", r.Method).
			Str("uri", path()).
			Int("status", sr.status).
			Str("clientIP", clientip.FromRequest(r).String()).
			Dur("latency", latency).
			Str("requestID", requestID).
			Msg("http request")
	})
}

// ZeroLogger returns the underlying zerolog.Logger for packages that need it
func (l *Logger) ZeroLogger() zerolog.Logger {
	return *l.logger.Load()
}

// SetLevel changes the minimum log level at runtime.
func (l *Logger) SetLevel(level zerolog.Level) {
	updated := l.logger.Load().Level(level)
	l.logger.Store(&updated)
}

// AttachHook adds a hook to this Logger in place and returns the same Logger.
// This mutates the existing Logger so that any code holding a reference
// (e.g., middleware closures) sees the updated logger with the hook.
func (l *Logger) AttachHook(hook zerolog.Hook) *Logger {
	updated := l.logger.Load().Hook(hook)
	l.logger.Store(&updated)
	return l
}

// AttachPublisher configures this Logger's capture writer to publish every
// log event (with its structured fields) to NATS under the given service name,
// rate-limited to maxPerSec entries per second. It returns the same Logger.
// This is the structured replacement for AttachHook on the NATS log path: the
// capture writer is part of the MultiLevelWriter created in NewLogger, so it
// survives SetLevel and needs no re-attach when the level changes.
//
// Entries go on sys.log.{service}.{publicKey}, the subject the collector
// binds to the sender, where publicKey is what pub's PublicKey() string
// method answers (as *messenger.Client has). A pub without the method, or
// whose key is empty, publishes nothing: the collector refuses a subject
// without the key, and the lines stay on the console.
func (l *Logger) AttachPublisher(pub NATSPublisher, service string, maxPerSec int64) *Logger {
	if l.capture != nil {
		l.capture.attach(pub, service, maxPerSec)
	}
	return l
}

// NewLoggerWithHook creates a logger with a hook pre-attached.
func NewLoggerWithHook(application string, component string, hook zerolog.Hook) *Logger {
	base := NewLogger(application, component)
	return base.AttachHook(hook)
}
