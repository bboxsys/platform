package ai

import "context"

// Provider runs one model turn. Implementations own the wire format of
// Message.Content, so a session is bound to the provider that created it
// (Session.Provider).
type Provider interface {
	// Name is the provider id, for example "anthropic".
	Name() string
	// Model is the model the provider will use when TurnInput.Model is empty.
	Model() string
	// UserMessage builds a user message from plain text.
	UserMessage(text string) Message
	// ToolResultMessage builds the user message that returns tool results
	// to the model. All results of one turn go in one message.
	ToolResultMessage(results []ToolResult) Message
	// Turn sends the history and tools to the model and returns the
	// assistant message to append. It calls emit for every streamed event
	// it can report (text, thinking, tool_use, usage, compaction); it must
	// not emit done or error, which belong to the loop. emit may be nil.
	Turn(ctx context.Context, in TurnInput, emit func(Event)) (*Turn, error)
}

// TurnInput is one model request.
type TurnInput struct {
	// System is the system prompt. Keep it stable across turns of a
	// session so the provider can cache it.
	System string
	// Messages is the whole history, oldest first, ending with a user
	// message.
	Messages []Message
	// Tools are offered in this order.
	Tools []Tool
	// Model overrides the provider's default when set.
	Model string
	// MaxTokens bounds the output; zero means the provider's default.
	MaxTokens int
}

// Turn is the result of one model request.
type Turn struct {
	// Message is the assistant message to append verbatim.
	Message Message
	// Text is the visible text of the message.
	Text string
	// ToolCalls are the calls requested, in order. They normally come with
	// StopReason "tool_use"; a turn cut off by another stop reason
	// (max_tokens, refusal) can still carry calls, which the loop answers
	// with error results instead of running so the history stays valid.
	ToolCalls []ToolCall
	// StopReason is the provider's stop reason: end_turn, tool_use,
	// max_tokens, refusal, or pause_turn.
	StopReason string
	// Usage is this turn's token usage.
	Usage Usage
}

// StopReasonToolUse is the stop reason that keeps the loop going.
const StopReasonToolUse = "tool_use"

// GatewayRouted is implemented by a provider that can call its model
// through the platform's model gateway (ai/gateway), where the model it
// names is a gateway alias. The gateway records every call it relays with
// its cost, so the RunRecord of a run whose provider reports ViaGateway
// names ProviderGateway as its provider and the model as its Alias,
// carries no Credential and no cost: spend is counted once, by the
// gateway.
type GatewayRouted interface {
	ViaGateway() bool
}

// GatewayCosted is implemented by a GatewayRouted provider whose gateway
// belongs to another deployment (instance.ModelGateway.Remote): it reads
// the cost the gateway puts in each answer (usage.cost_micros) into
// Turn.Usage.CostMicros and reports GatewayCost true. The RunRecord of
// its runs keeps that cost, since the gateway's own records are in the
// other deployment and nothing here counts it twice.
type GatewayCosted interface {
	GatewayCost() bool
}

// CostReporter is implemented by a provider whose model calls report what
// they cost (Turn.Usage.CostMicros): a gateway client that reads the
// gateway's cost, whether the gateway is another deployment's or this
// one's own. A RunMeter holds a caller's spend on such a model; a
// provider without it, or one that reports false, spends what nothing
// counts. GatewayCost says something else: whether that cost stays on the
// run's record.
type CostReporter interface {
	ReportsCost() bool
}

// TurnError is the error of a Turn that failed after the model had begun
// to answer: the stream broke, or the caller left, once the answer or its
// usage had started to arrive. Providers wrap their error in it so the
// loop can count what the call cost: the usage it carries, or, where that
// says no cost, an estimate. A call that was refused or never reached the
// model, and one that failed before anything of the answer arrived, is
// the plain error, and costs nothing.
type TurnError struct {
	// Usage is what the failed call reported before it failed; zero when
	// the answer had begun and no usage had arrived yet (the
	// chat-completions dialect reports usage last).
	Usage Usage
	// Err is the failure.
	Err error
}

func (e *TurnError) Error() string { return e.Err.Error() }
func (e *TurnError) Unwrap() error { return e.Err }

// AssistantTexter is implemented by a provider that can build an assistant
// message of plain text in its own wire format: what the loop appends when
// it ends a run with words of its own (a budget's refusal). The loop falls
// back to turning the role of a UserMessage for a provider without it.
type AssistantTexter interface {
	AssistantMessage(text string) Message
}

// ProviderFactory builds a provider from a resolved credential. Hosts keep
// one factory per Credential.Provider value.
type ProviderFactory func(cred Credential) (Provider, error)

// Checker is implemented by providers that can verify their credential
// without running a model turn, for a "test this key" action. Check must
// not spend output tokens.
type Checker interface {
	Check(ctx context.Context) (CheckResult, error)
}

// CheckResult describes what a successful check found.
type CheckResult struct {
	// Model is the model id the credential will use.
	Model string `json:"model,omitempty"`
	// DisplayName is the provider's name for the model.
	DisplayName string `json:"display_name,omitempty"`
	// ContextWindow is the model's maximum input tokens, when known.
	ContextWindow int64 `json:"context_window,omitempty"`
	// MaxOutput is the model's maximum output tokens, when known.
	MaxOutput int64 `json:"max_output,omitempty"`
}

// ModelLister is implemented by providers that can list the models their
// endpoint serves, so a form can offer them instead of asking for an id.
// ListModels must not spend output tokens; a failure is an *CheckError when
// it can be classified.
type ModelLister interface {
	ListModels(ctx context.Context) ([]ModelInfo, error)
}

// ModelInfo is one model a provider's endpoint offers.
type ModelInfo struct {
	// ID is the id to put in a credential's model tag.
	ID string `json:"id"`
	// DisplayName is the provider's name for it, when it has one.
	DisplayName string `json:"display_name,omitempty"`
	// ContextWindow is the context size in tokens, when the listing says.
	ContextWindow int64 `json:"context_window,omitempty"`
}

// CheckErrorKind classifies a failed credential check so a UI can say what
// to fix.
type CheckErrorKind string

const (
	// CheckAuth means the provider rejected the key.
	CheckAuth CheckErrorKind = "auth"
	// CheckNotFound means the key works but the model does not exist or is
	// not available to it.
	CheckNotFound CheckErrorKind = "not_found"
	// CheckUnreachable means the endpoint could not be reached.
	CheckUnreachable CheckErrorKind = "unreachable"
	// CheckRejected is any other refusal from the provider.
	CheckRejected CheckErrorKind = "rejected"
)

// CheckError is a classified check failure. Message never contains the
// credential's secret.
type CheckError struct {
	Kind    CheckErrorKind
	Message string
}

func (e *CheckError) Error() string { return e.Message }
