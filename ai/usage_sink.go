package ai

import (
	"context"
	"time"
)

// RunRecord describes one run, one user message driven to completion, for
// usage accounting. Service fills it after every run, successful or not,
// and hands it to ServiceOptions.Usage. The model gateway (ai/gateway)
// fills one per call it relays. Package ai/usage stores and reports it;
// any other sink works too.
type RunRecord struct {
	AccountID string `json:"account_id"`
	// UserID is the caller: the user's NATS public key for an assistant
	// run, the caller's identity ({accountID}:{email} for a user, the
	// public key of an agent or a service) for a gateway call.
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	// AgentID is the client's agent within a session, for a gateway call
	// that names one (Claude Code's x-claude-code-agent-id); empty
	// otherwise.
	AgentID string `json:"agent_id,omitempty"`
	// OnBehalfAccount and OnBehalfUser are, for a gateway call, the
	// account and the caller that the calling deployment says the call
	// was made for (the X-Gateway-Account and X-Gateway-User headers of
	// an assistant with attribution on). They are that deployment's own
	// ids and its own claim: the gateway records them and checks
	// nothing. Empty for an assistant run and for a call that names none.
	OnBehalfAccount string `json:"on_behalf_account,omitempty"`
	OnBehalfUser    string `json:"on_behalf_user,omitempty"`
	// Metered says the run's cost was already charged, call by call,
	// through the service's RunMeter: a sink that charges from records
	// (ai/budget) skips it. It is the service's note to its sinks and is
	// neither stored nor published.
	Metered bool `json:"-"`
	// Provider is the model provider, or the gateway's upstream name.
	// An assistant run whose provider called the model gateway
	// (GatewayRouted) names ProviderGateway and leaves the cost to the
	// gateway's own records.
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Alias is the gateway alias the caller named; for an assistant run,
	// the alias it called through the gateway, and empty when it called
	// the model directly.
	Alias string `json:"alias,omitempty"`
	// Operation is what a gateway call did (OperationEmbeddings,
	// OperationRerank); empty for an assistant run.
	Operation string `json:"operation,omitempty"`
	// Credential is the vault name of the model credential, never its secret.
	Credential string `json:"credential,omitempty"`
	// Turns is the number of model turns; ToolCalls the tools run in them.
	Turns     int   `json:"turns"`
	ToolCalls int   `json:"tool_calls"`
	Usage     Usage `json:"usage"`
	// Estimated is set when Usage, or part of it, was estimated rather
	// than reported by the provider (a stream that ended without its
	// usage, for example).
	Estimated bool `json:"estimated,omitempty"`
	// Notional says that Usage's cost is what the tokens would have cost at
	// list price, reported by a tool on a subscription: never money spent.
	// The totals keep it apart (usage.Totals.NotionalMicros), and what
	// charges from records (ai/budget, the gateway's month counters)
	// charges nothing for it.
	Notional bool `json:"notional,omitempty"`
	// StopReason is the final stop reason (end_turn, max_turns, refusal,
	// ...); Error is set when the run failed instead, with no secret in it.
	StopReason string        `json:"stop_reason,omitempty"`
	Error      string        `json:"error,omitempty"`
	Started    time.Time     `json:"started"`
	Duration   time.Duration `json:"duration"`
}

// Gateway operations, the RunRecord.Operation of a model gateway call.
const (
	OperationEmbeddings  = "embeddings"
	OperationRerank      = "rerank"
	OperationChat        = "chat"
	OperationMessages    = "messages"
	OperationCountTokens = "count_tokens"
)

// UsageSink receives a RunRecord after every run. RecordRun must not block
// for long: it is called on the request path after the stream has ended.
type UsageSink interface {
	RecordRun(ctx context.Context, r RunRecord)
}
