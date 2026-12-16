package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/logentry"
)

func TestErrorStatus(t *testing.T) {
	base := errors.New("the API said no")
	if got := ErrorStatus(base); got != 0 {
		t.Errorf("plain error = %d", got)
	}
	wrapped := fmt.Errorf("ai: provider x: %w", fmt.Errorf("stream: %w", WithStatus(base, 400)))
	if got := ErrorStatus(wrapped); got != 400 {
		t.Errorf("wrapped = %d", got)
	}
	if !errors.Is(wrapped, base) || wrapped.Error() != "ai: provider x: stream: the API said no" {
		t.Errorf("WithStatus changed the error: %v", wrapped)
	}
	if WithStatus(base, 0) != base || WithStatus(nil, 400) != nil {
		t.Error("WithStatus wrapped what it should leave alone")
	}
}

// runLogs captures the service's log entries.
type runLogs struct {
	mu      sync.Mutex
	entries []logentry.LogEntry
}

func (l *runLogs) PublishRaw(_ string, data []byte) error {
	var e logentry.LogEntry
	if json.Unmarshal(data, &e) == nil {
		l.mu.Lock()
		l.entries = append(l.entries, e)
		l.mu.Unlock()
	}
	return nil
}
func (l *runLogs) IsConnected() bool { return true }
func (l *runLogs) PublicKey() string { return "UTESTKEY" }

func (l *runLogs) find(msg string) []logentry.LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []logentry.LogEntry
	for _, e := range l.entries {
		if e.Message == msg {
			out = append(out, e)
		}
	}
	return out
}

func (l *runLogs) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, _ := json.Marshal(l.entries)
	return string(b)
}

// A run the model's API ends is one warning with the session, the model
// and the status, never the error's text.
func TestAFailedRunIsLoggedByItsStatus(t *testing.T) {
	h := newServiceHarness(t)
	logs := &runLogs{}
	h.svc.opts.Logger.AttachPublisher(logs, "ai", 1_000_000)
	h.resolver.setModel(&Credential{Name: "claude", Provider: ProviderAnthropic, Bearer: "k"})
	session := h.newSession()

	run := func(step scriptStep) {
		t.Helper()
		h.provider.mu.Lock()
		h.provider.steps = []scriptStep{step}
		h.provider.mu.Unlock()
		if rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+session.ID+"/messages", `{"content":"hi"}`); rr.Code != http.StatusOK {
			t.Fatalf("run = %d %s", rr.Code, rr.Body.String())
		}
	}
	waitFor := func(n int) []logentry.LogEntry {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := logs.find("ai: run failed")
			if len(got) >= n || time.Now().After(deadline) {
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	run(scriptStep{err: WithStatus(errors.New(`400 Bad Request {"message":"context_management: the quoted conversation"}`), 400)})
	got := waitFor(1)
	if len(got) != 1 {
		t.Fatalf("warnings = %d, want 1", len(got))
	}
	e := got[0]
	if e.Level != "warn" || e.Fields["session"] != session.ID || e.Fields["provider"] != "fake" || e.Fields["model"] != "fake-1" ||
		e.Fields["credential"] != "claude" || e.Fields["status"] != float64(400) {
		t.Errorf("warning = %+v", e)
	}
	if strings.Contains(logs.text(), "quoted conversation") {
		t.Error("the error's text reached the log")
	}

	// An error without a status is logged with status 0.
	run(scriptStep{err: errors.New("connection reset")})
	if got = waitFor(2); len(got) != 2 || got[1].Fields["status"] != float64(0) {
		t.Fatalf("warnings = %+v", got)
	}

	// A run that ends well logs no warning.
	run(scriptStep{turn: endTurn("done")})
	time.Sleep(50 * time.Millisecond)
	if n := len(logs.find("ai: run failed")); n != 2 {
		t.Errorf("warnings after a good run = %d, want 2", n)
	}
}
