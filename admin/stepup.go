package admin

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/admin/client"
)

// The step-up (docs/INSTALLATION.md): the authenticator code that opens, for
// a while, what a product asks it for. One book serves every process of a
// product: each asks with the bearer of the person whose request it has, and
// no route takes the name of a user. What is open is in memory alone. A code
// is checked as every TOTP code is (totp.go), under the same lockout, and is
// in no log line, error or answer.

// StepUpOptions configures EnableStepUp.
type StepUpOptions struct {
	Required bool          // false: nothing asks, and State says so
	Window   time.Duration // 1 minute to 24 hours
}

// Bounds of StepUpOptions.Window.
const (
	minStepUpWindow = time.Minute
	maxStepUpWindow = 24 * time.Hour
)

// errStepUpOff is the methods' error until EnableStepUp was called.
var errStepUpOff = errors.New("admin: the step-up is not turned on")

// stepUpBook is what is open, by user, in memory alone.
type stepUpBook struct {
	mu   sync.Mutex
	o    *StepUpOptions // nil: off
	open map[stepUpUser]stepUpEntry
}

type stepUpUser struct{ accountID, userID string }

// stepUpEntry is until when a code opened the step-up, and what the user's
// record said then: a revocation of the sessions, another key and another
// authenticator each shut it, whether or not anybody called shut.
type stepUpEntry struct {
	until            time.Time
	publicKey        string
	tokensValidAfter int64
	enrolledAt       time.Time
}

// options returns what EnableStepUp was given.
func (b *stepUpBook) options() (StepUpOptions, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.o == nil {
		return StepUpOptions{}, false
	}
	return *b.o, true
}

// shut closes what the user has open. Every end of a user's sessions calls
// it (revokeUserSessions).
func (b *stepUpBook) shut(accountID, userID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.open, stepUpUser{accountID, userID})
}

// at returns the user's entry that is open at now.
func (b *stepUpBook) at(accountID, userID string, now time.Time) (stepUpEntry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := stepUpUser{accountID, userID}
	e, ok := b.open[key]
	if ok && !now.Before(e.until) {
		delete(b.open, key)
		ok = false
	}
	return e, ok
}

// put opens the user's entry, and drops those that have run out.
func (b *stepUpBook) put(accountID, userID string, e stepUpEntry, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, old := range b.open {
		if !now.Before(old.until) {
			delete(b.open, k)
		}
	}
	if b.open == nil {
		b.open = map[stepUpUser]stepUpEntry{}
	}
	b.open[stepUpUser{accountID, userID}] = e
}

// EnableStepUp turns the two routes on; without it they answer 404. Called
// again, it takes the new options and shuts whatever is open.
func (adminServer *AdminServer) EnableStepUp(o StepUpOptions) error {
	if (o.Required || o.Window != 0) && (o.Window < minStepUpWindow || o.Window > maxStepUpWindow) {
		return errors.New("admin: step-up: the window is 1 minute to 24 hours")
	}
	b := &adminServer.stepUp
	b.mu.Lock()
	defer b.mu.Unlock()
	b.o, b.open = &o, nil
	return nil
}

// stepUpRecord is what the user's record and authenticator say now, as an
// entry without its end. enrolled is false without an authenticator.
func (adminServer *AdminServer) stepUpRecord(accountID, userID string) (e stepUpEntry, enrolled bool, err error) {
	u, err := adminServer.st.GetUserByID(accountID, userID)
	if err != nil {
		return e, false, err
	}
	if u.ID != userID || u.PublicKey == "" {
		return e, false, errors.New("admin: step-up: no such user")
	}
	rec, err := adminServer.st.getTOTP(accountID, userID)
	if err != nil {
		return e, false, err
	}
	e = stepUpEntry{publicKey: u.PublicKey, tokensValidAfter: u.TokensValidAfter}
	if rec.enrolled() {
		e.enrolledAt = rec.EnrolledAt
	}
	return e, rec.enrolled(), nil
}

// StepUpState says whether the user's second factor is open: accountID and
// store id, as GetUserByID takes them. An error is no answer, and what asks
// for the step-up does not go on.
func (adminServer *AdminServer) StepUpState(accountID, userID string) (client.StepUpState, error) {
	o, on := adminServer.stepUp.options()
	if !on {
		return client.StepUpState{}, errStepUpOff
	}
	now, enrolled, err := adminServer.stepUpRecord(accountID, userID)
	if err != nil {
		return client.StepUpState{}, err
	}
	out := client.StepUpState{Required: o.Required, Enrolled: enrolled}
	if !o.Required || !enrolled {
		return out, nil
	}
	e, open := adminServer.stepUp.at(accountID, userID, adminServer.totp.clock())
	if open && e.publicKey == now.publicKey && e.tokensValidAfter == now.tokensValidAfter && e.enrolledAt.Equal(now.enrolledAt) {
		out.Until = e.until
	}
	return out, nil
}

// OpenStepUp opens it with a code, for the window. A refusal is a
// *client.StepUpRefusal; failures count toward the lockout of VerifyTOTP.
// With Required false the code is not looked at.
func (adminServer *AdminServer) OpenStepUp(accountID, userID, code string) (client.StepUpState, error) {
	o, on := adminServer.stepUp.options()
	if !on {
		return client.StepUpState{}, errStepUpOff
	}
	if !o.Required {
		return adminServer.StepUpState(accountID, userID)
	}
	// Read before the code is checked: sessions revoked meanwhile leave the
	// entry with the old value, which opens nothing.
	e, _, err := adminServer.stepUpRecord(accountID, userID)
	if err != nil {
		return client.StepUpState{}, err
	}
	switch err := adminServer.verifyTOTP(accountID, userID, code, "step_up"); {
	case errors.Is(err, ErrTOTPNotEnrolled):
		return client.StepUpState{}, &client.StepUpRefusal{Reason: client.StepUpNotEnrolled}
	case errors.Is(err, ErrTOTPInvalid):
		return client.StepUpState{}, &client.StepUpRefusal{Reason: client.StepUpInvalid}
	case errors.Is(err, ErrTOTPRateLimited):
		return client.StepUpState{}, &client.StepUpRefusal{Reason: client.StepUpRateLimited}
	case err != nil:
		return client.StepUpState{}, err
	}
	now := adminServer.totp.clock()
	e.until = now.Add(o.Window).UTC()
	adminServer.stepUp.put(accountID, userID, e, now)
	return adminServer.StepUpState(accountID, userID)
}

// stepUpSelf is the user a step-up route works on: the bearer's own, and
// nobody a request could name. ok is false once it has answered: 404 while
// the step-up is off, 403 for a caller that is not a user on record.
func (adminServer *AdminServer) stepUpSelf(w http.ResponseWriter, r *http.Request) (idCaller, bool) {
	if _, on := adminServer.stepUp.options(); !on {
		writeErrorJSON(w, http.StatusNotFound, "the step-up is not turned on")
		return idCaller{}, false
	}
	return adminServer.totpSelf(w, r)
}

// GetMyStepUp serves GET /api/v1/users/me/step-up.
func (adminServer *AdminServer) GetMyStepUp(w http.ResponseWriter, r *http.Request) {
	c, ok := adminServer.stepUpSelf(w, r)
	if !ok {
		return
	}
	state, err := adminServer.StepUpState(c.Account, c.ID)
	adminServer.answerStepUp(w, state, err)
}

// OpenMyStepUp serves POST /api/v1/users/me/step-up.
func (adminServer *AdminServer) OpenMyStepUp(w http.ResponseWriter, r *http.Request) {
	c, ok := adminServer.stepUpSelf(w, r)
	if !ok {
		return
	}
	code := ""
	if o, _ := adminServer.stepUp.options(); o.Required {
		if code, ok = readTOTPCode(w, r); !ok {
			return
		}
		if strings.TrimSpace(code) == "" {
			writeErrorJSON(w, http.StatusBadRequest, "a code is required")
			return
		}
	}
	state, err := adminServer.OpenStepUp(c.Account, c.ID, code)
	adminServer.answerStepUp(w, state, err)
}

// answerStepUp answers the state, or why there is none.
func (adminServer *AdminServer) answerStepUp(w http.ResponseWriter, state client.StepUpState, err error) {
	w.Header().Set("Cache-Control", "no-store")
	refusal := (*client.StepUpRefusal)(nil)
	switch {
	case err == nil:
		writeJSONBody(w, http.StatusOK, state)
	case errors.As(err, &refusal):
		status, msg := http.StatusForbidden, ErrTOTPInvalid.Error()
		switch refusal.Reason {
		case client.StepUpNotEnrolled:
			msg = ErrTOTPNotEnrolled.Error()
		case client.StepUpRateLimited:
			status, msg = http.StatusTooManyRequests, ErrTOTPRateLimited.Error()
		}
		writeJSONBody(w, status, map[string]string{"error": msg, "reason": refusal.Reason})
	default:
		adminServer.Logger.ErrorE().Err(err).Msg("step-up: the state could not be read")
		writeErrorJSON(w, http.StatusInternalServerError, "the step-up could not be read")
	}
}
