package agent

import (
	"bytes"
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
	Transport  string          // "nats", "websocket" or "https"
	NATS       *nats.Conn      // nil over https
	SecretsDir string          // where the granted secrets are kept
	ConfigDir  string          // the agent's configuration directory: a member's folder for a member
	Member     bool            // the agent is a member of the run, not the directory's own
	Logger     *logger.Logger

	token func() string
	// httpsClient builds an HTTPS client that trusts the agent's CA
	// bundle.
	httpsClient func() (*http.Client, error)
	report      func(json.RawMessage)
}

// Token is the identity's current JWT: a renewal is seen at once.
func (e *Env) Token() string {
	if e.token == nil {
		return ""
	}
	return e.token()
}

// Client returns an HTTP client for a service's API and the base its
// request URLs start with. Over NATS it is natsapi to service (base
// "nats://{service}"); over HTTPS it is httpsBase with the agent's CA
// bundle, or nil and ErrNotOverHTTPS when httpsBase is "". Every request
// it sends carries the agent's current JWT as bearer and its account in
// natsapi.HeaderAccountID. The client sets no timeout of its own: bound
// each request with its context.
func (e *Env) Client(service, httpsBase string) (*http.Client, string, error) {
	if e.NATS != nil {
		if !natsapi.ValidService(service) {
			return nil, "", errors.New("agent: " + service + " is not a service name")
		}
		rt := &natsapi.Transport{Conn: e.NATS}
		return &http.Client{Transport: e.authorize(rt)}, "nats://" + service, nil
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
	return &http.Client{Transport: e.authorize(rt)}, strings.TrimRight(httpsBase, "/"), nil
}

func (e *Env) authorize(rt http.RoundTripper) http.RoundTripper {
	return &bearerTransport{base: rt, token: e.Token, account: e.AccountID}
}

// Report records the product's own status under "product" in the status
// file: `status` prints it and `status --json` returns it. v must marshal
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
	token   func() string
	account string
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+t.token())
	r.Header.Set(natsapi.HeaderAccountID, t.account)
	return t.base.RoundTrip(r)
}
