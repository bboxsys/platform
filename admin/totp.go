package admin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/store"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
	"rsc.io/qr"
)

// TOTP (docs/TELEGRAM.md section 3): RFC 6238 with SHA-1, 6 digits and
// 30-second steps, one step either side accepted. The secret is 20 random
// bytes sealed with the store's secrets key and read only to verify a
// code. The secret, a code, the otpauth URI and the QR image never reach
// a log, an error or an audit record, and are answered once, by POST
// /api/v1/users/me/totp.

const (
	// TOTPDigits, TOTPPeriod and TOTPSkew are the code's shape: 6 digits,
	// 30-second steps, one step either side accepted.
	TOTPDigits = 6
	TOTPPeriod = 30 * time.Second
	TOTPSkew   = 1
	// TOTPSecretBytes is the size of a secret.
	TOTPSecretBytes = 20
	// TOTPEnrolmentLifetime is how long a pending enrolment may be
	// confirmed.
	TOTPEnrolmentLifetime = 10 * time.Minute
	// TOTPFailures failures for one user within TOTPFailureWindow refuse
	// every code for TOTPLockout.
	TOTPFailures      = 5
	TOTPFailureWindow = 15 * time.Minute
	TOTPLockout       = 15 * time.Minute

	totpPrefix = "totp"
	// totpDefaultIssuer names the issuer when the host sets no branding.
	totpDefaultIssuer = "Black Box"
	totpBodyLimit     = 1 << 10
)

var (
	// ErrTOTPNotEnrolled is a user without a confirmed enrolment.
	ErrTOTPNotEnrolled = errors.New("two-factor is not set up")
	// ErrTOTPInvalid is a wrong code, or a right one already used.
	ErrTOTPInvalid = errors.New("the code is not valid")
	// ErrTOTPRateLimited refuses every code after too many failures.
	ErrTOTPRateLimited = errors.New("too many attempts; try again later")
)

// totpRecord is a user's TOTP state as the store keeps it, under
// {accountID}:totp:{userID}. Both secrets are sealed under the record
// (label totp) and stay sealed in memory: the secret is bytes, not text, so
// it never goes through JSON in clear. An enrolment moves the pending value
// into Secret within the record.
type totpRecord struct {
	UserID     string    `json:"user_id"`
	Secret     string    `json:"secret,omitempty"`
	EnrolledAt time.Time `json:"enrolled_at,omitzero"`
	// LastStep is the step of the last code accepted: a code of that
	// step or an earlier one is refused.
	LastStep         int64       `json:"last_step,omitempty"`
	PendingSecret    string      `json:"pending_secret,omitempty"`
	PendingExpiresAt time.Time   `json:"pending_expires_at,omitzero"`
	Failures         []time.Time `json:"failures,omitempty"`
	LockedUntil      time.Time   `json:"locked_until,omitzero"`
}

func (rec *totpRecord) enrolled() bool { return rec != nil && rec.Secret != "" }

// totpState serializes TOTP reads and writes, so a step is used once.
type totpState struct {
	mu sync.Mutex
	// now is the clock; nil is time.Now.
	now func() time.Time
}

func (s *totpState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// hotp is RFC 4226's HOTP value of counter with the given digits.
func hotp(key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := (uint32(sum[off])&0x7f)<<24 | uint32(sum[off+1])<<16 | uint32(sum[off+2])<<8 | uint32(sum[off+3])
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	s := strconv.FormatUint(uint64(bin%mod), 10)
	return strings.Repeat("0", digits-len(s)) + s
}

// totpStep is the RFC 6238 time step of t.
func totpStep(t time.Time) int64 {
	return t.Unix() / int64(TOTPPeriod/time.Second)
}

// totpMatch finds the step within TOTPSkew of now, later than after, whose
// code is code.
func totpMatch(key []byte, code string, now time.Time, after int64) (int64, bool) {
	step := totpStep(now)
	for d := int64(-TOTPSkew); d <= TOTPSkew; d++ {
		s := step + d
		if s <= after || s < 0 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(hotp(key, uint64(s), TOTPDigits)), []byte(code)) == 1 {
			return s, true
		}
	}
	return 0, false
}

// normalTOTPCode drops spaces; ok is false unless six digits are left.
func normalTOTPCode(code string) (string, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != TOTPDigits {
		return "", false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return "", false
		}
	}
	return code, true
}

var totpBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// errTOTPRecordMoved is a TOTP record whose user_id is not the user it was
// read for: its secrets are sealed for the record's own key, and the
// record is never another user's.
var errTOTPRecordMoved = errors.New("totp: the record is not the user's")

// getTOTP reads the user's record, nil without one. A record whose user_id
// differs from userID is an error, so that its secrets are opened and
// written back only under the key it was read at.
func (s *Store) getTOTP(accountID, userID string) (*totpRecord, error) {
	var rec totpRecord
	if err := s.GetScoped(accountID, totpPrefix, userID, &rec); err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if rec.UserID != userID {
		s.logSealFailure(store.ScopedKey(accountID, totpPrefix, userID), 1)
		return nil, errTOTPRecordMoved
	}
	return &rec, nil
}

func (s *Store) putTOTP(accountID string, rec *totpRecord) error {
	return s.PutScoped(accountID, totpPrefix, rec.UserID, rec)
}

// totpSealContext is what a user's TOTP secrets are sealed for.
func totpSealContext(accountID, userID string) sealContext {
	return sealContext{Key: store.ScopedKey(accountID, totpPrefix, userID), Label: "totp"}
}

// openTOTPSecret opens a sealed secret of the user's record into its bytes.
// A value in clear, enc1, or sealed for another record is an error.
func (s *Store) openTOTPSecret(accountID, userID, sealed string) ([]byte, error) {
	if sealed == "" {
		return nil, errors.New("totp: no secret")
	}
	plain, err := s.secrets.open(sealed, totpSealContext(accountID, userID))
	if err != nil {
		s.logSealFailure(store.ScopedKey(accountID, totpPrefix, userID), 1)
		return nil, err
	}
	return []byte(plain), nil
}

func (s *Store) deleteTOTP(accountID, userID string) error {
	return s.DeleteScoped(accountID, totpPrefix, userID)
}

// checkTOTPCode verifies code against the sealed secret, applying the
// lockout and the used step, and writes the record back. The caller
// holds totpState.mu. On success it sets rec.LastStep and clears the
// failures; the caller may change rec further and write it again.
func (adminServer *AdminServer) checkTOTPCode(accountID string, rec *totpRecord, sealed, code string, after int64) error {
	now := adminServer.totp.clock()
	if now.Before(rec.LockedUntil) {
		return ErrTOTPRateLimited
	}
	if !rec.LockedUntil.IsZero() {
		rec.LockedUntil = time.Time{}
		rec.Failures = nil
	}
	kept := rec.Failures[:0]
	for _, t := range rec.Failures {
		if now.Sub(t) < TOTPFailureWindow {
			kept = append(kept, t)
		}
	}
	rec.Failures = kept
	ok := false
	if normal, valid := normalTOTPCode(code); valid {
		key, err := adminServer.st.openTOTPSecret(accountID, rec.UserID, sealed)
		if err != nil {
			return err
		}
		var step int64
		if step, ok = totpMatch(key, normal, now, after); ok {
			rec.LastStep = step
			rec.Failures = nil
		}
	}
	if !ok {
		rec.Failures = append(rec.Failures, now.UTC())
		if len(rec.Failures) >= TOTPFailures {
			rec.LockedUntil = now.Add(TOTPLockout).UTC()
			rec.Failures = nil
		}
	}
	if err := adminServer.st.putTOTP(accountID, rec); err != nil {
		return err
	}
	if !ok {
		return ErrTOTPInvalid
	}
	return nil
}

// TOTPEnrolled reports whether the user (accountID and store id, as
// GetUserByID takes them) has a confirmed TOTP enrolment.
func (adminServer *AdminServer) TOTPEnrolled(accountID, userID string) (bool, error) {
	rec, err := adminServer.st.getTOTP(accountID, userID)
	if err != nil {
		return false, err
	}
	return rec.enrolled(), nil
}

// VerifyTOTP checks a code of the user's enrolment: nil,
// ErrTOTPNotEnrolled, ErrTOTPInvalid (also for a step already used) or
// ErrTOTPRateLimited. Failures count toward the lockout.
func (adminServer *AdminServer) VerifyTOTP(accountID, userID, code string) error {
	return adminServer.verifyTOTP(accountID, userID, code, "verify")
}

// verifyTOTP is VerifyTOTP for a step the log line names: one count of
// failures and one lockout, whoever asks.
func (adminServer *AdminServer) verifyTOTP(accountID, userID, code, step string) error {
	adminServer.totp.mu.Lock()
	defer adminServer.totp.mu.Unlock()
	rec, err := adminServer.st.getTOTP(accountID, userID)
	if err != nil {
		return err
	}
	if !rec.enrolled() {
		adminServer.logTOTP(accountID, userID, step, "not_enrolled")
		return ErrTOTPNotEnrolled
	}
	err = adminServer.checkTOTPCode(accountID, rec, rec.Secret, code, rec.LastStep)
	adminServer.logTOTP(accountID, userID, step, totpOutcome(err))
	return err
}

func totpOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrTOTPInvalid):
		return "invalid"
	case errors.Is(err, ErrTOTPRateLimited):
		return "rate_limited"
	case errors.Is(err, ErrTOTPNotEnrolled):
		return "not_enrolled"
	}
	return "error"
}

// logTOTP is the one TOTP log line: the user, the step and the outcome.
func (adminServer *AdminServer) logTOTP(accountID, userID, step, outcome string) {
	adminServer.Logger.InfoE().Str("accountID", accountID).Str("userID", userID).Str("step", step).Str("outcome", outcome).Msg("totp")
}

// totpIssuer is the host's branding name, else "Black Box".
func (adminServer *AdminServer) totpIssuer() string {
	if n := strings.TrimSpace(adminServer.branding.Name); n != "" {
		return n
	}
	return totpDefaultIssuer
}

// totpURI is the otpauth URI an authenticator app reads.
func totpURI(issuer, email, secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(email)
	q := "secret=" + secret + "&issuer=" + url.QueryEscape(issuer) + "&digits=" + strconv.Itoa(TOTPDigits) +
		"&period=" + strconv.Itoa(int(TOTPPeriod/time.Second))
	return "otpauth://totp/" + label + "?" + q
}

// ---- Routes ------------------------------------------------------------------

// TOTPState is the answer of GET /api/v1/users/me/totp.
type TOTPState struct {
	Enrolled   bool       `json:"enrolled"`
	EnrolledAt *time.Time `json:"enrolled_at"`
	Pending    bool       `json:"pending"`
}

// TOTPEnrolment is the answer of POST /api/v1/users/me/totp, the only
// place the secret is ever shown.
type TOTPEnrolment struct {
	Secret     string    `json:"secret"`
	OTPAuthURI string    `json:"otpauth_uri"`
	QRPNG      string    `json:"qr_png"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// totpSelf is the user a /users/me/totp route works on; ok is false (and
// 403 answered) for a caller that is not a user on record.
func (adminServer *AdminServer) totpSelf(w http.ResponseWriter, r *http.Request) (idCaller, bool) {
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return c, false
	}
	return c, true
}

// GetMyTOTP serves GET /api/v1/users/me/totp.
func (adminServer *AdminServer) GetMyTOTP(w http.ResponseWriter, r *http.Request) {
	c, ok := adminServer.totpSelf(w, r)
	if !ok {
		return
	}
	rec, err := adminServer.st.getTOTP(c.Account, c.ID)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be read")
		return
	}
	out := TOTPState{}
	if rec.enrolled() {
		out.Enrolled = true
		at := rec.EnrolledAt
		out.EnrolledAt = &at
	}
	if rec != nil && rec.PendingSecret != "" && adminServer.totp.clock().Before(rec.PendingExpiresAt) {
		out.Pending = true
	}
	writeJSONBody(w, http.StatusOK, out)
}

// StartMyTOTP serves POST /api/v1/users/me/totp: a pending enrolment.
func (adminServer *AdminServer) StartMyTOTP(w http.ResponseWriter, r *http.Request) {
	c, ok := adminServer.totpSelf(w, r)
	if !ok {
		return
	}
	u, err := adminServer.st.GetUserByID(c.Account, c.ID)
	if err != nil {
		writeErrorJSON(w, http.StatusNotFound, "user not found")
		return
	}
	adminServer.totp.mu.Lock()
	defer adminServer.totp.mu.Unlock()
	rec, err := adminServer.st.getTOTP(c.Account, c.ID)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be read")
		return
	}
	if rec.enrolled() {
		writeErrorJSON(w, http.StatusConflict, "two-factor is already set up; remove it first")
		return
	}
	if rec == nil {
		rec = &totpRecord{UserID: c.ID}
	}
	key := make([]byte, TOTPSecretBytes)
	if _, err := rand.Read(key); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the secret could not be made")
		return
	}
	sealed, err := adminServer.st.secrets.seal(string(key), totpSealContext(c.Account, rec.UserID))
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the secret could not be sealed")
		return
	}
	secret := totpBase32.EncodeToString(key)
	uri := totpURI(adminServer.totpIssuer(), u.Email, secret)
	code, err := qr.Encode(uri, qr.M)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the QR code could not be made")
		return
	}
	code.Scale = 6
	now := adminServer.totp.clock()
	rec.PendingSecret = sealed
	rec.PendingExpiresAt = now.Add(TOTPEnrolmentLifetime).UTC()
	if err := adminServer.st.putTOTP(c.Account, rec); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be written")
		return
	}
	adminServer.logTOTP(c.Account, c.ID, "start", "pending")
	writeJSONBody(w, http.StatusCreated, TOTPEnrolment{
		Secret:     secret,
		OTPAuthURI: uri,
		QRPNG:      base64.StdEncoding.EncodeToString(code.PNG()),
		ExpiresAt:  rec.PendingExpiresAt,
	})
}

// readTOTPCode reads {"code"}.
func readTOTPCode(w http.ResponseWriter, r *http.Request) (string, bool) {
	var in struct {
		Code string `json:"code"`
	}
	if !decodeJSONBody(w, r, totpBodyLimit, &in) {
		return "", false
	}
	return in.Code, true
}

// writeTOTPError answers a refused code: 429 while locked, else 400.
func writeTOTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrTOTPRateLimited):
		writeErrorJSON(w, http.StatusTooManyRequests, ErrTOTPRateLimited.Error())
	case errors.Is(err, ErrTOTPInvalid):
		writeErrorJSON(w, http.StatusBadRequest, ErrTOTPInvalid.Error())
	default:
		writeErrorJSON(w, http.StatusInternalServerError, "the code could not be checked")
	}
}

// ConfirmMyTOTP serves POST /api/v1/users/me/totp/confirm.
func (adminServer *AdminServer) ConfirmMyTOTP(w http.ResponseWriter, r *http.Request) {
	c, ok := adminServer.totpSelf(w, r)
	if !ok {
		return
	}
	code, ok := readTOTPCode(w, r)
	if !ok {
		return
	}
	adminServer.totp.mu.Lock()
	defer adminServer.totp.mu.Unlock()
	rec, err := adminServer.st.getTOTP(c.Account, c.ID)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be read")
		return
	}
	if rec.enrolled() {
		writeErrorJSON(w, http.StatusConflict, "two-factor is already set up")
		return
	}
	if rec == nil || rec.PendingSecret == "" || !adminServer.totp.clock().Before(rec.PendingExpiresAt) {
		writeErrorJSON(w, http.StatusBadRequest, "no set-up is pending; start again")
		return
	}
	if err := adminServer.checkTOTPCode(c.Account, rec, rec.PendingSecret, code, 0); err != nil {
		adminServer.logTOTP(c.Account, c.ID, "confirm", totpOutcome(err))
		writeTOTPError(w, err)
		return
	}
	rec.Secret = rec.PendingSecret
	rec.EnrolledAt = adminServer.totp.clock().UTC()
	rec.PendingSecret = ""
	rec.PendingExpiresAt = time.Time{}
	if err := adminServer.st.putTOTP(c.Account, rec); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be written")
		return
	}
	adminServer.logTOTP(c.Account, c.ID, "confirm", "enrolled")
	w.WriteHeader(http.StatusNoContent)
}

// RemoveMyTOTP serves POST /api/v1/users/me/totp/remove.
func (adminServer *AdminServer) RemoveMyTOTP(w http.ResponseWriter, r *http.Request) {
	c, ok := adminServer.totpSelf(w, r)
	if !ok {
		return
	}
	code, ok := readTOTPCode(w, r)
	if !ok {
		return
	}
	adminServer.totp.mu.Lock()
	defer adminServer.totp.mu.Unlock()
	rec, err := adminServer.st.getTOTP(c.Account, c.ID)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be read")
		return
	}
	if !rec.enrolled() {
		writeErrorJSON(w, http.StatusNotFound, ErrTOTPNotEnrolled.Error())
		return
	}
	if err := adminServer.checkTOTPCode(c.Account, rec, rec.Secret, code, rec.LastStep); err != nil {
		adminServer.logTOTP(c.Account, c.ID, "remove", totpOutcome(err))
		writeTOTPError(w, err)
		return
	}
	if err := adminServer.st.deleteTOTP(c.Account, c.ID); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be written")
		return
	}
	adminServer.logTOTP(c.Account, c.ID, "remove", "removed")
	w.WriteHeader(http.StatusNoContent)
}

// ResetUserTOTP serves DELETE /api/v1/users/{id}/totp: an administrator of
// the user's account, or a super administrator, removes another user's
// enrolment (a lost device). The account is the caller's, or for a super
// administrator ?account_id= or the account part of the id.
func (adminServer *AdminServer) ResetUserTOTP(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	userID := mux.Vars(r)["id"]
	account := adminServer.targetUserAccount(r, userID)
	if !c.manages(account) {
		writeErrorJSON(w, http.StatusForbidden, "an account administrator is required")
		return
	}
	if u, err := adminServer.st.GetUserByID(account, userID); err != nil || u.ID != userID {
		writeErrorJSON(w, http.StatusNotFound, "user not found")
		return
	}
	adminServer.totp.mu.Lock()
	defer adminServer.totp.mu.Unlock()
	if err := adminServer.st.deleteTOTP(account, userID); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "two-factor state could not be written")
		return
	}
	adminServer.Logger.InfoE().Str("accountID", account).Str("userID", userID).Str("by", c.ID).Str("step", "reset").Str("outcome", "removed").Msg("totp")
	w.WriteHeader(http.StatusNoContent)
}
