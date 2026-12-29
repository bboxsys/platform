package server

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/bboxsys/platform/clientip"
)

// lineCollector is a logger's publisher that keeps the lines.
type lineCollector chan string

func (c lineCollector) PublishRaw(_ string, line []byte) error {
	c <- string(line)
	return nil
}

func (c lineCollector) IsConnected() bool { return true }

func (c lineCollector) PublicKey() string { return "UTEST" }

// TestAWebsocketsClientAddress: the line of a connected client names the
// address clientip.FromRequest answers, so a header counts from a trusted
// proxy alone.
func TestAWebsocketsClientAddress(t *testing.T) {
	t.Cleanup(func() { clientip.SetTrustedProxies(nil) })
	for _, c := range []struct {
		trusted []netip.Prefix
		want    string
	}{
		{nil, "127.0.0.1"},
		{[]netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, "203.0.113.7"},
	} {
		clientip.SetTrustedProxies(c.trusted)
		lines := make(lineCollector, 16)
		ws := NewWebsocket(&WebsocketOptions{Application: "test"})
		ws.Logger = ws.Logger.AttachPublisher(lines, "test", 100)
		srv := httptest.NewServer(ws)
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), http.Header{"X-Forwarded-For": {"203.0.113.7"}})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case line := <-lines:
			if !strings.Contains(line, "websocket client connected") || !strings.Contains(line, `"`+c.want+`"`) {
				t.Errorf("trusted %v: %s, want the address %s", c.trusted, line, c.want)
			}
		case <-time.After(10 * time.Second):
			t.Errorf("trusted %v: no line", c.trusted)
		}
		_ = conn.Close()
		srv.Close()
	}
}
