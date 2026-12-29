package admin

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const stepUpRoute = "/api/v1/users/me/step-up"

// stepUpFixture is the TOTP fixture with the step-up required for 15 minutes
// and the member enrolled, a step after its enrolment.
func stepUpFixture(t *testing.T) (*vaultFixture, *testClock, string) {
	t.Helper()
	f, clock := totpFixture(t)
	require.NoError(t, f.as.EnableStepUp(StepUpOptions{Required: true, Window: 15 * time.Minute}))
	secret := f.enrol(t, clock, f.member, f.tenant)
	clock.add(TOTPPeriod)
	return f, clock, secret
}

func (f *vaultFixture) stepUpState(t *testing.T, u tokenTestUser, account string) client.StepUpState {
	t.Helper()
	r := f.as_(u, account, "GET", stepUpRoute, nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var s client.StepUpState
	r.decode(t, &s)
	return s
}

func (f *vaultFixture) openStepUp(t *testing.T, u tokenTestUser, account, code string) vaultReply {
	t.Helper()
	return f.as_(u, account, "POST", stepUpRoute, map[string]string{"code": code}, t)
}

func stepUpReason(t *testing.T, r vaultReply) string {
	t.Helper()
	var e struct{ Error, Reason string }
	r.decode(t, &e)
	assert.NotEmpty(t, e.Error)
	return e.Reason
}

func TestTheStepUpIsNotThereUntilTheHostTurnsItOn(t *testing.T) {
	f, _ := totpFixture(t)
	assert.Equal(t, http.StatusNotFound, f.as_(f.member, f.tenant, "GET", stepUpRoute, nil, t).status)
	assert.Equal(t, http.StatusNotFound, f.openStepUp(t, f.member, f.tenant, "000000").status)
	_, err := f.as.StepUpState(f.tenant, f.member.user.ID)
	assert.Error(t, err)
	_, err = f.as.OpenStepUp(f.tenant, f.member.user.ID, "000000")
	assert.Error(t, err)
	for _, window := range []time.Duration{0, time.Minute - 1, 24*time.Hour + 1, -time.Hour} {
		assert.Error(t, f.as.EnableStepUp(StepUpOptions{Required: true, Window: window}), window)
	}
	assert.Equal(t, http.StatusNotFound, f.as_(f.member, f.tenant, "GET", stepUpRoute, nil, t).status, "an error leaves it off")
	for _, window := range []time.Duration{time.Minute, 24 * time.Hour} {
		assert.NoError(t, f.as.EnableStepUp(StepUpOptions{Required: true, Window: window}))
	}
}

func TestACodeOpensTheStepUpForItsWindow(t *testing.T) {
	f, clock, secret := stepUpFixture(t)
	assert.Equal(t, client.StepUpState{Required: true, Enrolled: true}, f.stepUpState(t, f.member, f.tenant))
	assert.NotContains(t, string(f.as_(f.member, f.tenant, "GET", stepUpRoute, nil, t).body), "until", "left out while it is shut")

	code := codeAt(t, secret, clock.now(), 0)
	r := f.openStepUp(t, f.member, f.tenant, code[:3]+" "+code[3:])
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var opened client.StepUpState
	r.decode(t, &opened)
	assert.True(t, opened.Until.Equal(clock.now().Add(15*time.Minute)))
	state, err := f.as.StepUpState(f.tenant, f.member.user.ID)
	require.NoError(t, err)
	assert.True(t, state.Until.Equal(opened.Until), "one book for the routes and the process")

	// A code is used once: replayed, it opens nothing and extends nothing.
	clock.add(time.Second)
	replayed := f.openStepUp(t, f.member, f.tenant, code)
	assert.Equal(t, http.StatusForbidden, replayed.status)
	assert.Equal(t, client.StepUpInvalid, stepUpReason(t, replayed))
	assert.True(t, f.stepUpState(t, f.member, f.tenant).Until.Equal(opened.Until))
	assert.ErrorIs(t, f.as.VerifyTOTP(f.tenant, f.member.user.ID, code), ErrTOTPInvalid, "nor elsewhere")

	clock.add(15*time.Minute - 2*time.Second)
	assert.False(t, f.stepUpState(t, f.member, f.tenant).Until.IsZero())
	clock.add(time.Second)
	assert.True(t, f.stepUpState(t, f.member, f.tenant).Until.IsZero())

	// A code used elsewhere opens nothing here.
	elsewhere := codeAt(t, secret, clock.now(), 0)
	require.NoError(t, f.as.VerifyTOTP(f.tenant, f.member.user.ID, elsewhere))
	assert.Equal(t, client.StepUpInvalid, stepUpReason(t, f.openStepUp(t, f.member, f.tenant, elsewhere)))

	assert.Equal(t, client.StepUpNotEnrolled, stepUpReason(t, f.openStepUp(t, f.tenantAdmin, f.tenant, "123456")))
	f.noLeak(t, []string{secret, code, code[:3] + " " + code[3:], elsewhere, "123456"}, r.body, replayed.body)
}

func TestTheStepUpIsTheBearersOwnAndNobodyElses(t *testing.T) {
	f, clock, secret := stepUpFixture(t)
	other := f.enrol(t, clock, f.tenantAdmin, f.tenant)
	clock.add(TOTPPeriod)

	// Another user's bearer with this user's right code, and with every way
	// to name this user.
	code := codeAt(t, secret, clock.now(), 0)
	r := f.do(t, f.tenantAdmin.bearer, f.tenant, "POST", stepUpRoute+"?userID="+f.member.user.ID, map[string]string{
		"code": code, "user_id": f.member.user.ID, "id": f.member.user.ID, "public_key": f.member.user.PublicKey})
	assert.Equal(t, client.StepUpInvalid, stepUpReason(t, r))
	assert.True(t, f.stepUpState(t, f.member, f.tenant).Until.IsZero())

	// What one opens is open for one.
	require.Equal(t, http.StatusOK, f.openStepUp(t, f.tenantAdmin, f.tenant, codeAt(t, other, clock.now(), 0)).status)
	assert.False(t, f.stepUpState(t, f.tenantAdmin, f.tenant).Until.IsZero())
	assert.True(t, f.stepUpState(t, f.member, f.tenant).Until.IsZero())

	// A service, a holder of every capability, an agent and an API key.
	sv := f.namedService(t, f.tenant, "worker")
	f.holdCapabilities(t, f.tenant, map[*user.Service][]string{sv: {CapabilityIdentitiesResolve, CapabilityAgentsManage, CapabilityGatewayKeys, CapabilityGatewayRead}})
	_, agentBearer := f.agentToken(t, f.tenant, "reader")
	_, apiKey := f.apiKeyOf(t, f.tenant, f.member.user.PublicKey, IdentityKindUser, f.member.user.ID, false)
	for name, bearer := range map[string]string{"a service": f.bearerOfService(t, f.tenant, sv), "an agent": agentBearer, "an API key of the user": apiKey} {
		assert.Equal(t, http.StatusForbidden, f.do(t, bearer, f.tenant, "GET", stepUpRoute, nil).status, name)
		assert.Equal(t, http.StatusForbidden, f.do(t, bearer, f.tenant, "POST", stepUpRoute, map[string]string{"code": code}).status, name)
	}
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", f.tenant, "GET", stepUpRoute, nil).status)
	assert.True(t, f.stepUpState(t, f.member, f.tenant).Until.IsZero())
	// None of them used the code up.
	assert.Equal(t, http.StatusOK, f.openStepUp(t, f.member, f.tenant, code).status)
}

func TestWrongCodesOfTheStepUpCountTowardTheOneLockout(t *testing.T) {
	f, clock, secret := stepUpFixture(t)
	id := f.member.user.ID
	// Two here, one through the method, two at the enrolment's own route.
	for _, code := range []string{"000000", "abc"} {
		assert.Equal(t, client.StepUpInvalid, stepUpReason(t, f.openStepUp(t, f.member, f.tenant, code)))
	}
	assert.ErrorIs(t, f.as.VerifyTOTP(f.tenant, id, "000000"), ErrTOTPInvalid)
	for range 2 {
		assert.Equal(t, http.StatusBadRequest, f.as_(f.member, f.tenant, "POST", "/api/v1/users/me/totp/remove", map[string]string{"code": "000000"}, t).status)
	}
	right := codeAt(t, secret, clock.now(), 0)
	r := f.openStepUp(t, f.member, f.tenant, right)
	assert.Equal(t, http.StatusTooManyRequests, r.status)
	assert.Equal(t, client.StepUpRateLimited, stepUpReason(t, r))
	assert.ErrorIs(t, f.as.VerifyTOTP(f.tenant, id, right), ErrTOTPRateLimited)
	assert.True(t, f.stepUpState(t, f.member, f.tenant).Until.IsZero())

	clock.add(TOTPLockout)
	assert.Equal(t, http.StatusOK, f.openStepUp(t, f.member, f.tenant, codeAt(t, secret, clock.now(), 0)).status)

	// And here alone, with a request without a code counting for nothing.
	clock.add(TOTPPeriod)
	for range TOTPFailures {
		assert.Equal(t, http.StatusBadRequest, f.openStepUp(t, f.member, f.tenant, " ").status)
	}
	for range TOTPFailures {
		assert.Equal(t, client.StepUpInvalid, stepUpReason(t, f.openStepUp(t, f.member, f.tenant, "000000")))
	}
	assert.ErrorIs(t, f.as.VerifyTOTP(f.tenant, id, codeAt(t, secret, clock.now(), 0)), ErrTOTPRateLimited)
}

func TestTheStepUpShutsWithTheUsersSessionsAndAuthenticator(t *testing.T) {
	f, clock, secret := stepUpFixture(t)
	u := f.member.user
	open := func() {
		t.Helper()
		clock.add(TOTPPeriod)
		s, err := f.as.OpenStepUp(f.tenant, u.ID, codeAt(t, secret, clock.now(), 0))
		require.NoError(t, err)
		require.False(t, s.Until.IsZero())
	}
	shut := func(why string) {
		t.Helper()
		s, err := f.as.StepUpState(f.tenant, u.ID)
		require.NoError(t, err)
		assert.True(t, s.Until.IsZero(), why)
	}
	open()
	_, err := f.as.revokeUserSessions(f.tenant, u)
	require.NoError(t, err)
	shut("the sessions were revoked")

	// Without the call, the record says it.
	open()
	_, err = f.as.st.UpdateUser(f.tenant, u.ID, func(cur *user.User) error { cur.TokensValidAfter++; return nil })
	require.NoError(t, err)
	shut("the record's not-before moved")

	open()
	f.as.stepUp.shut(f.tenant, u.ID)
	shut("shut")

	// A lost device: the enrolment goes, and another one opens nothing by
	// itself.
	open()
	require.Equal(t, http.StatusNoContent, f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/users/"+u.ID+"/totp", nil, t).status)
	shut("the authenticator was removed")
	require.NoError(t, f.as.st.putTOTP(f.tenant, &totpRecord{UserID: u.ID, Secret: "x", EnrolledAt: clock.now()}))
	shut("another authenticator")

	require.NoError(t, f.as.st.DeleteUser(f.tenant, u.ID))
	_, err = f.as.StepUpState(f.tenant, u.ID)
	assert.Error(t, err, "nobody is no user with a shut step-up")
}

func TestAStepUpThatIsNotRequiredLooksAtNoCode(t *testing.T) {
	f, clock := totpFixture(t)
	require.NoError(t, f.as.EnableStepUp(StepUpOptions{}))
	secret := f.enrol(t, clock, f.member, f.tenant)
	clock.add(TOTPPeriod)
	for range TOTPFailures + 1 {
		r := f.openStepUp(t, f.member, f.tenant, "000000")
		require.Equal(t, http.StatusOK, r.status)
		assert.JSONEq(t, `{"required":false,"enrolled":true}`, strings.TrimSpace(string(r.body)))
	}
	assert.Equal(t, http.StatusOK, f.as_(f.member, f.tenant, "POST", stepUpRoute, nil, t).status)
	assert.NoError(t, f.as.VerifyTOTP(f.tenant, f.member.user.ID, codeAt(t, secret, clock.now(), 0)), "nothing was counted")
	assert.Equal(t, client.StepUpState{}, f.stepUpState(t, f.tenantAdmin, f.tenant))
}
