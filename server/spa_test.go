package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
)

// TestSPAHandlerLeavesTheAPIAlone: /api and everything under it answers 404
// with a JSON error for every method, never the application's document; a
// route of the application, one that only begins with the letters api
// included, still gets index.html.
func TestSPAHandlerLeavesTheAPIAlone(t *testing.T) {
	h := SPAHandler(fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}})
	send := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	for _, path := range []string{"/api", "/api/", "//api/v1/x", "/api/v1/nosuchthing", "/api/v1/nosuchthing.js"} {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
			rec := send(method, path)
			assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s", method, path)
			assert.Equal(t, "application/json", rec.Header().Get("Content-Type"), "%s %s", method, path)
			assert.JSONEq(t, `{"error":"not found"}`, rec.Body.String(), "%s %s", method, path)
		}
	}
	for _, path := range []string{"/", "/accounts/x", "/apikeys", "/settings/api"} {
		rec := send("GET", path)
		assert.Equal(t, http.StatusOK, rec.Code, path)
		assert.Contains(t, rec.Body.String(), "<!doctype", path)
	}
	assert.Equal(t, http.StatusMethodNotAllowed, send("POST", "/accounts/x").Code)
}
