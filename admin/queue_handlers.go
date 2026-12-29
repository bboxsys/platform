package admin

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/gorilla/mux"
)

// queueServiceKind is the service endpoint kind the queue proxy forwards to.
const queueServiceKind = "queue_service"

// GetQueueJobs proxies the queue service's job list (GET /api/v1/queue) so
// the admin SPA reads it same-origin with its own bearer token. Of the
// query it passes on account_id alone, the account a super administrator
// asks for; the queue service decides who may name one.
func (adminServer *AdminServer) GetQueueJobs(w http.ResponseWriter, r *http.Request) {
	path := "/api/v1/queue"
	if account := r.URL.Query().Get("account_id"); account != "" {
		path += "?" + url.Values{"account_id": {account}}.Encode()
	}
	adminServer.proxyQueue(w, r, path)
}

// GetQueueJob proxies one job with its latest status (GET /api/v1/queue/{id}).
func (adminServer *AdminServer) GetQueueJob(w http.ResponseWriter, r *http.Request) {
	adminServer.proxyQueue(w, r, "/api/v1/queue/"+url.PathEscape(mux.Vars(r)["id"]))
}

// proxyQueue forwards a GET to the queue service named by the queue_service
// endpoint, passing the caller's bearer token through. The queue service
// validates that token itself, so this adds no authority: it only spares the
// SPA a cross-origin call to another port.
func (adminServer *AdminServer) proxyQueue(w http.ResponseWriter, r *http.Request, path string) {
	adminServer.proxyEndpoint(w, r, proxyTarget{kind: queueServiceKind, label: "queue service"}, http.MethodGet, path, nil)
}

// proxyTarget names the service endpoint a proxy forwards to.
type proxyTarget struct {
	kind  string
	label string
	// shield401 turns a 401 from the service into a 502: it means the
	// service does not accept this admin's sessions, not that the session
	// ended, and the SPA signs the user out on a 401.
	shield401 bool
}

// proxyEndpoint forwards a request to the service published under the
// target's endpoint kind with the caller's bearer token and account
// headers, and copies the answer back. With no such endpoint it answers
// 503 {"error": "{label} not configured"}.
func (adminServer *AdminServer) proxyEndpoint(w http.ResponseWriter, r *http.Request, t proxyTarget, method, path string, body io.Reader) {
	endpoint, err := adminServer.endpointOf(t.kind)
	base := endpoint.URL
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("kind", t.kind).Msg("proxy: error reading service endpoints")
		http.Error(w, `{"error":"`+t.label+` lookup failed"}`, http.StatusInternalServerError)
		return
	}
	if base == "" {
		http.Error(w, `{"error":"`+t.label+` not configured"}`, http.StatusServiceUnavailable)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), method, strings.TrimRight(base, "/")+path, body)
	if err != nil {
		http.Error(w, `{"error":"`+t.label+` request failed"}`, http.StatusInternalServerError)
		return
	}
	// The services run the same ID + Bearer middleware as every service,
	// so they need the account hint alongside the token.
	for _, h := range []string{"Authorization", "X-Blackbox-AccountID", "X-Blackbox-UserID"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	// A service that is a process apart is sent a token for itself alone.
	if endpoint.Audience != "" {
		bearer, err := adminServer.BindToken(r.Context(), AccountIDFromContext(r.Context()), BearerCredential(r.Header.Get("Authorization")), endpoint.Audience)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("kind", t.kind).Msg("proxy: no token for the service")
			http.Error(w, `{"error":"`+t.label+` request failed"}`, http.StatusInternalServerError)
			return
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := adminServer.queueHTTPClient().Do(req)
	if err != nil {
		// The service's kind and path, never the query string.
		adminServer.Logger.ErrorE().Str("kind", t.kind).Str("path", logger.LoggablePath(path)).Msg("proxy: service unreachable")
		http.Error(w, `{"error":"`+t.label+` unavailable"}`, http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if t.shield401 && status == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		http.Error(w, `{"error":"the `+t.label+` did not accept this session"}`, http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := io.Copy(w, resp.Body); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("proxy: error copying response")
	}
}

// endpointOf returns the endpoint of a kind; its URL is "" when none is
// published in the service endpoint map.
func (adminServer *AdminServer) endpointOf(kind string) (ServiceEndpoint, error) {
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return ServiceEndpoint{}, err
	}
	return endpoints[kind], nil
}

var (
	queueClientOnce sync.Once
	queueClient     *http.Client
)

// queueHTTPClient is the client the proxy uses: it trusts the system roots
// plus the CA the admin server was given, which in a self-signed profile is
// the queue server's own certificate.
func (adminServer *AdminServer) queueHTTPClient() *http.Client {
	queueClientOnce.Do(func() {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if adminServer.ServerOptions != nil && len(adminServer.ServerOptions.CA) > 0 {
			pool.AppendCertsFromPEM(adminServer.ServerOptions.CA)
		}
		queueClient = &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			},
		}
	})
	return queueClient
}
