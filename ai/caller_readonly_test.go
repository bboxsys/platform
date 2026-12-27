package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nkeys"
)

type policyTool struct {
	name     string
	readOnly bool
}

func (t policyTool) Name() string                 { return t.name }
func (t policyTool) Description() string          { return "" }
func (t policyTool) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t policyTool) ReadOnly() bool               { return t.readOnly }
func (t policyTool) Execute(context.Context, json.RawMessage) (Result, error) {
	return Result{}, nil
}

// A caller that reads only runs read-only tools and the host's named tools
// alone, with writes allowed or not: a write tool that reaches no checked
// route (a remote MCP server's) never runs for a viewer.
func TestAReadOnlyCallerRunsNoWriteTool(t *testing.T) {
	read, write := policyTool{"read", true}, policyTool{"write", false}
	for _, tc := range []struct {
		name        string
		caller      Caller
		tool        Tool
		allowWrites bool
		allowed     bool
		want        bool
	}{
		{"a user's write with writes on", Caller{}, write, true, false, true},
		{"a user's write with writes off", Caller{}, write, false, false, false},
		{"a viewer's write with writes on", Caller{ReadOnly: true}, write, true, false, false},
		{"a viewer's write with writes off", Caller{ReadOnly: true}, write, false, false, false},
		{"a viewer's read", Caller{ReadOnly: true}, read, false, false, true},
		{"a viewer's named tool (its own notes)", Caller{ReadOnly: true}, write, true, true, true},
		{"a user's named tool with writes off", Caller{}, write, false, true, true},
	} {
		if got := tc.caller.MayRun(tc.tool, tc.allowWrites, tc.allowed); got != tc.want {
			t.Errorf("%s: MayRun = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// serverTool is a tool of a remote MCP server; wrappedTool hides it the way
// a host's wrapper does.
type serverTool struct {
	policyTool
	server string
}

func (t serverTool) MCPServer() string { return t.server }

type wrappedTool struct{ Tool }

func (t wrappedTool) Unwrap() Tool { return t.Tool }

// readOnlyService is a service with writes on, a host write, a named tool
// and the tools of two MCP servers, one of which only writes. offered
// receives the tool names of each run.
func readOnlyService(t *testing.T) (*Service, *[]string) {
	t.Helper()
	offered := &[]string{}
	svc, err := NewService(ServiceOptions{
		Credentials: StaticCredentials{
			ModelCredential:      &Credential{Name: "m", Bearer: "k"},
			MCPServerCredentials: []Credential{{Name: "wiki"}, {Name: "tickets"}},
		},
		Providers: map[string]ProviderFactory{ProviderAnthropic: func(Credential) (Provider, error) {
			return toolNamesProvider{Provider: &scriptedProvider{steps: []scriptStep{{turn: endTurn("done")}}}, names: offered}, nil
		}},
		Sessions: NewMemorySessions(),
		Tools: func(context.Context, Caller) ([]Tool, error) {
			return []Tool{
				policyTool{"read", true}, policyTool{"write", false}, policyTool{"memory", false},
				wrappedTool{serverTool{policyTool{"wiki_look", true}, "wiki"}},
				serverTool{policyTool{"wiki_edit", false}, "wiki"},
				serverTool{policyTool{"tickets_close", false}, "tickets"},
			}, nil
		},
		AllowWrites: true,
		AllowTools:  []string{"memory"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, offered
}

// toolNamesProvider records the tools a run offers the model.
type toolNamesProvider struct {
	Provider
	names *[]string
}

func (p toolNamesProvider) Turn(ctx context.Context, in TurnInput, emit func(Event)) (*Turn, error) {
	*p.names = nil
	for _, d := range in.Tools {
		*p.names = append(*p.names, d.Name())
	}
	return p.Provider.Turn(ctx, in, emit)
}

// The model of a caller that reads only is offered the tools it may run and
// no other, after the host's own rewrite too; anyone else's all of them.
func TestAReadOnlyCallerIsOfferedOnlyWhatItMayRun(t *testing.T) {
	addWrite := func(tools []Tool) []Tool { return append(tools, policyTool{"added", false}) }
	for _, tc := range []struct {
		name     string
		readOnly bool
		want     string
	}{
		{"a user", false, "read write memory wiki_look wiki_edit tickets_close added"},
		{"a viewer", true, "read memory wiki_look"},
	} {
		svc, offered := readOnlyService(t)
		out, err := svc.Turn(context.Background(), Caller{AccountID: "A", UserID: "U", ReadOnly: tc.readOnly}, TurnRequest{Prompt: "hi", Tools: addWrite})
		if err != nil || out.Error != "" {
			t.Fatalf("%s: %v %s", tc.name, err, out.Error)
		}
		if got := sortedWords(strings.Join(*offered, " ")); got != sortedWords(tc.want) {
			t.Errorf("%s: offered %q, want %q", tc.name, got, sortedWords(tc.want))
		}
	}
}

// Status names what a run offers: for a caller that reads only, no write
// tool and no server without a tool for it.
func TestStatusOfAReadOnlyCaller(t *testing.T) {
	svc, _ := readOnlyService(t)
	for _, tc := range []struct {
		name           string
		roles          []string
		tools, servers string
	}{
		{"a user", []string{"user"}, "memory read tickets_close wiki_edit wiki_look write", "wiki tickets"},
		{"a viewer", []string{"viewer"}, "memory read wiki_look", "wiki"},
	} {
		st := statusAs(t, svc, tc.roles)
		if got := strings.Join(st.Tools, " "); got != tc.tools {
			t.Errorf("%s: tools = %q, want %q", tc.name, got, tc.tools)
		}
		if got := strings.Join(st.MCPServers, " "); got != tc.servers {
			t.Errorf("%s: servers = %q, want %q", tc.name, got, tc.servers)
		}
	}
}

// statusAs asks the status route through the platform's own middleware, as
// a user whose token carries roles.
func statusAs(t *testing.T, svc *Service, roles []string) Status {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	account, err := kp.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	u, _, err := user.NewUser(&user.UserConfig{AccountID: account, Email: "someone@example.com", Password: "pw", Roles: roles}, kp)
	if err != nil {
		t.Fatal(err)
	}
	token, err := user.NewUserToken(u, 5, kp)
	if err != nil {
		t.Fatal(err)
	}
	l := logger.NewLogger("test", "ai")
	auth := client.NewAuth(client.AuthConfig{Logger: l, TrustedAccounts: []string{account}})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Blackbox-AccountID", account)
	r.Header.Set("Authorization", "Bearer "+token.String())
	rr := httptest.NewRecorder()
	id := client.NewID(client.IDConfig{Logger: l})
	id.Middleware(auth.Bearer(svc.Status)).ServeHTTP(rr, r)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rr.Code, rr.Body.String())
	}
	var st Status
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func sortedWords(s string) string {
	words := strings.Fields(s)
	sort.Strings(words)
	return strings.Join(words, " ")
}

// A write named in AllowWriteTools runs with AllowWrites off for a caller
// that may write, and for no one else; a write that is not named stays
// refused. A tool in AllowTools runs for everyone, as before.
func TestAllowWriteToolsOpensTheNamedWritesToThoseWhoMayWrite(t *testing.T) {
	svc := &Service{opts: ServiceOptions{AllowTools: []string{"memory"}, AllowWriteTools: []string{"draft"}}}
	user, viewer := Caller{}, Caller{ReadOnly: true}
	for _, tc := range []struct {
		tool         policyTool
		user, viewer bool
	}{
		{policyTool{"read", true}, true, true},
		{policyTool{"memory", false}, true, true},
		{policyTool{"draft", false}, true, false},
		{policyTool{"delete", false}, false, false},
	} {
		if got := svc.mayRun(user, tc.tool); got != tc.user {
			t.Errorf("%s for a user = %v, want %v", tc.tool.Name(), got, tc.user)
		}
		if got := svc.mayRun(viewer, tc.tool); got != tc.viewer {
			t.Errorf("%s for a viewer = %v, want %v", tc.tool.Name(), got, tc.viewer)
		}
	}
	names := func(tools []Tool) string {
		var out []string
		for _, tool := range tools {
			out = append(out, tool.Name())
		}
		return strings.Join(out, " ")
	}
	all := []Tool{policyTool{"read", true}, policyTool{"memory", false}, policyTool{"draft", false}, policyTool{"delete", false}}
	if got := names(svc.offered(viewer, all)); got != "read memory" {
		t.Errorf("a viewer is offered %q", got)
	}
}

func TestServiceAllowWriteTools(t *testing.T) {
	h := newServiceHarness(t)
	for _, tc := range []struct {
		name   string
		allow  []string
		denied bool
	}{
		{"named", []string{"write"}, false},
		{"another named", []string{"other"}, true},
	} {
		h.svc.opts.AllowWriteTools = tc.allow
		session := h.newSession()
		h.provider.steps = []scriptStep{{turn: toolUseTurn(call("c1", "write", `{}`))}, {turn: endTurn("ok")}}
		rr := h.do("alice", http.MethodPost, "/api/v1/ai/sessions/"+session.ID+"/messages", `{"content":"write"}`)
		events, _ := parseSSE(t, rr.Body.String())
		results := 0
		for _, e := range events {
			if e.Type == EventToolResult {
				results++
				if e.Result.Denied != tc.denied {
					t.Errorf("%s: denied = %v, want %v", tc.name, e.Result.Denied, tc.denied)
				}
			}
		}
		if results != 1 {
			t.Errorf("%s: %d tool results, want 1", tc.name, results)
		}
	}
}
