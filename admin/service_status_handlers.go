package admin

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/bboxsys/platform/server"
)

// SetMonitoringHost sets the host the NATS monitoring port listens on, the
// controller's MonitorHost. The proxies dial it, or 127.0.0.1 when it is
// empty or unspecified (0.0.0.0, ::).
func (adminServer *AdminServer) SetMonitoringHost(host string) {
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	adminServer.monitoringHost = host
}

// monitoringDialHost is the host the proxies dial for a monitoring host.
func monitoringDialHost(host string) string {
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	if host == "" {
		return "127.0.0.1"
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.IsUnspecified() {
		return "127.0.0.1"
	}
	return host
}

// monitoringURL is the URL of a path of the NATS monitoring port; ok is
// false when no port is set.
func (adminServer *AdminServer) monitoringURL(path string) (string, bool) {
	adminServer.mu.Lock()
	host, port := adminServer.monitoringHost, adminServer.monitoringPort
	adminServer.mu.Unlock()
	if port <= 0 {
		return "", false
	}
	return "http://" + net.JoinHostPort(monitoringDialHost(host), strconv.Itoa(port)) + path, true
}

// GetServicesStatus proxies the NATS monitoring /connz endpoint.
func (adminServer *AdminServer) GetServicesStatus(w http.ResponseWriter, r *http.Request) {
	url, ok := adminServer.monitoringURL("/connz?subs=1")
	if !ok {
		http.Error(w, `{"error":"monitoring port not configured"}`, http.StatusServiceUnavailable)
		return
	}

	resp, err := http.Get(url)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("services status: error proxying to NATS monitoring")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("services status: error closing response body")
		}
	}()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("services status: error copying response")
	}
}

// GetServerVarz proxies the NATS monitoring /varz endpoint.
func (adminServer *AdminServer) GetServerVarz(w http.ResponseWriter, r *http.Request) {
	url, ok := adminServer.monitoringURL("/varz")
	if !ok {
		http.Error(w, `{"error":"monitoring port not configured"}`, http.StatusServiceUnavailable)
		return
	}

	resp, err := http.Get(url)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("server varz: error proxying to NATS monitoring")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("server varz: error closing response body")
		}
	}()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("server varz: error copying response")
	}
}
