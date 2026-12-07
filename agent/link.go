package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
)

// Transport selection (docs/AGENT_PAIRING_AND_SECRETS.md).
const (
	// DefaultAttempts is how many times a transport is tried before the
	// next one is.
	DefaultAttempts = 3
	// DefaultRetryFirst is how often an agent on a later transport tries
	// the first one again.
	DefaultRetryFirst = 5 * time.Minute
	// adminService is the natsapi service of the admin API.
	adminService = "admin_service"
	// DefaultPingInterval and natsMaxPingsOut notice a dead NATS
	// connection within a minute: a ping every 20 s, and the connection
	// is dropped when a third goes out with two unanswered. It is then
	// tried again as many times as a transport is at start (attempts)
	// before it closes and the agent moves to the next transport.
	DefaultPingInterval = 20 * time.Second
	natsMaxPingsOut     = 2
)

var (
	errNoTransport = errors.New("the configuration names no transport")
	errAllFailed   = errors.New("no transport connected")
)

// link is one open way to the control plane: a NATS connection (nats or
// websocket), over which the admin API runs through natsapi, or the admin
// API over HTTPS.
type link struct {
	kind  string
	url   string
	index int
	// mc is the NATS connection, nil over HTTPS.
	mc      *messenger.Client
	client  *http.Client
	base    string
	account string
	token   func() string
}

// Do sends one admin API call with the agent's JWT as bearer and its
// account; path starts with /api/v1/.
func (l *link) Do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, l.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+l.token())
	req.Header.Set(natsapi.HeaderAccountID, l.account)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return l.client.Do(req)
}

// close closes the NATS connection, if any.
func (l *link) close() {
	if l.mc != nil && l.mc.Client != nil && !l.mc.Client.Conn.IsClosed() {
		l.mc.Close()
	}
}

// transportsOf lists the ways to try in order: the configuration's
// transports, or for a configuration written by register its controller
// URL and admin URL.
func transportsOf(cfg *host.AgentConfig) []user.Transport {
	if len(cfg.Transports) > 0 {
		return cfg.Transports
	}
	var ts []user.Transport
	if cfg.ControllerURL != "" {
		ts = append(ts, user.Transport{Kind: user.TransportNATS, URL: cfg.ControllerURL})
	}
	if cfg.AdminURL != "" {
		ts = append(ts, user.Transport{Kind: user.TransportHTTPS, URL: cfg.AdminURL})
	}
	return ts
}

// dial opens one transport.
func (a *app) dial(ctx context.Context, s *session, t user.Transport, index int) (*link, error) {
	cfg := s.current()
	l := &link{kind: t.Kind, url: t.URL, index: index, account: cfg.AccountID, token: s.token}
	switch t.Kind {
	case user.TransportNATS, user.TransportWebsocket:
		ca, err := a.caBundle(cfg.CA)
		if err != nil {
			return nil, err
		}
		opts := &messenger.ClientOptions{
			Application:    a.opts.Name,
			Component:      "agent",
			ControllerURL:  t.URL,
			AccountID:      cfg.AccountID,
			CA:             ca,
			SystemRoots:    true,
			JWT:            cfg.JWT,
			Seed:           cfg.Seed,
			HandshakeFirst: t.HandshakeFirst,
			ServerName:     t.ServerName,
			PingInterval:   a.pingInterval,
			MaxPingsOut:    natsMaxPingsOut,
			MaxReconnects:  max(a.attempts, 1),
			ReconnectWait:  a.reconnectWait,
			InboxPrefix:    inboxPrefix(cfg.Seed),
		}
		// Over WebSocket the server asks for no certificate.
		if t.Kind == user.TransportNATS {
			opts.Certificate = cfg.Certificate
			opts.PrivateKey = cfg.PrivateKey
		}
		mc, err := a.dialNATS(opts)
		if err != nil {
			return nil, err
		}
		l.mc = mc
		l.client = &http.Client{Transport: &natsapi.Transport{Conn: mc.Client.Conn}}
		l.base = "nats://" + adminService
		return l, nil
	case user.TransportHTTPS:
		client, err := a.httpClient(cfg.CA, t.ServerName)
		if err != nil {
			return nil, err
		}
		l.client = client
		l.base = strings.TrimRight(t.URL, "/")
		// Any HTTP answer means the way is open; what it says is for the
		// calls that follow.
		pctx, cancel := context.WithTimeout(ctx, httpTimeout)
		defer cancel()
		resp, err := l.Do(pctx, http.MethodGet, "/api/v1/agents/me/secrets", nil)
		if err != nil {
			return nil, err
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return l, nil
	default:
		return nil, fmt.Errorf("unknown transport kind %q", t.Kind)
	}
}

// inboxPrefix is the agent's own inbox prefix, from the public key of its
// seed: a managed agent's JWT may subscribe to that inbox alone. Empty
// (nats.go's default) when the seed cannot be read.
func inboxPrefix(seed string) string {
	kp, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return ""
	}
	defer kp.Wipe()
	pk, err := kp.PublicKey()
	if err != nil {
		return ""
	}
	return user.AgentInboxPrefix(pk)
}

// connectAny tries the transports in order, each attempts times, and
// answers the first that connects; only kinds lists the kinds to try when
// set.
func (a *app) connectAny(ctx context.Context, s *session, attempts int, only ...string) (*link, error) {
	return a.connectFrom(ctx, s, attempts, 0, only...)
}

// connectFrom is connectAny from the transport at index from on: the way
// on after a transport was lost.
func (a *app) connectFrom(ctx context.Context, s *session, attempts, from int, only ...string) (*link, error) {
	ts := transportsOf(s.current())
	if len(ts) == 0 {
		return nil, errNoTransport
	}
	tried := false
	for i, t := range ts {
		if i < from || (len(only) > 0 && !contains(only, t.Kind)) {
			continue
		}
		tried = true
		for attempt := 1; attempt <= attempts; attempt++ {
			l, err := a.dial(ctx, s, t, i)
			if err == nil {
				a.l.InfoE().Str("transport", t.Kind).Str("url", t.URL).Msg("connected")
				return l, nil
			}
			a.l.WarnE().Str("transport", t.Kind).Str("url", t.URL).Int("attempt", attempt).Str("reason", errReason(err)).Msg("transport did not connect")
			if attempt < attempts || i < len(ts)-1 {
				if !sleep(ctx, a.attemptWait) {
					return nil, ctx.Err()
				}
			}
		}
	}
	if !tried {
		return nil, errNoTransport
	}
	return nil, errAllFailed
}

// errReason is an error's text without a URL's query, which url.Error
// would print.
func errReason(err error) string {
	msg := err.Error()
	if i := strings.IndexByte(msg, '?'); i >= 0 {
		msg = msg[:i]
	}
	return msg
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// sleep waits d or until ctx ends, and reports whether d passed.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
