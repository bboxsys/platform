package main

import (
	"testing"

	"github.com/spf13/viper"

	"github.com/bboxsys/platform/config"
)

// TestControllerURLFollowsTheHost: without controller.url the process dials
// the embedded controller where controller.host binds it, and by the name a
// profile's certificate carries wherever loopback reaches it.
func TestControllerURLFollowsTheHost(t *testing.T) {
	for host, want := range map[string]string{
		"":            "nats://localhost:4222",
		"0.0.0.0":     "nats://localhost:4222",
		"::":          "nats://localhost:4222",
		"127.0.0.1":   "nats://localhost:4222",
		"[::1]":       "nats://localhost:4222",
		"127.0.0.2":   "nats://127.0.0.2:4222",
		"192.0.2.10":  "nats://192.0.2.10:4222",
		"2001:db8::1": "nats://[2001:db8::1]:4222",
		"example.com": "nats://example.com:4222",
	} {
		c := &config.Config{V: viper.New()}
		c.V.Set("controller.port", 4222)
		c.V.Set("controller.host", host)
		if got := controllerURL(c); got != want {
			t.Errorf("host %q: %q, want %q", host, got, want)
		}
		c.V.Set("controller.url", "nats://example.com:4333")
		if got := controllerURL(c); got != "nats://example.com:4333" {
			t.Errorf("host %q: controller.url is not dialed as written: %q", host, got)
		}
	}
}
