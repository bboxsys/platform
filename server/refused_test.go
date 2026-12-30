package server

import (
	"crypto/tls"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/internal/testports"
)

// keptLines keeps what a logger publishes.
type keptLines struct {
	mu  sync.Mutex
	got []string
}

func (k *keptLines) PublishRaw(_ string, data []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.got = append(k.got, string(data))
	return nil
}
func (k *keptLines) IsConnected() bool { return true }
func (k *keptLines) PublicKey() string { return "UTEST" }
func (k *keptLines) has(parts ...string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, line := range k.got {
		all := true
		for _, p := range parts {
			all = all && strings.Contains(line, p)
		}
		if all {
			return true
		}
	}
	return false
}

// A server that closes before the minute is over writes what it has counted
// of the refused requests.
func TestAServerThatClosesWritesTheRefusalsItCounted(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certPEM, keyPEM := namedPair(t, "host")
	writePairFiles(t, certFile, keyFile, certPEM, keyPEM)
	options := fileOptions(certFile, keyFile)
	options.HTTPHost, options.HTTPPort = "127.0.0.1", testports.Reserve(t)
	s, err := NewServer(options)
	if err != nil {
		t.Fatal(err)
	}
	lines := &keptLines{}
	s.Logger.AttachPublisher(lines, "test", 1_000_000)
	s.Router.HandleFunc("/refused", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	served := make(chan struct{})
	go func() { defer close(served); s.Serve() }()
	closed := sync.OnceFunc(func() { s.Srv.Close(); <-served })
	t.Cleanup(closed)
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	t.Cleanup(c.CloseIdleConnections)
	url := "https://127.0.0.1:" + strconv.Itoa(options.HTTPPort) + "/refused"
	answered := 0
	for end := time.Now().Add(20 * time.Second); answered < 107 && time.Now().Before(end); {
		resp, err := c.Get(url)
		if err != nil { // it does not listen yet
			time.Sleep(5 * time.Millisecond)
			continue
		}
		resp.Body.Close()
		answered++
	}
	if answered != 107 {
		t.Fatalf("%d requests answered, want 107", answered)
	}
	closed()
	eventually(t, "the counted refusals", func() bool { return lines.has("refused requests counted", `"count":7`, `"status":401`) })
}
