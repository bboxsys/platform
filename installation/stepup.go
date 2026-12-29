package installation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/bboxsys/platform/admin/client"
)

// stepUpPath is the user's own step-up at the admin server.
const stepUpPath = "/api/v1/users/me/step-up"

// StepUpClientOptions configure NewStepUp.
type StepUpClientOptions struct {
	AdminURL string
	Client   *http.Client
}

// StepUp asks the admin server for a person's second factor with that
// person's own bearer. It has no token of its own and names no user, so
// that no process can state whose step-up it reads. No answer is cached.
type StepUp struct{ o ClientOptions }

// NewStepUp is a StepUp over GET and POST /api/v1/users/me/step-up.
func NewStepUp(o StepUpClientOptions) *StepUp {
	return &StepUp{o: ClientOptions{BaseURL: o.AdminURL, Client: o.Client}}
}

// State says whether it is open. An error wraps ErrUnavailable: it is not
// open then, and the caller is told to ask again.
func (s *StepUp) State(ctx context.Context, accountID, bearer string) (client.StepUpState, error) {
	return s.call(ctx, http.MethodGet, accountID, bearer, nil)
}

// Open opens it with a code. A refusal is a *client.StepUpRefusal; anything
// else wraps ErrUnavailable. The code is in no error.
func (s *StepUp) Open(ctx context.Context, accountID, bearer, code string) (client.StepUpState, error) {
	return s.call(ctx, http.MethodPost, accountID, bearer, map[string]string{"code": code})
}

func (s *StepUp) call(ctx context.Context, method, accountID, bearer string, body any) (client.StepUpState, error) {
	route := method + " " + stepUpPath
	if bearer == "" {
		return client.StepUpState{}, fmt.Errorf("%s: %w: the request carries no sign-in", route, ErrUnavailable)
	}
	a, err := Send(ctx, s.o, Call{Method: method, Path: stepUpPath, Bearer: bearer, Account: accountID, Body: body})
	if err != nil {
		return client.StepUpState{}, err
	}
	if a.Status == http.StatusOK {
		// Required is always in the answer: without it nothing was said, and
		// "not required" must never be read out of silence.
		var said struct {
			Required *bool `json:"required"`
		}
		var out client.StepUpState
		if err := a.Decode(&said); err != nil {
			return client.StepUpState{}, err
		}
		if err := a.Decode(&out); err != nil {
			return client.StepUpState{}, err
		}
		if said.Required == nil {
			return client.StepUpState{}, fmt.Errorf("%s: %w: the answer does not fit the question", route, ErrUnavailable)
		}
		return out, nil
	}
	if method == http.MethodPost {
		if reason := refusalReason(a); reason != "" {
			return client.StepUpState{}, &client.StepUpRefusal{Reason: reason}
		}
	}
	return client.StepUpState{}, fmt.Errorf("%s: %w: status %d", route, ErrUnavailable, a.Status)
}

// refusalReason is why a code opened nothing, "" for an answer that is not
// about the code.
func refusalReason(a Answer) string {
	var said struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(a.Body, &said)
	switch {
	case a.Status == http.StatusBadRequest:
		// No code was given.
		return client.StepUpInvalid
	case a.Status == http.StatusForbidden && (said.Reason == client.StepUpNotEnrolled || said.Reason == client.StepUpInvalid):
		return said.Reason
	case a.Status == http.StatusTooManyRequests && said.Reason == client.StepUpRateLimited:
		return said.Reason
	}
	return ""
}
