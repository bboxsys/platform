package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/fsnotify/fsnotify"
	"github.com/rs/zerolog"
)

// One run serves several agents: the configuration directory's own and
// one more per folder of {config dir}/agents (docs/AGENT_PAIRING_AND_SECRETS.md,
// "Several agents in one run"). Each member is an agent of its own, with
// its own pairing, JWT, connection, secrets, status and logger, run in a
// goroutine of the same process; the host's own duties (the PF plan, the
// process-wide loggers) stay with the configuration directory's agent.

const (
	// MembersDirName is the folder of the configuration directory that
	// holds the other agents a run serves, one folder each.
	MembersDirName = "agents"
	// PairTokenFileName is a pairing token left in a member's folder
	// (mode 0600 at most) for the run to redeem; it is removed once used.
	PairTokenFileName = "pair-token"
	// PairResultFileName records the outcome of the last pairing from a
	// token file: {"outcome", "status", "at"}, never the token.
	PairResultFileName = "pair.json"
)

// membersPoll is how often the members folder is read besides its
// events; memberRestart how long a member that stopped on a panic or a
// failed load waits before it starts again.
var (
	membersPoll   = 10 * time.Second
	memberRestart = 30 * time.Second
)

var memberNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// ValidMemberName reports whether name can be a member's folder: a DNS
// label, as an agent's name is.
func ValidMemberName(name string) bool { return memberNameRE.MatchString(name) }

// MemberDir is the folder of the member name in the configuration
// directory dir.
func MemberDir(dir, name string) string { return filepath.Join(dir, MembersDirName, name) }

// PairResult is the content of a member's pair.json.
type PairResult struct {
	// Outcome is "paired", "refused" (the admin refused the token: it is
	// removed) or "failed" (the admin could not be reached: the token is
	// kept and tried again).
	Outcome string    `json:"outcome"`
	Status  int       `json:"status,omitempty"`
	At      time.Time `json:"at"`
}

// membersDir is the folder of this run's members.
func (a *app) membersDir() string { return filepath.Join(a.configDir, MembersDirName) }

// memberApp is the app of the member name: the options, tunables and
// trust of this one, with the member's folder as its configuration
// directory and a logger of its own.
func (a *app) memberApp(name string) *app {
	dir := MemberDir(a.configDir, name)
	m := &app{
		opts:          a.opts,
		c:             a.c,
		asService:     a.asService,
		configDir:     dir,
		configFile:    filepath.Join(dir, a.configFileName()),
		secretsDir:    filepath.Join(dir, "secrets"),
		caFile:        a.caFile,
		member:        name,
		sectionFile:   filepath.Join(dir, SectionFileName),
		noSectionCopy: a.noSectionCopy,
		sectionMaxAge: a.sectionMaxAge,
		attempts:      a.attempts,
		attemptWait:   a.attemptWait,
		retryFirst:    a.retryFirst,
		pollEvery:     a.pollEvery,
		renewRetry:    a.renewRetry,
		runRetry:      a.runRetry,
		configPoll:    a.configPoll,
		offlineAfter:  a.offlineAfter,
		statusEvery:   a.statusEvery,
		statusGap:     a.statusGap,
		statusProbe:   a.statusProbe,
		pingInterval:  a.pingInterval,
		reconnectWait: a.reconnectWait,
		dialNATS:      a.dialNATS,
		pairing:       a.pairing,
	}
	m.connect = m.connectNATS
	m.l = logger.NewLogger(a.opts.Name, "rootCmd")
	m.l.AttachHook(memberHook(name))
	return m
}

// memberHook names the member on every line of its logger.
type memberHook string

func (h memberHook) Run(e *zerolog.Event, _ zerolog.Level, _ string) { e.Str("agent", string(h)) }

// runAll runs the configuration directory's agent and the members of its
// folder until ctx ends; a members folder made later is found by the
// poll. A directory that is not paired runs its members alone, and one
// with neither fails as it always did.
func (a *app) runAll(ctx context.Context, s *session) error {
	if s.signIn != "" || a.member != "" {
		return a.run(ctx, s)
	}
	_, cerr := os.Stat(a.configFile)
	if _, merr := os.Stat(a.membersDir()); cerr != nil && merr != nil {
		return a.run(ctx, s)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.runMembers(ctx)
	}()
	defer wg.Wait()
	if cerr != nil {
		a.l.InfoE().Str("dir", a.membersDir()).Msg("this directory is not paired; running the agents of its members folder alone")
		<-ctx.Done()
		return nil
	}
	return a.run(ctx, s)
}

// runningMember is a member being run.
type runningMember struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// runMembers follows the members folder until ctx ends: it redeems the
// pairing tokens left there, starts each paired member, and stops a
// member whose folder or configuration is gone.
func (a *app) runMembers(ctx context.Context) {
	running := map[string]*runningMember{}
	defer func() {
		for name, m := range running {
			m.cancel()
			<-m.done
			delete(running, name)
		}
	}()
	events, watch := a.watchMembers(ctx)
	tick := time.NewTicker(membersPoll)
	defer tick.Stop()
	for {
		a.scanMembers(ctx, running)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			// A folder made since is watched from now on.
			watch()
		case <-events:
			// A burst of events (a folder made, a file written) is one scan.
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}
}

// scanMembers brings the running members in step with the folder.
func (a *app) scanMembers(ctx context.Context, running map[string]*runningMember) {
	entries, err := os.ReadDir(a.membersDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		a.l.WarnE().Str("reason", errReason(err)).Msg("members folder cannot be read; the running members are kept")
		return
	}
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !ValidMemberName(name) {
			continue
		}
		seen[name] = true
		dir := MemberDir(a.configDir, name)
		if _, err := os.Stat(filepath.Join(dir, PairTokenFileName)); err == nil {
			if m := running[name]; m != nil {
				// A new token replaces the member's identity: stop it first.
				m.cancel()
				<-m.done
				delete(running, name)
			}
			a.redeemToken(ctx, name)
		}
		if running[name] != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, a.configFileName())); err != nil {
			continue
		}
		running[name] = a.startMember(ctx, name)
	}
	for name, m := range running {
		if seen[name] {
			if _, err := os.Stat(filepath.Join(MemberDir(a.configDir, name), a.configFileName())); err == nil {
				continue
			}
		}
		a.l.InfoE().Str("agent", name).Msg("member removed; stopping it")
		m.cancel()
		<-m.done
		delete(running, name)
	}
}

// startMember runs the member name until its context ends, starting it
// again after memberRestart when it stops on its own or on a panic.
func (a *app) startMember(ctx context.Context, name string) *runningMember {
	mctx, cancel := context.WithCancel(ctx)
	m := &runningMember{cancel: cancel, done: make(chan struct{})}
	a.l.InfoE().Str("agent", name).Msg("starting member")
	go func() {
		defer close(m.done)
		for {
			ma := a.memberApp(name)
			if err := runMemberOnce(mctx, ma); err != nil {
				ma.l.WarnE().Str("reason", err.Error()).Msg("member stopped; starting it again")
			}
			if !sleep(mctx, memberRestart) {
				return
			}
		}
	}()
	return m
}

// runMemberOnce runs one member once; a panic stops this member alone.
func runMemberOnce(ctx context.Context, m *app) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return m.run(ctx, &session{a: m})
}

// redeemToken pairs the member name with the token left in its folder.
// A token the admin refused is removed; one that could not be sent stays
// for the next scan. The token is never logged.
func (a *app) redeemToken(ctx context.Context, name string) {
	m := a.memberApp(name)
	path := filepath.Join(m.configDir, PairTokenFileName)
	info, err := os.Lstat(path)
	if err != nil {
		return
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		m.l.Warn("pairing token file refused: it must be a regular file readable by its owner alone; it is removed")
		_ = os.Remove(path)
		m.writePairResult(PairResult{Outcome: "refused"})
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		m.l.WarnE().Str("reason", errReason(err)).Msg("pairing token file cannot be read")
		return
	}
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	say := func(msg string) { m.l.InfoE().Str("step", msg).Msg("pairing waits") }
	err = m.pair(pctx, io.Discard, say, strings.TrimSpace(string(data)))
	var refused *pairRefusedError
	switch {
	case err == nil:
		_ = os.Remove(path)
		m.writePairResult(PairResult{Outcome: "paired"})
	case errors.As(err, &refused):
		_ = os.Remove(path)
		m.l.WarnE().Int("status", refused.status).Msg("pairing refused; the token is removed")
		m.writePairResult(PairResult{Outcome: "refused", Status: refused.status})
	case ctx.Err() != nil:
	default:
		m.l.WarnE().Str("reason", errReason(err)).Msg("pairing failed; trying again")
		m.writePairResult(PairResult{Outcome: "failed"})
	}
}

// writePairResult records the outcome of a pairing from a token file.
func (a *app) writePairResult(r PairResult) {
	r.At = time.Now().UTC().Truncate(time.Second)
	data, _ := json.Marshal(r)
	if err := writeFileAtomic(filepath.Join(a.configDir, PairResultFileName), data); err != nil {
		a.l.DebugE().Err(err).Msg("pairing result not written")
	}
}

// watchMembers signals a change in the members folder or one of its
// folders; the poll covers what the events miss.
func (a *app) watchMembers(ctx context.Context) (<-chan struct{}, func()) {
	out := make(chan struct{}, 1)
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return out, func() {}
	}
	add := func() {
		_ = w.Add(a.membersDir())
		entries, _ := os.ReadDir(a.membersDir())
		for _, e := range entries {
			if e.IsDir() && ValidMemberName(e.Name()) {
				_ = w.Add(MemberDir(a.configDir, e.Name()))
			}
		}
	}
	add()
	go func() {
		defer w.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-w.Events:
				if !ok {
					return
				}
				if e.Op&fsnotify.Create != 0 {
					add()
				}
				select {
				case out <- struct{}{}:
				default:
				}
			case _, ok := <-w.Errors:
				if !ok {
					return
				}
			}
		}
	}()
	return out, add
}

// Members lists the member folders of the configuration directory dir,
// sorted: what a product beside the agent may show.
func Members(dir string) []string {
	entries, _ := os.ReadDir(filepath.Join(dir, MembersDirName))
	var out []string
	for _, e := range entries {
		if e.IsDir() && ValidMemberName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}
