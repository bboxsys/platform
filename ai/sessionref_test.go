package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A session's ref ties it to a thing of the host's: it is stored, listed,
// filtered on, moved, and seen by the host's Tools during a run; a
// message's context reaches the model and not the display text.
func TestSessionRefAndContext(t *testing.T) {
	h := newServiceHarness(t)
	var seen []string
	h.svc.opts.Tools = func(ctx context.Context, c Caller) ([]Tool, error) {
		seen = append(seen, SessionRef(ctx))
		return nil, nil
	}
	h.resolver.setModel(&Credential{Name: "claude", Provider: ProviderAnthropic, Bearer: "sk"})
	rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions", `{"title":"Note: plan","ref":"note:abc"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rr.Code, rr.Body.String())
	}
	var noted Session
	_ = json.Unmarshal(rr.Body.Bytes(), &noted)
	if noted.Ref != "note:abc" {
		t.Fatalf("ref = %q", noted.Ref)
	}
	h.do("alice", http.MethodPost, "/api/v1/ai/sessions", `{"title":"other"}`)
	if rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions", `{"ref":"bad\u0007ref"}`); rr.Code != http.StatusBadRequest {
		t.Errorf("a ref with a control character = %d", rr.Code)
	}

	var list []SessionSummary
	_ = json.Unmarshal(h.do("alice", http.MethodGet, "/api/v1/ai/sessions?ref=note:abc", "").Body.Bytes(), &list)
	if len(list) != 1 || list[0].ID != noted.ID || list[0].Ref != "note:abc" {
		t.Fatalf("list by ref = %+v", list)
	}
	_ = json.Unmarshal(h.do("alice", http.MethodGet, "/api/v1/ai/sessions", "").Body.Bytes(), &list)
	if len(list) != 2 {
		t.Errorf("list = %+v", list)
	}

	h.provider.mu.Lock()
	h.provider.steps = []scriptStep{{turn: endTurn("done")}}
	h.provider.mu.Unlock()
	body := `{"content":"tighten the intro","context":"Title: Plan\n\nThe draft body."}`
	if rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+noted.ID+"/messages", body); rr.Code != http.StatusOK {
		t.Fatalf("send = %d %s", rr.Code, rr.Body.String())
	}
	if len(seen) == 0 || seen[len(seen)-1] != "note:abc" {
		t.Errorf("the run's Tools saw ref %v", seen)
	}
	var got Session
	_ = json.Unmarshal(h.do("alice", http.MethodGet, "/api/v1/ai/sessions/"+noted.ID, "").Body.Bytes(), &got)
	if len(got.Messages) == 0 || got.Messages[0].Text != "tighten the intro" {
		t.Fatalf("display text = %+v", got.Messages)
	}
	if c := string(got.Messages[0].Content); !strings.Contains(c, "The draft body.") || !strings.Contains(c, `\u003ccontext\u003e`) {
		t.Errorf("the context must reach the model: %s", c)
	}
	big := `{"content":"x","context":"` + strings.Repeat("a", MaxContextBytes+1) + `"}`
	if rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+noted.ID+"/messages", big); rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("a context too large = %d", rr.Code)
	}

	rr = h.do("alice", http.MethodPatch, "/api/v1/ai/sessions/"+noted.ID, `{"ref":"note:def"}`)
	var sum SessionSummary
	_ = json.Unmarshal(rr.Body.Bytes(), &sum)
	if rr.Code != http.StatusOK || sum.Ref != "note:def" {
		t.Errorf("move = %d %s", rr.Code, rr.Body.String())
	}
}
