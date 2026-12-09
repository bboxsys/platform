package messenger

import (
	"testing"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

func TestTLSConfigServerName(t *testing.T) {
	cases := []struct {
		url, serverName, want string
	}{
		{"tls://nats.example.com:4222", "", "nats.example.com"},
		{"wss://nats.example.com", "", "nats.example.com"},
		{"tls://192.0.2.1:4222", "nats.example.com", "nats.example.com"},
		{"", "", "localhost"},
	}
	for _, c := range cases {
		cfg, err := (&ClientOptions{ControllerURL: c.url, ServerName: c.serverName}).GetTLSConfig()
		if err != nil {
			t.Fatalf("%q: %v", c.url, err)
		}
		if cfg.ServerName != c.want {
			t.Errorf("%q: ServerName %q, want %q", c.url, cfg.ServerName, c.want)
		}
		if len(cfg.Certificates) != 0 {
			t.Errorf("%q: a certificate without one configured", c.url)
		}
		if cfg.InsecureSkipVerify {
			t.Errorf("%q: verification off", c.url)
		}
	}
	if _, err := (&ClientOptions{Certificate: []byte("not a certificate")}).GetTLSConfig(); err == nil {
		t.Error("a broken certificate was accepted")
	}
}

func TestSetJWTIsPresentedNextConnect(t *testing.T) {
	mc := newClient(&ClientOptions{Application: "test", Component: "jwt", JWT: "first"})
	o := nats.GetDefaultOptions()
	if err := mc.NATSCreds()(&o); err != nil {
		t.Fatal(err)
	}
	got, _ := o.UserJWT()
	if got != "first" {
		t.Fatalf("JWT %q", got)
	}
	mc.SetJWT("second")
	if got, _ := o.UserJWT(); got != "second" {
		t.Fatalf("after SetJWT the callback answers %q", got)
	}
}

func TestLivenessOptions(t *testing.T) {
	apply := func(co *ClientOptions) nats.Options {
		t.Helper()
		o := nats.GetDefaultOptions()
		for _, opt := range newClient(co).natsOptions(false) {
			if err := opt(&o); err != nil {
				t.Fatal(err)
			}
		}
		return o
	}
	def := nats.GetDefaultOptions()
	o := apply(&ClientOptions{Application: "test", Component: "ping"})
	if o.PingInterval != def.PingInterval || o.MaxPingsOut != def.MaxPingsOut ||
		o.ReconnectWait != time.Second || o.MaxReconnect != 600 {
		t.Fatalf("defaults: ping %v/%d, reconnect %v x %d", o.PingInterval, o.MaxPingsOut, o.ReconnectWait, o.MaxReconnect)
	}
	o = apply(&ClientOptions{Application: "test", Component: "ping",
		PingInterval: 20 * time.Second, MaxPingsOut: 2, MaxReconnects: 3, ReconnectWait: 500 * time.Millisecond})
	if o.PingInterval != 20*time.Second || o.MaxPingsOut != 2 || o.MaxReconnect != 3 || o.ReconnectWait != 500*time.Millisecond {
		t.Fatalf("set: ping %v/%d, reconnect %v x %d", o.PingInterval, o.MaxPingsOut, o.ReconnectWait, o.MaxReconnect)
	}
	o = apply(&ClientOptions{Application: "test", Component: "ping", ReconnectForever: true})
	if o.MaxReconnect != -1 || !o.IgnoreAuthErrorAbort || o.CustomReconnectDelayCB == nil ||
		o.CustomReconnectDelayCB(600) != time.Second || o.CustomReconnectDelayCB(601) != ReconnectForeverWait {
		t.Fatalf("forever: reconnect x %d, ignore auth abort %v", o.MaxReconnect, o.IgnoreAuthErrorAbort)
	}
}

// The per-key log and usage subjects take the client's identity from
// PublicKey: the key of its seed, or none.
func TestPublicKeyIsTheSeeds(t *testing.T) {
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}
	want, err := kp.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if got := newClient(&ClientOptions{Application: "test", Component: "pk", Seed: string(seed)}).PublicKey(); got != want {
		t.Errorf("PublicKey() = %q, want the seed's key", got)
	}
	if got := newClient(&ClientOptions{Application: "test", Component: "pk"}).PublicKey(); got != "" {
		t.Errorf("PublicKey() without a seed = %q, want empty", got)
	}
	if got := newClient(&ClientOptions{Application: "test", Component: "pk", Seed: "not a seed"}).PublicKey(); got != "" {
		t.Errorf("PublicKey() of a broken seed = %q, want empty", got)
	}
	var nilClient *Client
	if got := nilClient.PublicKey(); got != "" {
		t.Errorf("PublicKey() of nil = %q, want empty", got)
	}
}

// The platform's log and usage publishers hand in a *Client; it must stay
// a keyed publisher for both, or they fall back to the legacy subjects.
var (
	_ logger.NATSPublisher            = (*Client)(nil)
	_ usage.Publisher                 = (*Client)(nil)
	_ interface{ PublicKey() string } = (*Client)(nil)
)
