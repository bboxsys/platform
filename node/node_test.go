package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/controller"
	"github.com/bboxsys/platform/pki"
)

// testConfig is a configuration as pairing answers it, with a real user
// key and JWT so the controller's checks run on its remote.
func testConfig(t *testing.T) *Config {
	t.Helper()
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountID, err := account.PublicKey()
	require.NoError(t, err)
	userKey, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := userKey.PublicKey()
	require.NoError(t, err)
	claims := jwt.NewUserClaims(public)
	claims.Pub.Allow.Add(Subject("edge"))
	claims.Sub.Allow.Add("$LDS.>")
	token, err := claims.Encode(account)
	require.NoError(t, err)
	seed, err := userKey.Seed()
	require.NoError(t, err)
	return &Config{
		Name:         "edge",
		AccountID:    accountID,
		JWT:          token,
		Seed:         string(seed),
		LeafURLs:     []string{"tls://hub-leaf.example.com:443", "wss://hub-ws.example.com:443"},
		JWTExpiresAt: time.Now().Add(365 * 24 * time.Hour).UTC().Truncate(time.Second),
	}
}

func TestSaveLoad(t *testing.T) {
	c := testConfig(t)
	c.Certificate = pki.Certificate("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n")
	path := filepath.Join(t.TempDir(), "nested", "node.json")
	require.NoError(t, Save(path, c))

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1, "no temporary file left behind")

	got, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, c, got)

	// Saving again replaces the file.
	c.Name = "edge2"
	require.NoError(t, Save(path, c))
	got, err = Load(path)
	require.NoError(t, err)
	require.Equal(t, "edge2", got.Name)

	require.Error(t, Save(path, nil))
}

func TestLoadRefuses(t *testing.T) {
	dir := t.TempDir()
	c := testConfig(t)

	_, err := Load(filepath.Join(dir, "missing.json"))
	require.ErrorIs(t, err, os.ErrNotExist)

	bad := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte(`{"seed": "`+c.Seed+`"`), 0o600))
	_, err = Load(bad)
	require.Error(t, err)
	require.NotContains(t, err.Error(), c.Seed)

	for name, change := range map[string]func(*Config){
		"name": func(c *Config) { c.Name = "" },
		"jwt":  func(c *Config) { c.JWT = "" },
		"seed": func(c *Config) { c.Seed = "" },
		"urls": func(c *Config) { c.LeafURLs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			incomplete := *testConfig(t)
			seed := incomplete.Seed
			change(&incomplete)
			path := filepath.Join(dir, name+".json")
			b, err := json.Marshal(&incomplete)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, b, 0o600))
			_, err = Load(path)
			require.ErrorContains(t, err, "incomplete")
			require.NotContains(t, err.Error(), seed)
		})
	}
}

func TestRemote(t *testing.T) {
	c := testConfig(t)
	c.Certificate = pki.Certificate("cert")
	c.PrivateKey = pki.PrivateKey("key")
	c.CA = pki.Certificate("ca")

	r := Remote(c, "ALINK")
	require.Equal(t, []string{"tls://hub-leaf.example.com:443"}, r.URLs, "one scheme: the first URL's")
	require.True(t, r.HandshakeFirst)
	require.Equal(t, "ALINK", r.LocalAccount)
	require.Equal(t, c.JWT, r.JWT)
	require.Equal(t, c.Seed, r.Seed)
	require.Equal(t, []byte("cert"), r.CertPEM)
	require.Equal(t, []byte("key"), r.KeyPEM)
	require.Equal(t, []byte("ca"), r.CAPEM)
	require.Empty(t, r.ServerName, "the URL's host")
	require.Empty(t, r.DenyImports)
	require.Empty(t, r.DenyExports)

	c.LeafURLs = []string{"wss://hub-ws.example.com:443", "tls://hub-leaf.example.com:443", "wss://hub-ws2.example.com"}
	r = Remote(c, "ALINK")
	require.Equal(t, []string{"wss://hub-ws.example.com:443", "wss://hub-ws2.example.com"}, r.URLs)
	require.False(t, r.HandshakeFirst)

	// The URLs of c are not shared with the remote.
	r.URLs[0] = "changed"
	require.Equal(t, "wss://hub-ws.example.com:443", c.LeafURLs[0])
}

// TestRemotePassesTheController: the remote of a paired configuration is
// one the controller takes.
func TestRemotePassesTheController(t *testing.T) {
	c := testConfig(t)
	link, err := nkeys.CreateAccount()
	require.NoError(t, err)
	linkID, err := link.PublicKey()
	require.NoError(t, err)
	for _, urls := range [][]string{c.LeafURLs, {c.LeafURLs[1], c.LeafURLs[0]}} {
		c.LeafURLs = urls
		cfg := controller.ControllerConfig{SystemAccountID: "ASYS", LeafRemotes: []controller.LeafRemote{Remote(c, linkID)}}
		require.NoError(t, controller.ValidateLeafRemotes(cfg))
	}
}

func startNATS(t *testing.T) *natsd.Server {
	t.Helper()
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
	require.NoError(t, err)
	go srv.Start()
	require.True(t, srv.ReadyForConnections(10*time.Second))
	t.Cleanup(srv.Shutdown)
	return srv
}

func TestPublisher(t *testing.T) {
	srv := startNATS(t)
	sub, err := nats.Connect(srv.ClientURL())
	require.NoError(t, err)
	defer sub.Close()
	statuses, err := sub.SubscribeSync("node.*.status")
	require.NoError(t, err)
	require.NoError(t, sub.Flush())

	pub, err := nats.Connect(srv.ClientURL())
	require.NoError(t, err)
	defer pub.Close()

	started := time.Now().UTC()
	var calls atomic.Int32
	p := &Publisher{
		Conn:     pub,
		Name:     "edge",
		Interval: 100 * time.Millisecond,
		Collect: func() Status {
			calls.Add(1)
			return Status{
				Node:      "someone else",
				Version:   "v1",
				StartedAt: started,
				Services:  []ServiceState{{Name: "knowledge", Ready: true}},
				Totals:    map[string]int64{"documents": 3},
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()

	for i := 0; i < 3; i++ {
		msg, err := statuses.NextMsg(5 * time.Second)
		require.NoError(t, err)
		require.Equal(t, "node.edge.status", msg.Subject)
		var st Status
		require.NoError(t, json.Unmarshal(msg.Data, &st))
		require.Equal(t, "edge", st.Node, "the subject's name, whatever Collect said")
		require.Equal(t, "100ms", st.Interval)
		require.Equal(t, "v1", st.Version)
		require.Equal(t, int64(3), st.Totals["documents"])
		require.WithinDuration(t, time.Now(), st.At, 5*time.Second)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return when its context ended")
	}

	t.Run("an unset interval is a minute", func(t *testing.T) {
		p := &Publisher{Conn: pub, Name: "edge", Collect: func() Status { return Status{} }}
		p.publish()
		msg, err := statuses.NextMsg(5 * time.Second)
		require.NoError(t, err)
		var st Status
		require.NoError(t, json.Unmarshal(msg.Data, &st))
		require.Equal(t, "1m0s", st.Interval)
	})

	t.Run("a status over the bound is dropped", func(t *testing.T) {
		p := &Publisher{Conn: pub, Name: "edge", Collect: func() Status {
			return Status{Version: string(make([]byte, MaxStatusBytes))}
		}}
		p.publish()
		require.NoError(t, pub.Flush())
		_, err := statuses.NextMsg(300 * time.Millisecond)
		require.ErrorIs(t, err, nats.ErrTimeout)
	})

	t.Run("nothing is queued while disconnected", func(t *testing.T) {
		before := calls.Load()
		closed, err := nats.Connect(srv.ClientURL())
		require.NoError(t, err)
		closed.Close()
		p := &Publisher{Conn: closed, Name: "edge", Collect: p.Collect}
		p.publish()
		require.Equal(t, before, calls.Load(), "Collect is not called for a status that cannot be sent")
	})
}
