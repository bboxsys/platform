package server

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHealthHandler(t *testing.T) {
	ready := false
	h := HealthHandler(func() bool { return ready })
	ask := func() (int, string, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", HealthPath, nil))
		return w.Code, w.Body.String(), w.Header().Get("Cache-Control")
	}
	code, body, cache := ask()
	assert.Equal(t, 503, code)
	assert.JSONEq(t, `{"status":"unavailable"}`, body)
	assert.Equal(t, "no-store", cache)
	ready = true
	code, body, _ = ask()
	assert.Equal(t, 200, code)
	assert.JSONEq(t, `{"status":"ok"}`, body)
}
