package admin

import "net/http"

// logPath has the access line of r name path, a route's template, instead
// of the request's path, which may hold a token.
//
// It stands in for logger.LogPath until that is merged: it rewrites the
// request's URL, which the logger's LogRequest shares with the handler, to
// the template without a query. At the merge its body becomes
// logger.LogPath(r, path).
func logPath(r *http.Request, path string) {
	if r.URL == nil {
		return
	}
	r.URL.Path, r.URL.RawPath, r.URL.RawQuery, r.URL.ForceQuery = path, "", "", false
}
