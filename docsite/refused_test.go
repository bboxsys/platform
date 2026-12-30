package docsite

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/bboxsys/platform/logger"
)

// countLines counts the lines a logger publishes.
type countLines struct {
	mu sync.Mutex
	n  int
}

func (c *countLines) PublishRaw(string, []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return nil
}
func (c *countLines) IsConnected() bool { return true }
func (c *countLines) PublicKey() string { return "UTEST" }
func (c *countLines) lines() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// The lines of the sessions refused to one address are bounded behind the
// server's access log.
func TestTheLinesOfRefusedSessionsAreBounded(t *testing.T) {
	site, err := Load(fixtureFS(), Options{Project: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	said, l := &countLines{}, logger.NewLogger("test", "docsite")
	l.SetLevel(zerolog.InfoLevel)
	l.AttachPublisher(said, "docsite", 1_000_000)
	h, err := Handler(site, HandlerOptions{Prefix: "/docs", Auth: trust{}, Users: minted, Logger: l, SignIn: func(string) string { return "/" }})
	if err != nil {
		t.Fatal(err)
	}
	h = logger.NewLogger("test", "server").LogRequest(h)
	for range 150 {
		r := httptest.NewRequest(http.MethodPost, "/docs/_session", nil)
		r.Header.Set("Authorization", "Bearer x")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%d: %s", rr.Code, rr.Body)
		}
	}
	for end := time.Now().Add(10 * time.Second); said.lines() < 100 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // one too many would come now
	if n := said.lines(); n != 100 {
		t.Errorf("%d lines, want 100", n)
	}
}
