// Package usage records what an AI instance spends and reports it to the
// admin server. Every host of package ai (the admin server, a product
// service, a host agent) gets it by default through package ai/instance.
//
// An instance keeps its own records in its own store for a retention
// period, publishes each one over NATS on UsageSubjectFor(instance, key),
// and publishes a Heartbeat with running totals every HeartbeatInterval
// on HeartbeatSubjectFor(instance, key), where key is the publisher's
// public key. Records that could not be published wait in
// an outbox in the store and are retried on the next heartbeat; the
// collector stores records by ID, so a retry never counts twice. Without a
// NATS connection everything still works and stays local.
//
// The admin server's AI collector subscribes to SubjectWildcard in every
// account (the same per-account connections that collect logs and store
// metrics) and keeps an aggregate store the AI > Usage page reads.
package usage

import (
	"time"

	"github.com/bboxsys/platform/ai"
)

const (
	// SubjectPrefix is the base of every AI usage subject. Agents and
	// services may publish the ones that end in their own public key by
	// default (user.OwnPublishSubjects).
	SubjectPrefix = "sys.ai"
	// SubjectWildcard matches every usage and heartbeat subject.
	SubjectWildcard = "sys.ai.>"

	// DefaultRetention is how long an instance keeps its own records.
	DefaultRetention = 30 * 24 * time.Hour
	// DefaultHeartbeatInterval is how often an instance reports its totals.
	DefaultHeartbeatInterval = 60 * time.Second
	// OfflineAfter is how many missed heartbeats mark an instance offline.
	OfflineAfter = 3
)

// UsageSubject is the legacy subject of an instance's records, without
// the publisher's key. The collector refuses it since v0.40.0; it is kept
// for tests that check so.
func UsageSubject(instance string) string { return SubjectPrefix + ".usage." + instance }

// HeartbeatSubject is the legacy subject of an instance's heartbeats,
// without the publisher's key. The collector refuses it since v0.40.0.
func HeartbeatSubject(instance string) string { return SubjectPrefix + ".heartbeat." + instance }

// UsageSubjectFor is where an instance whose publisher has the given
// public key publishes each Record: sys.ai.usage.{instance}.{publicKey}.
// An empty key gives "": a publisher without a key publishes nothing.
func UsageSubjectFor(instance, publicKey string) string {
	if publicKey == "" {
		return ""
	}
	return UsageSubject(instance) + "." + publicKey
}

// HeartbeatSubjectFor is where an instance whose publisher has the given
// public key publishes its Heartbeat: sys.ai.heartbeat.{instance}.{publicKey}.
// An empty key gives "": a publisher without a key publishes nothing.
func HeartbeatSubjectFor(instance, publicKey string) string {
	if publicKey == "" {
		return ""
	}
	return HeartbeatSubject(instance) + "." + publicKey
}

// Record is one run as stored and reported: the ai.RunRecord plus where it
// ran. ID is unique (a ULID), so a collector can store records idempotently.
type Record struct {
	ID string `json:"id"`
	// Instance names the AI instance (for example "admin_service"); Host is
	// the machine it runs on. Instance plus Host identifies one running
	// instance.
	Instance string `json:"instance"`
	Service  string `json:"service,omitempty"`
	Host     string `json:"host"`
	ai.RunRecord
	At time.Time `json:"at"`
	// SourceAccount is the NATS account the record arrived from, set by the
	// collector, not by the instance; "" for a record of the installation's
	// gateway, which counts under the account it names.
	SourceAccount string `json:"source_account,omitempty"`
	// Sender is the public key the record's subject names, set by the
	// collector; "" for a record that came in process (or, before v0.40.0,
	// on a subject without the key).
	Sender string `json:"sender,omitempty"`
}

// Totals are cumulative counters.
type Totals struct {
	Runs      int64    `json:"runs"`
	Turns     int64    `json:"turns"`
	ToolCalls int64    `json:"tool_calls"`
	Errors    int64    `json:"errors"`
	Usage     ai.Usage `json:"usage"`
	// NotionalMicros is the cost of the notional records
	// (ai.RunRecord.Notional); Usage.CostMicros never holds it.
	NotionalMicros int64 `json:"notional_micros,omitempty"`
}

// split is r's usage as Totals count it: the tokens with the money spent,
// and the notional cost apart.
func split(r Record) (u ai.Usage, notionalMicros int64) {
	u = r.Usage
	if r.Notional {
		notionalMicros = u.CostMicros
		u.CostMicros, u.CostReported = 0, false
	}
	return u, notionalMicros
}

// negated is u with every count negative, so that Add takes it back.
func negated(u ai.Usage) ai.Usage {
	return ai.Usage{InputTokens: -u.InputTokens, OutputTokens: -u.OutputTokens, CacheReadTokens: -u.CacheReadTokens,
		CacheWriteTokens: -u.CacheWriteTokens, CostMicros: -u.CostMicros, ThinkingTokens: -u.ThinkingTokens}
}

// Add accumulates one record. The cost of a notional record goes into
// NotionalMicros and not into Usage; its tokens count as any.
func (t *Totals) Add(r Record) {
	t.Runs++
	t.Turns += int64(r.Turns)
	t.ToolCalls += int64(r.ToolCalls)
	if r.Error != "" {
		t.Errors++
	}
	u, notional := split(r)
	t.Usage.Add(u)
	t.NotionalMicros += notional
}

// remove takes back one record Add accumulated.
func (t *Totals) remove(r Record) {
	t.Runs--
	t.Turns -= int64(r.Turns)
	t.ToolCalls -= int64(r.ToolCalls)
	if r.Error != "" {
		t.Errors--
	}
	u, notional := split(r)
	t.Usage.Add(negated(u))
	t.NotionalMicros -= notional
}

// unmerge takes o from t.
func (t *Totals) unmerge(o Totals) {
	t.Runs -= o.Runs
	t.Turns -= o.Turns
	t.ToolCalls -= o.ToolCalls
	t.Errors -= o.Errors
	t.Usage.Add(negated(o.Usage))
	t.NotionalMicros -= o.NotionalMicros
}

// merge adds o to t.
func (t *Totals) merge(o Totals) {
	t.Runs += o.Runs
	t.Turns += o.Turns
	t.ToolCalls += o.ToolCalls
	t.Errors += o.Errors
	t.Usage.Add(o.Usage)
	t.NotionalMicros += o.NotionalMicros
}

// Heartbeat reports that an instance is running and what it has spent.
// Totals cover the records the instance still holds (its retention
// window), so they are comparable across restarts.
type Heartbeat struct {
	Instance string `json:"instance"`
	Service  string `json:"service,omitempty"`
	Host     string `json:"host"`
	// Version is the platform build or a host-supplied version string.
	Version string `json:"version,omitempty"`
	// Provider and Model are the instance's defaults, when it has one.
	Provider  string    `json:"provider,omitempty"`
	Model     string    `json:"model,omitempty"`
	StartedAt time.Time `json:"started_at"`
	At        time.Time `json:"at"`
	// IntervalSeconds is the heartbeat period, so a collector can tell when
	// the instance went quiet.
	IntervalSeconds int    `json:"interval_seconds"`
	Totals          Totals `json:"totals"`
	SourceAccount   string `json:"source_account,omitempty"`
	// Sender is the public key the heartbeat's subject names, set by the
	// collector.
	Sender string `json:"sender,omitempty"`
}

// Publisher sends bytes on a NATS subject. *messenger.Client satisfies it.
// A Publisher is used only when it also has a PublicKey() string method
// answering a non-empty key (as *messenger.Client does), and publishes on
// the per-key subjects, UsageSubjectFor and HeartbeatSubjectFor. Any other
// is not used: the collector refuses a subject without the key, so the
// Recorder keeps its records as it does without a Publisher. Over NATS the
// message is signed with that key (messenger.SenderMsg), as *messenger.Client
// does; the collector drops a service's that is not.
type Publisher interface {
	PublishRaw(subject string, data []byte) error
}

// AnsweringPublisher is a Publisher whose nil says that the collector has
// stored the record, and not that it was sent. A Recorder then keeps each
// record in its outbox from the commit that stores it until that answer.
type AnsweringPublisher interface {
	Publisher
	Answers() bool
}

func answering(p Publisher) bool {
	a, ok := p.(AnsweringPublisher)
	return ok && a.Answers()
}

// publisherKey is the public key p publishes as, or "".
func publisherKey(p Publisher) string {
	if k, ok := p.(interface{ PublicKey() string }); ok {
		return k.PublicKey()
	}
	return ""
}

// Local receives records and heartbeats in-process, for a host that is
// itself the collector (the admin server's own assistant). The admin's
// AIUsageStore satisfies it.
//
// A Local that also has a ReserveInstance(name string) method, as
// AIUsageStore does, is told the Recorder's instance name when the
// Recorder is made: what arrives from another process under that name is then
// not taken.
type Local interface {
	PutRecord(r Record) error
	PutHeartbeat(h Heartbeat) error
}

// QueuedLocal is a Local that takes a record without waiting for its
// write. A Recorder whose Local implements it hands each record to
// QueueRecord instead of PutRecord, so that RecordRun, on the caller's
// request path, does not wait on the Local's disk. The Local stores the
// records in the order it took them, and answers a read only once the
// records queued before it are stored. The admin's AIUsageStore
// implements it.
type QueuedLocal interface {
	Local
	QueueRecord(r Record)
}
