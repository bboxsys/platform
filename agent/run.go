package agent

import (
	"context"
	"errors"
	"fmt"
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
before each expiry, and keeps the configuration in memory.

It connects over the configuration's transports in order, falls back to
the next after three failed attempts, and tries the first again every five
minutes. A NATS connection is pinged every 20 s; two unanswered pings drop
it, and three failed reconnects move the agent to the next transport. The
secrets the agent is granted are written under --secrets-dir and kept
current, each as a link to a directory of one version.

With --bearer-file the current JWT is kept in that file (mode 0600,
replaced by rename) for programs beside the agent, and removed when the
agent stops. Once the agent holds a JWT, has written the bearer file and
every granted secret, its status says ready (status --check).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if s.signIn != "" {
				if s.signIn != SignInKubernetes {
					return fmt.Errorf("--signin %q: only %q is known", s.signIn, SignInKubernetes)
				}
				if s.adminURL == "" {
					return errors.New("--signin needs --admin-url")
				}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return a.runAll(ctx, s)
		},
	}
	cmd.Flags().StringVar(&s.signIn, "signin", "", "sign in instead of reading a paired configuration: kubernetes")
	cmd.Flags().StringVar(&s.adminURL, "admin-url", "", "admin server URL to sign in at (with --signin)")
	cmd.Flags().StringVar(&s.tokenFile, "token-file", DefaultTokenFile, "ServiceAccount token to sign in with (with --signin kubernetes)")
	cmd.Flags().StringVar(&s.bearerFile, "bearer-file", "", "file to keep the agent's current JWT in, for programs beside it")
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
	// this one.
	a.removeStatus()
	if err := s.load(ctx); err != nil {
		return fmt.Errorf("error loading the agent configuration: %w", err)
	}
	defer s.removeBearer()
	var changed <-chan struct{}
	if s.signIn == "" {
		changed = a.watchConfig(ctx)
	}
	defer a.removeStatus()

	var next *link
	// from is the transport to try first: the one after a transport that
	// was lost, else the first.
	from := 0
	for ctx.Err() == nil {
		if next == nil && s.renewDue() {
			if _, err := s.renew(ctx, nil); err != nil {
				a.l.WarnE().Str("reason", errReason(err)).Msg("renewal failed")
			} else {
				a.l.Info("JWT renewed")
			}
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
				if !sleep(ctx, a.attemptWait) {
					return nil
				}
				continue
			}
		}
		var out outcome
		out, next, from = a.serve(ctx, s, l, changed)
		if out == outcomeStop {
			break
		}
	}
	if next != nil {
		next.close()
	}
	return nil
}

// serve runs the host agent and the secrets over l (nil: no control
// plane) until the link is lost, the JWT changes identity, the
// configuration file changes, the first transport is back, or ctx ends.
// It answers the link to use next when it found one, else the index of
// the transport to try first.
func (a *app) serve(ctx context.Context, s *session, l *link, changed <-chan struct{}) (outcome, *link, int) {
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
		agent.SignalAndWaitAllClosed()
		if l != nil {
			l.close()
		}
		wg.Wait()
	}

	if l != nil && a.opts.Run != nil {
		prod = a.startProduct(sctx, s, l)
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

	for {
		select {
		case <-ctx.Done():
			teardown()
			return outcomeStop, nil, 0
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
			ok, err := s.reloadIfChanged()
			if err != nil {
				a.l.WarnE().Err(err).Msg("configuration file changed but cannot be read; keeping the running one")
				continue
			}
			if ok {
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
				resetRenew(a.renewRetry)
				continue
			}
			a.l.Info("JWT renewed")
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
			}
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
