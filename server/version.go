package server

import (
	"encoding/json"
	"net/http"
)

// VersionPath is where a product answers the release it runs: on the server
// that serves its console, on the console's own origin. The UI kit reads it
// (VersionLabel, lib/buildVersion).
const VersionPath = "/api/v1/version"

// Build names the release a process runs. A product fills it from the
// values its build stamps into the binary.
type Build struct {
	// Version is the release tag, vX.Y.Z; a build outside a release says
	// so in its own words.
	Version string `json:"version"`
	// Commit is the commit the binary was built from.
	Commit string `json:"commit,omitempty"`
	// Built is when it was built.
	Built string `json:"built,omitempty"`
}

// VersionHandler answers b as JSON, without a sign-in and never cached. A
// product mounts it for GET VersionPath beside SPAHandler:
//
//	mux.Handle("GET "+server.VersionPath, server.VersionHandler(server.Build{Version: Version}))
//
// A console is part of the binary it is served from, so the answer a page
// reads when it loads is the version of the console in that tab; a later
// answer that names another release tells a tab left open across an
// upgrade that a newer console is there. Nothing in a Build is a secret:
// say nothing in it that is.
func VersionHandler(b Build) http.Handler {
	body, _ := json.Marshal(b)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	})
}
