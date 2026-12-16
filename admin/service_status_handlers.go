package admin

import (
	"bytes"
	"encoding/json"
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

// connzAuthDrop are the fields /connz adds with auth=1 that never leave
// the admin: a client's JWT, its issuer, the user it authorized as and
// its tags. account (the account's public key) and name_tag (the name in
// its JWT) stay, for the Services view's Account and Client columns.
var connzAuthDrop = []string{"jwt", "issuer_key", "authorized_user", "tags"}

// scrubConnz removes connzAuthDrop from every connection of a /connz
// answer. Numbers keep their digits (json.Number): byte and message
// counts pass 2^53.
func scrubConnz(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		return nil, err
	}
	if conns, ok := body["connections"].([]any); ok {
		for _, c := range conns {
			if m, ok := c.(map[string]any); ok {
				for _, k := range connzAuthDrop {
					delete(m, k)
				}
			}
		}
	}
	return json.Marshal(body)
}

// maxConnzBytes bounds the /connz answer the admin reads.
const maxConnzBytes = 32 << 20

// GetServicesStatus proxies the NATS monitoring /connz endpoint, with each
// connection's account and without its credentials (scrubConnz).
func (adminServer *AdminServer) GetServicesStatus(w http.ResponseWriter, r *http.Request) {
	url, ok := adminServer.monitoringURL("/connz?subs=1&auth=1")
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

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxConnzBytes))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("services status: error reading NATS monitoring")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	if resp.StatusCode != http.StatusOK {
		// Not a connz answer: nothing of it is passed on.
		http.Error(w, `{"error":"NATS monitoring answered `+strconv.Itoa(resp.StatusCode)+`"}`, http.StatusBadGateway)
		return
	}
	out, err := scrubConnz(raw)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("services status: NATS monitoring answer is not JSON")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(out); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("services status: error writing response")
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
