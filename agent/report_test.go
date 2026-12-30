package agent

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/user"
)

func lastReport(f *fakeAdmin) reportBody {
	reports, _ := f.reported()
	if len(reports) == 0 {
		return nil
	}
	return reports[len(reports)-1]
}

func TestTheAgentReportsWhatIsApplied(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setStatusCode(http.StatusNoContent)
	first, second := map[string]any{"n": 1}, map[string]any{"n": 2}
	n.setConfig(first)
	apply := make(chan struct{})
	rec := newProductRecorder(func(ctx context.Context, env *Env, _ int) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case s := <-env.Sections():
				<-apply
				env.Applied(s.Version, s.Generation)
			}
		}
	})
	n.start(t, rec, func(a *app) {
		a.opts.Live = true
		a.opts.Version = "v1.2.3"
		a.statusEvery = time.Hour
	})

	// The section Run was called with counts as applied.
	eventually(t, "first report", func() bool { return lastReport(n.fakeAdmin) != nil })
	got := lastReport(n.fakeAdmin)
	if got.section() != versionOf(t, first)+" 1 hub" {
		t.Fatalf("first report %s", got.section())
	}
	if len(got) != 6 || string(got["agent_version"]) != `"v1.2.3"` || string(got["transport"]) != `"nats"` || string(got["product"]) != "null" {
		t.Fatalf("report %s", got)
	}
	for _, c := range n.callsTo(statusPath) {
		if c.transport != "nats" || c.method != http.MethodPost {
			t.Fatalf("reported with %s over %s", c.method, c.transport)
		}
	}

	// A change that was only delivered is not reported; applied, it is.
	n.setConfig(second)
	n.notice()
	eventually(t, "change read", func() bool { return readCopyFile(n.sectionFile()).Generation == 2 })
	time.Sleep(300 * time.Millisecond)
	if reports, _ := n.reported(); len(reports) != 1 {
		t.Fatalf("%d reports before the product applied", len(reports))
	}
	close(apply)
	eventually(t, "second report", func() bool {
		return lastReport(n.fakeAdmin).section() == versionOf(t, second)+" 2 hub"
	})

	// A call that is over says nothing any more.
	n.nats.Shutdown()
	eventually(t, "offline", func() bool { return rec.calls() == 2 })
	rec.env(0).Applied("stale", 99)
	if st := readStatusFile(t, n.dir).Section; st == nil || st.Version == "stale" {
		t.Fatalf("status %+v", st)
	}
}

// Without Live and without Applied each call of Run is reported, and a new
// generation of the same bytes without one.
func TestAProductThatSaysNothingIsReportedAsCalled(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setStatusCode(http.StatusNoContent)
	one := map[string]any{"n": 1}
	n.setConfig(one)
	rec := newProductRecorder(blockUntilDone)
	n.start(t, rec, func(a *app) { a.statusEvery = time.Hour })
	want := func(section string) {
		t.Helper()
		// A report that a renewal's reconnect cuts off is tried again after
		// its timeout.
		eventuallyWithin(t, statusTimeout+10*time.Second, "report "+section, func() bool {
			r := lastReport(n.fakeAdmin)
			return r != nil && r.section() == section
		})
	}
	want(versionOf(t, one) + " 1 hub")
	two := map[string]any{"n": 2}
	n.setConfig(two)
	n.notice()
	want(versionOf(t, two) + " 2 hub")
	n.setConfig(two)
	n.notice()
	want(versionOf(t, two) + " 3 hub")
	if rec.calls() != 2 {
		t.Fatalf("%d calls", rec.calls())
	}
	n.setConfig(nil)
	n.notice()
	want(" 0 hub")
}

func TestAChangedProductReportWaitsForTheGapAndTheLatestWins(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setStatusCode(http.StatusNoContent)
	n.setConfig(map[string]any{"n": 1})
	goOn := make(chan struct{})
	took := make(chan time.Duration, 1)
	rec := newProductRecorder(func(ctx context.Context, env *Env, _ int) error {
		<-goOn
		begun := time.Now()
		for i := range 20 {
			env.Report(map[string]int{"step": i})
			time.Sleep(5 * time.Millisecond)
		}
		// The same again asks for nothing.
		env.Report(map[string]int{"step": 19})
		took <- time.Since(begun)
		<-ctx.Done()
		return nil
	})
	const gap = 700 * time.Millisecond
	n.start(t, rec, func(a *app) {
		a.statusEvery = time.Hour
		a.statusGap = gap
		// One call of the product: a run from the copy first, on a machine
		// that takes long to connect, is a change of what is applied, which
		// waits for no gap.
		a.opts.RunOffline = false
	})
	eventually(t, "first report", func() bool { return lastReport(n.fakeAdmin) != nil })
	close(goOn)
	eventually(t, "product reported", func() bool { return string(lastReport(n.fakeAdmin)["product"]) == `{"step":19}` })
	time.Sleep(gap + 300*time.Millisecond)
	reports, at := n.reported()
	// The burst takes a tenth of a second. One that a loaded machine draws
	// out past the gap may have a report more for each gap it lasted.
	burst := <-took
	if want := 2 + int(burst/gap); len(reports) < 2 || len(reports) > want {
		t.Fatalf("%d reports for a burst of %s, want %d", len(reports), burst, want)
	}
	for i := 1; i < len(at); i++ {
		if d := at[i].Sub(at[i-1]); d < gap-50*time.Millisecond {
			t.Fatalf("report %d came after %s", i+1, d)
		}
	}
}

func TestTheAgentReportsEveryBeatOverHTTPS(t *testing.T) {
	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.transports = []user.Transport{{Kind: user.TransportHTTPS, URL: f.httpsURL()}}
	f.setStatusCode(http.StatusNoContent)
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	// No product: the agent reports for itself.
	startAgent(t, func(a *app) { a.statusEvery = 150 * time.Millisecond }, "--config-dir", dir, "run")
	eventually(t, "four reports", func() bool { r, _ := f.reported(); return len(r) >= 4 })
	reports, at := f.reported()
	if reports[0].section() != " 0 hub" || string(reports[0]["transport"]) != `"https"` || string(reports[0]["agent_version"]) != `""` {
		t.Fatalf("report %s", reports[0])
	}
	for i := 1; i < 4; i++ {
		if d := at[i].Sub(at[i-1]); d < 100*time.Millisecond {
			t.Fatalf("report %d came after %s", i, d)
		}
	}
}

// startOldAdmin runs an agent at an admin without the route and returns
// once it was asked, its product running with a second section.
func startOldAdmin(t *testing.T, probe time.Duration) (*natsAgent, *logLines) {
	t.Helper()
	n := newNATSAgent(t, true)
	n.setConfig(map[string]any{"n": 1})
	rec := newProductRecorder(func(ctx context.Context, env *Env, n int) error {
		env.Report(map[string]int{"call": n})
		<-ctx.Done()
		return nil
	})
	lines := &logLines{}
	n.start(t, rec, func(a *app) {
		a.l.AttachHook(lines)
		a.statusEvery = 50 * time.Millisecond
		a.statusGap = 10 * time.Millisecond
		a.statusProbe = probe
		// Its connection is reopened by the test alone.
		a.attempts = 200
	})
	eventually(t, "asked", func() bool { return len(n.callsTo(statusPath)) == 1 })
	eventually(t, "Run called", func() bool { return rec.calls() == 1 })
	return n, lines
}

func TestAnAdminWithoutTheRouteIsAskedAgainLater(t *testing.T) {
	const probe = 700 * time.Millisecond
	n, lines := startOldAdmin(t, probe)
	// Neither the beat nor a change asks before the probe does.
	time.Sleep(probe / 2)
	if got := len(n.callsTo(statusPath)); got != 1 {
		t.Fatalf("asked %d times before the probe", got)
	}
	eventually(t, "asked again", func() bool { return len(n.callsTo(statusPath)) == 2 })
	if lines.count("status not reported") != 0 {
		t.Fatal("an older admin was logged as a failure")
	}
	// The admin is upgraded: the next probe is taken, and the beat goes on.
	n.setStatusCode(http.StatusNoContent)
	eventually(t, "reported", func() bool { return lastReport(n.fakeAdmin) != nil })
	begun := time.Now()
	eventually(t, "five more", func() bool { r, _ := n.reported(); return len(r) >= 6 })
	if d := time.Since(begun); d > 2*probe {
		t.Fatalf("five beats took %s", d)
	}
	if string(lastReport(n.fakeAdmin)["product"]) != `{"call":1}` {
		t.Fatalf("report %s", lastReport(n.fakeAdmin))
	}
}

// An admin up to v0.53.0 that serves the console answers 405 to a POST it
// has no route for.
func TestAnOldAdminWithTheConsoleIsAskedAgainLater(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setStatusCode(http.StatusMethodNotAllowed)
	lines := &logLines{}
	n.start(t, nil, func(a *app) {
		a.l.AttachHook(lines)
		a.statusEvery = 50 * time.Millisecond
		a.statusProbe = time.Hour
	})
	eventually(t, "asked", func() bool { return len(n.callsTo(statusPath)) > 0 })
	time.Sleep(400 * time.Millisecond)
	if got := len(n.callsTo(statusPath)); got != 1 || lines.count("status not reported") != 0 {
		t.Fatalf("asked %d times, %d warnings", got, lines.count("status not reported"))
	}
}

func TestAReconnectAsksAnAdminWithoutTheRouteAtOnce(t *testing.T) {
	n, lines := startOldAdmin(t, time.Hour)
	// A change makes no difference; its renewal reconnects, and asks once.
	n.setConfig(map[string]any{"n": 2})
	n.notice()
	eventually(t, "asked on the reconnect", func() bool { return len(n.callsTo(statusPath)) == 2 })
	time.Sleep(400 * time.Millisecond)
	if got := len(n.callsTo(statusPath)); got != 2 {
		t.Fatalf("asked %d times", got)
	}

	// The hub is upgraded under the agent, whose link lasts.
	n.nats.Shutdown()
	n.setStatusCode(http.StatusNoContent)
	n.startNATS(n.port, 0)
	eventually(t, "reported", func() bool { r, _ := n.reported(); return len(r) >= 3 })
	if lines.count("connection lost") != 0 {
		t.Fatal("the link was lost: this tests a reconnect")
	}
}

func TestAFailedReportIsLoggedOncePerOutage(t *testing.T) {
	n := newNATSAgent(t, true)
	n.setStatusCode(http.StatusInternalServerError)
	lines := &logLines{}
	n.start(t, nil, func(a *app) {
		a.l.AttachHook(lines)
		a.statusEvery = 50 * time.Millisecond
	})
	eventually(t, "five tries", func() bool { return len(n.callsTo(statusPath)) >= 5 })
	if got := lines.count("status not reported"); got != 1 {
		t.Fatalf("%d lines for one outage", got)
	}
	n.setStatusCode(http.StatusNoContent)
	eventually(t, "two reports", func() bool { r, _ := n.reported(); return len(r) >= 2 })
	eventually(t, "the end logged", func() bool { return lines.count("reported to the admin again") == 1 })
	if got := lines.count("status not reported"); got != 1 {
		t.Fatalf("%d lines after the outage", got)
	}
}

func TestAMemberKeepsItsOwnCopyAndReport(t *testing.T) {
	defer func(p time.Duration) { membersPoll = p }(membersPoll)
	membersPoll = 100 * time.Millisecond

	// Two admins, so that each agent has a section and reports of its own.
	own, other := newNATSAgent(t, true), newNATSAgent(t, true)
	own.setStatusCode(http.StatusNoContent)
	other.setStatusCode(http.StatusNoContent)
	own.setConfig(map[string]any{"who": "own"})
	other.setConfig(map[string]any{"who": "member"})
	member := MemberDir(own.dir, "alpha")
	if err := os.MkdirAll(member, 0o700); err != nil {
		t.Fatal(err)
	}
	other.writeConfig(filepath.Join(member, "blackbox-agent.json"))
	moved := filepath.Join(t.TempDir(), "moved.json")

	rec := newProductRecorder(func(ctx context.Context, env *Env, _ int) error {
		env.Report(map[string]bool{"member": env.Member})
		<-ctx.Done()
		return nil
	})
	own.start(t, rec, func(a *app) { a.statusGap = 50 * time.Millisecond }, "--section-file", moved)

	eventually(t, "both copies", func() bool {
		return string(readCopyFile(moved).Config) == `{"who":"own"}` &&
			string(readCopyFile(filepath.Join(member, SectionFileName)).Config) == `{"who":"member"}`
	})
	for a, want := range map[*natsAgent]string{own: "false", other: "true"} {
		eventually(t, "report of member "+want, func() bool {
			r := lastReport(a.fakeAdmin)
			return r != nil && strings.Contains(string(r["product"]), want)
		})
	}
	if lastReport(own.fakeAdmin).section() == lastReport(other.fakeAdmin).section() {
		t.Fatal("both reported one section")
	}

	// The member runs from its own copy when its hub goes.
	calls := rec.calls()
	other.nats.Shutdown()
	eventually(t, "member offline", func() bool { return rec.calls() == calls+1 })
	if env := rec.env(calls); !env.Offline || !env.Member || string(env.Config) != `{"who":"member"}` {
		t.Fatalf("offline member: %v %s", env.Offline, env.Config)
	}
	if st := readStatusFile(t, own.dir); st.Transport != user.TransportNATS || st.Section == nil || st.Section.Source != "hub" {
		t.Fatalf("the directory's own agent: %+v", st)
	}
}
