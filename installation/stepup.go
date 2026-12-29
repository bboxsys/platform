package installation

import (
	"context"
	"net/http"

	"github.com/bboxsys/platform/admin/client"
)

// StepUpClientOptions configure NewStepUp.
type StepUpClientOptions struct {
	AdminURL string
	Client   *http.Client
}

// StepUp asks the admin server for a person's second factor with that
// person's own bearer. No answer is cached.
type StepUp struct{}

// NewStepUp is a StepUp over GET and POST /api/v1/users/me/step-up.
func NewStepUp(o StepUpClientOptions) *StepUp { return &StepUp{} }

// State says whether it is open. An error wraps ErrUnavailable.
func (s *StepUp) State(ctx context.Context, accountID, bearer string) (client.StepUpState, error) {
	return client.StepUpState{}, errNotBuilt
}

// Open opens it with a code. A refusal is a *client.StepUpRefusal; anything
// else wraps ErrUnavailable.
func (s *StepUp) Open(ctx context.Context, accountID, bearer, code string) (client.StepUpState, error) {
	return client.StepUpState{}, errNotBuilt
}
