package node

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/bboxsys/platform/controller"
)

// tokenPayload is what a token carries after its prefix, base64url
// without padding.
type tokenPayload struct {
	U string `json:"u"`
	A string `json:"a"`
	S string `json:"s"`
}

// NewToken makes a node pairing token for the admin URL, the nodes
// account and the secret. The hub mints tokens with it.
func NewToken(adminURL, accountID, secret string) string {
	b, _ := json.Marshal(tokenPayload{U: adminURL, A: accountID, S: secret})
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// ParseToken reads the admin URL, the nodes account and the secret out of
// a node pairing token. Its errors never quote the token.
func ParseToken(token string) (adminURL, accountID, secret string, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(token), TokenPrefix)
	if !ok {
		return "", "", "", errors.New("node: not a node pairing token: it starts with " + TokenPrefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(rest, "="))
	if err != nil {
		return "", "", "", errors.New("node: the pairing token is not valid base64url")
	}
	var p tokenPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.A == "" || p.S == "" {
		return "", "", "", errors.New("node: the pairing token lacks its account or secret")
	}
	return p.U, p.A, p.S, nil
}

// pairTimeout bounds a pairing when the caller gives no client.
const pairTimeout = 30 * time.Second

// maxConfigBytes bounds the pairing answer.
const maxConfigBytes = 1 << 20

// Pair spends a bbn1. token at the admin URL it names and returns the
// configuration. Errors never carry the token. A nil client is one with a
// timeout of 30 seconds and the system roots.
func Pair(ctx context.Context, token, hostname string, client *http.Client) (*Config, error) {
	adminURL, accountID, _, err := ParseToken(token)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(adminURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("node: the pairing token names no https admin URL")
	}
	if client == nil {
		client = &http.Client{Timeout: pairTimeout}
	}
	body, _ := json.Marshal(map[string]string{"token": strings.TrimSpace(token), "hostname": hostname})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(adminURL, "/")+"/api/v1/nodes/pair", bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("node: the pairing request could not be made")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Blackbox-AccountID", accountID)
	resp, err := client.Do(req)
	if err != nil {
		// The request URL carries no token (it is in the body); the
		// reason is cut at any query all the same.
		return nil, fmt.Errorf("node: the admin server could not be reached: %s", reason(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigBytes))
	if err != nil {
		return nil, errors.New("node: the pairing answer could not be read")
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("node: pairing refused: %d %s", resp.StatusCode, e.Error)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil || c.Name == "" || c.JWT == "" || c.Seed == "" || len(c.LeafURLs) == 0 {
		return nil, errors.New("node: the admin server answered no node configuration")
	}
	return &c, nil
}

// reason is an error's text without a URL query.
func reason(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	msg := err.Error()
	if i := strings.IndexByte(msg, '?'); i >= 0 {
		msg = msg[:i]
	}
	return msg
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
