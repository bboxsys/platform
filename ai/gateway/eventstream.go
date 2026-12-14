package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
)

// relayFrames passes Bedrock's streamed answer (InvokeModelWithResponseStream,
// AWS event-stream frames, each checked against its CRCs) to the caller as
// Anthropic server-sent events: every chunk's bytes are one Anthropic
// event, written as "event: {type}" and its data line and flushed, the
// one with the usage with the call's cost (withAnswerCost). An
// exception frame ends the stream with an Anthropic error event that names
// the exception's type, never its message. A caller that leaves is
// followed as in relayStream (leaveWatch): after the answer's last
// content the frames are read on, written nowhere, to the upstream's
// usage.
func (s *Server) relayFrames(w http.ResponseWriter, r *http.Request, c *call, a Alias, resp *http.Response, st *sendState, m meter) {
	up := c.upstream
	st.waitDone()
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	flush()
	lw := watchLeave(r.Context(), st)
	defer lw.close()
	dec := eventstream.NewDecoder()
	var payload []byte
	var failed error
	exception, stop := "", false
	for {
		msg, err := dec.Decode(resp.Body, payload)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				failed = err
			}
			break
		}
		payload = msg.Payload[:0]
		switch headerString(msg.Headers, ":message-type") {
		case "event":
			if headerString(msg.Headers, ":event-type") != "chunk" {
				continue
			}
			event, typ, ok := chunkEvent(msg.Payload)
			if !ok {
				failed = errors.New("malformed chunk")
				break
			}
			m.line(event)
			if m.usageLine() {
				event = withAnswerCost(c, a, m, event)
			}
			if !lw.left.Load() {
				if !writeEvent(w, typ, event) {
					lw.leave()
				} else {
					flush()
				}
			}
			lw.past.Store(m.pastContent())
			if lw.done(m) {
				stop = true
			}
		case "exception":
			exception = headerString(msg.Headers, ":exception-type")
		case "error":
			exception = headerString(msg.Headers, ":error-code")
		}
		if stop || failed != nil || exception != "" {
			break
		}
	}
	if exception != "" && !lw.left.Load() {
		ev, _ := json.Marshal(AnthropicErrorBody{Type: "error", Error: ErrorDetail{
			Type:    streamErrorType(exception),
			Message: "the upstream ended the stream (" + clipHeader(exception) + ")",
		}})
		_, _ = io.WriteString(w, "event: error\ndata: ")
		_, _ = w.Write(ev)
		_, _ = io.WriteString(w, "\n\n")
	}
	if !lw.left.Load() {
		flush()
	}
	switch {
	case lw.left.Load() || r.Context().Err() != nil:
		c.outcome = OutcomeCanceled
		if m.complete() {
			up.noteResult("")
		}
	case failed != nil, exception != "":
		c.outcome = OutcomeStreamBroken
		up.noteResult(OutcomeStreamBroken)
	case !m.complete():
		c.outcome = OutcomeStreamIncomplete
		up.noteResult(OutcomeStreamIncomplete)
	default:
		up.noteResult("")
	}
}

// writeEvent writes one Anthropic event; false when the caller is gone.
func writeEvent(w io.Writer, typ string, event []byte) bool {
	if _, err := io.WriteString(w, "event: "+typ+"\ndata: "); err != nil {
		return false
	}
	if _, err := w.Write(event); err != nil {
		return false
	}
	_, err := io.WriteString(w, "\n\n")
	return err == nil
}

// chunkEvent reads a chunk frame's payload, {"bytes": base64}: the
// Anthropic event, compacted onto one line, and its type.
func chunkEvent(payload []byte) ([]byte, string, bool) {
	var chunk struct {
		Bytes string `json:"bytes"`
	}
	if json.Unmarshal(payload, &chunk) != nil || chunk.Bytes == "" {
		return nil, "", false
	}
	raw, err := base64.StdEncoding.DecodeString(chunk.Bytes)
	if err != nil {
		return nil, "", false
	}
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return nil, "", false
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(out.Bytes(), &head) != nil || head.Type == "" || !tokenLike(head.Type) {
		return nil, "", false
	}
	return out.Bytes(), head.Type, true
}

// headerString is a frame header's string value, "" when absent.
func headerString(h eventstream.Headers, name string) string {
	v := h.Get(name)
	if v == nil {
		return ""
	}
	if sv, ok := v.(eventstream.StringValue); ok {
		return string(sv)
	}
	return ""
}

// streamErrorType is the Anthropic error type of a Bedrock stream
// exception.
func streamErrorType(exception string) string {
	switch exception {
	case "throttlingException":
		return "rate_limit_error"
	case "serviceUnavailableException":
		return "overloaded_error"
	case "validationException":
		return "invalid_request_error"
	}
	return "api_error"
}
