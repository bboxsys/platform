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

// The Services proxy asks for each connection's account (auth=1) and
// passes on its account and name tag, never its JWT, issuer, authorized
// user or tags; counts keep every digit. A monitoring error is a 502
// that passes nothing of the answer on.
func TestServicesStatusCarriesAccountsWithoutCredentials(t *testing.T) {
	var query string
	status := http.StatusOK
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.WriteHeader(status)
		w.Write([]byte(`{"num_connections":1,"connections":[{"cid":7,"name":"brian_log_collector","account":"AACCOUNTKEY",` +
			`"name_tag":"log collector","jwt":"eyJ.SECRET.JWT","issuer_key":"AISSUER","authorized_user":"UUSERKEY",` +
			`"tags":["t"],"in_msgs":9007199254740993,"out_msgs":5}]}`))
	}))
	t.Cleanup(monitor.Close)
	_, portText, err := net.SplitHostPort(monitor.Listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	as.SetMonitoringPort(port)

	rr := httptest.NewRecorder()
	as.GetServicesStatus(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "subs=1&auth=1", query)
	body := rr.Body.String()
	for _, gone := range []string{"SECRET", "AISSUER", "UUSERKEY", `"tags"`, `"jwt"`} {
		assert.NotContains(t, body, gone)
	}
	assert.Contains(t, body, `"account":"AACCOUNTKEY"`)
	assert.Contains(t, body, `"name_tag":"log collector"`)
	assert.Contains(t, body, `"in_msgs":9007199254740993`)

	status = http.StatusInternalServerError
	rr = httptest.NewRecorder()
	as.GetServicesStatus(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Equal(t, http.StatusBadGateway, rr.Code)
	assert.NotContains(t, rr.Body.String(), "SECRET")
}
