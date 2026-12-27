package logger

import (
	"bytes"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bboxsys/platform/logentry"
)

// captureWriter is an io.Writer that sits in a zerolog MultiLevelWriter and
// receives the raw JSON for every log event. Because it parses the full JSON
// (unlike a zerolog.Hook, whose Run only sees the message string), it can carry
// the event's structured fields into a logentry.LogEntry and publish it to
// NATS. It is fire-and-forget and never breaks logging: Write always reports
// success even on a parse or publish error.
type captureWriter struct {
	// publisher is set atomically once AttachPublisher runs; nil means the
	// capture path is inert and events are only written to the console.
	publisher atomic.Pointer[publisherRef]

	// service/component default and rate limit are only read/written from
	// AttachPublisher (before publishing begins), so a plain field plus the
	// atomic publisher gate is sufficient.
	service          string
	defaultComponent string

	// Rate limiting (mirrors NATSHook).
	count       atomic.Int64
	windowStart atomic.Int64 // Unix nanos
	maxPerSec   atomic.Int64
	mu          sync.Mutex
	dropped     atomic.Int64

	// pending holds the raw events written while there was nowhere to
	// publish them: before AttachPublisher, and while the publisher was
	// not connected. The oldest go first when it is full.
	pendingMu    sync.Mutex
	pending      [][]byte
	pendingBytes int
	pendingLost  int64
}

const (
	// maxPendingEvents and maxPendingBytes bound what a logger keeps while
	// it cannot publish. The events are published in one go, so their
	// number stays under the burst the collector takes from one sender.
	maxPendingEvents = 200
	maxPendingBytes  = 256 << 10
	// fatalFlushWait bounds how long a fatal event holds the exit so that
	// it leaves the process; fatalCollectWait is then given to a collector
	// in this same process to store it.
	fatalFlushWait   = time.Second
	fatalCollectWait = 250 * time.Millisecond
)

// flusher is a publisher that can wait until what it published has left,
// as *messenger.Client can.
type flusher interface {
	Flush(timeout time.Duration) error
}

// publisherRef wraps a NATSPublisher so it can be stored in an atomic.Pointer.
type publisherRef struct {
	pub NATSPublisher
	// subject is where pub publishes: the per-key subject of pub's public
	// key. A publisher without a key is not stored.
	subject string
}

// standardKeys are the zerolog/logger-managed keys that are lifted into
// dedicated LogEntry fields and therefore removed from the Fields map.
var standardKeys = []string{"level", "message", "time", "application", "component"}

// newCaptureWriter creates a capture writer with the given default component.
// The publisher is nil until AttachPublisher is called.
func newCaptureWriter(defaultComponent string) *captureWriter {
	cw := &captureWriter{defaultComponent: defaultComponent}
	cw.maxPerSec.Store(100)
	cw.windowStart.Store(time.Now().UnixNano())
	return cw
}

// attach configures the publisher, service name, and rate limit. It is called
// from Logger.AttachPublisher.
func (cw *captureWriter) attach(pub NATSPublisher, service string, maxPerSec int64) {
	if maxPerSec <= 0 {
		maxPerSec = 100
	}
	cw.service = service
	cw.maxPerSec.Store(maxPerSec)
	cw.windowStart.Store(time.Now().UnixNano())
	subject := subjectFor(pub, service)
	if subject == "" {
		// No key, no subject the collector takes: the lines stay on the
		// console alone.
		cw.publisher.Store(nil)
		return
	}
	ref := &publisherRef{pub: pub, subject: subject}
	cw.publisher.Store(ref)
	if pub.IsConnected() {
		cw.publishPending(ref)
	}
}

// keep adds an event to pending, dropping the oldest ones it has no room
// for.
func (cw *captureWriter) keep(p []byte) {
	if len(p) > maxPendingBytes {
		return
	}
	cw.pendingMu.Lock()
	defer cw.pendingMu.Unlock()
	cw.pending = append(cw.pending, append([]byte(nil), p...))
	cw.pendingBytes += len(p)
	for len(cw.pending) > maxPendingEvents || cw.pendingBytes > maxPendingBytes {
		cw.pendingBytes -= len(cw.pending[0])
		cw.pending[0] = nil
		cw.pending = cw.pending[1:]
		cw.pendingLost++
	}
}

// publishPending publishes the kept events in the order they were written.
// The collector stamps an entry with its arrival, so each carries the time
// it was written in the field "writtenAt".
func (cw *captureWriter) publishPending(ref *publisherRef) {
	cw.pendingMu.Lock()
	events, lost := cw.pending, cw.pendingLost
	cw.pending, cw.pendingBytes, cw.pendingLost = nil, 0, 0
	cw.pendingMu.Unlock()
	if len(events) == 0 {
		return
	}
	go func() {
		if lost > 0 {
			cw.publishDropped(ref, lost, "kept no more while the publisher was away")
		}
		for _, p := range events {
			if data := cw.entry(p, true); data != nil {
				_ = ref.pub.PublishRaw(ref.subject, data)
			}
		}
	}()
}

// publishDropped publishes one warn entry that says how many lines the
// log store will not have. It goes to the publisher alone: written through
// the logger it would be counted itself.
func (cw *captureWriter) publishDropped(ref *publisherRef, n int64, why string) {
	entry := logentry.NewLogEntryWithFields(cw.service, "warn", "logger: lines not published", cw.defaultComponent,
		map[string]interface{}{"count": n, "reason": why})
	if data, err := json.Marshal(entry); err == nil {
		_ = ref.pub.PublishRaw(ref.subject, data)
	}
}

// Write implements io.Writer. It parses one zerolog JSON event, builds a
// logentry.LogEntry carrying the remaining keys as Fields, and publishes it
// fire-and-forget. An event that cannot be published yet is kept, up to a
// bound, and published once it can be. A fatal event, after which zerolog
// ends the process, is published before Write returns. It always returns
// len(p), nil so logging is never broken.
func (cw *captureWriter) Write(p []byte) (int, error) {
	ref := cw.publisher.Load()
	if ref == nil || !ref.pub.IsConnected() {
		cw.keep(p)
		// An attach or a reconnect in between saw nothing to publish.
		if ref = cw.publisher.Load(); ref != nil && ref.pub.IsConnected() {
			cw.publishPending(ref)
		}
		return len(p), nil
	}
	cw.publishPending(ref)
	fatal := bytes.Contains(p, []byte(`"level":"fatal"`))
	if !cw.allowEntry(ref) && !fatal {
		return len(p), nil
	}
	data := cw.entry(p, false)
	if data == nil {
		return len(p), nil
	}
	if fatal {
		_ = ref.pub.PublishRaw(ref.subject, data)
		if f, ok := ref.pub.(flusher); ok && f.Flush(fatalFlushWait) == nil {
			time.Sleep(fatalCollectWait)
		}
		return len(p), nil
	}
	// Fire-and-forget: don't block the caller.
	go func() {
		_ = ref.pub.PublishRaw(ref.subject, data)
	}()
	return len(p), nil
}

// entry is the JSON of the logentry.LogEntry for one zerolog event, nil
// for one that does not parse. late adds the time the event was written.
func (cw *captureWriter) entry(p []byte, late bool) []byte {
	var raw map[string]interface{}
	if err := json.Unmarshal(p, &raw); err != nil {
		// Not valid JSON (shouldn't happen with zerolog) -- never break logging.
		return nil
	}

	// Extract level and message.
	level := "info"
	if lvl, ok := raw["level"].(string); ok && lvl != "" {
		level = normalizeLevel(lvl)
	}
	message, _ := raw["message"].(string)

	// Component comes from the event's "component" field, falling back to the
	// writer's configured default.
	component := cw.defaultComponent
	if comp, ok := raw["component"].(string); ok && comp != "" {
		component = comp
	}
	written := raw["time"]

	// Remove the standard keys, leaving the remainder as structured fields.
	for _, k := range standardKeys {
		delete(raw, k)
	}
	if late && written != nil {
		raw["writtenAt"] = written
	}
	var fields map[string]interface{}
	if len(raw) > 0 {
		fields = raw
	}

	data, err := json.Marshal(logentry.NewLogEntryWithFields(cw.service, level, message, component, fields))
	if err != nil {
		return nil
	}
	return data
}

// allowEntry returns true if this entry is within the per-second rate
// limit. The first entry of a new window reports what the last one dropped.
func (cw *captureWriter) allowEntry(ref *publisherRef) bool {
	now := time.Now().UnixNano()
	windowStart := cw.windowStart.Load()
	elapsed := now - windowStart

	// Reset window every second.
	if elapsed >= int64(time.Second) {
		cw.mu.Lock()
		if time.Now().UnixNano()-cw.windowStart.Load() >= int64(time.Second) {
			if n := cw.dropped.Swap(0); n > 0 {
				go cw.publishDropped(ref, n, "over the rate limit")
			}
			cw.count.Store(0)
			cw.windowStart.Store(time.Now().UnixNano())
		}
		cw.mu.Unlock()
	}

	current := cw.count.Add(1)
	if current > cw.maxPerSec.Load() {
		cw.dropped.Add(1)
		return false
	}
	return true
}

// normalizeLevel maps a zerolog level string to the canonical set used by
// LogEntry (matching levelToString). Zerolog emits "panic" for panic-level
// events; both panic and fatal collapse to "fatal".
func normalizeLevel(lvl string) string {
	switch lvl {
	case "trace":
		return "debug"
	case "debug", "info", "warn", "error":
		return lvl
	case "fatal", "panic":
		return "fatal"
	default:
		return "info"
	}
}
