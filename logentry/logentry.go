// Package logentry defines the log entry model used for centralized log collection.
package logentry

import (
	"crypto/rand"
	"os"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

// LogEntry represents a single log message published by a service.
type LogEntry struct {
	ID        string                 `json:"id"`        // ULID for time-ordered keys
	Timestamp int64                  `json:"timestamp"` // Unix millis
	Service   string                 `json:"service"`   // e.g. "admin_server", "queue_server"
	Level     string                 `json:"level"`     // "debug","info","warn","error","fatal"
	Message   string                 `json:"message"`
	Component string                 `json:"component"`          // sub-component within service
	Hostname  string                 `json:"hostname,omitempty"` // OS hostname of the publishing node
	Fields    map[string]interface{} `json:"fields,omitempty"`   // structured fields from the log call site
	// Account and Sender are set by the collector that stores the entry:
	// the account it arrived in and the public key its subject names
	// ("" for an entry stored before v0.40.0 from a subject without the
	// key). A publisher's own values are discarded.
	Account string `json:"account,omitempty"`
	Sender  string `json:"sender,omitempty"`
	// Truncated is set by the collector when it cut the entry to
	// MaxEntryBytes.
	Truncated bool `json:"truncated,omitempty"`
}

// MaxEntryBytes is the most JSON a collected entry keeps; a larger one is
// cut to it.
const MaxEntryBytes = 16384

var (
	hostnameOnce sync.Once
	hostname     string
)

// localHostname returns the OS hostname, resolved once per process.
func localHostname() string {
	hostnameOnce.Do(func() {
		hostname, _ = os.Hostname()
	})
	return hostname
}

// NATSSubjectPrefix is the base subject for log publishing.
// Full subject: sys.log.{service}.{publicKey}, where publicKey is the
// publishing identity's. The collector refuses the legacy form without
// the key, sys.log.{service}.
const NATSSubjectPrefix = "sys.log"

// NATSSubjectWildcard matches all service log subjects.
const NATSSubjectWildcard = "sys.log.>"

// NATSSubject returns the legacy NATS subject for a given service name.
// The collector refuses it since v0.40.0; it is kept for tests that check
// so.
func NATSSubject(service string) string {
	return NATSSubjectPrefix + "." + service
}

// NATSSubjectFor returns the subject a publisher whose identity has the
// given public key publishes a service's entries on. An empty key gives
// "": a publisher without a key publishes nothing.
func NATSSubjectFor(service, publicKey string) string {
	if publicKey == "" {
		return ""
	}
	return NATSSubjectPrefix + "." + service + "." + publicKey
}

// NewLogEntry creates a new LogEntry with a ULID and current timestamp.
func NewLogEntry(service, level, message, component string) *LogEntry {
	return NewLogEntryWithFields(service, level, message, component, nil)
}

// NewLogEntryWithFields creates a new LogEntry with structured fields attached.
// A nil or empty fields map is omitted from the serialized entry.
func NewLogEntryWithFields(service, level, message, component string, fields map[string]interface{}) *LogEntry {
	now := time.Now()
	id := ulid.MustNew(ulid.Timestamp(now), rand.Reader)
	if len(fields) == 0 {
		fields = nil
	}
	return &LogEntry{
		ID:        id.String(),
		Timestamp: now.UnixMilli(),
		Service:   service,
		Level:     level,
		Message:   message,
		Component: component,
		Hostname:  localHostname(),
		Fields:    fields,
	}
}
