package messenger

import (
	"testing"

	"github.com/nats-io/nats.go"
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
