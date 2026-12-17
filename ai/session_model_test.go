package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	admin "github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/gorilla/mux"
)

// listedResolver offers several model credentials, the first the default.
type listedResolver struct{ models []Credential }

func (l listedResolver) Model(_ context.Context, _, _, name string) (Credential, error) {
	for _, c := range l.models {
		if name == "" || c.Name == name {
			return c, nil
		}
	}
	return Credential{}, ErrNoCredential
}

func (l listedResolver) Models(context.Context, string, string) ([]Credential, error) {
	return l.models, nil
}

func (l listedResolver) Embedding(context.Context, string, string, string) (Credential, error) {
	return Credential{}, ErrNoCredential
}

func (l listedResolver) MCPServers(context.Context, string, string) ([]Credential, error) {
	return nil, nil
}

// namedProvider is a scripted provider with the name and model of its
// credential.
type namedProvider struct {
	*scriptedProvider
	name, model string
}

func (p namedProvider) Name() string  { return p.name }
func (p namedProvider) Model() string { return p.model }

// A conversation switches to another model credential of the same
// provider kind; an unknown one is 404. A session with no messages takes
// another kind too; one with messages answers 409 for it.
func TestSessionSwitchesModel(t *testing.T) {
	res := listedResolver{models: []Credential{
		{Name: "opus", ResourceType: ResourceTypeModel, Provider: ProviderAnthropic, Model: "claude-opus-5-5"},
		{Name: "haiku", ResourceType: ResourceTypeModel, Provider: ProviderAnthropic, Model: "claude-haiku-5-5"},
		{Name: "other", ResourceType: ResourceTypeModel, Provider: "openai", Model: "gpt-x"},
	}}
	factory := func(name string) ProviderFactory {
		return func(c Credential) (Provider, error) {
			return namedProvider{scriptedProvider: &scriptedProvider{}, name: name, model: c.Model}, nil
		}
	}
	store := NewMemorySessions()
	svc, err := NewService(ServiceOptions{
		Credentials: res,
		Providers:   map[string]ProviderFactory{ProviderAnthropic: factory("anthropic"), "openai": factory("openai")},
		Sessions:    store,
		Logger:      logger.NewLogger("test", "ai"),
	})
	if err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	id := admin.NewID(admin.IDConfig{Logger: logger.NewLogger("test", "id")})
	svc.Mount(router, "", func(next http.HandlerFunc) http.HandlerFunc { return id.Middleware(next).ServeHTTP })
	do := func(user, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer tok")
		r.Header.Set("X-Blackbox-AccountID", "ACCT")
		r.Header.Set("X-Blackbox-UserID", user)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, r)
		return rr
	}

	rr := do("alice", http.MethodPost, "/api/v1/ai/sessions", `{}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rr.Code, rr.Body.String())
	}
	var created Session
	_ = json.Unmarshal(rr.Body.Bytes(), &created)
	if created.Credential != "opus" || created.Model != "claude-opus-5-5" {
		t.Fatalf("created = %+v", created)
	}
	path := "/api/v1/ai/sessions/" + created.ID

	rr = do("alice", http.MethodPatch, path, `{"credential":"haiku"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("switch = %d %s", rr.Code, rr.Body.String())
	}
	var sum SessionSummary
	_ = json.Unmarshal(rr.Body.Bytes(), &sum)
	if sum.Credential != "haiku" || sum.Model != "claude-haiku-5-5" || sum.Provider != "anthropic" {
		t.Errorf("after switch = %+v", sum)
	}
	rr = do("alice", http.MethodGet, path, "")
	if !strings.Contains(rr.Body.String(), `"credential":"haiku"`) {
		t.Errorf("stored session: %s", rr.Body.String())
	}
	rr = do("alice", http.MethodGet, "/api/v1/ai/sessions", "")
	if !strings.Contains(rr.Body.String(), `"credential":"haiku"`) {
		t.Errorf("summary list carries the credential: %s", rr.Body.String())
	}

	if rr = do("alice", http.MethodPatch, path, `{"credential":"nope"}`); rr.Code != http.StatusNotFound {
		t.Errorf("unknown credential = %d %s", rr.Code, rr.Body.String())
	}
	// Still empty: the session takes the other kind, and back again.
	rr = do("alice", http.MethodPatch, path, `{"credential":"other"}`)
	_ = json.Unmarshal(rr.Body.Bytes(), &sum)
	if rr.Code != http.StatusOK || sum.Provider != "openai" || sum.Credential != "other" || sum.Model != "gpt-x" {
		t.Errorf("empty session, other provider = %d %s", rr.Code, rr.Body.String())
	}
	rr = do("alice", http.MethodPatch, path, `{"credential":"haiku"}`)
	_ = json.Unmarshal(rr.Body.Bytes(), &sum)
	if rr.Code != http.StatusOK || sum.Provider != "anthropic" {
		t.Errorf("empty session, back = %d %s", rr.Code, rr.Body.String())
	}

	// With a message, the conversation stays with its provider.
	stored, err := store.Get(context.Background(), "ACCT", "alice", created.ID)
	if err != nil {
		t.Fatal(err)
	}
	stored.Messages = append(stored.Messages, Message{Role: RoleUser, Text: "hello"})
	if err := store.Put(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	if rr = do("alice", http.MethodPatch, path, `{"credential":"other"}`); rr.Code != http.StatusConflict {
		t.Errorf("other provider = %d %s", rr.Code, rr.Body.String())
	}
	rr = do("alice", http.MethodGet, path, "")
	if !strings.Contains(rr.Body.String(), `"provider":"anthropic"`) || !strings.Contains(rr.Body.String(), `"credential":"haiku"`) {
		t.Errorf("a refused switch changed the session: %s", rr.Body.String())
	}
	// A title and a credential together.
	rr = do("alice", http.MethodPatch, path, `{"title":"t","credential":"opus"}`)
	_ = json.Unmarshal(rr.Body.Bytes(), &sum)
	if rr.Code != http.StatusOK || sum.Title != "t" || sum.Credential != "opus" {
		t.Errorf("both = %d %+v", rr.Code, sum)
	}
	// Another user's session stays theirs.
	if rr = do("bob", http.MethodPatch, path, `{"credential":"haiku"}`); rr.Code != http.StatusNotFound {
		t.Errorf("other user = %d", rr.Code)
	}
}
