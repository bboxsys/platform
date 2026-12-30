package controller

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// hookLines keeps the level and message of every line of a logger.
type hookLines struct {
	mu    sync.Mutex
	lines []hookLine
}

type hookLine struct {
	level zerolog.Level
	msg   string
}

func (h *hookLines) Run(_ *zerolog.Event, level zerolog.Level, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lines = append(h.lines, hookLine{level, msg})
}

// matching answers the lines that hold every part.
func (h *hookLines) matching(parts ...string) []hookLine {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []hookLine
line:
	for _, l := range h.lines {
		for _, p := range parts {
			if !strings.Contains(l.msg, p) {
				continue line
			}
		}
		out = append(out, l)
	}
	return out
}

func (h *hookLines) all() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var b strings.Builder
	for _, l := range h.lines {
		b.WriteString(l.msg)
		b.WriteByte('\n')
	}
	return b.String()
}

// TestRefusedClientLeavesALine: the controller as a hosting process builds
// it (NewController, Start, no logger of its own) writes one error line
// for each client it refuses and for a publish outside a client's
// permissions, with no payload and the inbox masked.
func TestRefusedClientLeavesALine(t *testing.T) {
	p := newTestPKI(t)
	op := newTestOperator(t)
	cfg := op.config(t, p, "")
	cfg.JetStream = false
	_, work := op.account(t, "work", false)
	narrow := newTestUser(t, work, func(c *jwt.UserClaims) {
		c.Pub.Allow.Add("allowed.>")
	})

	ctrl := NewController(cfg)
	got := &hookLines{}
	ctrl.Logger.AttachHook(got)
	ctrl.Start()
	t.Cleanup(func() { ctrl.Close() })
	setBoundPorts(ctrl, &cfg)

	const attempts = 5
	for i := 0; i < attempts; i++ {
		token, seed := foreignUser(t)
		nc, err := dial(cfg, clientTLS(t, p, p.cert, p.key), nats.UserJWTAndSeed(token, seed))
		if err == nil {
			nc.Close()
			t.Fatal("a client of an unknown account was accepted")
		}
	}
	require.Eventually(t, func() bool { return len(got.matching("authentication error")) == attempts },
		5*time.Second, 20*time.Millisecond, "authentication lines:\n%s", got.all())
	for _, l := range got.matching("authentication error") {
		require.Equal(t, zerolog.ErrorLevel, l.level)
	}

	// Each refusal also leaves the resolver's warning: ten lines, the cap
	// of one second. The next second has room again.
	time.Sleep(1100 * time.Millisecond)
	const secret = "n0tInAnyServerLine0123"
	nc := client(t, cfg, p, narrow)
	require.NoError(t, nc.Publish("_INBOX.UAGENTPUBLICKEY."+secret, []byte("payload never logged")))
	require.NoError(t, nc.Flush())
	require.Eventually(t, func() bool { return len(got.matching("Publish Violation")) == 1 },
		5*time.Second, 20*time.Millisecond, "violation lines:\n%s", got.all())
	l := got.matching("Publish Violation")[0]
	require.Equal(t, zerolog.ErrorLevel, l.level)
	require.Contains(t, l.msg, "_INBOX.UAGENTPUBLICKEY.*")
	all := got.all()
	require.NotContains(t, all, secret)
	require.NotContains(t, all, "payload never logged")
}

func TestServerLineMasksInboxesAndCuts(t *testing.T) {
	for in, want := range map[string]string{
		`Subject "_INBOX.UKEY.tok3n"`:     `Subject "_INBOX.UKEY.*"`,
		`Subject "_INBOX.UKEY.a.b.c"`:     `Subject "_INBOX.UKEY.*"`,
		`Subject "_INBOX.t0ken"`:          `Subject "_INBOX.*"`,
		`subs _INBOX.UKEY.> and _INBOX.x`: `subs _INBOX.UKEY.* and _INBOX.*`,
		`no inbox here: api.svc.GET.x`:    `no inbox here: api.svc.GET.x`,
	} {
		require.Equal(t, want, serverLine("%s", []any{in}), in)
	}
	long := serverLine("%s", []any{strings.Repeat("é", serverLogMaxLine)})
	require.LessOrEqual(t, len(long), serverLogMaxLine)
	require.True(t, strings.HasPrefix(long, "é"))
	require.NotContains(t, long, "�")
}

// TestServerLinesCapped: once the server is ready, at most perSecond lines
// a second are written, and the excess is reported in one line.
func TestServerLinesCapped(t *testing.T) {
	l := logger.NewLogger("unit_testing", "nats-server")
	got := &hookLines{}
	l.AttachHook(got)
	s := newServerLogger(l)
	s.report = 100 * time.Millisecond

	// Before the server is ready every line goes.
	for i := 0; i < 15; i++ {
		s.Noticef("start-up line %d", i)
	}
	require.Len(t, got.matching("start-up line"), 15)

	s.limited.Store(true)
	for i := 0; i < 25; i++ {
		s.Errorf("refused %d", i)
	}
	s.Debugf("debug %d", 1)
	s.Tracef("trace %d", 1)
	require.Len(t, got.matching("refused"), serverLogPerSecond)
	require.Empty(t, got.matching("debug"))
	require.Empty(t, got.matching("trace"))
	require.Eventually(t, func() bool { return len(got.matching("lines over the rate cap dropped")) == 1 },
		2*time.Second, 10*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	require.Len(t, got.matching("lines over the rate cap dropped"), 1)
}

// TestServerLinesCappedPerKind: each kind of line has its own cap, so a
// flood of failed TLS handshakes, which need no credentials, or of refused
// connects leaves the permission violations of the same second written,
// and the dropped lines are reported per kind.
func TestServerLinesCappedPerKind(t *testing.T) {
	l := logger.NewLogger("unit_testing", "nats-server")
	got := &hookLines{}
	l.AttachHook(got)
	s := newServerLogger(l)
	s.report = 100 * time.Millisecond
	s.limited.Store(true)

	for i := 0; i < 3*serverLogPerSecond; i++ {
		s.Errorf("%s - %s%s", "127.0.0.1:5000 - cid:1", "TLS handshake error: remote error: tls: bad certificate", "")
		s.Errorf("%s - %s%s", "127.0.0.1:5001 - cid:2", "authentication error", "")
	}
	s.Errorf("%s - %s%s", "127.0.0.1:5002 - cid:3", `Publish Violation - Subject "api.admin_service.DELETE.users"`, "")
	s.Errorf("%s - %s%s", "127.0.0.1:5002 - cid:3", `Subscription Violation - Subject "_INBOX.UOTHER.x", SID 1`, "")
	s.Warnf("Slow Consumer Detected: MaxPending of %d Exceeded", 10)

	require.Len(t, got.matching("Publish Violation"), 1)
	require.Len(t, got.matching("Subscription Violation"), 1)
	require.Len(t, got.matching("Slow Consumer"), 1)
	require.Len(t, got.matching("handshake error"), serverLogPerSecond)
	require.Len(t, got.matching("authentication error"), serverLogPerSecond)
	require.Eventually(t, func() bool { return len(got.matching("lines over the rate cap dropped")) == 2 },
		2*time.Second, 10*time.Millisecond)

	for line, kind := range map[string]int{
		`cid:1 - Publish Violation - Reply "x"`:                kindPermission,
		`Removed sub "x" (sid "1") for UKEY - not authorized`:  kindPermission,
		"cid:1 - authentication error - UKEY":                  kindAuthentication,
		"cid:1 - User Authentication Expired":                  kindAuthentication,
		"cid:1 - TLS client handshake error: EOF":              kindConnection,
		"cid:1 - Client parser ERROR, state=0, i=0: proto='x'": kindConnection,
		"cid:1 - read error: connection reset":                 kindConnection,
		"Server is ready":                                      kindOther,
	} {
		require.Equal(t, kind, serverLineKind(line), line)
	}
}
