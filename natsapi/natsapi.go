// Package natsapi carries a service's HTTP API over NATS request/reply.
//
// A caller that knows only the NATS controller and its own credentials can
// make the same calls it would make over HTTPS: the same verbs, paths,
// headers, payloads, and status codes. On the service side the request is
// turned into an *http.Request and dispatched through the service's normal
// router, so the ID middleware and every Bearer/RequireAdmin wrapper run
// unchanged and permissions cannot drift from the REST API.
//
// # Wire format
//
// Each request is one NATS message on
//
//	api.{service}.{METHOD}.{resource}
//
// where resource is the first path segment after /api/v1/ (see
// ResourceToken). The headers carry the HTTP headers plus X-Path, the full
// request path and query, which is authoritative; the resource token exists
// only so a user JWT can restrict a caller to, say, api.admin_service.GET.>.
// The service rejects a request whose token does not match its path.
//
// Bodies and responses stream in chunks so they are not bounded by the
// NATS max payload. A response is a sequence of messages on the reply
// inbox: the first carries X-Status and the response headers, every
// message carries X-Seq, and the last carries X-End. A request body larger
// than one chunk is pulled by the service: the caller publishes the first
// message with X-Body-Stream naming a subject it serves, and the service
// requests successive chunks from it until one arrives with X-End.
//
// Replies and body pulls are bound to the caller. The caller draws a fresh
// inbox for the reply, another for the body, and a token, each from
// crypto/rand (NewInbox, NewToken), and sends the token in X-Reply-Token.
// The service refuses a reply subject or a body stream that is not an
// inbox (ValidInbox), and a request without a token (400), before the
// handler runs, and sends the token back on every reply message and every
// body pull. The caller drops a message with another token and ends the
// call with ErrReplyToken on one without a token; a message whose X-Seq is
// not the next one ends the body with an error.
//
// A caller that stops reading before X-End (its context ends, a wait times
// out, the body is closed early, or a GET is sent again) publishes one
// empty message with the request's X-Reply-Token on CancelSubject. The
// service then ends the request's context, and its response writer
// publishes nothing more.
//
// A GET or HEAD whose body fit in the request message is published once
// more, with a new inbox and token, when the caller's connection reopened
// after the request was sent and nothing arrived 250 ms after: an answer
// published while the caller was not connected is lost. The first request
// is canceled.
//
// Service discovery uses the nats micro protocol: every served account
// answers $SRV.PING, $SRV.INFO and $SRV.STATS with the service name and one
// endpoint per verb. natsapi answers them itself, with micro's documents,
// and only to an inbox (ValidInbox), like every other reply.
package natsapi

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
)

const (
	// SubjectPrefix is the first token of every API subject.
	SubjectPrefix = "api"

	// HeaderPath carries the request path and query (authoritative).
	HeaderPath = "X-Path"
	// HeaderStatus carries the HTTP status code on the first reply message.
	HeaderStatus = "X-Status"
	// HeaderSeq numbers the messages of a chunked body from zero.
	HeaderSeq = "X-Seq"
	// HeaderEnd marks the last message of a chunked body.
	HeaderEnd = "X-End"
	// HeaderBodyStream names the subject a service pulls request body
	// chunks from when the body does not fit in the request message.
	HeaderBodyStream = "X-Body-Stream"
	// HeaderReplyToken carries the caller's per-request token. The service
	// sends it back on every reply message and every body pull, and the
	// caller drops a message that carries another one.
	HeaderReplyToken = "X-Reply-Token"
	// HeaderTransport is set on every bridged request so handlers and logs
	// can tell a NATS call from an HTTPS call.
	HeaderTransport = "X-Transport"
	// HeaderAccountID is the account header the ID middleware reads.
	HeaderAccountID = "X-Blackbox-AccountID"

	// TransportNATS is the value of HeaderTransport.
	TransportNATS = "nats"

	// DefaultQueueGroup is the queue group instances of a service share.
	DefaultQueueGroup = "api"
	// DefaultTimeout bounds the wait for each message of a chunked body.
	DefaultTimeout = 30 * time.Second
	// DefaultChunkSize is the body chunk size unless the connection's max
	// payload forces a smaller one.
	DefaultChunkSize = 256 << 10
	// chunkHeadroom is reserved for headers inside the max payload.
	chunkHeadroom = 16 << 10
	// DefaultVersion is the micro service version when none is given.
	DefaultVersion = "1.0.0"
)

// Methods lists the HTTP methods served over NATS; each is a micro endpoint.
var Methods = []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD"}

var (
	// ErrNoService is returned when no instance of the service answered.
	ErrNoService = errors.New("natsapi: no service responded")
	// ErrBadURL is returned for a request URL that is not nats://{service}/path.
	ErrBadURL = errors.New("natsapi: request URL must be nats://{service}/api/...")
	// ErrNotConnected is returned when the transport has no connection.
	ErrNotConnected = errors.New("natsapi: not connected")
	// ErrReplyToken is returned for a reply that does not carry the
	// request's token: an older service, or a message the service did not
	// send.
	ErrReplyToken = errors.New("natsapi: reply without the request's token")
	// ErrSequence is returned for a reply message that is not the next
	// one of the answer: a message was lost.
	ErrSequence = errors.New("natsapi: reply message out of sequence")
	// errInboxPrefix is returned when the connection's inbox prefix does
	// not give inboxes a service accepts.
	errInboxPrefix = errors.New("natsapi: the connection's inbox prefix is not under " + inboxRoot)
)

// inboxRoot is the first token of every subject a service replies to or
// pulls a body from.
const inboxRoot = "_INBOX"

// maxInboxLen bounds a reply or body stream subject.
const maxInboxLen = 255

// tokenAlphabet is base62; tokenLen characters of it carry about 131 bits.
const (
	tokenAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	tokenLen      = 22
)

// NewToken returns 22 base62 characters from crypto/rand.
func NewToken() string {
	out := make([]byte, 0, tokenLen)
	buf := make([]byte, 2*tokenLen)
	for len(out) < tokenLen {
		if _, err := rand.Read(buf); err != nil {
			// crypto/rand does not fail on supported platforms; a token
			// that is not random must never be used.
			panic("natsapi: crypto/rand: " + err.Error())
		}
		for _, b := range buf {
			// 248 is the largest multiple of 62 under 256: no bias.
			if b < 248 && len(out) < tokenLen {
				out = append(out, tokenAlphabet[b%62])
			}
		}
	}
	return string(out)
}

// NewInbox returns a fresh inbox for nc: its inbox prefix, or _INBOX when
// it has none, then a NewToken. An agent's connection keeps its own prefix
// (_INBOX.{publicKey}), which is all its JWT may subscribe to.
func NewInbox(nc *nats.Conn) string {
	prefix := inboxRoot
	if nc != nil && nc.Opts.InboxPrefix != "" {
		prefix = nc.Opts.InboxPrefix
	}
	return prefix + "." + NewToken()
}

// ValidInbox reports whether subject is one a service may reply to or pull
// a body from: _INBOX and at least one more token, at most 255 bytes, no
// token empty or holding a wildcard, whitespace or a control character.
func ValidInbox(subject string) bool {
	if len(subject) > maxInboxLen || !strings.HasPrefix(subject, inboxRoot+".") || !utf8.ValidString(subject) {
		return false
	}
	for _, tok := range strings.Split(subject, ".") {
		if tok == "" {
			return false
		}
		for _, c := range tok {
			if c == '*' || c == '>' || unicode.IsSpace(c) || unicode.IsControl(c) {
				return false
			}
		}
	}
	return true
}

// sameToken compares a message's token with the request's in constant
// time; two empty tokens are the same.
func sameToken(got, want string) bool {
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// headerValue reads a NATS header, whose keys are case-sensitive, by its
// canonical key first and then by any spelling.
func headerValue(h nats.Header, key string) string {
	if v := h.Get(key); v != "" {
		return v
	}
	for k, vs := range h {
		if len(vs) > 0 && strings.EqualFold(k, key) {
			return vs[0]
		}
	}
	return ""
}

var serviceNameRegexp = regexp.MustCompile(`^[A-Za-z0-9\-_]+$`)

// ValidService reports whether name can be a service token and micro name.
func ValidService(name string) bool {
	return serviceNameRegexp.MatchString(name)
}

// ResourceToken returns the subject token for a request path: the first
// segment after the /api/{version}/ prefix, with characters that cannot
// appear in a subject token replaced by "_", or "_" when there is none.
// The query string is ignored.
func ResourceToken(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	path = strings.TrimPrefix(path, "/api/")
	segments := strings.Split(path, "/")
	if len(segments) > 0 && isVersion(segments[0]) {
		segments = segments[1:]
	}
	for _, seg := range segments {
		if seg != "" {
			return sanitizeToken(seg)
		}
	}
	return "_"
}

func isVersion(seg string) bool {
	if len(seg) < 2 || seg[0] != 'v' {
		return false
	}
	for _, c := range seg[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func sanitizeToken(seg string) string {
	var b strings.Builder
	for _, c := range seg {
		switch c {
		case ' ', '.', '*', '>', '\t', '\r', '\n':
			b.WriteByte('_')
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// Subject returns the request subject for a service, method, and path.
func Subject(service, method, path string) (string, error) {
	if !ValidService(service) {
		return "", fmt.Errorf("natsapi: invalid service name %q", service)
	}
	if !strings.HasPrefix(path, "/api/") {
		return "", fmt.Errorf("natsapi: path %q is not under /api/", path)
	}
	method = strings.ToUpper(method)
	if method == "" {
		method = "GET"
	}
	return fmt.Sprintf("%s.%s.%s.%s", SubjectPrefix, service, method, ResourceToken(path)), nil
}

// CancelSubject is the subject a caller cancels a request of the service
// on: api.{service}.CANCEL. It has three tokens, so no endpoint subject
// (api.{service}.{METHOD}.>) receives it.
func CancelSubject(service string) string {
	return SubjectPrefix + "." + service + ".CANCEL"
}

// EndpointSubject is the wildcard subject a service subscribes to for one
// method.
func EndpointSubject(service, method string) string {
	return fmt.Sprintf("%s.%s.%s.>", SubjectPrefix, service, strings.ToUpper(method))
}

// URL builds the request URL the Transport understands.
func URL(service, path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "nats://" + service + path
}

// parseSubject splits api.{service}.{METHOD}.{resource} into its tokens.
func parseSubject(subject string) (service, method, resource string, ok bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) < 4 || tokens[0] != SubjectPrefix {
		return "", "", "", false
	}
	return tokens[1], tokens[2], strings.Join(tokens[3:], "."), true
}

// splitURL turns nats://{service}/path?query into its parts.
func splitURL(u *url.URL) (service, path string, err error) {
	if u == nil || u.Scheme != "nats" || u.Host == "" {
		return "", "", ErrBadURL
	}
	return u.Host, u.RequestURI(), nil
}

// protocolHeaders are the natsapi headers that are not HTTP headers and are
// stripped on both sides of the bridge.
var protocolHeaders = map[string]bool{
	HeaderPath:       true,
	HeaderStatus:     true,
	HeaderSeq:        true,
	HeaderEnd:        true,
	HeaderBodyStream: true,
	HeaderReplyToken: true,
}

// isProtocolHeader takes a canonical HTTP header key.
func isProtocolHeader(key string) bool {
	if protocolHeaders[key] {
		return true
	}
	// NATS and micro reserve their own namespace.
	return strings.HasPrefix(key, "Nats-")
}
