package agent

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/bboxsys/platform/agent/secrets"
	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/fsnotify/fsnotify"
	"github.com/nats-io/nats.go"
	"github.com/spf13/cobra"
)

// renewRetry is how long a failed renewal waits before the next try.
const renewRetry = 30 * time.Second

// httpsFailures is how many polls in a row may fail over HTTPS before the
// agent looks for another transport.
const httpsFailures = 3

func (a *app) newRunCmd() *cobra.Command {
	s := &session{a: a}
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run the agent in daemon mode",
		Long: `runs the agent in daemon mode. Without --signin it reads the paired
configuration, renews its JWT before it expires and writes it back, and
starts again when the file is changed by anyone else. With --signin
kubernetes it signs in with the pod's ServiceAccount token at start and
before each expiry, and keeps the configuration in memory; while the admin
server does not answer or cannot judge the sign-in yet it tries again, and
it ends when the sign-in is refused.

It connects over the configuration's transports in order, falls back to
the next after three failed attempts, and tries the first again every five
minutes. A NATS connection is pinged every 20 s; two unanswered pings drop
it, and three failed reconnects move the agent to the next transport. The
secrets the agent is granted are written under --secrets-dir and kept
current, each as a link to a directory of one version.

With --bearer-file the current JWT is kept in that file (mode 0600,
replaced by rename) for programs beside the agent, and removed when the
agent stops. That JWT is good at every service and reads the agent's
secrets. With --bearer-file NAME=FILE, once for each service, the file holds
a token that is good at the service NAME alone, renewed every few minutes:
the program reads it at each request. An admin server that makes no tokens
for one service writes none, and the agent does not become ready. Once the
agent holds a JWT, has written the bearer files and every granted secret,
its status says ready (status --check).

Each product section it reads is kept in section.json in the
configuration directory (mode 0600; --section-file moves it,
--no-section-copy keeps none). When the section cannot be read from the
admin server for 30 s, at start or after a connection was lost, a product
that can run without it runs from that copy until it can be read, as long as
the copy is this agent's and was read less than --section-max-age ago. The
copy is removed when the admin server refuses the agent's identity. While
connected the agent reports to the admin which section the product runs.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if s.signIn != "" {
				if s.signIn != SignInKubernetes {
					return fmt.Errorf("--signin %q: only %q is known", s.signIn, SignInKubernetes)
				}
				if s.adminURL == "" {
					return errors.New("--signin needs --admin-url")
				}
				// Said at once: a sign-in that gets no answer is tried again.
				if u, err := url.Parse(s.adminURL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
					return errors.New("--admin-url is not an https URL")
				}
			}
			var err error
			if s.bearerFile, s.serviceBearers, err = parseBearerFiles(s.bearerFlags); err != nil {
				return err
			}
			if a.sectionMaxAge <= 0 {
				return errors.New("--section-max-age is a positive duration; --no-section-copy keeps no copy")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return a.runAll(ctx, s)
		},
	}
	cmd.Flags().StringVar(&s.signIn, "signin", "", "sign in instead of reading a paired configuration: kubernetes")
	cmd.Flags().StringVar(&s.adminURL, "admin-url", "", "admin server URL to sign in at (with --signin)")
	cmd.Flags().StringVar(&s.tokenFile, "token-file", DefaultTokenFile, "ServiceAccount token to sign in with (with --signin kubernetes)")
	cmd.Flags().StringArrayVar(&s.bearerFlags, "bearer-file", nil, "file to keep the agent's current JWT in, for programs beside it; NAME=FILE keeps a token that is good at the service NAME alone (repeatable)")
	cmd.Flags().StringVar(&a.sectionFileFlag, "section-file", "", "file to keep the copy of the product section in (default: "+SectionFileName+" in the configuration directory)")
	cmd.Flags().BoolVar(&a.noSectionCopy, "no-section-copy", false, "keep no copy of the product section, and remove one kept before")
	cmd.Flags().DurationVar(&a.sectionMaxAge, "section-max-age", a.opts.SectionMaxAge, "how old the copy of the product section may be for the product to run from it without the admin server")
	a.addSecretsDirFlag(cmd)
	return cmd
}

// outcome is why serve returned.
type outcome int

const (
	outcomeStop outcome = iota
	outcomeReconnect
)

// run loads the configuration and keeps the agent connected until ctx ends.
func (a *app) run(ctx context.Context, s *session) error {
	// A status left by an agent that did not stop cleanly says nothing of
	// this one, and what it left in a service's bearer file may be another
	// token than one for that service.
	a.removeStatus()
	defer a.removeStatus()
	s.removeServiceBearers()
	if a.noSectionCopy {
		a.removeCopy()
	}
	if err := a.load(ctx, s); err != nil {
		if ctx.Err() != nil && cannotTell(err) {
			// Stopped while it waited for the admin: a clean stop.
			return nil
		}
		if identityRefused(err) {
			a.refused(s, nil)
		}
		return fmt.Errorf("error loading the agent configuration: %w", err)
	}
	defer s.removeBearer()
	a.dropForeignCopy(s.publicKey())
	// off runs the product from the section's copy until it is read from
	// the hub; the product's loop stops it then, a link alone does not. It
	// starts once the agent knows who it is: the copy names its agent.
	off := a.startOffline(ctx, s)
	defer func() { off.stop() }()
	owner := s.current()
	var changed <-chan struct{}
	if s.signIn == "" {
		changed = a.watchConfig(ctx)
	}

	var next *link
	// from is the transport to try first: the one after a transport that
	// was lost, else the first.
	from := 0
	for ctx.Err() == nil {
		if next == nil {
			// serve takes a change of the file while a link is up. Without
			// one it is taken here, or the agent this was would be tried,
			// and its product run from the copy, until it connects.
			select {
			case <-changed:
				if a.reloadConfig(s) {
					a.l.Info("configuration changed")
					from = 0
				}
			default:
			}
		}
		if next == nil && s.renewDue() {
			if _, err := s.renew(ctx, nil); err != nil {
				a.l.WarnE().Str("reason", errReason(err)).Msg("renewal failed")
				if identityRefused(err) {
					a.refused(s, off)
				}
			} else {
				a.l.Info("JWT renewed")
			}
		}
		if cfg := s.current(); !sameIdentity(owner, cfg) {
			// The copy is of the section of the agent this was.
			off.stop()
			a.removeCopy()
			off, owner = a.startOffline(ctx, s), cfg
		}
		l := next
		next = nil
		if l == nil {
			var err error
			l, err = a.connectFrom(ctx, s, a.attempts, from)
			from = 0
			switch {
			case errors.Is(err, errNoTransport):
				a.l.Warn("the configuration names no transport; running without the control plane")
			case err != nil:
				if ctx.Err() != nil {
					return nil
				}
				a.l.WarnE().Str("reason", errReason(err)).Msg("no transport connected; trying again")
				a.dropEndedBearers(s)
				if !sleep(ctx, a.attemptWait) {
					return nil
				}
				continue
			}
		}
		var out outcome
		out, next, from = a.serve(ctx, s, l, off, changed)
		if out == outcomeStop {
			break
		}
		if off.stopped {
			// The section was read on that link, and its product has ended
			// with it: the wait begins again. One that was not goes on.
			off = a.startOffline(ctx, s)
		} else if a.productRuns() {
			a.writeStatus(s, nil)
		}
	}
	if next != nil {
		next.close()
	}
	return nil
}

// load loads the configuration. A sign-in that says nothing of the agent
// (cannotTell) is tried again, each wait twice the one before up to
// renewRetry; a refused one, and a file that cannot be read, is its error.
func (a *app) load(ctx context.Context, s *session) error {
	wait := a.attemptWait
	for logged := false; ; logged = true {
		err := s.load(ctx)
		if err == nil || !cannotTell(err) || ctx.Err() != nil {
			return err
		}
		if !logged {
			a.l.WarnE().Str("reason", errReason(err)).Msg("cannot sign in yet; trying again")
		}
		if !sleep(ctx, wait) {
			return err
		}
		wait = min(2*wait, max(a.renewRetry, a.attemptWait))
	}
}

// reloadConfig reads the configuration file after a change of it and
// reports whether it holds another configuration.
func (a *app) reloadConfig(s *session) bool {
	ok, err := s.reloadIfChanged()
	if err != nil {
		a.l.WarnE().Err(err).Msg("configuration file changed but cannot be read; keeping the running one")
	}
	return ok
}

// serve runs the host agent and the secrets over l (nil: no control
// plane) until the link is lost, the JWT changes identity, the
// configuration file changes, the first transport is back, or ctx ends.
// It answers the link to use next when it found one, else the index of
// the transport to try first. off goes on until the product section is read
// over l.
func (a *app) serve(ctx context.Context, s *session, l *link, off *offline, changed <-chan struct{}) (outcome, *link, int) {
	cfg := s.current()
	agent, err := host.NewAgent(cfg)
	if err != nil {
		a.l.ErrorE().Err(err).Msg("error creating the agent")
		return outcomeStop, nil, 0
	}
	agent.SetConfigLocation(a.configFile)
	onNATS := l != nil && l.mc != nil
	var mc *messenger.Client
	if onNATS {
		mc = l.mc
		a.l.AttachPublisher(l.mc, host.LogService, host.LogPublishMaxPerSec)
	}
	if a.member != "" {
		// A member leaves the host's duties (the PF plan, the
		// process-wide loggers) to the directory's own agent.
		agent.StartMember(mc)
	} else {
		agent.ApplyPfConfigs()
		agent.StartWith(mc)
	}

	sctx, cancel := context.WithCancel(ctx)
	// background runs f on a goroutine teardown waits for. Once teardown
	// has begun it starts nothing: a NATS callback (a reconnect) can still
	// come while teardown waits.
	var (
		wg      sync.WaitGroup
		bgMu    sync.Mutex
		stopped bool
	)
	background := func(f func()) {
		bgMu.Lock()
		defer bgMu.Unlock()
		if stopped {
			return
		}
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	// prod runs Options.Run on the link; it is stopped, and Run waited
	// for, before anything else is torn down.
	var prod *product
	teardown := func() {
		cancel()
		bgMu.Lock()
		stopped = true
		bgMu.Unlock()
		if prod != nil {
			prod.wait()
		}
		a.setReporter(nil)
		agent.SignalAndWaitAllClosed()
		if l != nil {
			l.close()
		}
		wg.Wait()
	}

	// asks are the renewals a read of the section asks for (takeAccess).
	asks := make(chan accessAsk)
	accessAgain := make(chan struct{}, 1)
	var rep *reporter
	if l != nil {
		rep = newReporter(a, l)
		a.setReporter(rep)
		background(func() { rep.loop(sctx) })
		if a.opts.Run != nil {
			prod = a.startProduct(sctx, s, l, off, asks)
		} else {
			rep.pokeApplied()
			background(func() { a.followAccess(sctx, s, l, asks, accessAgain) })
		}
	}

	lost := make(chan struct{})
	var lostOnce sync.Once
	markLost := func() { lostOnce.Do(func() { close(lost) }) }

	if l != nil {
		sc := &secrets.Client{API: l, Dir: a.secretsDir, Logger: a.l}
		synced := func() { a.secretsSynced(s, l) }
		syncNow := func() {
			if err := sc.Sync(sctx); err != nil {
				if sctx.Err() == nil {
					a.l.WarnE().Str("reason", errReason(err)).Msg("secrets sync failed")
				}
				return
			}
			synced()
		}
		if onNATS {
			nc := l.mc.Client.Conn
			nc.SetClosedHandler(func(*nats.Conn) { markLost() })
			// Notices sent while the connection was down are lost: read
			// the list again on every reconnect.
			nc.SetReconnectHandler(func(*nats.Conn) {
				if prod != nil {
					prod.notify()
				}
				select {
				case accessAgain <- struct{}{}:
				default:
				}
				rep.pokeReconnected()
				background(syncNow)
			})
			if _, err := sc.Follow(sctx, nc); err != nil {
				a.l.WarnE().Err(err).Msg("cannot follow secret rotations")
			}
			background(syncNow)
		} else {
			background(func() { a.pollSecrets(sctx, sc, markLost, synced) })
		}
	}
	a.writeStatus(s, l)
	if l != nil && len(s.serviceBearers) > 0 {
		background(func() { a.keepServiceBearers(sctx, s, l) })
	}

	renewTimer := time.NewTimer(time.Hour)
	renewTimer.Stop()
	resetRenew := func(d time.Duration) {
		renewTimer.Stop()
		if d < 0 {
			d = 0
		}
		renewTimer.Reset(d)
	}
	if _, at := s.expiry(); !at.IsZero() {
		resetRenew(time.Until(at))
	}
	defer renewTimer.Stop()

	// A config notice also means the admin may issue a different JWT now
	// (its permissions or roles changed): renew at once, so a tightened
	// permission reaches a paired agent in seconds and not at its next
	// renewal, up to hours away.
	var renewNow chan struct{}
	if onNATS {
		renewNow = make(chan struct{}, 1)
		sub, err := l.mc.Client.Conn.Subscribe(user.AgentConfigSubject(s.publicKey()), func(*nats.Msg) {
			select {
			case renewNow <- struct{}{}:
			default:
			}
		})
		if err != nil {
			a.l.WarnE().Err(err).Msg("cannot follow configuration notices")
		} else {
			defer sub.Unsubscribe()
		}
	}

	var retryFirst <-chan time.Time
	if l != nil && l.index > 0 {
		t := time.NewTicker(a.retryFirst)
		defer t.Stop()
		retryFirst = t.C
	}

	// asked are the asks the next renewal answers. One whose JWT is there
	// already, renewed on the notice of the same change, needs none.
	var asked []accessAsk
	for {
		select {
		case <-ctx.Done():
			teardown()
			return outcomeStop, nil, 0
		case ask := <-asks:
			if !s.accessDue(ask.want) {
				close(ask.done)
				continue
			}
			a.l.Info("this agent's access changed; renewing its JWT")
			asked = append(asked, ask)
			resetRenew(0)
		case <-lost:
			// nats.go closes the connection after its reconnects failed;
			// HTTPS after failed polls. Either way the next transport is
			// tried first, as at start.
			from := l.index + 1
			if from >= len(transportsOf(s.current())) {
				from = 0
			}
			a.l.WarnE().Str("transport", l.kind).Msg("connection lost; trying the next transport")
			teardown()
			return outcomeReconnect, nil, from
		case <-changed:
			if a.reloadConfig(s) {
				a.l.Info("configuration changed, restarting agent")
				teardown()
				return outcomeReconnect, nil, 0
			}
		case <-renewNow:
			resetRenew(0)
		case <-renewTimer.C:
			r, err := s.renew(sctx, l)
			if err != nil {
				a.l.WarnE().Str("reason", errReason(err)).Msg("renewal failed; trying again")
				if identityRefused(err) {
					a.refused(s, off)
				}
				resetRenew(a.renewRetry)
				asked = answerAsks(asked)
				continue
			}
			a.l.Info("JWT renewed")
			for _, ask := range asked {
				if s.accessTried(ask.want) {
					a.l.Warn("the renewed JWT is not of the access the admin named; not renewing for it again")
				}
			}
			if r.identity {
				teardown()
				return outcomeReconnect, nil, 0
			}
			if onNATS {
				// The server ends a connection when the JWT it was opened
				// with expires; open it again with the new one now.
				l.mc.SetJWT(s.token())
				if err := l.mc.Reconnect(); err != nil {
					a.l.WarnE().Err(err).Msg("reconnect with the renewed JWT failed")
				}
			} else if prod != nil {
				// A reconnect reads the section again. Over HTTPS there is
				// none, and a read refused with the JWT before would wait
				// for its retry.
				prod.notify()
			}
			asked = answerAsks(asked)
			a.writeStatus(s, l)
			if _, at := s.expiry(); !at.IsZero() {
				resetRenew(time.Until(at))
			}
		case <-retryFirst:
			first := transportsOf(s.current())[0]
			nl, err := a.dial(ctx, s, first, 0)
			if err != nil {
				a.l.DebugE().Str("transport", first.Kind).Str("reason", errReason(err)).Msg("first transport still down")
				continue
			}
			a.l.InfoE().Str("transport", first.Kind).Str("url", first.URL).Msg("first transport is back; moving to it")
			teardown()
			return outcomeReconnect, nl, 0
		}
	}
}

// pollSecrets syncs at once and then every poll interval, calling synced
// after each sync that wrote every granted secret; after httpsFailures
// failed calls in a row it reports the link lost.
func (a *app) pollSecrets(ctx context.Context, sc *secrets.Client, lost, synced func()) {
	failures := 0
	for {
		if err := sc.Sync(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			a.l.WarnE().Str("reason", errReason(err)).Int("failures", failures).Msg("secrets sync failed")
			if failures >= httpsFailures {
				lost()
				return
			}
		} else {
			failures = 0
			synced()
		}
		if !sleep(ctx, a.pollEvery) {
			return
		}
	}
}

// watchConfig returns a channel that receives a value whenever the
// configuration file is written, by anyone: the receiver tells its own
// writes apart.
func (a *app) watchConfig(ctx context.Context) <-chan struct{} {
	changed := make(chan struct{}, 1)
	w, err := fsnotify.NewWatcher()
	if err != nil {
		a.l.WarnE().Err(err).Msg("cannot watch the configuration file")
		return changed
	}
	// The directory, so a file replaced by rename is still seen.
	dir := dirOf(a.configFile)
	if err := w.Add(dir); err != nil {
		a.l.WarnE().Err(err).Msg("cannot watch the configuration directory")
		w.Close()
		return changed
	}
	a.l.InfoE().Str("configFile", a.configFile).Msg("watching configuration file for changes")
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
				if cleanPath(e.Name) != cleanPath(a.configFile) || e.Op&(fsnotify.Write|fsnotify.Create) == 0 {
					continue
				}
				select {
				case changed <- struct{}{}:
				default:
				}
			case _, ok := <-w.Errors:
				if !ok {
					return
				}
			}
		}
	}()
	return changed
}
