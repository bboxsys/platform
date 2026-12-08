// Package usage records what an AI instance spends and reports it to the
// admin server. Every host of package ai (the admin server, a product
// service, a host agent) gets it by default through package ai/instance.
//
// An instance keeps its own records in its own store for a retention
// period, publishes each one over NATS on UsageSubject(instance), and
// publishes a Heartbeat with running totals every HeartbeatInterval on
// HeartbeatSubject(instance). Records that could not be published wait in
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
	// services may publish under it by default (user.BaselinePublishSubjects).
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

// UsageSubject is the legacy subject of an instance's records, for a
// publisher without a public key.
func UsageSubject(instance string) string { return SubjectPrefix + ".usage." + instance }

// HeartbeatSubject is the legacy subject of an instance's heartbeats, for
// a publisher without a public key.
func HeartbeatSubject(instance string) string { return SubjectPrefix + ".heartbeat." + instance }

// UsageSubjectFor is where an instance whose publisher has the given
// public key publishes each Record: sys.ai.usage.{instance}.{publicKey}.
// An empty key gives the legacy subject.
func UsageSubjectFor(instance, publicKey string) string {
	if publicKey == "" {
		return UsageSubject(instance)
	}
	return UsageSubject(instance) + "." + publicKey
}

// HeartbeatSubjectFor is where an instance whose publisher has the given
// public key publishes its Heartbeat: sys.ai.heartbeat.{instance}.{publicKey}.
// An empty key gives the legacy subject.
func HeartbeatSubjectFor(instance, publicKey string) string {
	if publicKey == "" {
		return HeartbeatSubject(instance)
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
	// collector, not by the instance.
	SourceAccount string `json:"source_account,omitempty"`
	// Sender is the public key the record's subject names, set by the
	// collector; "" for a record that came in process or on the legacy
	// subject.
	Sender string `json:"sender,omitempty"`
}

// Totals are cumulative counters.
type Totals struct {
	Runs      int64    `json:"runs"`
	Turns     int64    `json:"turns"`
	ToolCalls int64    `json:"tool_calls"`
	Errors    int64    `json:"errors"`
	Usage     ai.Usage `json:"usage"`
}

// Add accumulates one record.
func (t *Totals) Add(r Record) {
	t.Runs++
	t.Turns += int64(r.Turns)
	t.ToolCalls += int64(r.ToolCalls)
	if r.Error != "" {
		t.Errors++
	}
	t.Usage.Add(r.Usage)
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
// A Publisher that also has a PublicKey() string method answering a
// non-empty key (as *messenger.Client does) publishes on the per-key
// subjects, UsageSubjectFor and HeartbeatSubjectFor; any other on the
// legacy ones.
type Publisher interface {
	PublishRaw(subject string, data []byte) error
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
// Recorder is made: the collector then drops what arrives over NATS under
// that name.
type Local interface {
	PutRecord(r Record) error
	PutHeartbeat(h Heartbeat) error
}
