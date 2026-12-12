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
// with it, and calls it again when the section's version changes or after
// an error.
type product struct {
	a *app
	s *session
	l *link
	// poke asks for the section to be read again.
	poke chan struct{}
	done chan struct{}
}

// startProduct starts the product's loop on l; ctx ends it.
func (a *app) startProduct(ctx context.Context, s *session, l *link) *product {
	p := &product{a: a, s: s, l: l, poke: make(chan struct{}, 1), done: make(chan struct{})}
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

func (p *product) loop(ctx context.Context) {
	defer close(p.done)
	a := p.a

	var tick <-chan time.Time
	if p.l.mc != nil && p.l.mc.Client != nil {
		pk := p.s.publicKey()
		sub, err := p.l.mc.Client.Conn.Subscribe(user.AgentConfigSubject(pk), func(*nats.Msg) { p.notify() })
		if err != nil {
			a.l.WarnE().Err(err).Msg("cannot follow product section changes")
		} else {
			defer sub.Unsubscribe()
		}
	} else {
		t := time.NewTicker(a.configPoll)
		defer t.Stop()
		tick = t.C
	}

	var (
		cur     *runCall
		config  json.RawMessage
		version string
		known   bool
		// retry calls Run again after it failed; reread reads the
		// section again after a read failed.
		retry  = newRetry(a.runRetry)
		reread = newRetry(a.runRetry)
	)
	defer retry.clear()
	defer reread.clear()
	stop := func() {
		if cur == nil {
			return
		}
		cur.cancel()
		<-cur.exited
		cur = nil
	}
	defer stop()
	start := func() {
		retry.clear()
		rctx, cancel := context.WithCancel(ctx)
		c := &runCall{cancel: cancel, exited: make(chan error, 1)}
		env := p.env(config, version)
		go func() {
			defer cancel()
			c.exited <- callRun(rctx, a.opts.Run, env)
		}()
		cur = c
	}
	refresh := func() {
		cfg, ver, err := p.read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.l.WarnE().Str("reason", errReason(err)).Msg("product section not read")
			reread.set()
			return
		}
		reread.clear()
		if known && ver == version {
			return
		}
		if known {
			a.l.InfoE().Str("version", ver).Msg("product section changed; running the product again")
		}
		stop()
		config, version, known = cfg, ver, true
		start()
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
			if err != nil && ctx.Err() == nil {
				a.l.WarnE().Str("reason", errReason(err)).Dur("retry", a.runRetry).Msg("product run failed; running it again later")
				retry.set()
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

// read asks the admin for the product section. An admin that does not
// know the route (404) has none for the agent.
func (p *product) read(ctx context.Context) (json.RawMessage, string, error) {
	rctx, cancel := context.WithTimeout(ctx, configReadTimeout)
	defer cancel()
	resp, err := p.l.Do(rctx, http.MethodGet, configPath, nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, resp.Body)
		return nil, "", nil
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return nil, "", fmt.Errorf("%s answered %d", configPath, resp.StatusCode)
	}
	var ans struct {
		Config  json.RawMessage `json:"config"`
		Version string          `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ans); err != nil {
		return nil, "", fmt.Errorf("%s: %w", configPath, err)
	}
	cfg := bytes.TrimSpace(ans.Config)
	if len(cfg) == 0 || bytes.Equal(cfg, []byte("null")) {
		return nil, "", nil
	}
	return json.RawMessage(cfg), ans.Version, nil
}

// env is the Env of one call of Run.
func (p *product) env(config json.RawMessage, version string) *Env {
	a, s, l := p.a, p.s, p.l
	cfg := s.current()
	st := statusOf(cfg)
	e := &Env{
		Name:       st.Name,
		AccountID:  cfg.AccountID,
		PublicKey:  st.PublicKey,
		Config:     config,
		Version:    version,
		Transport:  l.kind,
		SecretsDir: a.secretsDir,
		ConfigDir:  a.configDir,
		Member:     a.member != "",
		Logger:     a.l,
		token:      s.token,
		httpsClient: func() (*http.Client, error) {
			return a.httpClient(s.current().CA, "")
		},
		report: func(data json.RawMessage) { a.reportProduct(s, l, data) },
	}
	if l.mc != nil && l.mc.Client != nil {
		e.NATS = l.mc.Client.Conn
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
