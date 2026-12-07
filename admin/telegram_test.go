package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/notify/telegram"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testClock is a clock a test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock {
	return &testClock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// telegramFixture is the vault fixture with Telegram enabled (MayLink as
// given), a bot name and a clock.
func telegramFixture(t *testing.T, mayLink func(*user.User) bool) (*vaultFixture, *testClock) {
	t.Helper()
	f := newVaultFixture(t)
	require.NoError(t, f.as.EnableTelegram(TelegramOptions{MayLink: mayLink}))
	clock := newTestClock()
	f.as.telegram.Load().now = clock.now
	f.as.SetTelegramBot("@brian_test_bot")
	return f, clock
}

func (f *vaultFixture) telegramCode(t *testing.T, u tokenTestUser, account string) TelegramCode {
	t.Helper()
	r := f.as_(u, account, "POST", "/api/v1/telegram/codes", nil, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var c TelegramCode
	r.decode(t, &c)
	return c
}

func (f *vaultFixture) telegramState(t *testing.T, u tokenTestUser, account string) TelegramState {
	t.Helper()
	r := f.as_(u, account, "GET", "/api/v1/telegram", nil, t)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var s TelegramState
	r.decode(t, &s)
	return s
}

func everyone(*user.User) bool { return true }

func TestTelegramDisabled(t *testing.T) {
	f := newVaultFixture(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/telegram"}, {"POST", "/api/v1/telegram/codes"}, {"DELETE", "/api/v1/telegram/link"},
		{"GET", "/api/v1/telegram/links"}, {"DELETE", "/api/v1/telegram/links/42"},
	} {
		r := f.as_(f.super, f.adminAccount, c.method, c.path, nil, t)
		assert.Equal(t, http.StatusNotFound, r.status, "%s %s", c.method, c.path)
	}
	_, err := f.as.RedeemTelegramCode("ABCDEFGHJK", telegram.User{ID: 1})
	assert.ErrorIs(t, err, ErrTelegramDisabled)
	_, _, err = f.as.TelegramLinkFor(1)
	assert.ErrorIs(t, err, ErrTelegramDisabled)
	_, err = f.as.TelegramLinks()
	assert.ErrorIs(t, err, ErrTelegramDisabled)
	assert.ErrorIs(t, f.as.UnlinkTelegram(1), ErrTelegramDisabled)
	f.as.SetTelegramBot("ignored")
	assert.Nil(t, f.as.telegram.Load())
}

// TestTelegramRouteCallers covers every route for a super administrator,
// an ordinary user, an administrator of another account, an agent and an
// unauthenticated request, with the default MayLink.
func TestTelegramRouteCallers(t *testing.T) {
	f, _ := telegramFixture(t, nil)
	_, agentBearer := f.agentToken(t, f.tenant, "host1")

	routes := []struct{ method, path string }{
		{"GET", "/api/v1/telegram"}, {"POST", "/api/v1/telegram/codes"}, {"DELETE", "/api/v1/telegram/link"},
		{"GET", "/api/v1/telegram/links"}, {"DELETE", "/api/v1/telegram/links/42"},
	}
	for _, c := range routes {
		r := f.do(t, "", "", c.method, c.path, nil)
		assert.Equal(t, http.StatusUnauthorized, r.status, "unauthenticated %s %s", c.method, c.path)
		r = f.do(t, agentBearer, f.tenant, c.method, c.path, nil)
		assert.Equal(t, http.StatusForbidden, r.status, "agent %s %s", c.method, c.path)
	}

	// Super administrator: may link, lists and deletes links.
	s := f.telegramState(t, f.super, f.adminAccount)
	assert.True(t, s.Enabled)
	assert.True(t, s.MayLink)
	assert.Equal(t, "brian_test_bot", s.BotUsername)
	assert.Nil(t, s.Link)
	assert.Nil(t, s.CodeExpiresAt)
	code := f.telegramCode(t, f.super, f.adminAccount)
	assert.Equal(t, "https://t.me/brian_test_bot?start="+code.Code, code.StartURL)
	assert.Equal(t, "brian_test_bot", code.BotUsername)
	s = f.telegramState(t, f.super, f.adminAccount)
	require.NotNil(t, s.CodeExpiresAt)
	assert.True(t, s.CodeExpiresAt.Equal(code.ExpiresAt))
	r := f.as_(f.super, f.adminAccount, "GET", "/api/v1/telegram/links", nil, t)
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, "[]\n", string(r.body))
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/telegram/links/42", nil, t)
	assert.Equal(t, http.StatusNotFound, r.status)
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/telegram/links/nope", nil, t)
	assert.Equal(t, http.StatusNotFound, r.status)
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/telegram/link", nil, t)
	assert.Equal(t, http.StatusNoContent, r.status, "no link is still 204")

	// An ordinary user and an administrator of another account: may read
	// their state and unlink, nothing else.
	for _, u := range []struct {
		who     tokenTestUser
		account string
	}{{f.member, f.tenant}, {f.otherAdmin, f.other}, {f.tenantAdmin, f.tenant}} {
		s := f.telegramState(t, u.who, u.account)
		assert.True(t, s.Enabled)
		assert.False(t, s.MayLink, u.who.user.Email)
		r := f.as_(u.who, u.account, "POST", "/api/v1/telegram/codes", nil, t)
		assert.Equal(t, http.StatusForbidden, r.status, u.who.user.Email)
		r = f.as_(u.who, u.account, "GET", "/api/v1/telegram/links", nil, t)
		assert.Equal(t, http.StatusForbidden, r.status, u.who.user.Email)
		r = f.as_(u.who, u.account, "DELETE", "/api/v1/telegram/links/42", nil, t)
		assert.Equal(t, http.StatusForbidden, r.status, u.who.user.Email)
		r = f.as_(u.who, u.account, "DELETE", "/api/v1/telegram/link", nil, t)
		assert.Equal(t, http.StatusNoContent, r.status, u.who.user.Email)
	}

	// The link shows in GET, in the list, and goes with DELETE.
	link, err := f.as.RedeemTelegramCode(code.Code, telegram.User{ID: 7001, FirstName: "Root", Username: "root_tg"})
	require.NoError(t, err)
	s = f.telegramState(t, f.super, f.adminAccount)
	require.NotNil(t, s.Link)
	assert.Equal(t, int64(7001), s.Link.TelegramUserID)
	assert.Equal(t, f.super.user.ID, s.Link.UserID)
	assert.Nil(t, s.CodeExpiresAt, "the code is spent")
	r = f.as_(f.super, f.adminAccount, "GET", "/api/v1/telegram/links", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	assert.NotContains(t, string(r.body), link.PublicKey, "the public key is never answered")
	var links []TelegramLink
	r.decode(t, &links)
	require.Len(t, links, 1)
	assert.Equal(t, "root_tg", links[0].TelegramUsername)
	r = f.as_(f.super, f.adminAccount, "GET", "/api/v1/telegram/links?limit=1", nil, t)
	assert.Contains(t, string(r.body), `"items"`)
	r = f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/telegram/links/7001", nil, t)
	assert.Equal(t, http.StatusNoContent, r.status)
	_, ok, err := f.as.TelegramLinkFor(7001)
	require.NoError(t, err)
	assert.False(t, ok)

	f.noLeak(t, []string{code.Code})
}

func TestTelegramCodeAndRedeem(t *testing.T) {
	f, clock := telegramFixture(t, nil)
	code := f.telegramCode(t, f.super, f.adminAccount)
	require.Len(t, code.Code, TelegramCodeLength)
	for _, ch := range code.Code {
		assert.Contains(t, TelegramCodeAlphabet, string(ch))
	}
	assert.True(t, code.ExpiresAt.Equal(clock.now().Add(TelegramCodeLifetime)))

	// Only the hash is stored.
	raw, err := f.as.st.GetOneRaw(telegramCodeStoreKey(f.adminAccount, f.super.user.ID))
	require.NoError(t, err)
	assert.NotContains(t, raw, code.Code)
	assert.Contains(t, raw, pairingHash(code.Code))

	// A bot or a malformed code is refused.
	_, err = f.as.RedeemTelegramCode(code.Code, telegram.User{ID: 5, IsBot: true})
	assert.ErrorIs(t, err, ErrTelegramCode)
	_, err = f.as.RedeemTelegramCode("short", telegram.User{ID: 5})
	assert.ErrorIs(t, err, ErrTelegramCode)

	// Typed in lower case with a space, it still works, once.
	typed := strings.ToLower(code.Code[:5]) + " " + strings.ToLower(code.Code[5:])
	link, err := f.as.RedeemTelegramCode(typed, telegram.User{ID: 9001, Username: "rooty"})
	require.NoError(t, err)
	assert.Equal(t, f.adminAccount, link.AccountID)
	assert.Equal(t, f.super.user.ID, link.UserID)
	assert.Equal(t, f.super.user.PublicKey, link.PublicKey)
	assert.Equal(t, f.super.user.Email, link.Email)
	assert.Equal(t, int64(9001), link.TelegramUserID)
	b, err := json.Marshal(link)
	require.NoError(t, err)
	assert.NotContains(t, string(b), link.PublicKey)

	_, err = f.as.RedeemTelegramCode(code.Code, telegram.User{ID: 9002})
	assert.ErrorIs(t, err, ErrTelegramCode, "spent")

	got, ok, err := f.as.TelegramLinkFor(9001)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, link, got)

	// A new code replaces the open one.
	first := f.telegramCode(t, f.super, f.adminAccount)
	second := f.telegramCode(t, f.super, f.adminAccount)
	_, err = f.as.RedeemTelegramCode(first.Code, telegram.User{ID: 9003})
	assert.ErrorIs(t, err, ErrTelegramCode, "replaced")

	// Expired after 10 minutes, and gone.
	clock.add(TelegramCodeLifetime)
	_, err = f.as.RedeemTelegramCode(second.Code, telegram.User{ID: 9003})
	assert.ErrorIs(t, err, ErrTelegramCode, "expired")
	assert.False(t, f.as.st.mustExist(telegramCodeStoreKey(f.adminAccount, f.super.user.ID)))

	// A code made while allowed is refused when MayLink no longer allows
	// the user at redeem.
	f.as.telegram.Load().mayLink = func(*user.User) bool { return true }
	c := f.telegramCode(t, f.member, f.tenant)
	f.as.telegram.Load().mayLink = func(*user.User) bool { return false }
	_, err = f.as.RedeemTelegramCode(c.Code, telegram.User{ID: 9004})
	assert.ErrorIs(t, err, ErrTelegramCode)

	f.noLeak(t, []string{code.Code, first.Code, second.Code, c.Code, typed})
}

// mustExist reports whether a key is in the store.
func (s *Store) mustExist(key string) bool {
	ok, _ := s.GetKeyExists(key)
	return ok
}

func TestTelegramRedeemRateLimit(t *testing.T) {
	f, clock := telegramFixture(t, nil)
	tg := telegram.User{ID: 4242}
	for i := range TelegramRedeemFailures {
		_, err := f.as.RedeemTelegramCode("ABCDEFGHJK", tg)
		assert.ErrorIs(t, err, ErrTelegramCode, "failure %d", i)
		clock.add(time.Minute)
	}
	code := f.telegramCode(t, f.super, f.adminAccount)
	_, err := f.as.RedeemTelegramCode(code.Code, tg)
	assert.ErrorIs(t, err, ErrTelegramRateLimited, "a right code is refused too")
	// Another Telegram id is not limited.
	f.as.telegram.Load().mayLink = everyone
	other := f.telegramCode(t, f.tenantAdmin, f.tenant)
	_, err = f.as.RedeemTelegramCode(other.Code, telegram.User{ID: 4343})
	require.NoError(t, err)

	// The first failure was 5 minutes ago; it leaves the window after 10.
	clock.add(TelegramRedeemWindow - 5*time.Minute)
	code = f.telegramCode(t, f.super, f.adminAccount)
	_, err = f.as.RedeemTelegramCode(code.Code, tg)
	require.NoError(t, err)
	_, ok, err := f.as.TelegramLinkFor(tg.ID)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Eventually(t, func() bool { return strings.Contains(f.logs.all(), "rate_limited") }, 5*time.Second, 10*time.Millisecond)
}

func TestTelegramLinkReplacement(t *testing.T) {
	f, _ := telegramFixture(t, everyone)
	redeem := func(u tokenTestUser, account string, tgID int64) {
		t.Helper()
		c := f.telegramCode(t, u, account)
		_, err := f.as.RedeemTelegramCode(c.Code, telegram.User{ID: tgID})
		require.NoError(t, err)
	}
	owner := func(tgID int64) string {
		t.Helper()
		l, ok, err := f.as.TelegramLinkFor(tgID)
		require.NoError(t, err)
		if !ok {
			return ""
		}
		return l.UserID
	}

	redeem(f.member, f.tenant, 1)
	assert.Equal(t, f.member.user.ID, owner(1))
	// The same user from another Telegram account: the first link goes.
	redeem(f.member, f.tenant, 2)
	assert.Equal(t, "", owner(1))
	assert.Equal(t, f.member.user.ID, owner(2))
	// Another user from that Telegram account: it moves to them.
	redeem(f.otherAdmin, f.other, 2)
	assert.Equal(t, f.otherAdmin.user.ID, owner(2))
	assert.Nil(t, f.telegramState(t, f.member, f.tenant).Link)
	require.NotNil(t, f.telegramState(t, f.otherAdmin, f.other).Link)

	links, err := f.as.TelegramLinks()
	require.NoError(t, err)
	require.Len(t, links, 1)

	// The caller's own unlink.
	r := f.as_(f.otherAdmin, f.other, "DELETE", "/api/v1/telegram/link", nil, t)
	assert.Equal(t, http.StatusNoContent, r.status)
	assert.Equal(t, "", owner(2))
	// Log lines are published from the logger's own goroutine.
	assert.Eventually(t, func() bool { return strings.Contains(f.logs.all(), "unlinked") }, 5*time.Second, 10*time.Millisecond)

	// UnlinkTelegram of a link that is not there is not an error.
	redeem(f.member, f.tenant, 3)
	require.NoError(t, f.as.UnlinkTelegram(3))
	require.NoError(t, f.as.UnlinkTelegram(3))
	assert.Equal(t, "", owner(3))
}

func TestTelegramLookupsDropLinks(t *testing.T) {
	f, _ := telegramFixture(t, everyone)
	link := func(u tokenTestUser, account string, tgID int64) {
		c := f.telegramCode(t, u, account)
		_, err := f.as.RedeemTelegramCode(c.Code, telegram.User{ID: tgID})
		require.NoError(t, err)
	}
	link(f.member, f.tenant, 11)
	link(f.tenantAdmin, f.tenant, 12)
	link(f.otherAdmin, f.other, 13)
	open := f.telegramCode(t, f.member, f.tenant)

	// A user deleted through the route takes their link and code along.
	r := f.as_(f.tenantAdmin, f.tenant, "DELETE", "/api/v1/users/"+f.member.user.ID, nil, t)
	require.Equal(t, http.StatusNoContent, r.status)
	assert.False(t, f.as.st.mustExist(telegramLinkStoreKey(11)))
	assert.False(t, f.as.st.mustExist(telegramCodeStoreKey(f.tenant, f.member.user.ID)))
	_, err := f.as.RedeemTelegramCode(open.Code, telegram.User{ID: 14})
	assert.ErrorIs(t, err, ErrTelegramCode)

	// A link whose user is gone without DeleteUser is dropped on lookup.
	require.NoError(t, f.as.st.DeleteScoped(f.tenant, "user", f.tenantAdmin.user.ID))
	_, ok, err := f.as.TelegramLinkFor(12)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.False(t, f.as.st.mustExist(telegramLinkStoreKey(12)), "deleted")

	// A user MayLink no longer allows is dropped from the list, and the
	// link is gone when MayLink allows them again.
	links, err := f.as.TelegramLinks()
	require.NoError(t, err)
	require.Len(t, links, 1)
	f.as.telegram.Load().mayLink = func(u *user.User) bool { return u.AccountID != f.other }
	links, err = f.as.TelegramLinks()
	require.NoError(t, err)
	assert.Empty(t, links)
	f.as.telegram.Load().mayLink = everyone
	_, ok, err = f.as.TelegramLinkFor(13)
	require.NoError(t, err)
	assert.False(t, ok)

	// Deleting an account drops its links.
	link(f.otherAdmin, f.other, 15)
	require.NoError(t, f.as.st.DeleteAccountData(f.other))
	assert.False(t, f.as.st.mustExist(telegramLinkStoreKey(15)))
}
