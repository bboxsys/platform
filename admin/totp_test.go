package admin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// RFC 6238 appendix B (SHA-1, 8 digits) and RFC 4226 appendix D (6
// digits), with the RFCs' secret.
func TestTOTPVectors(t *testing.T) {
	key := []byte("12345678901234567890")
	for _, v := range []struct {
		unix int64
		code string
	}{
		{59, "94287082"}, {1111111109, "07081804"}, {1111111111, "14050471"},
		{1234567890, "89005924"}, {2000000000, "69279037"}, {20000000000, "65353130"},
	} {
		step := totpStep(time.Unix(v.unix, 0))
		assert.Equal(t, v.code, hotp(key, uint64(step), 8), "T=%d", v.unix)
		assert.Equal(t, v.code[2:], hotp(key, uint64(step), TOTPDigits), "T=%d, 6 digits", v.unix)
	}
	for counter, code := range []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"} {
		assert.Equal(t, code, hotp(key, uint64(counter), 6), "HOTP counter %d", counter)
	}

	// One step either side; never a step at or before the last used.
	now := time.Unix(1111111111, 0)
	step := totpStep(now)
	for _, d := range []int64{-1, 0, 1} {
		got, ok := totpMatch(key, hotp(key, uint64(step+d), 6), now, 0)
		assert.True(t, ok, "skew %d", d)
		assert.Equal(t, step+d, got)
	}
	for _, d := range []int64{-2, 2} {
		_, ok := totpMatch(key, hotp(key, uint64(step+d), 6), now, 0)
		assert.False(t, ok, "skew %d", d)
	}
	_, ok := totpMatch(key, hotp(key, uint64(step), 6), now, step)
	assert.False(t, ok, "used step")
}

// totpFixture is the vault fixture with a clock on TOTP.
func totpFixture(t *testing.T) (*vaultFixture, *testClock) {
	t.Helper()
	f := newVaultFixture(t)
	clock := newTestClock()
	f.as.totp.now = clock.now
	return f, clock
}

// codeAt is the code of a base32 secret at the step of t plus d.
func codeAt(t *testing.T, secret string, at time.Time, d int64) string {
	t.Helper()
	key, err := totpBase32.DecodeString(secret)
	require.NoError(t, err)
	return hotp(key, uint64(totpStep(at)+d), TOTPDigits)
}

func (f *vaultFixture) totpState(t *testing.T, u tokenTestUser, account string) TOTPState {
	t.Helper()
	r := f.as_(u, account, "GET", "/api/v1/users/me/totp", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var s TOTPState
	r.decode(t, &s)
	return s
}

func (f *vaultFixture) startTOTP(t *testing.T, u tokenTestUser, account string) (TOTPEnrolment, []byte) {
	t.Helper()
	r := f.as_(u, account, "POST", "/api/v1/users/me/totp", nil, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var e TOTPEnrolment
	r.decode(t, &e)
	return e, r.body
}

// enrol sets the user up and answers the secret.
func (f *vaultFixture) enrol(t *testing.T, clock *testClock, u tokenTestUser, account string) string {
	t.Helper()
	e, _ := f.startTOTP(t, u, account)
	r := f.as_(u, account, "POST", "/api/v1/users/me/totp/confirm", map[string]string{"code": codeAt(t, e.Secret, clock.now(), 0)}, t)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	return e.Secret
}

func TestTOTPEnrolment(t *testing.T) {
	f, clock := totpFixture(t)
	acct, u := f.tenant, f.member

	s := f.totpState(t, u, acct)
	assert.Equal(t, TOTPState{}, s)
	enrolled, err := f.as.TOTPEnrolled(acct, u.user.ID)
	require.NoError(t, err)
	assert.False(t, enrolled)
	assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, "123456"), ErrTOTPNotEnrolled)

	e, _ := f.startTOTP(t, u, acct)
	key, err := totpBase32.DecodeString(e.Secret)
	require.NoError(t, err)
	assert.Len(t, key, TOTPSecretBytes)
	assert.True(t, e.ExpiresAt.Equal(clock.now().Add(TOTPEnrolmentLifetime)))
	uri, err := url.Parse(e.OTPAuthURI)
	require.NoError(t, err)
	assert.Equal(t, "otpauth", uri.Scheme)
	assert.Equal(t, "totp", uri.Host)
	assert.Equal(t, "/Black Box:"+u.user.Email, uri.Path)
	assert.Equal(t, e.Secret, uri.Query().Get("secret"))
	assert.Equal(t, "Black Box", uri.Query().Get("issuer"))
	assert.Equal(t, "6", uri.Query().Get("digits"))
	assert.Equal(t, "30", uri.Query().Get("period"))
	raw, err := base64.StdEncoding.DecodeString(e.QRPNG)
	require.NoError(t, err)
	img, err := png.Decode(bytes.NewReader(raw))
	require.NoError(t, err)
	assert.Equal(t, img.Bounds().Dx(), img.Bounds().Dy())
	assert.Greater(t, img.Bounds().Dx(), 100)

	s = f.totpState(t, u, acct)
	assert.True(t, s.Pending)
	assert.False(t, s.Enrolled)

	// A second start replaces the pending secret.
	e2, _ := f.startTOTP(t, u, acct)
	assert.NotEqual(t, e.Secret, e2.Secret)
	r := f.as_(u, acct, "POST", "/api/v1/users/me/totp/confirm", map[string]string{"code": codeAt(t, e.Secret, clock.now(), 0)}, t)
	assert.Equal(t, http.StatusBadRequest, r.status, "the replaced secret")
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/confirm", map[string]string{"code": "12345"}, t)
	assert.Equal(t, http.StatusBadRequest, r.status)
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/confirm", "not an object", t)
	assert.Equal(t, http.StatusBadRequest, r.status)
	first := codeAt(t, e2.Secret, clock.now(), 0)
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/confirm", map[string]string{"code": first}, t)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))

	s = f.totpState(t, u, acct)
	assert.True(t, s.Enrolled)
	assert.False(t, s.Pending)
	require.NotNil(t, s.EnrolledAt)
	assert.True(t, s.EnrolledAt.Equal(clock.now()))
	enrolled, err = f.as.TOTPEnrolled(acct, u.user.ID)
	require.NoError(t, err)
	assert.True(t, enrolled)

	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp", nil, t)
	assert.Equal(t, http.StatusConflict, r.status)
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/confirm", map[string]string{"code": first}, t)
	assert.Equal(t, http.StatusConflict, r.status)

	// Replay: the step the confirmation used is spent, the next one is not,
	// and it is spent once.
	assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, first), ErrTOTPInvalid)
	clock.add(TOTPPeriod)
	next := codeAt(t, e2.Secret, clock.now(), 0)
	require.NoError(t, f.as.VerifyTOTP(acct, u.user.ID, next))
	assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, next), ErrTOTPInvalid)
	// A code typed with a space.
	clock.add(TOTPPeriod)
	c := codeAt(t, e2.Secret, clock.now(), 0)
	require.NoError(t, f.as.VerifyTOTP(acct, u.user.ID, c[:3]+" "+c[3:]))

	// GET /api/v1/users/{id} tells an administrator.
	r = f.as_(f.tenantAdmin, acct, "GET", "/api/v1/users/"+u.user.ID, nil, t)
	require.Equal(t, http.StatusOK, r.status)
	assert.Contains(t, string(r.body), `"totp_enrolled":true`)

	// Remove needs a current code.
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/remove", map[string]string{"code": c}, t)
	assert.Equal(t, http.StatusBadRequest, r.status, "used")
	clock.add(TOTPPeriod)
	rm := codeAt(t, e2.Secret, clock.now(), 0)
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/remove", map[string]string{"code": rm}, t)
	assert.Equal(t, http.StatusNoContent, r.status, string(r.body))
	assert.Equal(t, TOTPState{}, f.totpState(t, u, acct))
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/remove", map[string]string{"code": rm}, t)
	assert.Equal(t, http.StatusNotFound, r.status)

	f.noLeak(t, []string{e.Secret, e2.Secret, e.OTPAuthURI, e.QRPNG, e2.QRPNG, first, next, c, rm, string(key)})
}

func TestTOTPPendingExpires(t *testing.T) {
	f, clock := totpFixture(t)
	e, _ := f.startTOTP(t, f.member, f.tenant)
	clock.add(TOTPEnrolmentLifetime)
	assert.False(t, f.totpState(t, f.member, f.tenant).Pending)
	r := f.as_(f.member, f.tenant, "POST", "/api/v1/users/me/totp/confirm", map[string]string{"code": codeAt(t, e.Secret, clock.now(), 0)}, t)
	assert.Equal(t, http.StatusBadRequest, r.status)
	assert.False(t, f.totpState(t, f.member, f.tenant).Enrolled)
}

func TestTOTPLockout(t *testing.T) {
	f, clock := totpFixture(t)
	acct, u := f.tenant, f.member
	secret := f.enrol(t, clock, u, acct)
	clock.add(TOTPPeriod)

	// Three failures through VerifyTOTP and two through the remove route.
	for range 3 {
		assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, "000000"), ErrTOTPInvalid)
	}
	r := f.as_(u, acct, "POST", "/api/v1/users/me/totp/remove", map[string]string{"code": "000000"}, t)
	assert.Equal(t, http.StatusBadRequest, r.status)
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/remove", map[string]string{"code": "abc"}, t)
	assert.Equal(t, http.StatusBadRequest, r.status)

	// Locked: a right code is refused, by the method and the route.
	right := codeAt(t, secret, clock.now(), 0)
	assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, right), ErrTOTPRateLimited)
	r = f.as_(u, acct, "POST", "/api/v1/users/me/totp/remove", map[string]string{"code": right}, t)
	assert.Equal(t, http.StatusTooManyRequests, r.status)
	clock.add(TOTPLockout - time.Second)
	assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, codeAt(t, secret, clock.now(), 0)), ErrTOTPRateLimited)

	// After 15 minutes it is open again, with a fresh count.
	clock.add(time.Second)
	require.NoError(t, f.as.VerifyTOTP(acct, u.user.ID, codeAt(t, secret, clock.now(), 0)))
	for range TOTPFailures - 1 {
		assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, "111111"), ErrTOTPInvalid)
	}
	clock.add(TOTPPeriod)
	require.NoError(t, f.as.VerifyTOTP(acct, u.user.ID, codeAt(t, secret, clock.now(), 0)), "four failures do not lock")

	// Failures older than 15 minutes do not count.
	for range TOTPFailures - 1 {
		assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, "222222"), ErrTOTPInvalid)
	}
	clock.add(TOTPFailureWindow)
	assert.ErrorIs(t, f.as.VerifyTOTP(acct, u.user.ID, "333333"), ErrTOTPInvalid)
	require.NoError(t, f.as.VerifyTOTP(acct, u.user.ID, codeAt(t, secret, clock.now(), 0)))

	// Another user is not locked by this one.
	other := f.enrol(t, clock, f.tenantAdmin, acct)
	for range TOTPFailures {
		_ = f.as.VerifyTOTP(acct, u.user.ID, "444444")
	}
	clock.add(TOTPPeriod)
	require.NoError(t, f.as.VerifyTOTP(acct, f.tenantAdmin.user.ID, codeAt(t, other, clock.now(), 0)))
	assert.Eventually(t, func() bool { return strings.Contains(f.logs.all(), "rate_limited") }, 5*time.Second, 10*time.Millisecond)
	f.noLeak(t, []string{secret, other, right})
}

func TestTOTPSealed(t *testing.T) {
	f, clock := totpFixture(t)
	e, _ := f.startTOTP(t, f.member, f.tenant)
	key, err := totpBase32.DecodeString(e.Secret)
	require.NoError(t, err)
	readRaw := func() string {
		raw, err := f.as.st.GetOneRaw(f.tenant + ":" + totpPrefix + ":" + f.member.user.ID)
		require.NoError(t, err)
		return raw
	}
	check := func(raw string) {
		t.Helper()
		assert.NotContains(t, raw, e.Secret)
		assert.NotContains(t, raw, string(key))
		assert.NotContains(t, raw, base64.StdEncoding.EncodeToString(key))
		assert.NotContains(t, raw, base64.RawStdEncoding.EncodeToString(key))
		assert.Contains(t, raw, sealedPrefix)
	}
	check(readRaw())
	r := f.as_(f.member, f.tenant, "POST", "/api/v1/users/me/totp/confirm", map[string]string{"code": codeAt(t, e.Secret, clock.now(), 0)}, t)
	require.Equal(t, http.StatusNoContent, r.status)
	raw := readRaw()
	check(raw)
	assert.True(t, strings.Contains(raw, `"secret":"`+sealedPrefix))
	assert.NotContains(t, raw, "pending_secret")

	// GET answers no secret.
	r = f.as_(f.member, f.tenant, "GET", "/api/v1/users/me/totp", nil, t)
	f.noLeak(t, []string{e.Secret, e.OTPAuthURI}, r.body)
}

// TestTOTPRouteCallers covers the routes for every caller kind.
func TestTOTPRouteCallers(t *testing.T) {
	f, clock := totpFixture(t)
	_, agentBearer := f.agentToken(t, f.tenant, "host1")
	self := []struct{ method, path string }{
		{"GET", "/api/v1/users/me/totp"}, {"POST", "/api/v1/users/me/totp"},
		{"POST", "/api/v1/users/me/totp/confirm"}, {"POST", "/api/v1/users/me/totp/remove"},
	}
	reset := "/api/v1/users/" + f.member.user.ID + "/totp"
	for _, c := range append(self, struct{ method, path string }{"DELETE", reset}) {
		r := f.do(t, "", "", c.method, c.path, map[string]string{"code": "123456"})
		assert.Equal(t, http.StatusUnauthorized, r.status, "unauthenticated %s %s", c.method, c.path)
		r = f.do(t, agentBearer, f.tenant, c.method, c.path, map[string]string{"code": "123456"})
		assert.Equal(t, http.StatusForbidden, r.status, "agent %s %s", c.method, c.path)
	}

	// Every user manages their own: a super administrator, an ordinary
	// user, an administrator of another account.
	secrets := map[string]string{}
	for _, u := range []struct {
		who     tokenTestUser
		account string
	}{{f.super, f.adminAccount}, {f.member, f.tenant}, {f.otherAdmin, f.other}} {
		secrets[u.who.user.ID] = f.enrol(t, clock, u.who, u.account)
		assert.True(t, f.totpState(t, u.who, u.account).Enrolled, u.who.user.Email)
	}

	// The reset: not an ordinary user, not another account's
	// administrator; the user's own administrator and a super
	// administrator may.
	r := f.as_(f.member, f.tenant, "DELETE", "/api/v1/users/"+f.tenantAdmin.user.ID+"/totp", nil, t)
	assert.Equal(t, http.StatusForbidden, r.status)
	r = f.as_(f.member, f.tenant, "DELETE", reset, nil, t)
	assert.Equal(t, http.StatusForbidden, r.status, "not even their own: that takes a code")
	// Another account's administrator works in their own account, where
	// the user is not.
	r = f.as_(f.otherAdmin, f.other, "DELETE", reset, nil, t)
	assert.Equal(t, http.StatusNotFound, r.status)
	r = f.as_(f.otherAdmin, f.other, "DELETE", reset+"?account_id="+f.tenant, nil, t)
	assert.Equal(t, http.StatusNotFound, r.status)
	r = f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/users/"+f.otherAdmin.user.ID+"/totp", nil, t)
	assert.Equal(t, http.StatusNotFound, r.status, "not in their account")
	assert.True(t, f.totpState(t, f.member, f.tenant).Enrolled)

	r = f.as_(f.tenantAdmin, f.tenant, "DELETE", reset, nil, t)
	assert.Equal(t, http.StatusNoContent, r.status)
	assert.False(t, f.totpState(t, f.member, f.tenant).Enrolled)
	r = f.as_(f.tenantAdmin, f.tenant, "DELETE", reset, nil, t)
	assert.Equal(t, http.StatusNoContent, r.status, "none is still 204")

	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/users/"+f.otherAdmin.user.ID+"/totp", nil, t)
	assert.Equal(t, http.StatusNoContent, r.status)
	assert.False(t, f.totpState(t, f.otherAdmin, f.other).Enrolled)
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/users/nobody@nowhere.example.com/totp?account_id="+f.tenant, nil, t)
	assert.Equal(t, http.StatusNotFound, r.status)
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/users/me/totp", nil, t)
	assert.Equal(t, http.StatusNotFound, r.status)
	assert.True(t, f.totpState(t, f.super, f.adminAccount).Enrolled)
	assert.Eventually(t, func() bool { return strings.Contains(f.logs.all(), `"step":"reset"`) }, 5*time.Second, 10*time.Millisecond)

	// Deleting a user deletes their enrolment.
	enrolled, err := f.as.TOTPEnrolled(f.adminAccount, f.super.user.ID)
	require.NoError(t, err)
	require.True(t, enrolled)
	require.NoError(t, f.as.st.DeleteUser(f.adminAccount, f.super.user.ID))
	assert.False(t, f.as.st.mustExist(f.adminAccount+":"+totpPrefix+":"+f.super.user.ID))

	all := []string{}
	for _, s := range secrets {
		all = append(all, s)
	}
	f.noLeak(t, all)
}

// TestTOTPIssuer takes the host's branding name.
func TestTOTPIssuer(t *testing.T) {
	f, _ := totpFixture(t)
	f.as.branding.Name = "Brian & Co"
	e, _ := f.startTOTP(t, f.member, f.tenant)
	uri, err := url.Parse(e.OTPAuthURI)
	require.NoError(t, err)
	assert.Equal(t, "/Brian & Co:"+f.member.user.Email, uri.Path)
	assert.Equal(t, "Brian & Co", uri.Query().Get("issuer"))
	assert.True(t, strings.HasPrefix(e.OTPAuthURI, "otpauth://totp/Brian%20&%20Co:"))
}

// TestTwoFactorRoutesNeverTools keeps every Telegram and TOTP route out of
// the assistant's tools: tagged Auth and in aiDeniedRoutes.
func TestTwoFactorRoutesNeverTools(t *testing.T) {
	include, err := aiToolFilter(openapiSpec)
	require.NoError(t, err)
	denyOnly, err := aiToolFilter([]byte(`{"paths":{}}`))
	require.NoError(t, err)
	routes := []struct{ method, path, template string }{
		{"GET", "/api/v1/telegram", "/api/v1/telegram"},
		{"POST", "/api/v1/telegram/codes", "/api/v1/telegram/codes"},
		{"DELETE", "/api/v1/telegram/link", "/api/v1/telegram/link"},
		{"GET", "/api/v1/telegram/links", "/api/v1/telegram/links"},
		{"DELETE", "/api/v1/telegram/links/42", "/api/v1/telegram/links/{telegramUserID}"},
		{"GET", "/api/v1/users/me/totp", "/api/v1/users/me/totp"},
		{"POST", "/api/v1/users/me/totp", "/api/v1/users/me/totp"},
		{"POST", "/api/v1/users/me/totp/confirm", "/api/v1/users/me/totp/confirm"},
		{"POST", "/api/v1/users/me/totp/remove", "/api/v1/users/me/totp/remove"},
		{"DELETE", "/api/v1/users/a:b@example.com/totp", "/api/v1/users/{id}/totp"},
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Tags []string `json:"tags"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(openapiSpec, &spec))
	for _, c := range routes {
		assert.False(t, include(c.method, c.path), "%s %s is a tool", c.method, c.path)
		assert.False(t, include(c.method, c.template), "%s %s is a tool", c.method, c.template)
		assert.False(t, denyOnly(c.method, c.path), "%s %s is not in aiDeniedRoutes", c.method, c.path)
		op, ok := spec.Paths[c.template][strings.ToLower(c.method)]
		require.True(t, ok, "%s %s is not documented", c.method, c.template)
		assert.Equal(t, []string{aiDeniedTag}, op.Tags, "%s %s", c.method, c.template)
	}
	// The neighbours stay tools.
	assert.True(t, include("GET", "/api/v1/users/a:b@example.com"))
	assert.True(t, include("PUT", "/api/v1/users/me/theme"))
}

// TestMovedTOTPRecordIsRefused: a user's TOTP record copied whole to
// another user's key is refused, so the first user's codes never pass the
// second's check.
func TestMovedTOTPRecordIsRefused(t *testing.T) {
	f, clock := totpFixture(t)
	st := f.as.Store()
	a, b := f.member, f.tenantAdmin
	secretA := f.enrol(t, clock, a, f.tenant)
	f.enrol(t, clock, b, f.tenant)
	clock.add(TOTPPeriod)

	aKey := store.ScopedKey(f.tenant, totpPrefix, a.user.ID)
	bKey := store.ScopedKey(f.tenant, totpPrefix, b.user.ID)
	require.NoError(t, st.PutOne(bKey, rawRecord(t, st, aKey)))

	err := f.as.VerifyTOTP(f.tenant, b.user.ID, codeAt(t, secretA, clock.now(), 0))
	assert.ErrorIs(t, err, errTOTPRecordMoved, "user A's code passes user B's two-factor check")
	assert.Equal(t, rawRecord(t, st, aKey), rawRecord(t, st, bKey), "nothing was written back")
}
