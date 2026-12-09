package server

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestEndpointOrigins(t *testing.T) {
	got := EndpointOrigins([]string{
		"https://b.example.com:9443/api/v1",
		"wss://a.example.com/ws",
		"https://b.example.com:9443/other",
		"tls://nats.example.com:4222",
		"http://plain.example.com",
		"nats://gateway_server/api/v1",
		"::not a url",
		"HTTPS://Upper.Example.com",
	})
	want := []string{"https://b.example.com:9443", "https://upper.example.com", "wss://a.example.com"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("EndpointOrigins = %v, want %v", got, want)
	}
}

func TestConsolePolicy(t *testing.T) {
	want := "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self' https://a.example.com wss://b.example.com; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'self'"
	if got := ConsolePolicy([]string{"https://a.example.com", "wss://b.example.com"}); got != want {
		t.Fatalf("ConsolePolicy =\n%s\nwant\n%s", got, want)
	}
	if got := ConsolePolicy(nil); !strings.Contains(got, "connect-src 'self';") {
		t.Fatal(got)
	}
}

// TestConsoleHeaders: a console's document carries the policy and the frame
// refusal; every answer nosniff, no referrer and, over TLS, HSTS; every
// answer but the SPA's (which sets its own) no-store.
func TestConsoleHeaders(t *testing.T) {
	spa := SPAHandler(fstest.MapFS{
		"index.html":      {Data: []byte("<!doctype html><html><head></head><body></body></html>")},
		"assets/app-1.js": {Data: []byte("console.log(1)")},
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/serviceendpoints/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{}"))
	})
	mux.HandleFunc("/sniffed", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<!doctype html><p>no type set</p>"))
	})
	mux.Handle("/", spa)
	h := ConsoleHeaders(mux, func() []string { return []string{"https://api.example.com"} })
	get := func(path string, overTLS bool) http.Header {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if overTLS {
			r.TLS = &tls.ConnectionState{}
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		return rr.Result().Header
	}
	for _, path := range []string{"/", "/some/route", "/sniffed"} {
		hd := get(path, false)
		if csp := hd.Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'self' https://api.example.com;") {
			t.Fatalf("%s: policy %q", path, csp)
		}
		if hd.Get("X-Frame-Options") != "DENY" || hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("%s: headers %v", path, hd)
		}
		if hd.Get("Strict-Transport-Security") != "" {
			t.Fatalf("%s: HSTS without TLS", path)
		}
	}
	if hd := get("/", false); hd.Get("Cache-Control") != "no-cache" {
		t.Fatalf("the SPA keeps no-cache: %q", hd.Get("Cache-Control"))
	}
	if hd := get("/assets/app-1.js", false); !strings.Contains(hd.Get("Cache-Control"), "immutable") || hd.Get("Content-Security-Policy") != "" {
		t.Fatalf("an asset: %v", hd)
	}
	hd := get("/serviceendpoints/", true)
	if hd.Get("Cache-Control") != "no-store" || hd.Get("Content-Security-Policy") != "" || hd.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("serviceendpoints: %v", hd)
	}
	if hd.Get("Strict-Transport-Security") != "max-age=31536000" {
		t.Fatalf("HSTS over TLS: %q", hd.Get("Strict-Transport-Security"))
	}
}

// TestServerAPIHeadersAndHeaderLimit: a NewServer answers its API paths with
// nosniff and no-store (a handler may set its own Cache-Control), leaves
// other paths alone, and answers a header block over MaxHeaderBytes 431.
func TestServerAPIHeadersAndHeaderLimit(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certPEM, keyPEM := namedPair(t, "headers")
	writePairFiles(t, certFile, keyFile, certPEM, keyPEM)
	s, err := NewServer(fileOptions(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	if s.Srv.MaxHeaderBytes != MaxHeaderBytes {
		t.Fatalf("MaxHeaderBytes = %d", s.Srv.MaxHeaderBytes)
	}
	ok := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) }
	s.Router.HandleFunc("/api/v1/thing", ok)
	s.Router.HandleFunc("/v1/models", ok)
	s.Router.HandleFunc("/mcp", ok)
	s.Router.HandleFunc("/api/v1/cached", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, max-age=60")
		w.Write([]byte(`{}`))
	})
	s.Router.HandleFunc("/page", ok)

	ts := httptest.NewUnstartedServer(s.Srv.Handler)
	ts.Config.MaxHeaderBytes = s.Srv.MaxHeaderBytes
	ts.Start()
	t.Cleanup(ts.Close)
	get := func(path string, header http.Header) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range header {
			req.Header[k] = v
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	for _, path := range []string{"/api/v1/thing", "/v1/models", "/mcp", "/api/v1/missing"} {
		resp := get(path, nil)
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %v", path, resp.Header)
		}
	}
	if resp := get("/api/v1/cached", nil); resp.Header.Get("Cache-Control") != "private, max-age=60" {
		t.Fatalf("a handler's own Cache-Control: %q", resp.Header.Get("Cache-Control"))
	}
	if resp := get("/page", nil); resp.Header.Get("Cache-Control") != "" {
		t.Fatalf("not an API path: %v", resp.Header)
	}
	big := http.Header{"X-Big": []string{strings.Repeat("a", MaxHeaderBytes+8192)}}
	if resp := get("/api/v1/thing", big); resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("a header over the limit: %d", resp.StatusCode)
	}
}

// TestReadHeaderTimeout: a NewServer closes a connection whose header block
// does not complete within ReadHeaderTimeout, 10 s.
func TestReadHeaderTimeout(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certPEM, keyPEM := namedPair(t, "headers")
	writePairFiles(t, certFile, keyFile, certPEM, keyPEM)
	s, err := NewServer(fileOptions(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	if s.Srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %s", s.Srv.ReadHeaderTimeout)
	}
	s.Router.HandleFunc("/api/v1/thing", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Srv.ServeTLS(l, "", "")
	t.Cleanup(func() { s.Srv.Close() })

	conn, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	if _, err := conn.Write([]byte("GET /api/v1/thing HTTP/1.1\r\nHost: headers\r\nX-Slow: ")); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	n, err := conn.Read(make([]byte, 1024))
	waited := time.Since(start)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("the connection was still open after %s", waited)
	}
	if err == nil {
		t.Fatalf("answered %d bytes to an unfinished header block", n)
	}
	if waited < 9*time.Second || waited > 12*time.Second {
		t.Fatalf("closed after %s", waited)
	}
}
