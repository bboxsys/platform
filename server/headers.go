package server

import (
	"bufio"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// MaxHeaderBytes bounds a request's header block on every server NewServer
// makes; a request over it is answered 431. A product's own http.Server
// sets the same. net/http reads up to 4 KiB past it before it refuses over
// HTTP/1.1, and over HTTP/2 a block over it resets the stream.
const MaxHeaderBytes = 65536

// ReadHeaderTimeout is how long every server NewServer makes waits for a
// request's header block, the TLS handshake included, before it closes the
// connection. A product's own http.Server sets the same.
const ReadHeaderTimeout = 10 * time.Second

// ConsolePolicy is the Content-Security-Policy of a console document: its
// own origin for everything, data: images, inline styles (the kit's
// components set style attributes), and connections to its own origin and
// the origins given (EndpointOrigins of the service endpoint map).
func ConsolePolicy(origins []string) string {
	connect := "connect-src 'self'"
	if len(origins) > 0 {
		connect += " " + strings.Join(origins, " ")
	}
	return "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; " +
		connect + "; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'self'"
}

// EndpointOrigins returns the https and wss origins of urls, sorted, each
// once. A URL of another scheme, or one that does not parse, is left out.
func EndpointOrigins(urls []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, raw := range urls {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" {
			continue
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "https" && scheme != "wss" {
			continue
		}
		origin := scheme + "://" + strings.ToLower(u.Host)
		if !seen[origin] {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	sort.Strings(out)
	return out
}

// ConsoleHeaders sets a console's security headers on next's answers: the
// policy of ConsolePolicy(origins()) and X-Frame-Options DENY on a text/html
// answer; X-Content-Type-Options nosniff and Referrer-Policy no-referrer on
// every answer; Strict-Transport-Security on every answer to a request that
// came over TLS; and Cache-Control no-store on every answer whose handler set
// none (the SPA sets its own no-cache and immutable). origins is called for
// each HTML answer, so a changed endpoint map applies at the next load.
func ConsoleHeaders(next http.Handler, origins func() []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(&consoleWriter{ResponseWriter: w, origins: origins}, r)
	})
}

// consoleWriter adds the headers that depend on the answer just before the
// header block is written.
type consoleWriter struct {
	http.ResponseWriter
	origins func() []string
	wrote   bool
}

func (cw *consoleWriter) before(body []byte) {
	if cw.wrote {
		return
	}
	cw.wrote = true
	h := cw.Header()
	ctype := h.Get("Content-Type")
	if ctype == "" && body != nil {
		ctype = http.DetectContentType(body)
		h.Set("Content-Type", ctype)
	}
	if strings.HasPrefix(strings.ToLower(ctype), "text/html") {
		var origins []string
		if cw.origins != nil {
			origins = cw.origins()
		}
		h.Set("Content-Security-Policy", ConsolePolicy(origins))
		h.Set("X-Frame-Options", "DENY")
	}
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "no-store")
	}
}

func (cw *consoleWriter) WriteHeader(code int) {
	cw.before(nil)
	cw.ResponseWriter.WriteHeader(code)
}

func (cw *consoleWriter) Write(b []byte) (int, error) {
	cw.before(b)
	return cw.ResponseWriter.Write(b)
}

func (cw *consoleWriter) Flush() {
	cw.before(nil)
	if f, ok := cw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (cw *consoleWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := cw.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (cw *consoleWriter) Unwrap() http.ResponseWriter { return cw.ResponseWriter }

// apiPath reports whether a request path is an API's: under /api/ or /v1/,
// or /mcp.
func apiPath(p string) bool {
	return strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/v1/") || p == "/mcp" || strings.HasPrefix(p, "/mcp/")
}

// APIHeaders sets X-Content-Type-Options nosniff and Cache-Control no-store
// on every answer to an API path (apiPath). They are set before next runs,
// so a handler that sets its own Cache-Control replaces it.
func APIHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if apiPath(r.URL.Path) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}
