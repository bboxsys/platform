package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
)

// TestAdminUIDoesNotShadowAPIRoutes verifies that wiring the admin SPA does not
// shadow API routes: a GET to an API endpoint must reach its handler (returning
// JSON), not the SPA's index.html, while unknown paths and assets still fall to
// the SPA. Regression for the catch-all PathPrefix("/") that returned
// index.html for GET /api/v1/login.
func TestAdminUIDoesNotShadowAPIRoutes(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")

	uiFS := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>Admin</title>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	adminServer.ServeUI(uiFS)
	adminServer.AddHandlers()

	// GET /api/v1/login must reach the login handler (401 without credentials),
	// NOT be swallowed by the SPA.
	rec := httptest.NewRecorder()
	adminServer.Router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/login", nil))
	assert.NotContains(t, rec.Body.String(), "<!doctype", "the login API must not be shadowed by the SPA")

	// An unknown client-side route falls back to index.html for SPA routing.
	rec = httptest.NewRecorder()
	adminServer.Router.ServeHTTP(rec, httptest.NewRequest("GET", "/accounts", nil))
	assert.Contains(t, rec.Body.String(), "<!doctype")

	// A real static asset is served from the embedded FS.
	rec = httptest.NewRecorder()
	adminServer.Router.ServeHTTP(rec, httptest.NewRequest("GET", "/assets/app.js", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "console.log")
}

// TestTheAdminConsoleCarriesItsHeaders: the console's document has
// the policy, with every https and wss origin of the endpoint map in
// connect-src, and the frame refusal; its bootstrap routes and the API
// answers are nosniff and no-store.
func TestTheAdminConsoleCarriesItsHeaders(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	adminServer.ServeUI(fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>Admin</title>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	})
	adminServer.AddHandlers()
	assert.NoError(t, adminServer.PutServiceEndpointsMap(map[string]ServiceEndpoint{
		"admin_service":      {Kind: "admin_service", URL: "https://admin.example.com:9900"},
		"knowledge_service":  {Kind: "knowledge_service", URL: "https://knowledge.example.com"},
		"controller_service": {Kind: "controller_service", URL: "tls://nats.example.com:4222"},
		"websocket_service":  {Kind: "websocket_service", URL: "wss://ws.example.com/socket"},
	}))
	get := func(path string) http.Header {
		rec := httptest.NewRecorder()
		adminServer.Srv.Handler.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec.Result().Header
	}
	for _, path := range []string{"/", "/accounts"} {
		h := get(path)
		assert.Equal(t, "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self' https://admin.example.com:9900 https://knowledge.example.com wss://ws.example.com; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'self'", h.Get("Content-Security-Policy"), path)
		assert.Equal(t, "DENY", h.Get("X-Frame-Options"), path)
		assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"), path)
		assert.Equal(t, "no-referrer", h.Get("Referrer-Policy"), path)
		assert.Equal(t, "no-cache", h.Get("Cache-Control"), path)
	}
	for _, path := range []string{"/serviceendpoints/", "/branding/", "/api/v1/noop", "/api/v1/roles"} {
		h := get(path)
		assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"), path)
		assert.Equal(t, "no-store", h.Get("Cache-Control"), path)
		assert.Empty(t, h.Get("Content-Security-Policy"), path)
	}
}

// TestAnUnknownAPIPathIsNotTheConsole: /api and everything under it that no
// route takes answers 404 with a JSON error for every method; a console
// route, one that only begins with the letters api included, still gets
// index.html.
func TestAnUnknownAPIPathIsNotTheConsole(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	adminServer.ServeUI(fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>Admin</title>")}})
	adminServer.AddHandlers()
	send := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		adminServer.Srv.Handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	for _, path := range []string{"/api", "/api/", "/api/v1/nosuchthing", "/api/v1/nosuchthing.js", "/api/v2/users?x=1"} {
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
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
}
