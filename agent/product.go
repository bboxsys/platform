package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
)

// Products on the agent (docs/AGENT_PAIRING_AND_SECRETS.md).
const (
	// DefaultRunRetry is how long after Options.Run returned an error it
	// is called again.
	DefaultRunRetry = 30 * time.Second
	// DefaultConfigPoll is how often the product section is read over
	// HTTPS, where its notice cannot arrive.
	DefaultConfigPoll = 5 * time.Minute
	// configPath is the agent's product section on the admin API.
	configPath = "/api/v1/agents/me/config"
	// configReadTimeout bounds one read of the section, so that an answer
	// lost on the way delays a change by this much at most.
	configReadTimeout = 5 * time.Second
)

// product runs Options.Run on one link: it reads the section, calls Run
// with it, and calls it again when the section's version changes (with
// Options.Live it hands the running call the new section instead) or after
// an error.
type product struct {
	a *app
	s *session
	l *link
	// off is the offline run, or the wait for one, that the first good read
	// ends.
	off *offline
	// asks has the JWT renewed for a changed access (takeAccess).
	asks chan<- accessAsk
	// poke asks for the section to be read again.
	poke chan struct{}
	done chan struct{}
}

// startProduct starts the product's loop on l; ctx ends it. off goes on
// until the loop has read the section.
func (a *app) startProduct(ctx context.Context, s *session, l *link, off *offline, asks chan<- accessAsk) *product {
	p := &product{a: a, s: s, l: l, off: off, asks: asks, poke: make(chan struct{}, 1), done: make(chan struct{})}
	go p.loop(ctx)
	return p
}

// notify asks for the section to be read again.
func (p *product) notify() {
	select {
	case p.poke <- struct{}{}:
	default:
	}
}

// wait returns once the loop and the Run it called have returned.
func (p *product) wait() { <-p.done }

// runCall is one call of Run.
type runCall struct {
	cancel context.CancelFunc
	exited chan error
}

// callProduct calls Run with env in its own goroutine.
func (a *app) callProduct(ctx context.Context, env *Env) *runCall {
	rctx, cancel := context.WithCancel(ctx)
	c := &runCall{cancel: cancel, exited: make(chan error, 1)}
	go func() {
		defer cancel()
		c.exited <- callRun(rctx, a.opts.Run, env)
	}()
	return c
}

// stop cancels the call and waits for Run to return; nil is none.
func (c *runCall) stop() {
	if c == nil {
		return
	}
	c.cancel()
	<-c.exited
}

func (p *product) loop(ctx context.Context) {
	defer close(p.done)
	a := p.a

	poll := a.configPoll
	if p.l.mc != nil && p.l.mc.Client != nil {
		pk := p.s.publicKey()
		sub, err := p.l.mc.Client.Conn.Subscribe(user.AgentConfigSubject(pk), func(*nats.Msg) { p.notify() })
		if err != nil {
			a.l.WarnE().Err(err).Msg("cannot follow product section changes")
		} else {
			defer sub.Unsubscribe()
		}
		// Notices say when the section changed. It is read now and then all
		// the same, so that a link lost after days leaves a copy whose age
		// counts from about then.
		poll = 0
		if a.keepsCopy() {
			poll = max(a.sectionMaxAge/copyReads, time.Minute)
		}
	}
	var tick <-chan time.Time
	if poll > 0 {
		t := time.NewTicker(poll)
		defer t.Stop()
		tick = t.C
	}

	var (
		cur    *runCall
		run    *sectionRun
		sec    Section
		readAt time.Time
		known  bool
		// live is the current call's Env.Sections, nil without
		// Options.Live. This loop alone sends on it.
		live chan Section
		// retry calls Run again after it failed; reread reads the
		// section again after a read failed.
		retry  = newRetry(a.runRetry)
		reread = newRetry(a.runRetry)
	)
	defer retry.clear()
	defer reread.clear()
	defer func() {
		if run != nil {
			a.endRun(run)
		}
	}()
	defer func() { cur.stop() }()
	start := func() {
		retry.clear()
		if a.opts.Live {
			live = make(chan Section, 1)
		}
		run = a.beginRun(p.s, p.l, sec, sourceHub, readAt)
		cur = a.callProduct(ctx, a.env(p.s, p.l, sec, run, live))
	}
	// deliver leaves sec on the channel in the place of one not read yet.
	deliver := func() {
		select {
		case <-live:
		default:
		}
		live <- sec
	}
	refresh := func() {
		// Taken before the read: a copy named by the key before a sign-in
		// answered another is not used, one named by the key after it might
		// hold the section of the agent this was.
		publicKey := p.s.publicKey()
		got, access, err := p.l.readSection(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			// A JWT past its time is refused whoever holds it: its renewal
			// says whether the agent is.
			if identityRefused(err) && !p.s.expired() {
				a.refused(p.s, p.off)
			}
			a.l.WarnE().Str("reason", errReason(err)).Msg("product section not read")
			reread.set()
			return
		}
		reread.clear()
		readAt = time.Now()
		// Before the product hears of the section: what a changed section
		// needs is in the JWT by then, and a product that is not running yet
		// has no call that the reconnect after a renewal could end.
		a.takeAccess(ctx, p.s, p.asks, access)
		if ctx.Err() != nil {
			return
		}
		if !known {
			// A wait that ends now finds this read in the copy, and is not
			// to run the product from it.
			p.off.cancel()
		}
		a.keepSection(got, publicKey, readAt)
		changed, regenerated := got.Version != sec.Version, got.Generation != sec.Generation
		wasKnown := known
		sec, known = got, true
		running := a.opts.Live && cur != nil
		switch {
		case wasKnown && !changed && regenerated && running:
			// The same bytes under a new generation: the product says when
			// it runs that one.
			deliver()
		case wasKnown && !changed:
			a.sectionSeen(p.s, p.l, sec, readAt)
		case wasKnown && running:
			a.l.InfoE().Str("version", sec.Version).Int64("generation", sec.Generation).Msg("product section changed; handing it to the running product")
			deliver()
		default:
			if !wasKnown {
				// The hand-over: the offline run has returned before the
				// product runs on this link.
				p.off.stop()
				if ctx.Err() != nil {
					return
				}
			} else {
				a.l.InfoE().Str("version", sec.Version).Msg("product section changed; running the product again")
			}
			cur.stop()
			cur = nil
			start()
		}
	}

	refresh()
	for {
		var exited <-chan error
		if cur != nil {
			exited = cur.exited
		}
		select {
		case <-ctx.Done():
			return
		case <-p.poke:
			refresh()
		case <-tick:
			refresh()
		case err := <-exited:
			cur = nil
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				a.l.WarnE().Str("reason", errReason(err)).Dur("retry", a.runRetry).Msg("product run failed; running it again later")
				retry.set()
				continue
			}
			// A section delivered as Run returned was read by nobody.
			select {
			case <-live:
				start()
			default:
			}
		case <-retry.c:
			retry.clear()
			if known && cur == nil {
				start()
			}
		case <-reread.c:
			reread.clear()
			refresh()
		}
	}
}

// retryTimer is a timer of the product's loop; c is nil while it is not
// set.
type retryTimer struct {
	after time.Duration
	t     *time.Timer
	c     <-chan time.Time
}

func newRetry(after time.Duration) *retryTimer { return &retryTimer{after: after} }

// set starts the timer again from now.
func (r *retryTimer) set() {
	r.clear()
	r.t = time.NewTimer(r.after)
	r.c = r.t.C
}

func (r *retryTimer) clear() {
	if r.t != nil {
		r.t.Stop()
	}
	r.t, r.c = nil, nil
}

// callRun calls run, turning a panic into an error so a product cannot
// take the agent down.
func callRun(ctx context.Context, run func(context.Context, *Env) error, env *Env) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("product run panicked: %v", r)
		}
	}()
	return run(ctx, env)
}

// readSection asks the admin for the product section, and for the version of
// the access it would issue now ("" from an admin that does not say). An
// admin that does not know the route (404) has no section for the agent.
func (l *link) readSection(ctx context.Context) (Section, string, error) {
	rctx, cancel := context.WithTimeout(ctx, configReadTimeout)
	defer cancel()
	resp, err := l.Do(rctx, http.MethodGet, configPath, nil)
	if err != nil {
		return Section{}, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, resp.Body)
		return Section{}, "", nil
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return Section{}, "", &callError{fmt.Errorf("%s answered %d", configPath, resp.StatusCode), resp.StatusCode}
	}
	var ans struct {
		Config  json.RawMessage `json:"config"`
		Version string          `json:"version"`
		// Generation is omitted by an admin from before v0.65.0.
		Generation int64 `json:"generation"`
		// AccessVersion is omitted by an admin that does not say.
		AccessVersion string `json:"access_version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ans); err != nil {
		return Section{}, "", fmt.Errorf("%s: %w", configPath, err)
	}
	cfg := bytes.TrimSpace(ans.Config)
	if len(cfg) == 0 || bytes.Equal(cfg, []byte("null")) {
		return Section{}, ans.AccessVersion, nil
	}
	return Section{Config: cfg, Version: ans.Version, Generation: ans.Generation}, ans.AccessVersion, nil
}

// env is the Env of one call of Run with sec: over l, or from the copy
// when l is nil.
func (a *app) env(s *session, l *link, sec Section, r *sectionRun, live chan Section) *Env {
	cfg := s.current()
	st := statusOf(cfg)
	e := &Env{
		Name:       st.Name,
		AccountID:  cfg.AccountID,
		PublicKey:  st.PublicKey,
		Config:     sec.Config,
		Version:    sec.Version,
		Generation: sec.Generation,
		Offline:    l == nil,
		SecretsDir: a.secretsDir,
		ConfigDir:  a.configDir,
		Member:     a.member != "",
		Logger:     a.l,
		token:      s.token,
		httpsClient: func() (*http.Client, error) {
			return a.httpClient(s.current().CA, "")
		},
		report:   func(data json.RawMessage) { a.reportProduct(s, l, data) },
		sections: live,
		applied:  func(version string, generation int64) { a.setApplied(s, l, r, version, generation) },
	}
	if l != nil {
		e.Transport = l.kind
		e.tokenFor = newServiceTokens(l).token
		if l.mc != nil && l.mc.Client != nil {
			e.NATS = l.mc.Client.Conn
		}
	}
	return e
}

// publicKey is the subject of the agent's JWT.
func (s *session) publicKey() string {
	if claims, err := jwt.DecodeUserClaims(s.token()); err == nil {
		return claims.Subject
	}
	return ""
}
