package agentkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/bboxsys/platform/ai"
	"github.com/google/jsonschema-go/jsonschema"
)

// DefaultSubmitName is the submit tool's name when Submit.Name is empty.
const DefaultSubmitName = "submit"

// MaxSubmitAttempts is how many invalid submit inputs a run takes: the
// first is answered with what is wrong so the model can call again; the
// last ends the run.
const MaxSubmitAttempts = 2

// maxSubmitBytes bounds a submit input.
const maxSubmitBytes = 256 * 1024

// Submit is a structured-output tool: the model hands its result in by
// calling it, with an input that must match Schema. Once a call is valid
// the run ends at once, with no further model turn, and Result.Submitted
// holds the input. An invalid call is answered with what is wrong, so the
// model can call again within the run, MaxSubmitAttempts in all.
type Submit struct {
	// Name is the tool's name; empty means DefaultSubmitName.
	Name string
	// Description tells the model what to submit and when.
	Description string
	// Schema is the JSON Schema of the input: an object, draft 2020-12 or
	// draft-07.
	Schema json.RawMessage
	// Check, when set, is further validation after the schema's. Its error
	// text is shown to the model, never logged.
	Check func(input json.RawMessage) error
}

func (s *Submit) name() string {
	if s.Name == "" {
		return DefaultSubmitName
	}
	return s.Name
}

// Causes of a run's context ending that the submit tool sets.
var (
	errSubmitted     = errors.New("agentkit: submit recorded")
	errSubmitInvalid = errors.New("agentkit: submit invalid too often")
)

// submitTool is the Submit of one run: it records the first valid input
// and cancels the run.
type submitTool struct {
	spec     *Submit
	schema   *jsonschema.Resolved
	cancel   context.CancelCauseFunc
	mu       sync.Mutex
	recorded json.RawMessage
	invalid  int
}

func newSubmitTool(s *Submit, cancel context.CancelCauseFunc) (*submitTool, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(s.Schema, &schema); err != nil {
		return nil, fmt.Errorf("agentkit: submit schema: %w", err)
	}
	if schema.Type != "object" {
		return nil, errors.New("agentkit: submit schema must be of type object")
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("agentkit: submit schema: %w", err)
	}
	return &submitTool{spec: s, schema: resolved, cancel: cancel}, nil
}

func (t *submitTool) Name() string { return t.spec.name() }

func (t *submitTool) Description() string {
	if t.spec.Description != "" {
		return t.spec.Description
	}
	return "Submit your result. Call this once, when you are done; the run ends when the input is valid."
}

func (t *submitTool) InputSchema() json.RawMessage { return t.spec.Schema }

// ReadOnly is false so that a turn's calls around a submit run in order.
func (t *submitTool) ReadOnly() bool { return false }

func (t *submitTool) Execute(_ context.Context, input json.RawMessage) (ai.Result, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.recorded != nil {
		return ai.Result{Content: "Already recorded."}, nil
	}
	if problem := t.validate(input); problem != "" {
		t.invalid++
		if t.invalid >= MaxSubmitAttempts {
			t.cancel(errSubmitInvalid)
			return ai.ErrorResult("The input is invalid again (%s). The run ends here.", problem), nil
		}
		return ai.ErrorResult("The input is invalid: %s. Fix it and call %s again.", problem, t.Name()), nil
	}
	var compact bytes.Buffer
	json.Compact(&compact, input)
	t.recorded = compact.Bytes()
	t.cancel(errSubmitted)
	return ai.Result{Content: "Recorded."}, nil
}

// validate returns what is wrong with input, "" when nothing is.
func (t *submitTool) validate(input json.RawMessage) string {
	if len(input) > maxSubmitBytes {
		return fmt.Sprintf("it is larger than %d bytes", maxSubmitBytes)
	}
	var instance any
	if err := json.Unmarshal(input, &instance); err != nil {
		return "it is not JSON"
	}
	if err := t.schema.Validate(instance); err != nil {
		return ai.Truncate(err.Error(), 2000)
	}
	if t.spec.Check != nil {
		if err := t.spec.Check(input); err != nil {
			return ai.Truncate(err.Error(), 2000)
		}
	}
	return ""
}

func (t *submitTool) result() json.RawMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.recorded
}
