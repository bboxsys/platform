package admin

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMonitoringDialHost(t *testing.T) {
	for host, want := range map[string]string{
		"":                 "127.0.0.1",
		"0.0.0.0":          "127.0.0.1",
		"::":               "127.0.0.1",
		"[::]":             "127.0.0.1",
		"127.0.0.1":        "127.0.0.1",
		"10.0.0.5":         "10.0.0.5",
		"::1":              "::1",
		"nats.example.com": "nats.example.com",
	} {
		assert.Equal(t, want, monitoringDialHost(host), host)
	}
}

// TestMonitoringProxies: the two proxies reach a monitoring port on
// loopback when no host is set, and the host set otherwise.
func TestMonitoringProxies(t *testing.T) {
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"path":"` + r.URL.Path + `"}`))
	}))
	t.Cleanup(monitor.Close)
	_, portText, err := net.SplitHostPort(monitor.Listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)

	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	call := func(h http.HandlerFunc) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		return rr
	}
	assert.Equal(t, http.StatusServiceUnavailable, call(as.GetServerVarz).Code, "no port")

	as.SetMonitoringPort(port)
	for _, host := range []string{"", "0.0.0.0", "::", "127.0.0.1"} {
		as.SetMonitoringHost(host)
		rr := call(as.GetServerVarz)
		assert.Equal(t, http.StatusOK, rr.Code, host)
		assert.JSONEq(t, `{"path":"/varz"}`, rr.Body.String(), host)
		rr = call(as.GetServicesStatus)
		assert.Equal(t, http.StatusOK, rr.Code, host)
		assert.JSONEq(t, `{"path":"/connz"}`, rr.Body.String(), host)
	}
	url, ok := as.monitoringURL("/varz")
	require.True(t, ok)
	assert.Equal(t, "http://127.0.0.1:"+portText+"/varz", url)
	as.SetMonitoringHost("192.0.2.10")
	url, _ = as.monitoringURL("/varz")
	assert.Equal(t, "http://192.0.2.10:"+portText+"/varz", url, "a host set is dialled")
}
