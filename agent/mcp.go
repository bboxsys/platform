package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os/signal"
	"reflect"
	"sync"
	"syscall"

	"github.com/bboxsys/platform/natsapi"
	"github.com/spf13/cobra"
)

// The MCP bridge: an MCP client on the agent's host starts `mcp` as a server
// on standard input and output, and each message goes to a service's
// streamable HTTP endpoint with the agent's identity. The client is given no
// token, so none can be used elsewhere, and none runs out under it.

const (
	// mcpMessageLimit bounds one message, each way.
	mcpMessageLimit = 16 << 20
	// mcpRequests is how many requests are under way at once at most.
	mcpRequests = 16

	mcpSessionHeader  = "Mcp-Session-Id"
	mcpProtocolHeader = "MCP-Protocol-Version"
	mcpMethodHeader   = "Mcp-Method"
	mcpNameHeader     = "Mcp-Name"
	// mcpStatelessProtocol is the first protocol version without an
	// initialize: each message names its version, and the headers repeat
	// what it is about.
	mcpStatelessProtocol = "2026-07-28"

	// The JSON-RPC errors the bridge answers itself.
	rpcParseError = -32700
	rpcNotSent    = -32000
)

func (a *app) newMCPCmd() *cobra.Command {
	var address, audience string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "serve a service's MCP endpoint on standard input and output, as the agent",
		Long: `is an MCP server on standard input and output for an MCP client on this
host: each message is sent to the MCP endpoint --url names (streamable
HTTP), as this agent, and the answers are written back. The client is given
no token. With --audience NAME the endpoint is sent a token that is good at
the service NAME alone, and never the agent's own; without one it is sent
the agent's own.

The agent's configuration is read at each request, so that a renewal by the
running agent is seen. The command ends when standard input does.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if u, err := url.Parse(address); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				return errors.New("--url is the https URL of an MCP endpoint")
			}
			if audience != "" && !audienceName.MatchString(audience) {
				return errors.New("--audience is the name of a service in a token: lower-case letters, digits and underscores")
			}
			b, err := a.newMCPBridge(address, audience)
			if err != nil {
				return err
			}
			b.out = cmd.OutOrStdout()
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return b.serve(ctx, cmd.InOrStdin())
		},
	}
	cmd.Flags().StringVar(&address, "url", "", "the MCP endpoint, https://HOST:PORT/mcp")
	cmd.Flags().StringVar(&audience, "audience", "", "send a token that is good at this service alone, by its name in tokens")
	return cmd
}

// mcpBridge passes the messages of one MCP client on.
type mcpBridge struct {
	url     string
	account string
	client  *http.Client
	// token is what the next request carries.
	token func(ctx context.Context) (string, error)

	outMu sync.Mutex
	out   io.Writer

	// session and protocol are what the endpoint answered to initialize,
	// sent with every request after it.
	mu                sync.Mutex
	session, protocol string
}

func (a *app) newMCPBridge(address, audience string) (*mcpBridge, error) {
	cfg, err := a.loadAgentConfig()
	if err != nil {
		return nil, err
	}
	s := &session{a: a}
	s.set(cfg)
	client, err := a.httpClient(cfg.CA, "")
	if err != nil {
		return nil, err
	}
	// A tool may take as long as the client waits for it, and what is sent
	// goes to the endpoint named and nowhere else.
	client.Timeout = 0
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	b := &mcpBridge{url: address, account: cfg.AccountID, client: client}
	// The running agent renews the JWT in the file.
	reload := func() error {
		now, err := a.loadAgentConfig()
		if err != nil {
			return errors.New("the agent's configuration cannot be read")
		}
		if now.AccountID != cfg.AccountID {
			return errors.New("the agent was paired with another account; start this command again")
		}
		s.set(now)
		return nil
	}
	b.token = func(context.Context) (string, error) {
		err := reload()
		return s.token(), err
	}
	if audience != "" {
		l, err := s.adminOverHTTPS()
		if err != nil {
			return nil, err
		}
		tokens := newServiceTokens(l)
		b.token = func(ctx context.Context) (string, error) {
			if err := reload(); err != nil {
				return "", err
			}
			return tokens.token(ctx, audience)
		}
	}
	return b, nil
}

// serve reads one message a line until in or ctx ends, and waits for the
// answers under way. Notifications and the first request go in their order;
// the requests after it do not wait for each other.
func (b *mcpBridge) serve(ctx context.Context, in io.Reader) error {
	lines, failed := make(chan []byte), make(chan error, 1)
	go func() {
		defer close(lines)
		r := bufio.NewReader(in)
		for {
			line, err := readLine(r)
			if len(bytes.TrimSpace(line)) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					failed <- err
				}
				return
			}
		}
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, mcpRequests)
	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if !ok {
				select {
				case err := <-failed:
					return err
				default:
					return nil
				}
			}
			var m rpcMessage
			if json.Unmarshal(line, &m) != nil {
				b.fail(nil, rpcParseError, "one JSON-RPC message a line")
				continue
			}
			if !m.request() || m.Method == "initialize" {
				b.pass(ctx, m, line)
				continue
			}
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return nil
			}
			wg.Go(func() {
				defer func() { <-slots }()
				b.pass(ctx, m, line)
			})
		}
	}
}

// readLine reads one line, without its end.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > mcpMessageLimit {
			return nil, errors.New("a message is too long")
		}
		line = append(line, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return bytes.TrimRight(line, "\r\n"), err
		}
	}
}

// rpcMessage is what the bridge reads of a JSON-RPC message.
type rpcMessage struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

func (m rpcMessage) hasID() bool   { return len(m.ID) > 0 && !bytes.Equal(m.ID, []byte("null")) }
func (m rpcMessage) request() bool { return m.Method != "" && m.hasID() }

// sameID reports whether two messages have the same id, however each spells
// it.
func (m rpcMessage) sameID(o rpcMessage) bool {
	var a, b any
	return json.Unmarshal(m.ID, &a) == nil && json.Unmarshal(o.ID, &b) == nil && reflect.DeepEqual(a, b)
}

// pass sends one message and writes what is answered. A request always gets
// an answer: one the endpoint does not give is the bridge's own error, which
// quotes nothing that was sent or answered.
func (b *mcpBridge) pass(ctx context.Context, m rpcMessage, line []byte) {
	answered, err := b.send(ctx, m, line)
	if ctx.Err() != nil || answered || !m.request() {
		return
	}
	why := "the service gave no answer"
	if err != nil {
		why = err.Error()
	}
	b.fail(m.ID, rpcNotSent, why)
}

func (b *mcpBridge) send(ctx context.Context, m rpcMessage, line []byte) (answered bool, err error) {
	token, err := b.token(ctx)
	if err != nil {
		return false, fmt.Errorf("nothing was sent: no token for the service: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, bytes.NewReader(line))
	if err != nil {
		return false, errors.New("nothing was sent: the request cannot be made")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(natsapi.HeaderAccountID, b.account)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	b.setHeaders(req.Header, m)
	resp, err := b.client.Do(req)
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return false, errors.New("the service's certificate is not one the agent trusts for the address of --url")
	}
	if err != nil {
		return false, errors.New("the service does not answer")
	}
	defer resp.Body.Close()
	take := func(data []byte) {
		if b.relay(m, data, resp.Header.Get(mcpSessionHeader)) {
			answered = true
		}
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK {
		// The endpoint's own JSON-RPC error is the client's to read: it says
		// which protocol versions there are.
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if kind == "application/json" {
			take(data)
		}
		if answered || resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
			return answered, nil
		}
		return false, fmt.Errorf("the service answered %d", resp.StatusCode)
	}
	if kind == "text/event-stream" {
		err = readEvents(resp.Body, take)
	} else {
		var data []byte
		if data, err = io.ReadAll(io.LimitReader(resp.Body, mcpMessageLimit+1)); err == nil && len(data) > mcpMessageLimit {
			err = errors.New("too long")
		}
		if err == nil {
			take(data)
		}
	}
	if err != nil {
		return answered, errors.New("the service's answer ended early or is too long")
	}
	return answered, nil
}

// setHeaders sets what the protocol wants beside the body. A client that
// speaks a version without an initialize names it in each message. The
// headers a tool's schema asks for (Mcp-Param-*) are not sent.
func (b *mcpBridge) setHeaders(h http.Header, m rpcMessage) {
	var params struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
		Meta struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
	}
	_ = json.Unmarshal(m.Params, &params)
	b.mu.Lock()
	session, version := b.session, b.protocol
	b.mu.Unlock()
	if params.Meta.Version != "" {
		version = params.Meta.Version
	}
	if session != "" {
		h.Set(mcpSessionHeader, session)
	}
	if version != "" {
		h.Set(mcpProtocolHeader, version)
	}
	if version < mcpStatelessProtocol || m.Method == "" {
		return
	}
	h.Set(mcpMethodHeader, m.Method)
	switch m.Method {
	case "tools/call", "prompts/get":
		h.Set(mcpNameHeader, params.Name)
	case "resources/read":
		h.Set(mcpNameHeader, params.URI)
	}
}

// relay writes one message of the endpoint, and reports whether it answers m:
// a response to a POST is of the request it carried. An error without an id is
// given the request's, or the client would wait on; a response to another
// request is not passed on.
func (b *mcpBridge) relay(m rpcMessage, data []byte, session string) bool {
	var got rpcMessage
	if json.Unmarshal(data, &got) != nil || got.Version == "" {
		return false
	}
	answers := got.Method == "" && m.request()
	if answers && !got.hasID() && len(got.Error) > 0 {
		data, _ = json.Marshal(map[string]any{"jsonrpc": got.Version, "id": m.ID, "error": got.Error})
	} else if answers && !got.sameID(m) {
		return false
	}
	if answers && m.Method == "initialize" {
		var result struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(got.Result, &result)
		b.mu.Lock()
		b.session, b.protocol = session, result.ProtocolVersion
		b.mu.Unlock()
	}
	b.write(data)
	return answers
}

// fail answers a request in the endpoint's place; id is null without one.
func (b *mcpBridge) fail(id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
	b.write(data)
}

// write writes one message as one line.
func (b *mcpBridge) write(data []byte) {
	var line bytes.Buffer
	if json.Compact(&line, data) != nil {
		return
	}
	line.WriteByte('\n')
	b.outMu.Lock()
	defer b.outMu.Unlock()
	b.out.Write(line.Bytes())
}

// readEvents reads an event stream to its end and hands on the data of each
// event.
func readEvents(r io.Reader, take func([]byte)) error {
	var (
		in   = bufio.NewReader(r)
		data []byte
	)
	for {
		line, err := readLine(in)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if len(data)+len(value) > mcpMessageLimit {
				return errors.New("a message is too long")
			}
			data = append(append(data, bytes.TrimPrefix(value, []byte(" "))...), '\n')
		}
		if len(line) == 0 && len(data) > 0 {
			take(data)
			data = nil
		}
		if err != nil {
			return nil
		}
	}
}
