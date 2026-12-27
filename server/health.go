package server

import "net/http"

// HealthPath is where a product answers whether it is up: GET, without a
// sign-in, beside VersionPath.
const HealthPath = "/api/v1/health"

// HealthHandler answers 200 {"status":"ok"} while ready answers true and
// 503 {"status":"unavailable"} otherwise, without a sign-in and never
// cached. A nil ready is always true: the process answers.
//
//	mux.Handle("GET "+server.HealthPath, server.HealthHandler(ready))
//
// Anyone may ask, so the answer is one word: which part is not ready is
// for the log and for the fleet's own view (package fleet), not for a
// stranger. ready is called for every request and must be cheap: read a
// flag, do not call another service from it.
func HealthHandler(ready func() bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if ready != nil && !ready() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
}
