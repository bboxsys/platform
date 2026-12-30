package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/mcp"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpEndpoint is a service's /mcp: it records the bearer of each request
// and takes it to its handler.
type mcpEndpoint struct {
	url string
	mu  sync.Mutex
	// sent are the bearers and headers of the requests.
	sent []http.Header
}

func newMCPEndpoint(t *testing.T, pki *testPKI, h http.Handler) *mcpEndpoint {
	t.Helper()
	e := &mcpEndpoint{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.sent = append(e.sent, r.Header.Clone())
		e.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	srv.TLS = pki.serverTLS()
	srv.StartTLS()
	t.Cleanup(srv.Close)
	e.url = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) + "/mcp"
	return e
}

func (e *mcpEndpoint) headers() []http.Header {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]http.Header(nil), e.sent...)
}

// An MCP client that speaks to the command does a service's tools as the
// agent. The endpoint is sent a token made for it alone, or without
// --audience the agent's own; what the client reads holds neither.
func TestAnMCPClientActsAsTheAgentAndIsGivenNoToken(t *testing.T) {
	echo := ai.NewTool("echo", "Echo", json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`), true,
		func(_ context.Context, in json.RawMessage) (ai.Result, error) {
			return ai.Result{Content: string(in)}, nil
		})
	for _, audience := range []string{"library_service", ""} {
		t.Run("audience "+audience, func(t *testing.T) {
			pki := newTestPKI(t)
			f := newFakeAdmin(t, pki)
			f.setAudiences("library_service")
			e := newMCPEndpoint(t, pki, mcp.HandlerWithInfo("library", "1", func(*http.Request) ([]ai.Tool, error) { return []ai.Tool{echo}, nil }))
			dir := t.TempDir()
			f.writeConfig(filepath.Join(MemberDir(dir, "reader"), "blackbox-agent.json"))

			fromClient, toBridge := io.Pipe()
			fromBridge, toClient := io.Pipe()
			var said bytes.Buffer
			ended := make(chan error, 1)
			go func() {
				root, _ := newCommand(Options{Name: "test-agent"})
				root.SetIn(fromClient)
				root.SetOut(io.MultiWriter(&said, toClient))
				root.SetErr(io.Discard)
				root.SetArgs([]string{"--config-dir", dir, "--agent", "reader", "mcp", "--url", e.url, "--audience", audience})
				ended <- root.ExecuteContext(t.Context())
				toClient.Close()
			}()
			client := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
			cs, err := client.Connect(t.Context(), &sdk.IOTransport{Reader: fromBridge, Writer: toBridge}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for i := range 2 * mcpRequests {
				wg.Go(func() {
					text := fmt.Sprintf("line one\nnumber %d", i)
					res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "echo", Arguments: map[string]string{"text": text}})
					if err != nil || len(res.Content) != 1 || !strings.Contains(res.Content[0].(*sdk.TextContent).Text, fmt.Sprintf("number %d", i)) {
						t.Errorf("call %d: %+v %v", i, res, err)
					}
				})
			}
			wg.Wait()
			if err := cs.Close(); err != nil {
				t.Error(err)
			}
			toBridge.Close()
			if err := <-ended; err != nil {
				t.Errorf("the command ended with %v", err)
			}

			sent := e.headers()
			for _, h := range sent {
				bearer := strings.TrimPrefix(h.Get("Authorization"), "Bearer ")
				claims, err := user.ValidateBoundToken(bearer, f.accountID)
				if err != nil || claims.Audience != audience || claims.Subject != f.publicKey || h.Get(natsapi.HeaderAccountID) != f.accountID {
					t.Fatalf("the endpoint was sent %+v (%v)", claims, err)
				}
				if strings.Contains(said.String(), bearer) {
					t.Error("the client was given the token")
				}
			}
			if len(sent) < 2*mcpRequests {
				t.Errorf("%d requests", len(sent))
			}
			if n := len(f.callsTo(serviceTokenPath)); audience != "" && n != 1 || audience == "" && n != 0 {
				t.Errorf("%d exchanges", n)
			}
		})
	}
}

// bridge runs the command over lines and answers what it wrote, by line.
func bridge(t *testing.T, dir, url, audience string, lines ...string) []string {
	t.Helper()
	root, _ := newCommand(Options{Name: "test-agent"})
	var out bytes.Buffer
	root.SetIn(strings.NewReader(strings.Join(lines, "\n")))
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--config-dir", dir, "mcp", "--url", url, "--audience", audience})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(out.String()), "\n")
}

// A request always gets one answer: the endpoint's, its JSON-RPC error of
// any status, or the bridge's own error, which quotes neither what was sent
// nor what was answered. A notification gets none.
func TestTheMCPBridgeAnswersEveryRequest(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.setAudiences("library_service")
	elsewhere := newMCPEndpoint(t, pki, http.NotFoundHandler())
	e := newMCPEndpoint(t, pki, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m rpcMessage
		json.NewDecoder(r.Body).Decode(&m)
		switch m.Method {
		case "initialize":
			w.Header().Set(mcpSessionHeader, "session-1")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\n \"id\":%s,\"result\":{\"protocolVersion\":\"2025-06-18\"}}", m.ID)
		case "events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, ": a comment\r\nevent: message\r\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\r\n\r\nid: 7\ndata: {\"jsonrpc\":\"2.0\",\ndata: \"id\":%s,\"result\":{}}\n\n", m.ID)
		case "versions":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32004,"message":"no such version"}}`, m.ID)
		case "nameless":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"not taken"}}`)
		case "another's":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":99,"result":{}}`)
		case "respelled":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"jsonrpc":"2.0","id":"a/b","result":{}}`)
		case "refused":
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "secret words"})
		case "moved":
			http.Redirect(w, r, elsewhere.url, http.StatusTemporaryRedirect)
		case "cut":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"jsonrpc\"")
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))

	ask := func(line, want string) {
		t.Helper()
		if got := bridge(t, dir, e.url, "library_service", line); strings.Join(got, "|") != want {
			t.Errorf("%s:\n%s\nwant\n%s", line, strings.Join(got, "|"), want)
		}
	}
	own := func(id, message string) string {
		return `{"error":{"code":-32000,"message":"` + message + `"},"id":` + id + `,"jsonrpc":"2.0"}`
	}
	ask(`{"jsonrpc":"2.0","id":1,"method":"events"}`, `{"jsonrpc":"2.0","method":"notifications/progress"}|{"jsonrpc":"2.0","id":1,"result":{}}`)
	ask(`{"jsonrpc":"2.0","id":"a","method":"versions"}`, `{"jsonrpc":"2.0","id":"a","error":{"code":-32004,"message":"no such version"}}`)
	// An error that names no request is of the one that was sent, and an
	// answer to another is none.
	ask(`{"jsonrpc":"2.0","id":6,"method":"nameless"}`, `{"error":{"code":-32600,"message":"not taken"},"id":6,"jsonrpc":"2.0"}`)
	ask(`{"jsonrpc":"2.0","id":7,"method":"another's"}`, own("7", "the service gave no answer"))
	ask(`{"jsonrpc":"2.0","id":"a\/b","method":"respelled"}`, `{"jsonrpc":"2.0","id":"a/b","result":{}}`)
	ask(`{"jsonrpc":"2.0","id":2,"method":"refused"}`, own("2", "the service answered 403"))
	ask(`{"jsonrpc":"2.0","id":3,"method":"moved"}`, own("3", "the service answered 307"))
	ask(`{"jsonrpc":"2.0","id":4,"method":"cut"}`, own("4", "the service gave no answer"))
	ask(`{"jsonrpc":"2.0","id":5,"method":"other"}`, own("5", "the service gave no answer"))
	ask(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, "")
	ask(`not JSON`, `{"error":{"code":-32700,"message":"one JSON-RPC message a line"},"id":null,"jsonrpc":"2.0"}`)
	if n := len(elsewhere.headers()); n != 0 {
		t.Errorf("a redirect was followed %d times", n)
	}

	// An address the certificate is not for says so.
	stranger := newMCPEndpoint(t, newTestPKI(t), http.NotFoundHandler())
	if got := bridge(t, dir, stranger.url, "library_service", `{"jsonrpc":"2.0","id":1,"method":"events"}`); !strings.Contains(got[0], "certificate") || len(stranger.headers()) != 0 {
		t.Errorf("a certificate of another authority: %q", got)
	}

	// What initialize answered goes with the messages after it, and a
	// message that names its own version is sent with its headers.
	before := len(e.headers())
	bridge(t, dir, e.url, "library_service", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, `{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
	sent := e.headers()[before:]
	if len(sent) != 3 || sent[0].Get(mcpSessionHeader) != "" || sent[0].Get(mcpProtocolHeader) != "" ||
		sent[1].Get(mcpSessionHeader) != "session-1" || sent[1].Get(mcpProtocolHeader) != "2025-06-18" || sent[1].Get(mcpMethodHeader) != "" ||
		sent[2].Get(mcpProtocolHeader) != "2026-07-28" || sent[2].Get(mcpMethodHeader) != "tools/call" || sent[2].Get(mcpNameHeader) != "echo" {
		t.Errorf("sent %+v", sent)
	}

	// Without a token for the service nothing is sent, and the agent's own
	// does not go in its place.
	before = len(e.headers())
	f.setAudiences()
	if got := bridge(t, dir, e.url, "library_service", `{"jsonrpc":"2.0","id":1,"method":"events"}`); len(got) != 1 || !strings.Contains(got[0], "nothing was sent") || !strings.Contains(got[0], "404") {
		t.Errorf("without a token: %q", got)
	}
	if n := len(e.headers()); n != before {
		t.Error("a request without a token was sent")
	}
}

// The command reads the JWT that the running agent renewed.
func TestTheMCPBridgeFollowsARenewal(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	dir := t.TempDir()
	file := filepath.Join(dir, "blackbox-agent.json")
	f.writeConfig(file)
	_, a := newCommand(Options{Name: "test-agent"})
	a.configFile = file
	b, err := a.newMCPBridge("https://localhost/mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := b.token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw := readFile(t, file)
	os.WriteFile(file, []byte(strings.Replace(raw, first, "another-jwt", 1)), 0o600)
	if got, err := b.token(t.Context()); err != nil || got != "another-jwt" {
		t.Errorf("after a renewal: %v", err)
	}
	os.Remove(file)
	if _, err := b.token(t.Context()); err == nil || strings.Contains(err.Error(), dir) {
		t.Errorf("without a configuration: %v", err)
	}
}
