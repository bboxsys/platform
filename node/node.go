package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/bboxsys/platform/controller"
)

// ErrNotImplemented is returned by Pair until the admin stream fills it.
var ErrNotImplemented = errors.New("node: not implemented")

// Pair spends a bbn1. token at the admin URL it names and returns the
// configuration. Errors never carry the token.
func Pair(ctx context.Context, token, hostname string, client *http.Client) (*Config, error) {
	return nil, ErrNotImplemented
}

// Save writes c to path, mode 0600, through a temporary file and a rename.
func Save(path string, c *Config) error {
	if c == nil {
		return errors.New("node: no configuration to save")
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".node-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads a configuration Save wrote.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("node: %s does not parse", filepath.Base(path))
	}
	if c.Name == "" || c.JWT == "" || c.Seed == "" || len(c.LeafURLs) == 0 {
		return nil, fmt.Errorf("node: %s is incomplete", filepath.Base(path))
	}
	return &c, nil
}

// Remote is the controller's LeafRemote for c, binding localAccount only.
//
// nats-server does not mix tls:// and wss:// URLs in one remote, so Remote
// takes the scheme of the first of c.LeafURLs and the URLs of that scheme:
// pairing answers the node_leaf URL first, and a node that must go through
// WebSocket puts its wss:// URL first. A tls:// link starts TLS first, as a
// passthrough route needs; the URL's host is the name the hub's
// certificate is checked against.
//
// It imports nothing by permission rather than by DenyImports: the leaf
// user the hub issues may subscribe to nothing, and the bound account holds
// the publisher alone, so nothing on the hub has a subscriber to reach on
// the node. DenyImports [">"] would also stop the status (nats-server
// applies import denies to what the node sends once the hub announces an
// overlapping wildcard; controller.TestLeafDenySilencesTheLink).
func Remote(c *Config, localAccount string) controller.LeafRemote {
	r := controller.LeafRemote{
		LocalAccount: localAccount,
		JWT:          c.JWT,
		Seed:         c.Seed,
		CertPEM:      []byte(c.Certificate),
		KeyPEM:       []byte(c.PrivateKey),
		CAPEM:        []byte(c.CA),
	}
	scheme := ""
	for _, raw := range c.LeafURLs {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		s := strings.ToLower(u.Scheme)
		if scheme == "" {
			scheme = s
		}
		if s == scheme {
			r.URLs = append(r.URLs, raw)
		}
	}
	r.HandshakeFirst = scheme == "tls"
	return r
}

// Publisher publishes Collect() on Subject(Name) over Conn, a connection
// of the bound account, at start and every Interval, until the context
// ends. A publish that fails is dropped; nothing is queued.
type Publisher struct {
	Conn     *nats.Conn
	Name     string
	Interval time.Duration
	Collect  func() Status
}

// Run publishes until ctx ends.
func (p *Publisher) Run(ctx context.Context) {
	interval := p.interval()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		p.publish()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// interval is Interval, or a minute when it is not set.
func (p *Publisher) interval() time.Duration {
	if p.Interval <= 0 {
		return time.Minute
	}
	return p.Interval
}

func (p *Publisher) publish() {
	if p.Conn == nil || p.Collect == nil {
		return
	}
	// A connection that is reconnecting would buffer the message and send
	// it late; a status is dropped instead.
	if !p.Conn.IsConnected() {
		return
	}
	st := p.Collect()
	st.Node = p.Name
	st.At = time.Now().UTC()
	if st.Interval == "" {
		st.Interval = p.interval().String()
	}
	b, err := json.Marshal(st)
	if err != nil || len(b) > MaxStatusBytes {
		return
	}
	_ = p.Conn.Publish(Subject(p.Name), b)
}
