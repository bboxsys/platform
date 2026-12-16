package gateway

import (
	"encoding/json"
	"regexp"
	"strings"
)

// What the log line of a call an upstream refused (a 4xx it answered)
// says of why: the error's type and the request field its message names
// first, each only when it is a token and never text. An upstream's
// message is never logged whole: it can quote the request.
//
// Anthropic answers {"type":"error","error":{"type":"invalid_request_error",
// "message":"context_management: Extra inputs are not permitted"}}, the
// OpenAI dialect {"error":{"type":..., "code":..., "message":...}} and
// Google {"error":{"status":"INVALID_ARGUMENT","message":...}}.

var (
	// refusalToken is an error type or code: one word of at most 64.
	refusalToken = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)
	// refusalField is a request path such as context_management or
	// messages.0.content.1.
	refusalField = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z0-9_]+){0,7}$`)
)

// maxRefusalField bounds the field a log line names.
const maxRefusalField = 64

// refusalFacts reads an upstream's error body for its type and the field
// its message begins with ("field: ..."). Either is empty when the body
// has none that is a token.
func refusalFacts(raw []byte) (errType, field string) {
	var body struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &body) != nil || len(body.Error) == 0 {
		return "", ""
	}
	var e struct {
		Type    string          `json:"type"`
		Status  string          `json:"status"`
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(body.Error, &e) != nil {
		return "", ""
	}
	var code string
	_ = json.Unmarshal(e.Code, &code)
	for _, t := range []string{e.Type, e.Status, code} {
		if refusalToken.MatchString(t) {
			errType = t
			break
		}
	}
	if head, _, ok := strings.Cut(e.Message, ":"); ok && len(head) <= maxRefusalField && refusalField.MatchString(head) {
		field = head
	}
	return errType, field
}
