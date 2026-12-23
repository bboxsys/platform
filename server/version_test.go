package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVersionHandler(t *testing.T) {
	want := Build{Version: "v9.8.7", Commit: "abc1234", Built: "2026-12-23T00:00:00Z"}
	mux := http.NewServeMux()
	mux.Handle("GET "+VersionPath, VersionHandler(want))

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, VersionPath, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200 without a sign-in", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control: got %q, want no-store", got)
	}
	var got Build
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("answer: got %+v, want %+v", got, want)
	}

	// A build that names its version alone says nothing of the rest.
	w = httptest.NewRecorder()
	VersionHandler(Build{Version: "dev"}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, VersionPath, nil))
	if body := w.Body.String(); body != `{"version":"dev"}` {
		t.Errorf("a version alone: got %s", body)
	}
}
