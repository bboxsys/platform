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

// Remote is the controller's LeafRemote for c, binding localAccount only,
// with nothing imported from the hub and TLS first for tls:// URLs.
func Remote(c *Config, localAccount string) controller.LeafRemote {
	r := controller.LeafRemote{
		URLs:         append([]string(nil), c.LeafURLs...),
		LocalAccount: localAccount,
		JWT:          c.JWT,
		Seed:         c.Seed,
		CertPEM:      []byte(c.Certificate),
		KeyPEM:       []byte(c.PrivateKey),
		CAPEM:        []byte(c.CA),
		DenyImports:  []string{">"},
	}
	for _, raw := range c.LeafURLs {
		if u, err := url.Parse(raw); err == nil && u.Scheme == "tls" {
			r.HandshakeFirst = true
			if r.ServerName == "" {
				r.ServerName = u.Hostname()
			}
		}
	}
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
	interval := p.Interval
	if interval <= 0 {
		interval = time.Minute
	}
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

func (p *Publisher) publish() {
	if p.Conn == nil || p.Collect == nil {
		return
	}
	st := p.Collect()
	st.Node = p.Name
	st.At = time.Now().UTC()
	if st.Interval == "" {
		st.Interval = p.Interval.String()
	}
	b, err := json.Marshal(st)
	if err != nil || len(b) > MaxStatusBytes {
		return
	}
	_ = p.Conn.Publish(Subject(p.Name), b)
}
