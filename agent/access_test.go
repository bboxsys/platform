package agent

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
)

func mayPublish(t *testing.T, token, subject string) bool {
	t.Helper()
	claims, err := jwt.DecodeUserClaims(token)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(claims.Permissions.Pub.Allow, subject)
}

// TestAnAgentThatWasAwayTakesItsNewPermissionsAtItsStart joins the agent and
// the admin: the permissions change while the paired agent does not run. The
// JWT it kept is hours from its renewal and no notice comes, and its product
// can use the new subject from its first moment on, against a NATS server
// that enforces the JWT.
func TestAnAgentThatWasAwayTakesItsNewPermissionsAtItsStart(t *testing.T) {
	const subject = "api.command_server.POST.agent"
	for transport, endpoints := range map[string]func(h *realHub) map[string]string{
		user.TransportNATS: func(h *realHub) map[string]string {
			return map[string]string{"controller_service": h.nats, "admin_service": h.url}
		},
		user.TransportHTTPS: func(h *realHub) map[string]string {
			return map[string]string{admin.EndpointAgentHTTPS: h.url}
		},
	} {
		t.Run(transport, func(t *testing.T) {
			h := newRealHub(t)
			m := map[string]admin.ServiceEndpoint{}
			for kind, url := range endpoints(h) {
				m[kind] = admin.ServiceEndpoint{Kind: kind, URL: url}
			}
			if err := h.as.PutServiceEndpointsMap(m); err != nil {
				t.Fatal(err)
			}
			h.apply(t, admin.AgentKindHost, `{"n":1}`)
			dir := t.TempDir()
			if res := execAgent(t, context.Background(), nil, "--config-dir", dir, "--ca-file", h.caFile, "pair", h.pairingToken(t)); res.err != nil {
				t.Fatal(res.err)
			}
			allow := func(subjects ...string) {
				t.Helper()
				if _, err := h.as.ApplyManagedAgent(admin.ManagedAgent{AccountID: h.account, Name: "runner", ManagedBy: "test runner", Kind: admin.AgentKindHost,
					Config: []byte(`{"n":1}`), Permissions: &user.NATSPermissions{PublishAllow: subjects}}); err != nil {
					t.Fatal(err)
				}
			}
			allow("api.brian.>", "api.command_server.>")

			refused := make(chan error, 1)
			rec := newProductRecorder(func(ctx context.Context, env *Env, _ int) error {
				if env.NATS != nil {
					env.NATS.Publish(subject, nil)
					env.NATS.FlushTimeout(5 * time.Second)
					err := env.NATS.LastError()
					if err != nil && !strings.Contains(strings.ToLower(err.Error()), "permissions violation") {
						err = nil
					}
					refused <- err
				}
				<-ctx.Done()
				return nil
			})
			lines := &logLines{}
			startAgent(t, func(a *app) {
				a.opts.Run = neverTwice(t, rec.run)
				a.configPoll = 100 * time.Millisecond
				a.l.AttachHook(lines)
			}, "--config-dir", dir, "--ca-file", h.caFile, "run")
			eventually(t, "Run called", func() bool { return rec.calls() == 1 })
			if !mayPublish(t, rec.env(0).Token(), "api.command_server.>") {
				t.Fatal("the product started with the permissions of before")
			}
			if transport == user.TransportNATS {
				if err := <-refused; err != nil {
					t.Fatalf("the new subject: %v", err)
				}
			} else {
				// Without a notice, over HTTPS, the next read says so, to a
				// product that goes on.
				allow("api.brian.>")
				eventually(t, "the JWT without the subject", func() bool { return !mayPublish(t, rec.env(0).Token(), "api.command_server.>") })
			}
			// One renewal per change.
			want := 1
			if transport == user.TransportHTTPS {
				want = 2
			}
			time.Sleep(500 * time.Millisecond)
			if n := lines.count("JWT renewed"); n != want || rec.calls() != 1 || rec.endedCount() != 0 {
				t.Fatalf("%d renewals, want %d, %d calls, %d ended", n, want, rec.calls(), rec.endedCount())
			}
		})
	}
}

// A change while the link was down is found when the link is back, once,
// and the product goes on through it.
func TestAReconnectFindsChangedPermissions(t *testing.T) {
	for name, saysAccess := range map[string]bool{"an admin that says": true, "an admin from before": false} {
		t.Run(name, func(t *testing.T) {
			n := newNATSAgent(t, true)
			n.saysAccess = saysAccess
			n.setConfig(map[string]any{"n": 1})
			rec := newProductRecorder(blockUntilDone)
			n.start(t, rec, func(a *app) { a.attempts = 200 })
			eventually(t, "Run called on the link", func() bool { return rec.calls() == 1 && !rec.env(0).Offline })
			if n.renewed() != 0 {
				t.Fatal("renewed without a change")
			}

			n.nats.Shutdown()
			n.setPublish("api.command_server.>", ">")
			reads := len(n.callsTo(configPath))
			n.startNATS(n.port, 0)
			eventually(t, "the section read again", func() bool { return len(n.callsTo(configPath)) > reads })
			want := 0
			if saysAccess {
				want = 1
				eventually(t, "the new permissions", func() bool { return mayPublish(t, rec.env(0).Token(), "api.command_server.>") })
			}
			time.Sleep(700 * time.Millisecond)
			if n.renewed() != want || rec.calls() != 1 || rec.endedCount() != 0 {
				t.Fatalf("%d renewals, %d calls, %d ended", n.renewed(), rec.calls(), rec.endedCount())
			}
		})
	}
}

// An access that a renewal does not bring (an admin of another release
// counting it otherwise) is asked for once, not at each reconnect that a
// renewal makes; a later change is asked for again.
func TestAnAccessARenewalDoesNotBringIsAskedForOnce(t *testing.T) {
	n := newNATSAgent(t, true)
	n.saysAccess, n.otherAccess = true, "of-another-form"
	rec := newProductRecorder(blockUntilDone)
	lines := &logLines{}
	n.start(t, rec, func(a *app) { a.l.AttachHook(lines) })
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	time.Sleep(700 * time.Millisecond)
	if n.renewed() != 1 || lines.count("not of the access") != 1 || rec.calls() != 1 {
		t.Fatalf("%d renewals, %d lines, %d calls", n.renewed(), lines.count("not of the access"), rec.calls())
	}
	n.mu.Lock()
	n.otherAccess = "of-another-form-2"
	n.mu.Unlock()
	n.nats.Shutdown()
	n.startNATS(n.port, 0)
	eventually(t, "renewed for the next one", func() bool { return n.renewed() == 2 })
}

// A renewal that fails keeps the product from nothing: it runs with the
// permissions the agent has, and the renewal is tried again.
func TestTheProductRunsWhileTheRenewalFails(t *testing.T) {
	n := newNATSAgent(t, true)
	n.saysAccess = true
	n.setPublish("api.command_server.>", ">")
	n.setRenewCode(http.StatusInternalServerError)
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, nil)
	eventually(t, "Run called", func() bool { return rec.calls() == 1 && !rec.env(0).Offline })
	if mayPublish(t, rec.env(0).Token(), "api.command_server.>") {
		t.Fatal("a renewal that failed changed the JWT")
	}
	n.setRenewCode(0)
	eventually(t, "the new permissions", func() bool { return mayPublish(t, rec.env(0).Token(), "api.command_server.>") })
	if rec.calls() != 1 || rec.endedCount() != 0 {
		t.Fatalf("%d calls, %d ended", rec.calls(), rec.endedCount())
	}
}

// An agent without a product reads no section, and still learns of its
// permissions at its start and at a reconnect.
func TestAnAgentWithoutAProductTakesItsNewPermissions(t *testing.T) {
	n := newNATSAgent(t, true)
	n.saysAccess = true
	n.setPublish("api.a.>", ">")
	n.start(t, nil, func(a *app) { a.attempts = 200 })
	inFile := func(subject string) bool {
		cfg, err := host.AgentConfigFromFile(filepath.Join(n.dir, "blackbox-agent.json"))
		return err == nil && mayPublish(t, cfg.JWT, subject)
	}
	eventually(t, "renewed at the start", func() bool { return inFile("api.a.>") })
	n.nats.Shutdown()
	n.setPublish("api.b.>", ">")
	n.startNATS(n.port, 0)
	eventually(t, "renewed at the reconnect", func() bool { return inFile("api.b.>") })
	time.Sleep(300 * time.Millisecond)
	if n.renewed() != 2 {
		t.Fatalf("%d renewals", n.renewed())
	}
}
