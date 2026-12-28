// Package anthropic is the ai.Provider on the official Anthropic SDK. It
// runs one streamed Messages request per turn, stores the response content
// blocks verbatim as the session's native history, and enables server-side
// compaction so the harness never has to rewrite earlier turns.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/shared/constant"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/logger"
)

const (
	// DefaultModel is used when the credential names none.
	DefaultModel = "claude-opus-5-5"
	// DefaultMaxTokens is the output cap when neither the options nor the
	// credential set one.
	DefaultMaxTokens = 16000
	// DefaultEffort is the reasoning effort when neither the options nor
	// the credential set one.
	DefaultEffort = "medium"
	// MemoryToolName is the tool name sent as the native memory tool.
	MemoryToolName = "memory"
)

// Options tunes the provider. The zero value is the recommended setup:
// medium effort, 16000 output tokens, compaction on, fallbacks off.
type Options struct {
	// Effort is the reasoning effort (low, medium, high, xhigh, max). It
	// overrides the credential's ai_effort tag; empty means that tag or
	// DefaultEffort.
	Effort string
	// MaxTokens caps output tokens per turn; zero means the credential's
	// ai_max_output tag or DefaultMaxTokens.
	MaxTokens int
	// Fallbacks enables server-side refusal fallbacks (fallbacks: "default").
	Fallbacks bool
	// DisableCompaction turns off server-side compaction, which is on by
	// default. Without it a long session eventually overflows the window.
	DisableCompaction bool
	// CacheConversation adds a second cache breakpoint, a top-level
	// cache_control the API applies to the last cacheable block, so each
	// call of a turn reads the conversation so far from the cache rather
	// than only the system prompt and tools. Off by default. Through the
	// model gateway to Bedrock or Vertex the gateway moves it onto the last
	// content block. When the step since the previous call adds more blocks
	// than the cache looks back over (conversationLookback), a third
	// breakpoint marks where the previous call ended, so the next call
	// still reads it.
	CacheConversation bool
	// HTTPClient replaces the SDK's default transport, for tests and proxies.
	HTTPClient *http.Client
	// GatewayToken, when set, makes the provider a client of the
	// platform's model gateway (ai/gateway), whose POST /v1/messages is the
	// Messages API passed through: the credential's Endpoint is the
	// gateway's /v1 base (the provider posts to {Endpoint}/messages), its
	// Model a gateway alias of type messages, and GatewayToken returns the
	// bearer of each request, a platform identity token sent as
	// Authorization: Bearer. It is called for every request, retries
	// included, so a renewed token is used from the next request on. The
	// credential's Bearer is not used, and the SDK's environment
	// credentials (ANTHROPIC_API_KEY and the like) are never read. Its
	// error must not carry a token.
	GatewayToken func(ctx context.Context) (string, error)
	// GatewayCost, with GatewayToken, reads the cost the gateway puts in
	// each answer's usage (cost_micros) into Turn.Usage.CostMicros, and
	// marks it Usage.CostReported; ReportsCost is then true
	// (ai.CostReporter). ai/instance sets it for every gateway. Whether
	// that cost stays on the run's record is GatewayLocal's question. Off,
	// the cost is not read.
	GatewayCost bool
	// GatewayLocal, with GatewayCost, says the gateway is this
	// deployment's own, whose usage store holds the gateway's records:
	// the cost is still read (ReportsCost) so a RunMeter can hold it, but
	// GatewayCost reports false, so the run's record leaves the cost to
	// the gateway's.
	GatewayLocal bool
	// GatewayAttribution, with GatewayToken, sends ai.GatewayCallerHeaders
	// of the turn's context with every request to the gateway. Off, no
	// such header is sent.
	GatewayAttribution bool
	// Logger receives debug lines; nil is silent.
	Logger *logger.Logger
}

// Provider is an ai.Provider for one credential.
type Provider struct {
	client    anthropic.Client
	model     string
	effort    string
	maxTokens int
	opts      Options
}

// New builds a provider from a resolved model credential. The credential's
// Bearer is the API key, Endpoint (when set) the base URL, and Model the
// model id. With Options.GatewayToken the provider calls the model
// gateway instead (see there).
func New(cred ai.Credential, opts Options) (*Provider, error) {
	var ro []option.RequestOption
	if opts.GatewayToken != nil {
		gw, err := gatewayOptions(cred, opts.GatewayToken, opts.GatewayAttribution)
		if err != nil {
			return nil, err
		}
		ro = gw
	} else {
		if cred.Bearer == "" {
			return nil, errors.New("anthropic: credential has no bearer")
		}
		ro = []option.RequestOption{option.WithAPIKey(cred.Bearer)}
		if cred.Endpoint != "" {
			ro = append(ro, option.WithBaseURL(cred.Endpoint))
		}
	}
	if opts.HTTPClient != nil {
		ro = append(ro, option.WithHTTPClient(opts.HTTPClient))
	}
	p := &Provider{
		client: anthropic.NewClient(ro...),
		model:  cred.Model,
		opts:   opts,
	}
	if p.model == "" {
		p.model = DefaultModel
	}
	p.effort = opts.Effort
	if p.effort == "" {
		p.effort = cred.Tag(ai.TagEffort)
	}
	if p.effort == "" {
		p.effort = DefaultEffort
	}
	p.maxTokens = opts.MaxTokens
	if p.maxTokens <= 0 {
		p.maxTokens = cred.IntTag(ai.TagMaxOutput, DefaultMaxTokens)
	}
	return p, nil
}

// gatewayOptions are the client options of a gateway client: no
// environment credentials, the gateway's root as the SDK's base (the SDK
// adds /v1/messages), and the bearer set on every request from token, with
// the caller's headers beside it when attribution is on.
func gatewayOptions(cred ai.Credential, token func(context.Context) (string, error), attribution bool) ([]option.RequestOption, error) {
	base := strings.TrimRight(strings.TrimSpace(cred.Endpoint), "/")
	u, err := url.Parse(base)
	if base == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("anthropic: the gateway endpoint must be an http or https URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("anthropic: the gateway endpoint must not carry user info, a query or a fragment")
	}
	if !strings.HasSuffix(u.Path, "/v1") {
		return nil, errors.New("anthropic: the gateway endpoint must be its /v1 base")
	}
	if cred.Model == "" {
		return nil, errors.New("anthropic: a gateway credential must name the alias as its model")
	}
	root := strings.TrimSuffix(base, "/v1") + "/"
	// The SDK runs its middleware on every attempt, so a retry carries the
	// same headers, with the context of the call.
	bearer := func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		tok, err := token(req.Context())
		if err != nil {
			return nil, fmt.Errorf("anthropic: gateway token: %w", err)
		}
		if tok == "" {
			return nil, errors.New("anthropic: gateway token: empty")
		}
		req.Header.Del("X-Api-Key")
		req.Header.Set("Authorization", "Bearer "+tok)
		if attribution {
			for name, v := range ai.GatewayCallerHeaders(req.Context()) {
				req.Header.Set(name, v)
			}
		}
		return next(req)
	}
	return []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(root),
		option.WithMiddleware(bearer),
	}, nil
}

// ViaGateway reports whether the provider calls the model gateway
// (Options.GatewayToken), so the service's usage record leaves the cost
// to the gateway (ai.GatewayRouted).
func (p *Provider) ViaGateway() bool { return p.opts.GatewayToken != nil }

var _ ai.GatewayRouted = (*Provider)(nil)

// GatewayCost reports whether the provider reads the cost another
// deployment's gateway puts in its answers (Options.GatewayCost with
// Options.GatewayToken), so the service's usage record keeps it
// (ai.GatewayCosted).
func (p *Provider) GatewayCost() bool {
	return p.ReportsCost() && !p.opts.GatewayLocal
}

// ReportsCost reports whether the provider reads the cost of its calls
// from the gateway's answers (ai.CostReporter): Options.GatewayCost with
// GatewayToken, whichever deployment the gateway belongs to.
func (p *Provider) ReportsCost() bool {
	return p.opts.GatewayToken != nil && p.opts.GatewayCost
}

var _ ai.CostReporter = (*Provider)(nil)

var _ ai.GatewayCosted = (*Provider)(nil)

// costField is the gateway's own member of an answer's usage object: the
// call's cost in millionths of a US dollar.
const costField = "cost_micros"

// costMicros reads costField from the usage of a message_delta. The SDK
// has no such field and keeps its raw JSON among the extra ones. Anything
// but a whole number of zero or more is zero.
func costMicros(u anthropic.BetaMessageDeltaUsage) (int64, bool) {
	n, err := strconv.ParseInt(u.JSON.ExtraFields[costField].Raw(), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// Factory returns an ai.ProviderFactory that builds providers with opts.
func Factory(opts Options) ai.ProviderFactory {
	return func(cred ai.Credential) (ai.Provider, error) {
		return New(cred, opts)
	}
}

// Name returns "anthropic".
func (p *Provider) Name() string { return ai.ProviderAnthropic }

// Model returns the model id in use.
func (p *Provider) Model() string { return p.model }

// UserMessage builds a user message holding one text block.
func (p *Provider) UserMessage(text string) ai.Message {
	content := mustMarshal([]anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock(text)})
	return ai.Message{Role: ai.RoleUser, Content: content, Text: text, CreatedAt: time.Now().UTC()}
}

// noText stands in for an assistant message without text: the API rejects
// an empty text block, and the stored history is sent again on every run.
const noText = "(no text)"

// AssistantMessage builds an assistant message holding one text block, for
// words the loop itself ends a run with (ai.AssistantTexter). It has the
// stored form of a completed turn that answered text alone. It carries no
// thinking block, which the API accepts of an earlier assistant message.
func (p *Provider) AssistantMessage(text string) ai.Message {
	block := text
	if strings.TrimSpace(block) == "" {
		block = noText
	}
	return ai.Message{
		Role:      ai.RoleAssistant,
		Content:   mustMarshal([]anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock(block)}),
		Text:      text,
		CreatedAt: time.Now().UTC(),
	}
}

var _ ai.AssistantTexter = (*Provider)(nil)

// ToolResultMessage builds the user message carrying one tool_result block
// per result, in order. A denied or failed call is marked is_error so the
// model treats the text as a failure to recover from.
func (p *Provider) ToolResultMessage(results []ai.ToolResult) ai.Message {
	blocks := make([]anthropic.BetaContentBlockParamUnion, 0, len(results))
	for _, r := range results {
		text := r.Result.Content
		if text == "" {
			// The API rejects an empty text block.
			text = "(no output)"
		}
		blocks = append(blocks, anthropic.NewBetaToolResultBlock(r.ID, text, r.Result.IsError || r.Denied))
	}
	return ai.Message{
		Role:        ai.RoleUser,
		Content:     mustMarshal(blocks),
		ToolResults: ai.DisplayToolResults(results),
		CreatedAt:   time.Now().UTC(),
	}
}

// Turn streams one Messages request, emitting text, thinking, and
// compaction events as they arrive, and returns the accumulated assistant
// message with its content blocks stored verbatim.
//
// A turn that fails after the answer reported usage returns an
// *ai.TurnError with the usage read so far; one that fails before returns
// the plain error. The SDK sends a request again only while no answer was
// handed to the stream, so that usage is always of the one attempt read.
func (p *Provider) Turn(ctx context.Context, in ai.TurnInput, emit func(ai.Event)) (*ai.Turn, error) {
	if emit == nil {
		emit = func(ai.Event) {}
	}
	params, err := p.params(in)
	if err != nil {
		return nil, err
	}
	t, err := p.stream(ctx, params, emit)
	if boundElsewhere(err) {
		dropBoundBlocks(&params)
		t, err = p.stream(ctx, params, emit)
	}
	return t, err
}

// boundElsewhere reports the refusal of a thinking block that no longer
// follows what it was made after. From Claude 5.6 on the API checks, for
// each thinking block sent back, that the system prompt, the tools and the
// messages before it are what they were. A session outlives those: a new
// release words a tool anew, a tool set follows the caller's rights.
func boundElsewhere(err error) bool {
	var e *anthropic.Error
	return errors.As(err, &e) && e.StatusCode == http.StatusBadRequest && strings.Contains(e.RawJSON(), "bound to a different conversation")
}

// dropBoundBlocks asks the API to leave such blocks out: the turn goes on
// without the model's earlier reasoning, and with every message of the
// session. It is asked for after a refusal alone, so a session whose
// prefix stands keeps its reasoning, and an upstream that does not know
// the setting never sees it.
func dropBoundBlocks(params *anthropic.BetaMessageNewParams) {
	if params.Thinking.OfAdaptive == nil {
		return
	}
	params.Betas = append(params.Betas, anthropic.AnthropicBetaThinkingBindingControls2026_08_01)
	params.Thinking.OfAdaptive.BlockBinding = anthropic.BetaThinkingBlockBindingParam{
		PrefixMismatchBehavior: anthropic.BetaThinkingPrefixMismatchBehaviorDropBlock,
	}
}

// stream sends one request and reads its answer.
func (p *Provider) stream(ctx context.Context, params anthropic.BetaMessageNewParams, emit func(ai.Event)) (*ai.Turn, error) {
	stream := p.client.Beta.Messages.NewStreaming(ctx, params)
	defer stream.Close()
	var msg anthropic.BetaMessage
	var cost int64
	// costed says a cost was read, zero included (ai.Usage.CostReported).
	costed := false
	var reported bool // the answer has reported usage
	fail := func(err error) (*ai.Turn, error) {
		if !reported {
			return nil, err
		}
		// A read that a cancelled context broke may name another cause.
		if cause := ctx.Err(); cause != nil && !errors.Is(err, cause) {
			err = fmt.Errorf("%w: %w", cause, err)
		}
		return nil, &ai.TurnError{Usage: turnUsage(msg, cost, costed), Err: err}
	}
	stopped := false
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return fail(fmt.Errorf("anthropic: accumulate %s: %w", ev.Type, err))
		}
		switch ev.Type {
		case "message_stop":
			stopped = true
		case "message_start":
			reported = reported || ev.Message.JSON.Usage.Valid()
		case "message_delta":
			reported = reported || ev.JSON.Usage.Valid()
			// The usage is a running total of the whole answer, its cost
			// too: a later event replaces an earlier one.
			if p.ReportsCost() {
				cost, costed = costMicros(ev.Usage)
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					emit(ai.Event{Type: ai.EventText, Text: ev.Delta.Text})
				}
			case "thinking_delta":
				if ev.Delta.Thinking != "" {
					emit(ai.Event{Type: ai.EventThinking, Text: ev.Delta.Thinking})
				}
			}
		case "content_block_stop":
			// The compaction summary is complete once its block stops; the
			// block itself stays in the history for the next request.
			if i := int(ev.Index); i < len(msg.Content) && msg.Content[i].Type == "compaction" {
				emit(ai.Event{Type: ai.EventCompaction, Text: msg.Content[i].Content.OfString})
			}
		}
	}
	if err := stream.Err(); err != nil {
		var apiErr *anthropic.Error
		if errors.As(err, &apiErr) {
			err = ai.WithStatus(err, apiErr.StatusCode)
		}
		return fail(fmt.Errorf("anthropic: stream: %w", err))
	}
	if msg.ID == "" && len(msg.Content) == 0 {
		return fail(errors.New("anthropic: stream ended without a message"))
	}
	// A stream that ends cleanly with neither a stop reason nor
	// message_stop was cut short on its way: a gateway whose upstream
	// broke mid-answer ends its own stream so. It is a failed call with
	// the usage read so far, never a complete answer that happens to
	// report no cost. (A stop reason without message_stop is a message the
	// model ended, max_tokens included.)
	if !stopped && msg.StopReason == "" {
		return fail(errors.New("anthropic: the stream ended before the message was complete"))
	}
	t, err := p.turn(msg)
	if err != nil {
		return fail(err)
	}
	t.Usage = turnUsage(msg, cost, costed)
	return t, nil
}

// turnUsage is the usage msg has reported so far, with the cost read
// beside it.
func turnUsage(msg anthropic.BetaMessage, cost int64, costed bool) ai.Usage {
	return ai.Usage{
		InputTokens:      msg.Usage.InputTokens,
		OutputTokens:     msg.Usage.OutputTokens,
		CacheReadTokens:  msg.Usage.CacheReadInputTokens,
		CacheWriteTokens: msg.Usage.CacheCreationInputTokens,
		CostMicros:       cost,
		CostReported:     costed,
	}
}

// turn projects the accumulated message onto ai.Turn, but for its usage.
//
// Two shapes a cut-off turn can take must still produce a history the API
// accepts on the next request, because the loop appends the message
// verbatim and never rewrites it: a tool_use block whose input JSON was
// cut short (max_tokens mid-input) is stored and reported with input {},
// and a message with no content blocks at all (a refusal can end with [])
// is stored as one text block naming the stop reason, while Turn.Text
// stays empty for display.
func (p *Provider) turn(msg anthropic.BetaMessage) (*ai.Turn, error) {
	t := &ai.Turn{StopReason: string(msg.StopReason)}
	if t.StopReason == "" {
		t.StopReason = string(anthropic.BetaStopReasonEndTurn)
	}
	params := msg.ToParam().Content
	var text strings.Builder
	for i, block := range msg.Content {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
		case "tool_use":
			input := json.RawMessage(block.Input)
			if len(input) == 0 || !json.Valid(input) {
				input = json.RawMessage("{}")
			}
			if params[i].OfToolUse != nil {
				params[i].OfToolUse.Input = input
			}
			t.ToolCalls = append(t.ToolCalls, ai.ToolCall{ID: block.ID, Name: block.Name, Input: input})
		}
	}
	if len(params) == 0 {
		params = []anthropic.BetaContentBlockParamUnion{
			anthropic.NewBetaTextBlock("(no content: stop reason " + t.StopReason + ")"),
		}
	}
	content, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("anthropic: marshal content: %w", err)
	}
	t.Text = text.String()
	t.Message = ai.Message{
		Role:      ai.RoleAssistant,
		Content:   content,
		Text:      t.Text,
		ToolCalls: t.ToolCalls,
		CreatedAt: time.Now().UTC(),
	}
	return t, nil
}

// params builds the request. The system prompt carries the cache
// breakpoint so tools and system are cached together across turns; with
// CacheConversation a top-level breakpoint caches the messages too.
func (p *Provider) params(in ai.TurnInput) (anthropic.BetaMessageNewParams, error) {
	model := in.Model
	if model == "" {
		model = p.model
	}
	maxTokens := in.MaxTokens
	if maxTokens <= 0 {
		maxTokens = p.maxTokens
	}
	messages, err := history(in.Messages)
	if err != nil {
		return anthropic.BetaMessageNewParams{}, err
	}
	tools, err := tools(in.Tools, nativeMemory(model))
	if err != nil {
		return anthropic.BetaMessageNewParams{}, err
	}

	params := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(model),
		MaxTokens: int64(maxTokens),
		Messages:  messages,
		Tools:     tools,
		Thinking: anthropic.BetaThinkingConfigParamUnion{
			OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{
				Display: anthropic.BetaThinkingConfigAdaptiveDisplaySummarized,
			},
		},
		OutputConfig: anthropic.BetaOutputConfigParam{
			Effort: anthropic.BetaOutputConfigEffort(p.effort),
		},
	}
	if in.System != "" {
		params.System = []anthropic.BetaTextBlockParam{{
			Text:         in.System,
			CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		}}
	}
	if p.opts.CacheConversation {
		params.CacheControl = anthropic.NewBetaCacheControlEphemeralParam()
		markPreviousCall(params.Messages)
	}
	if !p.opts.DisableCompaction {
		params.Betas = append(params.Betas, anthropic.AnthropicBetaCompact2026_01_12)
		params.ContextManagement = anthropic.BetaContextManagementConfigParam{
			Edits: []anthropic.BetaContextManagementConfigEditUnionParam{
				{OfCompact20260112: &anthropic.BetaCompact20260112EditParam{}},
			},
		}
	}
	if p.opts.Fallbacks {
		// The string form routes by refusal category server-side, so no
		// model list is maintained here.
		params.Betas = append(params.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
		params.Fallbacks = anthropic.BetaFallbacksParamUnion{OfDefault: constant.ValueOf[constant.Default]()}
	}
	return params, nil
}

// conversationLookback is the most blocks a step may add after the
// previous call's last block before that block gets a breakpoint of its
// own: the cache looks back 20 blocks from a breakpoint for an earlier
// one, and a little is kept in hand.
const conversationLookback = 18

// markPreviousCall puts a breakpoint on the last block of the message the
// previous call of the turn ended with (the one before the last assistant
// message) when more than conversationLookback blocks follow it: the
// top-level breakpoint then sits too far from it for the cache to find,
// as after a reply of many parallel tool calls and their results. It
// marks nothing when the history holds no such message, or when that
// block cannot carry a breakpoint.
func markPreviousCall(messages []anthropic.BetaMessageParam) {
	last := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == anthropic.BetaMessageParamRoleAssistant {
			last = i
			break
		}
	}
	if last < 1 {
		return
	}
	after := 0
	for _, m := range messages[last:] {
		after += len(m.Content)
	}
	prev := messages[last-1].Content
	if after <= conversationLookback || len(prev) == 0 {
		return
	}
	if cc := prev[len(prev)-1].GetCacheControl(); cc != nil {
		*cc = anthropic.NewBetaCacheControlEphemeralParam()
	}
}

// history decodes the session's native content back into request messages.
func history(msgs []ai.Message) ([]anthropic.BetaMessageParam, error) {
	out := make([]anthropic.BetaMessageParam, 0, len(msgs))
	for i, m := range msgs {
		var content []anthropic.BetaContentBlockParamUnion
		if err := json.Unmarshal(m.Content, &content); err != nil {
			return nil, fmt.Errorf("anthropic: message %d content: %w", i, err)
		}
		out = append(out, anthropic.BetaMessageParam{
			Role:    anthropic.BetaMessageParamRole(m.Role),
			Content: content,
		})
	}
	return out, nil
}

// nativeMemory reports whether model is a Claude model, the only kind
// that knows the native memory tool: Claude was trained on its commands,
// and Anthropic's API adds its prompting. Any other model behind a
// Messages endpoint (a local server's, through the model gateway) would
// see a tool with no description or schema. Through the gateway the model
// is the alias, which is why a messages alias for Claude is named after
// the Claude model it serves.
func nativeMemory(model string) bool {
	return strings.Contains(strings.ToLower(model), "claude")
}

// tools converts the tool set. With native, a tool named "memory" is sent
// as the native memory tool, whose schema and prompting the model already
// knows; without, it is an ordinary tool like the rest.
func tools(ts []ai.Tool, native bool) ([]anthropic.BetaToolUnionParam, error) {
	if len(ts) == 0 {
		return nil, nil
	}
	out := make([]anthropic.BetaToolUnionParam, 0, len(ts))
	for _, t := range ts {
		if native && t.Name() == MemoryToolName {
			out = append(out, anthropic.BetaToolUnionParam{OfMemoryTool20250818: &anthropic.BetaMemoryTool20250818Param{}})
			continue
		}
		var schema anthropic.BetaToolInputSchemaParam
		raw := t.InputSchema()
		if len(raw) == 0 {
			raw = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		if err := schema.UnmarshalJSON(raw); err != nil {
			return nil, fmt.Errorf("anthropic: tool %s schema: %w", t.Name(), err)
		}
		tool := anthropic.BetaToolParam{
			Name:        t.Name(),
			InputSchema: schema,
		}
		if d := t.Description(); d != "" {
			tool.Description = anthropic.String(d)
		}
		out = append(out, anthropic.BetaToolUnionParam{OfTool: &tool})
	}
	return out, nil
}

func mustMarshal(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		// Only SDK param structs reach here and they always marshal.
		panic(fmt.Sprintf("anthropic: marshal: %v", err))
	}
	return b
}

var _ ai.Checker = (*Provider)(nil)

// Check verifies the key, the endpoint, and the model by reading the model
// from the Models API. It sends no message, so it spends no tokens.
func (p *Provider) Check(ctx context.Context) (ai.CheckResult, error) {
	info, err := p.client.Models.Get(ctx, p.model, anthropic.ModelGetParams{})
	if err != nil {
		return ai.CheckResult{}, classifyCheck(err, p.model)
	}
	return ai.CheckResult{
		Model:         info.ID,
		DisplayName:   info.DisplayName,
		ContextWindow: info.MaxInputTokens,
		MaxOutput:     info.MaxTokens,
	}, nil
}

// classifyCheck turns an SDK error into an ai.CheckError with a message a
// person can act on. The SDK's own message carries the request URL and the
// response body; only the API's error message is kept.
func classifyCheck(err error, model string) error {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return &ai.CheckError{Kind: ai.CheckUnreachable, Message: "the endpoint could not be reached: " + err.Error()}
	}
	detail := apiErrorMessage(apiErr)
	switch apiErr.StatusCode {
	case http.StatusUnauthorized:
		return &ai.CheckError{Kind: ai.CheckAuth, Message: "the API key was rejected" + suffix(detail)}
	case http.StatusForbidden:
		return &ai.CheckError{Kind: ai.CheckAuth, Message: "the API key is not allowed to use this API" + suffix(detail)}
	case http.StatusNotFound:
		return &ai.CheckError{Kind: ai.CheckNotFound, Message: fmt.Sprintf("model %s was not found", model) + suffix(detail)}
	default:
		return &ai.CheckError{Kind: ai.CheckRejected, Message: fmt.Sprintf("the API answered %d", apiErr.StatusCode) + suffix(detail)}
	}
}

// apiErrorMessage extracts error.message from the response body the SDK
// appends to its error text.
func apiErrorMessage(e *anthropic.Error) string {
	text := e.Error()
	i := strings.Index(text, "{")
	if i < 0 {
		return ""
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(text[i:]), &body) != nil {
		return ""
	}
	return body.Error.Message
}

func suffix(detail string) string {
	if detail == "" {
		return ""
	}
	return ": " + detail
}
