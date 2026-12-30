package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/nats-io/nats.go"
)

// ErrNotOverHTTPS is Env.Client's answer over HTTPS for a service that
// has no HTTPS base: it can be reached over NATS only.
var ErrNotOverHTTPS = errors.New("agent: the service is reached over NATS only, and the agent is connected over https")

// ErrOffline is Env.Client's answer while the product runs from the
// section's copy: the hub is out of reach.
var ErrOffline = errors.New("agent: the hub is out of reach; the product runs from the section's copy")

// MaxReportBytes is the largest product status Env.Report records.
const MaxReportBytes = 16 << 10

// Env is what Options.Run gets: the agent's identity, the product
// section the admin holds for it, and the connection it runs on
// (docs/AGENT_PAIRING_AND_SECRETS.md, "Products on the agent").
type Env struct {
	Name       string          // the agent's name ("" for an unnamed agent)
	AccountID  string          // its account
	PublicKey  string          // its public key
	Config     json.RawMessage // the product section; nil when none
	Version    string          // its version (hex SHA-256 of Config; "" when none)
	Generation int64           // the admin's count of its changes; 0 when none or from an admin before v0.65.0
	Offline    bool            // the product runs from the section's copy, without the hub (Options.RunOffline alone)
	Transport  string          // "nats", "websocket" or "https"; "" offline
	NATS       *nats.Conn      // nil over https and offline
	SecretsDir string          // where the granted secrets are kept
	ConfigDir  string          // the agent's configuration directory: a member's folder for a member
	Member     bool            // the agent is a member of the run, not the directory's own
	Logger     *logger.Logger

	token func() string
	// tokenFor is a token for one service, by its audience; nil without a
	// link.
	tokenFor func(ctx context.Context, audience string) (string, error)
	// httpsClient builds an HTTPS client that trusts the agent's CA
	// bundle.
	httpsClient func() (*http.Client, error)
	report      func(json.RawMessage)
	sections    chan Section
	applied     func(version string, generation int64)
}

// Token is the identity's current JWT: a renewal is seen at once.
func (e *Env) Token() string {
	if e.token == nil {
		return ""
	}
	return e.token()
}

// Sections delivers a changed section to a product with Options.Live while
// its Run goes on: the latest alone when several came before it was read,
// and one with a nil Config when the agent has none any more. The first
// section is the Env's own. The channel is never closed, and it never
// delivers without Options.Live or offline.
func (e *Env) Sections() <-chan Section { return e.sections }

// Applied says which section the product runs now, by the version and
// generation it was given: the agent reports it to the admin. A product
// that never calls it is taken to run the section its Run was called with.
func (e *Env) Applied(version string, generation int64) {
	if e.applied != nil {
		e.applied(version, generation)
	}
}

// Client returns an HTTP client for a service's API and the base its
// request URLs start with. Over NATS it is natsapi to service (base
// "nats://{service}"); over HTTPS it is httpsBase with the agent's CA
// bundle, or nil and ErrNotOverHTTPS when httpsBase is "". Offline it is
// nil and ErrOffline. Every request
// it sends carries the agent's current JWT as bearer and its account in
// natsapi.HeaderAccountID. The client sets no timeout of its own: bound
// each request with its context.
func (e *Env) Client(service, httpsBase string) (*http.Client, string, error) {
	return e.client(service, httpsBase, func(context.Context) (string, error) { return e.Token(), nil })
}

// ClientFor is Client for a service that is sent a token made for it alone:
// audience is the name the hub gives the service in such tokens ("" is
// Client). The agent exchanges its JWT for one at the admin server
// (POST /api/v1/service-tokens), over the link it has, and keeps it in
// memory for half of its life. The JWT itself is never sent to the service:
// a request for which there is no token now fails, and nothing leaves the
// host.
func (e *Env) ClientFor(service, httpsBase, audience string) (*http.Client, string, error) {
	if audience == "" {
		return e.Client(service, httpsBase)
	}
	return e.client(service, httpsBase, func(ctx context.Context) (string, error) {
		if e.tokenFor == nil {
			return "", errors.New("agent: no token can be made for one service")
		}
		return e.tokenFor(ctx, audience)
	})
}

func (e *Env) client(service, httpsBase string, token func(context.Context) (string, error)) (*http.Client, string, error) {
	if e.Offline {
		return nil, "", ErrOffline
	}
	if e.NATS != nil {
		if !natsapi.ValidService(service) {
			return nil, "", errors.New("agent: " + service + " is not a service name")
		}
		rt := &natsapi.Transport{Conn: e.NATS}
		return &http.Client{Transport: e.authorize(rt, token)}, "nats://" + service, nil
	}
	if httpsBase == "" {
		return nil, "", ErrNotOverHTTPS
	}
	if e.httpsClient == nil {
		return nil, "", errors.New("agent: no HTTPS client")
	}
	c, err := e.httpsClient()
	if err != nil {
		return nil, "", err
	}
	rt := c.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	return &http.Client{Transport: e.authorize(rt, token)}, strings.TrimRight(httpsBase, "/"), nil
}

func (e *Env) authorize(rt http.RoundTripper, token func(context.Context) (string, error)) http.RoundTripper {
	return &bearerTransport{base: rt, token: token, account: e.AccountID}
}

// Report records the product's own status under "product" in the status
// file, and the agent sends it to the admin with its own: `status` prints
// it and `status --json` returns it. v must marshal
// to a JSON object of at most MaxReportBytes; anything else is logged and
// dropped. It never holds a secret.
func (e *Env) Report(v any) {
	data, err := json.Marshal(v)
	switch {
	case err != nil:
		e.logWarn("product status not recorded: it does not marshal to JSON")
		return
	case len(data) > MaxReportBytes:
		e.logWarn("product status not recorded: it is larger than 16 KiB")
		return
	case !isObject(data):
		e.logWarn("product status not recorded: it is not a JSON object")
		return
	}
	if e.report != nil {
		e.report(data)
	}
}

func (e *Env) logWarn(msg string) {
	if e.Logger != nil {
		e.Logger.Warn(msg)
	}
}

// isObject reports whether data is one JSON object.
func isObject(data []byte) bool {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return false
	}
	var m map[string]json.RawMessage
	return json.Unmarshal(data, &m) == nil
}

// bearerTransport adds the agent's bearer and account to every request.
type bearerTransport struct {
	base    http.RoundTripper
	token   func(context.Context) (string, error)
	account string
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.token(req.Context())
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(natsapi.HeaderAccountID, t.account)
	return t.base.RoundTrip(r)
}
