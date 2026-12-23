package admin

import (
	"net/http"

	"github.com/bboxsys/platform/server"
)

// SetBuild tells the admin server the release of the process it runs in,
// which GET /api/v1/version then answers: the admin console is part of the
// product's binary, and shows the product's version. A host calls it once,
// before the server starts. Without it the route answers 404 and the
// console shows no version.
func (adminServer *AdminServer) SetBuild(b server.Build) {
	adminServer.build.Store(&b)
}

// GetVersion serves GET /api/v1/version: the release the process runs, for
// the console's version label and its check for a newer console. Public,
// like the endpoint map: nothing in a Build is a secret.
func (adminServer *AdminServer) GetVersion(w http.ResponseWriter, r *http.Request) {
	b := adminServer.build.Load()
	if b == nil || b.Version == "" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
		return
	}
	server.VersionHandler(*b).ServeHTTP(w, r)
}
