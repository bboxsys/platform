package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// A console on another origin than the admin server reads the wait of a 429
// or a locked 403 from Retry-After only when the answer names it in
// Access-Control-Expose-Headers; Retry-After is not a CORS-safelisted
// response header.
func TestSignInRefusalExposesRetryAfterCrossOrigin(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := namedPair(t, "pair-a")
	writePairFiles(t, certFile, keyFile, certA, keyA)
	s, err := NewServer(fileOptions(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	s.Router.HandleFunc("/api/v1/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, `{"error":"too many sign-in attempts"}`, http.StatusTooManyRequests)
	})
	req := httptest.NewRequest(http.MethodGet, "https://console.example.com:9900/api/v1/login", nil)
	req.Header.Set("Origin", "https://console.example.com:9880")
	req.SetBasicAuth("someone@example.com", "made-up")
	rec := httptest.NewRecorder()
	s.Srv.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatalf("no Access-Control-Allow-Origin")
	}
	if !strings.Contains(strings.ToLower(rec.Header().Get("Access-Control-Expose-Headers")), "retry-after") {
		t.Errorf("Access-Control-Expose-Headers = %q, want Retry-After", rec.Header().Get("Access-Control-Expose-Headers"))
	}
}
