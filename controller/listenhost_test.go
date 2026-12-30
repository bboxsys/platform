package controller

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestListenerHosts starts a controller with its client, WebSocket and leaf
// listeners on and checks where each is bound: with a host, there alone;
// without one, on every interface, as before the settings existed. Each
// host is its own: one that is set moves no other listener.
func TestListenerHosts(t *testing.T) {
	outside := nonLoopbackAddress(t)
	for _, tc := range []struct {
		name                    string
		client, websocket, leaf string
	}{
		{name: "unset"},
		{name: "loopback", client: "127.0.0.1", websocket: "127.0.0.1", leaf: "127.0.0.1"},
		{name: "client alone", client: "127.0.0.1"},
		{name: "websocket alone", websocket: "127.0.0.1"},
		{name: "leaf alone", leaf: "127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newTestOperator(t).config(t, newTestPKI(t), "")
			cfg.WebsocketPort, cfg.LeafPort = anyPort, reservedPort(t)
			cfg.Host, cfg.WebsocketHost, cfg.LeafHost = tc.client, tc.websocket, tc.leaf
			ctrl, _ := startTestController(t, &cfg)

			for _, l := range []struct {
				name, host, bound string
				port              int
			}{
				{"client", tc.client, ctrl.Options.Host, cfg.Port},
				{"websocket", tc.websocket, ctrl.Options.Websocket.Host, cfg.WebsocketPort},
				{"leaf", tc.leaf, ctrl.Options.LeafNode.Host, cfg.LeafPort},
			} {
				want := l.host
				if want == "" {
					want = "0.0.0.0"
				}
				require.Equal(t, want, l.bound, l.name)
				require.True(t, answers("127.0.0.1", l.port), "the %s listener does not answer on 127.0.0.1", l.name)
				if outside != "" {
					require.Equal(t, l.host == "", answers(outside, l.port), "the %s listener at another address of the machine", l.name)
				}
			}
			if outside == "" {
				t.Log("the machine has no address but loopback: the dial from outside is not tried")
			}
		})
	}
}

// answers reports whether a TCP connection to the address is taken.
func answers(host string, port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func TestBindHost(t *testing.T) {
	for host, want := range map[string]string{
		"":            "",
		" ":           "",
		"127.0.0.1 ":  "127.0.0.1",
		"::1":         "::1",
		"[::1]":       "::1",
		"localhost":   "localhost",
		"example.com": "example.com",
	} {
		require.Equal(t, want, bindHost(host), "host %q", host)
	}
}
