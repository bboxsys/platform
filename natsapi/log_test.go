package natsapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/gorilla/mux"
)

type logLinePublisher struct {
	mu   sync.Mutex
	data [][]byte
}

func (p *logLinePublisher) PublishRaw(_ string, data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.data = append(p.data, append([]byte(nil), data...))
	return nil
}

func (p *logLinePublisher) IsConnected() bool { return true }

// requestLine waits for the bridge's "natsapi: request" line and returns
// it with every line published so far.
func (p *logLinePublisher) requestLine(t *testing.T) (logentry.LogEntry, [][]byte) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		all := append([][]byte(nil), p.data...)
		p.mu.Unlock()
		for _, d := range all {
			var e logentry.LogEntry
			if json.Unmarshal(d, &e) == nil && e.Message == "natsapi: request" {
				return e, all
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no natsapi: request line")
	return logentry.LogEntry{}, nil
}

// The bridge's "natsapi: request" line names the template a handler gave to
// logger.LogPath, as LogRequest's access line does, so a token in the path
// reaches neither; and it is as short as the access line.
func TestTheRequestLineNamesTheTemplateGivenToLogPath(t *testing.T) {
	pub := &logLinePublisher{}
	l := logger.NewLogger("acme", "admin_server")
	l.AttachPublisher(pub, "admin_server", 1000)

	r := mux.NewRouter()
	r.HandleFunc("/api/v1/invitations/{invitation}", func(w http.ResponseWriter, r *http.Request) {
		logger.LogPath(r, "/api/v1/invitations/{invitation}")
		w.WriteHeader(http.StatusNotFound)
	}).Methods("GET")

	f := newFixture(t, natsapi.Options{Handler: l.LogRequest(r), Logger: l})
	token := "invtok" + strings.Repeat("Q", 6000)
	resp, err := f.client.Do(f.request(t, http.MethodGet, "/api/v1/invitations/"+token, nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	e, all := pub.requestLine(t)
	if got := e.Fields["path"]; got != "/api/v1/invitations/{invitation}" {
		t.Errorf("path = %v", got)
	}
	for _, d := range all {
		var e logentry.LogEntry
		_ = json.Unmarshal(d, &e)
		if strings.Contains(string(d), "invtok") {
			t.Errorf("line %q holds the token", e.Message)
		}
		if len(d) > 4096 {
			t.Errorf("line %q is %d bytes", e.Message, len(d))
		}
	}
}

// Without LogPath the line carries the request's path, without its query,
// as LogRequest's access line writes it.
func TestTheRequestLineWritesThePathAlone(t *testing.T) {
	pub := &logLinePublisher{}
	l := logger.NewLogger("acme", "svc")
	l.AttachPublisher(pub, "svc", 1000)

	r := mux.NewRouter()
	r.HandleFunc("/api/v1/search", func(w http.ResponseWriter, r *http.Request) {}).Methods("GET")

	f := newFixture(t, natsapi.Options{Handler: r, Logger: l})
	resp, err := f.client.Do(f.request(t, http.MethodGet, "/api/v1/search?q=secret&x=1", nil))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	e, _ := pub.requestLine(t)
	if got := e.Fields["path"]; got != "/api/v1/search" {
		t.Errorf("path = %v", got)
	}
}
