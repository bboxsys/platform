package admin

import (
	"net/http"
	"testing"

	"github.com/bboxsys/platform/server"
	"github.com/stretchr/testify/assert"
)

// TestTheAdminAnswersItsHostsVersion: the route answers the build the host
// gave, to anyone, and 404 until the host gave one.
func TestTheAdminAnswersItsHostsVersion(t *testing.T) {
	f := newKeyFixture(t)

	rr := f.do("", "", http.MethodGet, server.VersionPath, "")
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.JSONEq(t, `{"error":"not found"}`, rr.Body.String())

	f.as.SetBuild(server.Build{Version: "v9.8.7", Commit: "abc1234"})
	rr = f.do("", "", http.MethodGet, server.VersionPath, "")
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.JSONEq(t, `{"version":"v9.8.7","commit":"abc1234"}`, rr.Body.String())
	assert.Equal(t, "no-store", rr.Header().Get("Cache-Control"))

	rr = f.do("", "", http.MethodPost, server.VersionPath, "")
	assert.NotEqual(t, http.StatusOK, rr.Code)
}
