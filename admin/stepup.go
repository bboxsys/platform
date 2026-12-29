package admin

import (
	"net/http"
	"time"

	"github.com/bboxsys/platform/admin/client"
)

// StepUpOptions configures EnableStepUp.
type StepUpOptions struct {
	Required bool          // false: nothing asks, and State says so
	Window   time.Duration // 1 minute to 24 hours
}

// stepUpBook is what is open, by user, in memory alone.
type stepUpBook struct{}

// shut closes what the user has open. Every end of a user's sessions calls
// it (revokeUserSessions).
func (b *stepUpBook) shut(accountID, userID string) {}

// EnableStepUp turns the two routes on; without it they answer 404.
func (adminServer *AdminServer) EnableStepUp(o StepUpOptions) error { return errNotBuilt }

// StepUpState says whether the user's second factor is open.
func (adminServer *AdminServer) StepUpState(accountID, userID string) (client.StepUpState, error) {
	return client.StepUpState{}, errNotBuilt
}

// OpenStepUp opens it with a code, for the window. A refusal is a
// *client.StepUpRefusal.
func (adminServer *AdminServer) OpenStepUp(accountID, userID, code string) (client.StepUpState, error) {
	return client.StepUpState{}, errNotBuilt
}

// stepUpOff answers 404: the host has not turned the step-up on.
func stepUpOff(w http.ResponseWriter) {
	writeErrorJSON(w, http.StatusNotFound, "the step-up is not turned on")
}

// GetMyStepUp serves GET /api/v1/users/me/step-up.
func (adminServer *AdminServer) GetMyStepUp(w http.ResponseWriter, r *http.Request) { stepUpOff(w) }

// OpenMyStepUp serves POST /api/v1/users/me/step-up.
func (adminServer *AdminServer) OpenMyStepUp(w http.ResponseWriter, r *http.Request) { stepUpOff(w) }
