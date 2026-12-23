package admin

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/notify/telegram"
	"github.com/bboxsys/platform/user"
	"github.com/dgraph-io/badger/v4"
	"github.com/gorilla/mux"
)

// Telegram links (docs/TELEGRAM.md section 2): a one-time code made in a
// console ties one Telegram user to one user of the admin, both ways
// unique. A code is never logged, listed or stored: the store keeps its
// SHA-256 alone, and it is in the answer of POST /api/v1/telegram/codes
// and nowhere else.

const (
	// TelegramCodeLength is the length of a link code.
	TelegramCodeLength = 10
	// TelegramCodeAlphabet is what a link code is made of: no 0, 1, I, L
	// or O, which a person misreads.
	TelegramCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	// TelegramCodeLifetime is how long a link code may be spent.
	TelegramCodeLifetime = 10 * time.Minute
	// TelegramRedeemFailures failed redeems by one Telegram id within
	// TelegramRedeemWindow refuse its next ones until the window passes.
	TelegramRedeemFailures = 5
	TelegramRedeemWindow   = 10 * time.Minute

	// telegramFailureSweep is the number of Telegram ids with failures
	// above which a redeem drops every id whose failures are all old.
	telegramFailureSweep = 1024

	telegramLinkKey = "telegram_link:"
	telegramCodeKey = "telegram_code:"
)

var (
	// ErrTelegramDisabled is answered until the host calls EnableTelegram.
	ErrTelegramDisabled = errors.New("telegram links are not enabled")
	// ErrTelegramCode is an unknown, expired or spent code, all alike.
	ErrTelegramCode = errors.New("the code is not valid")
	// ErrTelegramRateLimited refuses a redeem after too many failures.
	ErrTelegramRateLimited = errors.New("too many attempts; try again later")
)

// TelegramOptions configures EnableTelegram.
type TelegramOptions struct {
	// MayLink decides who may make a link code and keep a link; nil is
	// super administrators (administrators of the admin account) only. It is
	// checked when a code is made, when it is spent and on every lookup.
	MayLink func(u *user.User) bool
}

// TelegramLink ties a Telegram user to a user of the admin.
type TelegramLink struct {
	AccountID string `json:"account_id"`
	// UserID is the user's store id, as GetUserByID takes it.
	UserID string `json:"user_id"`
	// PublicKey is the user's public key: what a host passes as
	// ai.Caller.UserID. Never answered by a route.
	PublicKey        string    `json:"-"`
	Email            string    `json:"email"`
	TelegramUserID   int64     `json:"telegram_user_id"`
	TelegramUsername string    `json:"telegram_username,omitempty"`
	LinkedAt         time.Time `json:"linked_at"`
}

// telegramLinkRecord is a link as the store keeps it, under
// telegram_link:{telegramUserID}.
type telegramLinkRecord struct {
	AccountID        string    `json:"account_id"`
	UserID           string    `json:"user_id"`
	TelegramUserID   int64     `json:"telegram_user_id"`
	TelegramUsername string    `json:"telegram_username,omitempty"`
	LinkedAt         time.Time `json:"linked_at"`
}

// telegramCodeRecord is a user's open code, under
// telegram_code:{accountID}:{userID}: the SHA-256 of the code, never the
// code.
type telegramCodeRecord struct {
	AccountID string    `json:"account_id"`
	UserID    string    `json:"user_id"`
	Hash      string    `json:"hash"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// telegramState is what EnableTelegram turns on.
type telegramState struct {
	mayLink func(u *user.User) bool
	now     func() time.Time
	// mu serializes code and link writes and guards the fields below.
	mu       sync.Mutex
	bot      string
	failures map[int64][]time.Time
}

func telegramCodeStoreKey(accountID, userID string) string {
	return telegramCodeKey + accountID + ":" + userID
}

func telegramLinkStoreKey(telegramUserID int64) string {
	return telegramLinkKey + strconv.FormatInt(telegramUserID, 10)
}

// EnableTelegram turns on Telegram links. Call it before Start, as
// StartAI; until then the routes answer 404 and the methods
// ErrTelegramDisabled. A second call replaces the options.
func (adminServer *AdminServer) EnableTelegram(opts TelegramOptions) error {
	st := &telegramState{mayLink: opts.MayLink, now: time.Now, failures: map[int64][]time.Time{}}
	if old := adminServer.telegram.Load(); old != nil {
		old.mu.Lock()
		st.bot = old.bot
		st.now = old.now
		old.mu.Unlock()
	}
	adminServer.telegram.Store(st)
	adminServer.Logger.InfoE().Msg("telegram links enabled")
	return nil
}

// SetTelegramBot names the bot the console tells users to talk to, once
// the host's getMe answered. Without EnableTelegram it does nothing.
func (adminServer *AdminServer) SetTelegramBot(username string) {
	st := adminServer.telegram.Load()
	if st == nil {
		return
	}
	st.mu.Lock()
	st.bot = strings.TrimPrefix(strings.TrimSpace(username), "@")
	st.mu.Unlock()
}

func (st *telegramState) botName() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.bot
}

// mayLinkUser applies MayLink, or by default lets super administrators
// through.
func (adminServer *AdminServer) mayLinkUser(st *telegramState, accountID string, u *user.User) bool {
	if u == nil || u.Email == "" {
		return false
	}
	if u.AccountID == "" {
		u.AccountID = accountID
	}
	if st.mayLink != nil {
		return st.mayLink(u)
	}
	return adminServer.superAdministrator(accountID, u)
}

// newTelegramCode is 10 characters of TelegramCodeAlphabet from
// crypto/rand.
func newTelegramCode() (string, error) {
	var b strings.Builder
	n := big.NewInt(int64(len(TelegramCodeAlphabet)))
	for range TelegramCodeLength {
		i, err := rand.Int(rand.Reader, n)
		if err != nil {
			return "", err
		}
		b.WriteByte(TelegramCodeAlphabet[i.Int64()])
	}
	return b.String(), nil
}

// normalTelegramCode is the code as a person may type it: spaces and
// dashes dropped, any case. ok is false when it cannot be a code.
func normalTelegramCode(code string) (string, bool) {
	code = strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(code)))
	if len(code) != TelegramCodeLength {
		return "", false
	}
	for i := 0; i < len(code); i++ {
		if !strings.ContainsRune(TelegramCodeAlphabet, rune(code[i])) {
			return "", false
		}
	}
	return code, true
}

// newLinkCode makes the user's one open code, replacing an earlier one.
func (adminServer *AdminServer) newLinkCode(st *telegramState, accountID, userID string) (string, time.Time, error) {
	code, err := newTelegramCode()
	if err != nil {
		return "", time.Time{}, err
	}
	now := st.now().UTC()
	rec := telegramCodeRecord{
		AccountID: accountID,
		UserID:    userID,
		Hash:      pairingHash(code),
		ExpiresAt: now.Add(TelegramCodeLifetime),
		CreatedAt: now,
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := adminServer.st.PutOne(telegramCodeStoreKey(accountID, userID), rec); err != nil {
		return "", time.Time{}, err
	}
	return code, rec.ExpiresAt, nil
}

// rateLimited reports whether the Telegram id has used up its failures.
// The caller holds st.mu.
func (st *telegramState) rateLimited(id int64, now time.Time) bool {
	if len(st.failures) > telegramFailureSweep {
		for k, ts := range st.failures {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= TelegramRedeemWindow {
				delete(st.failures, k)
			}
		}
	}
	kept := st.failures[id][:0]
	for _, t := range st.failures[id] {
		if now.Sub(t) < TelegramRedeemWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(st.failures, id)
	} else {
		st.failures[id] = kept
	}
	return len(kept) >= TelegramRedeemFailures
}

// RedeemTelegramCode spends a link code and links its user to tg,
// replacing that user's earlier link and any link tg had to another
// user. An unknown, expired or spent code, a user gone or no longer
// allowed by MayLink, and a sender that is a bot are ErrTelegramCode.
// TelegramRedeemFailures failures by one Telegram id within
// TelegramRedeemWindow make the next ones ErrTelegramRateLimited until
// the window passes.
func (adminServer *AdminServer) RedeemTelegramCode(code string, tg telegram.User) (TelegramLink, error) {
	st := adminServer.telegram.Load()
	if st == nil {
		return TelegramLink{}, ErrTelegramDisabled
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := st.now()
	if st.rateLimited(tg.ID, now) {
		adminServer.Logger.WarnE().Int64("telegramUserID", tg.ID).Str("outcome", "rate_limited").Msg("telegram redeem")
		return TelegramLink{}, ErrTelegramRateLimited
	}
	fail := func(reason string) (TelegramLink, error) {
		st.failures[tg.ID] = append(st.failures[tg.ID], now)
		adminServer.Logger.InfoE().Int64("telegramUserID", tg.ID).Str("outcome", "refused").Str("reason", reason).Msg("telegram redeem")
		return TelegramLink{}, ErrTelegramCode
	}
	if tg.ID <= 0 || tg.IsBot {
		return fail("sender")
	}
	normal, ok := normalTelegramCode(code)
	if !ok {
		return fail("format")
	}
	var codes []telegramCodeRecord
	if err := adminServer.st.Get(telegramCodeKey, &codes); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("telegram redeem: codes could not be read")
		return TelegramLink{}, err
	}
	hash := []byte(pairingHash(normal))
	var found *telegramCodeRecord
	for i := range codes {
		if subtle.ConstantTimeCompare([]byte(codes[i].Hash), hash) == 1 {
			found = &codes[i]
			break
		}
	}
	if found == nil {
		return fail("unknown")
	}
	// Spent or expired, the code goes.
	if err := adminServer.st.DeleteOneByKey(telegramCodeStoreKey(found.AccountID, found.UserID)); err != nil {
		return TelegramLink{}, err
	}
	if !now.Before(found.ExpiresAt) {
		return fail("expired")
	}
	u, err := adminServer.st.GetUserByID(found.AccountID, found.UserID)
	if err != nil || u.ID != found.UserID {
		return fail("user")
	}
	if !adminServer.mayLinkUser(st, found.AccountID, u) {
		return fail("not_allowed")
	}
	replaced, err := adminServer.deleteTelegramLinksOf(found.AccountID, found.UserID, tg.ID)
	if err != nil {
		return TelegramLink{}, err
	}
	var previous telegramLinkRecord
	tookOver := adminServer.st.GetOne(telegramLinkStoreKey(tg.ID), &previous) == nil &&
		(previous.AccountID != found.AccountID || previous.UserID != found.UserID)
	rec := telegramLinkRecord{
		AccountID:        found.AccountID,
		UserID:           found.UserID,
		TelegramUserID:   tg.ID,
		TelegramUsername: tg.Username,
		LinkedAt:         now.UTC(),
	}
	if err := adminServer.st.PutOne(telegramLinkStoreKey(tg.ID), rec); err != nil {
		return TelegramLink{}, err
	}
	delete(st.failures, tg.ID)
	ev := adminServer.Logger.InfoE().Str("accountID", rec.AccountID).Str("userID", rec.UserID).Int64("telegramUserID", tg.ID).
		Int("replacedLinks", replaced).Str("outcome", "linked")
	if tookOver {
		ev = ev.Str("previousUserID", previous.UserID)
	}
	ev.Msg("telegram redeem")
	return linkView(rec, u), nil
}

// deleteTelegramLinksOf deletes the user's links to Telegram ids other
// than keep and counts them. The caller holds st.mu.
func (adminServer *AdminServer) deleteTelegramLinksOf(accountID, userID string, keep int64) (int, error) {
	recs, err := adminServer.telegramLinkRecords()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, rec := range recs {
		if rec.AccountID == accountID && rec.UserID == userID && rec.TelegramUserID != keep {
			if err := adminServer.st.DeleteOneByKey(telegramLinkStoreKey(rec.TelegramUserID)); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

func (adminServer *AdminServer) telegramLinkRecords() ([]telegramLinkRecord, error) {
	var recs []telegramLinkRecord
	if err := adminServer.st.Get(telegramLinkKey, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

func linkView(rec telegramLinkRecord, u *user.User) TelegramLink {
	return TelegramLink{
		AccountID:        rec.AccountID,
		UserID:           rec.UserID,
		PublicKey:        u.PublicKey,
		Email:            u.Email,
		TelegramUserID:   rec.TelegramUserID,
		TelegramUsername: rec.TelegramUsername,
		LinkedAt:         rec.LinkedAt,
	}
}

// liveLink is the link with its user, or false after deleting it when the
// user is gone or MayLink no longer allows them.
func (adminServer *AdminServer) liveLink(st *telegramState, rec telegramLinkRecord) (TelegramLink, bool) {
	u, err := adminServer.st.GetUserByID(rec.AccountID, rec.UserID)
	if err == nil && u.ID == rec.UserID && adminServer.mayLinkUser(st, rec.AccountID, u) {
		return linkView(rec, u), true
	}
	st.mu.Lock()
	// Only when it is still the same link: a redeem may have replaced it.
	var cur telegramLinkRecord
	if adminServer.st.GetOne(telegramLinkStoreKey(rec.TelegramUserID), &cur) == nil && cur.AccountID == rec.AccountID && cur.UserID == rec.UserID {
		_ = adminServer.st.DeleteOneByKey(telegramLinkStoreKey(rec.TelegramUserID))
		adminServer.Logger.InfoE().Str("accountID", rec.AccountID).Str("userID", rec.UserID).Int64("telegramUserID", rec.TelegramUserID).
			Str("outcome", "dropped").Msg("telegram unlink")
	}
	st.mu.Unlock()
	return TelegramLink{}, false
}

// TelegramLinkFor is the link of a Telegram user. A link whose user no
// longer exists or no longer passes MayLink is deleted and not answered.
func (adminServer *AdminServer) TelegramLinkFor(telegramUserID int64) (TelegramLink, bool, error) {
	st := adminServer.telegram.Load()
	if st == nil {
		return TelegramLink{}, false, ErrTelegramDisabled
	}
	var rec telegramLinkRecord
	if err := adminServer.st.GetOne(telegramLinkStoreKey(telegramUserID), &rec); err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return TelegramLink{}, false, nil
		}
		return TelegramLink{}, false, err
	}
	link, ok := adminServer.liveLink(st, rec)
	return link, ok, nil
}

// TelegramLinks is every link, sorted by email, leaving out (and deleting)
// those of users gone or no longer allowed.
func (adminServer *AdminServer) TelegramLinks() ([]TelegramLink, error) {
	st := adminServer.telegram.Load()
	if st == nil {
		return nil, ErrTelegramDisabled
	}
	recs, err := adminServer.telegramLinkRecords()
	if err != nil {
		return nil, err
	}
	out := make([]TelegramLink, 0, len(recs))
	for _, rec := range recs {
		if link, ok := adminServer.liveLink(st, rec); ok {
			out = append(out, link)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Email != out[j].Email {
			return out[i].Email < out[j].Email
		}
		return out[i].TelegramUserID < out[j].TelegramUserID
	})
	return out, nil
}

// UnlinkTelegram deletes the Telegram user's link; none is not an error.
func (adminServer *AdminServer) UnlinkTelegram(telegramUserID int64) error {
	st := adminServer.telegram.Load()
	if st == nil {
		return ErrTelegramDisabled
	}
	_, err := adminServer.unlinkTelegram(st, telegramUserID, "host")
	return err
}

// unlinkTelegram deletes the link and reports whether there was one.
func (adminServer *AdminServer) unlinkTelegram(st *telegramState, telegramUserID int64, by string) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var rec telegramLinkRecord
	if err := adminServer.st.GetOne(telegramLinkStoreKey(telegramUserID), &rec); err != nil {
		if errors.Is(err, badger.ErrKeyNotFound) {
			return false, nil
		}
		return false, err
	}
	if err := adminServer.st.DeleteOneByKey(telegramLinkStoreKey(telegramUserID)); err != nil {
		return false, err
	}
	adminServer.Logger.InfoE().Str("accountID", rec.AccountID).Str("userID", rec.UserID).Int64("telegramUserID", telegramUserID).
		Str("by", by).Str("outcome", "unlinked").Msg("telegram unlink")
	return true, nil
}

// deleteTelegramOf deletes the user's links and open code: a user deleted
// leaves nothing behind. It runs whether or not Telegram is enabled.
func (s *Store) deleteTelegramOf(accountID, userID string) error {
	var recs []telegramLinkRecord
	if err := s.Get(telegramLinkKey, &recs); err != nil {
		return err
	}
	for _, rec := range recs {
		if rec.AccountID == accountID && (userID == "" || rec.UserID == userID) {
			if err := s.DeleteOneByKey(telegramLinkStoreKey(rec.TelegramUserID)); err != nil {
				return err
			}
		}
	}
	if userID != "" {
		return s.DeleteOneByKey(telegramCodeStoreKey(accountID, userID))
	}
	var codes []telegramCodeRecord
	if err := s.Get(telegramCodeKey, &codes); err != nil {
		return err
	}
	for _, c := range codes {
		if c.AccountID == accountID {
			if err := s.DeleteOneByKey(telegramCodeStoreKey(c.AccountID, c.UserID)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ---- Routes ------------------------------------------------------------------

// telegramCaller answers 404 when Telegram is off and 403 for a caller that
// is not a user on record.
func (adminServer *AdminServer) telegramCaller(w http.ResponseWriter, r *http.Request) (idCaller, *telegramState, bool) {
	st := adminServer.telegram.Load()
	if st == nil {
		writeErrorJSON(w, http.StatusNotFound, ErrTelegramDisabled.Error())
		return idCaller{}, nil, false
	}
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return c, nil, false
	}
	return c, st, true
}

// TelegramState is the answer of GET /api/v1/telegram.
type TelegramState struct {
	Enabled       bool          `json:"enabled"`
	BotUsername   string        `json:"bot_username"`
	MayLink       bool          `json:"may_link"`
	Link          *TelegramLink `json:"link"`
	CodeExpiresAt *time.Time    `json:"code_expires_at"`
}

// TelegramCode is the answer of POST /api/v1/telegram/codes, the only
// place a code is ever shown.
type TelegramCode struct {
	Code        string    `json:"code"`
	ExpiresAt   time.Time `json:"expires_at"`
	BotUsername string    `json:"bot_username"`
	StartURL    string    `json:"start_url,omitempty"`
}

// GetTelegram serves GET /api/v1/telegram.
func (adminServer *AdminServer) GetTelegram(w http.ResponseWriter, r *http.Request) {
	c, st, ok := adminServer.telegramCaller(w, r)
	if !ok {
		return
	}
	u, err := adminServer.st.GetUserByID(c.Account, c.ID)
	if err != nil {
		writeErrorJSON(w, http.StatusNotFound, "user not found")
		return
	}
	out := TelegramState{Enabled: true, BotUsername: st.botName(), MayLink: adminServer.mayLinkUser(st, c.Account, u)}
	recs, err := adminServer.telegramLinkRecords()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("telegram: links could not be read")
		writeErrorJSON(w, http.StatusInternalServerError, "links could not be read")
		return
	}
	for _, rec := range recs {
		if rec.AccountID == c.Account && rec.UserID == c.ID {
			if link, ok := adminServer.liveLink(st, rec); ok {
				out.Link = &link
				break
			}
		}
	}
	var code telegramCodeRecord
	if adminServer.st.GetOne(telegramCodeStoreKey(c.Account, c.ID), &code) == nil && st.now().Before(code.ExpiresAt) {
		at := code.ExpiresAt
		out.CodeExpiresAt = &at
	}
	writeJSONBody(w, http.StatusOK, out)
}

// CreateTelegramCode serves POST /api/v1/telegram/codes.
func (adminServer *AdminServer) CreateTelegramCode(w http.ResponseWriter, r *http.Request) {
	c, st, ok := adminServer.telegramCaller(w, r)
	if !ok {
		return
	}
	u, err := adminServer.st.GetUserByID(c.Account, c.ID)
	if err != nil || !adminServer.mayLinkUser(st, c.Account, u) {
		writeErrorJSON(w, http.StatusForbidden, "you may not link Telegram")
		return
	}
	code, expires, err := adminServer.newLinkCode(st, c.Account, c.ID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("userID", c.ID).Msg("telegram: code could not be made")
		writeErrorJSON(w, http.StatusInternalServerError, "the code could not be made")
		return
	}
	adminServer.Logger.InfoE().Str("accountID", c.Account).Str("userID", c.ID).Str("outcome", "created").Msg("telegram code")
	out := TelegramCode{Code: code, ExpiresAt: expires, BotUsername: st.botName()}
	if out.BotUsername != "" {
		out.StartURL = "https://t.me/" + url.PathEscape(out.BotUsername) + "?start=" + code
	}
	writeJSONBody(w, http.StatusCreated, out)
}

// DeleteMyTelegramLink serves DELETE /api/v1/telegram/link.
func (adminServer *AdminServer) DeleteMyTelegramLink(w http.ResponseWriter, r *http.Request) {
	c, st, ok := adminServer.telegramCaller(w, r)
	if !ok {
		return
	}
	recs, err := adminServer.telegramLinkRecords()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "links could not be read")
		return
	}
	for _, rec := range recs {
		if rec.AccountID == c.Account && rec.UserID == c.ID {
			if _, err := adminServer.unlinkTelegram(st, rec.TelegramUserID, c.ID); err != nil {
				writeErrorJSON(w, http.StatusInternalServerError, "the link could not be deleted")
				return
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetTelegramLinks serves GET /api/v1/telegram/links (super administrators).
func (adminServer *AdminServer) GetTelegramLinks(w http.ResponseWriter, r *http.Request) {
	c, _, ok := adminServer.telegramCaller(w, r)
	if !ok {
		return
	}
	if !c.Super {
		writeErrorJSON(w, http.StatusForbidden, "a super administrator is required")
		return
	}
	links, err := adminServer.TelegramLinks()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "links could not be read")
		return
	}
	writeList(w, r, links, nil)
}

// DeleteTelegramLink serves DELETE /api/v1/telegram/links/{telegramUserID}
// (super administrators).
func (adminServer *AdminServer) DeleteTelegramLink(w http.ResponseWriter, r *http.Request) {
	c, st, ok := adminServer.telegramCaller(w, r)
	if !ok {
		return
	}
	if !c.Super {
		writeErrorJSON(w, http.StatusForbidden, "a super administrator is required")
		return
	}
	id, err := strconv.ParseInt(mux.Vars(r)["telegramUserID"], 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusNotFound, "link not found")
		return
	}
	found, err := adminServer.unlinkTelegram(st, id, c.ID)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "the link could not be deleted")
		return
	}
	if !found {
		writeErrorJSON(w, http.StatusNotFound, "link not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// addTwoFactorHandlers registers the Telegram link and TOTP routes
// (docs/TELEGRAM.md sections 2 and 3). Each is tagged Auth in openapi.json
// and denied to the assistant (aiDeniedRoutes); the handlers decide who
// may call them.
func (adminServer *AdminServer) addTwoFactorHandlers() {
	// The caller's own second factor and Telegram link are open to a
	// viewer and take a sign-in's token alone, never an API key (own); the
	// routes on another user's take Bearer.
	r, bearer, own := adminServer.Router, adminServer.auth.Bearer, adminServer.auth.BearerSession
	r.HandleFunc("/api/v1/telegram", bearer(adminServer.GetTelegram)).Methods("GET")
	r.HandleFunc("/api/v1/telegram/codes", own(adminServer.CreateTelegramCode)).Methods("POST")
	r.HandleFunc("/api/v1/telegram/link", own(adminServer.DeleteMyTelegramLink)).Methods("DELETE")
	r.HandleFunc("/api/v1/telegram/links", bearer(adminServer.GetTelegramLinks)).Methods("GET")
	r.HandleFunc("/api/v1/telegram/links/{telegramUserID}", bearer(adminServer.DeleteTelegramLink)).Methods("DELETE")
	r.HandleFunc("/api/v1/users/me/totp", bearer(adminServer.GetMyTOTP)).Methods("GET")
	r.HandleFunc("/api/v1/users/me/totp", own(adminServer.StartMyTOTP)).Methods("POST")
	r.HandleFunc("/api/v1/users/me/totp/confirm", own(adminServer.ConfirmMyTOTP)).Methods("POST")
	r.HandleFunc("/api/v1/users/me/totp/remove", own(adminServer.RemoveMyTOTP)).Methods("POST")
	r.HandleFunc("/api/v1/users/{id}/totp", bearer(adminServer.ResetUserTOTP)).Methods("DELETE")
}
