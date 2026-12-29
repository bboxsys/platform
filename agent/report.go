package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// The agent's report to the admin (docs/AGENT_PAIRING_AND_SECRETS.md, "The
// copy, live sections and the report, on the agent").
const (
	// DefaultStatusEvery is how often the agent reports its status while
	// nothing changes.
	DefaultStatusEvery = 60 * time.Second
	// DefaultStatusProbe is how often an admin that did not know the route
	// is asked again on the same link: it may have been upgraded.
	DefaultStatusProbe = 15 * time.Minute
	// defaultStatusGap is the least time between a report and the next one
	// that only a change of the product's status asks for.
	defaultStatusGap = 10 * time.Second
	// statusPath is where the agent reports on the admin API.
	statusPath = "/api/v1/agents/me/status"
	// statusTimeout bounds one report.
	statusTimeout = 10 * time.Second
)

// statusReport is the body of a report.
type statusReport struct {
	// Version and Generation are the section the product runs, "" and 0
	// for none.
	Version      string `json:"version"`
	Generation   int64  `json:"generation"`
	Source       string `json:"source"`
	AgentVersion string `json:"agent_version"`
	Transport    string `json:"transport"`
	// Product is the last object given to Env.Report, null for none.
	Product json.RawMessage `json:"product"`
}

func (r *statusReport) sameSection(o *statusReport) bool {
	return r.Version == o.Version && r.Generation == o.Generation && r.Source == o.Source
}

// reporter sends the agent's reports over one link.
type reporter struct {
	a *app
	l *link
	// applied and product ask for a report: what is applied may have
	// changed, the product's own status may have. reconnected says that the
	// link's connection was opened again, maybe to another admin.
	applied     chan struct{}
	product     chan struct{}
	reconnected chan struct{}
}

func newReporter(a *app, l *link) *reporter {
	return &reporter{a: a, l: l, applied: make(chan struct{}, 1), product: make(chan struct{}, 1), reconnected: make(chan struct{}, 1)}
}

// The pokes never block; a nil reporter (no link) sends
// nothing.
func (r *reporter) pokeApplied() {
	if r != nil {
		signalOn(r.applied)
	}
}

func (r *reporter) pokeProduct() {
	if r != nil {
		signalOn(r.product)
	}
}

func (r *reporter) pokeReconnected() {
	if r != nil {
		signalOn(r.reconnected)
	}
}

func signalOn(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// setReporter makes r the one a change is told to; nil for none. A product
// that runs from the copy already is its first report.
func (a *app) setReporter(r *reporter) {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	a.reporter = r
	if a.applied != nil {
		r.pokeApplied()
	}
}

// loop reports until ctx ends: at once when what is applied changed, a gap
// after the last report when the product's status changed, and every
// statusEvery. Once the admin answered that it does not know the route,
// only a reconnect and every statusProbe ask again, until it answers
// anything else.
func (r *reporter) loop(ctx context.Context) {
	a := r.a
	beat := time.NewTimer(a.statusEvery)
	defer beat.Stop()
	var (
		sent    *statusReport // the last one that arrived
		last    time.Time     // the last try
		due     = newRetry(0)
		unknown bool // the admin does not know the route
	)
	defer due.clear()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.applied:
			if unknown || (sent != nil && sent.sameSection(r.report())) {
				continue
			}
		case <-r.reconnected:
			// A report that was lost with the connection is sent again.
			if !unknown && sent != nil && sent.sameSection(r.report()) {
				continue
			}
		case <-r.product:
			if !unknown && due.c == nil {
				due.after = max(a.statusGap-time.Since(last), 0)
				due.set()
			}
			continue
		case <-due.c:
			due.clear()
			if unknown {
				continue
			}
			if sent != nil && bytes.Equal(sent.Product, r.report().Product) {
				continue
			}
		case <-beat.C:
		}
		rep := r.report()
		status, err := r.send(ctx, rep)
		if ctx.Err() != nil {
			return
		}
		// 405 is an admin up to v0.53.0 that serves the console: a POST to
		// no route of its own reached the console's handler.
		if err == nil && (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) {
			if !unknown {
				a.l.Debug("the admin takes no agent status; asking again later")
			}
			unknown = true
			a.endOutage()
			beat.Reset(a.statusProbe)
			continue
		}
		unknown = false
		if err == nil && status/100 != 2 {
			err = fmt.Errorf("%s answered %d", statusPath, status)
		}
		a.reportOutcome(err)
		if err == nil {
			sent = rep
		}
		last = time.Now()
		beat.Reset(a.statusEvery)
	}
}

// report is what the agent would report now.
func (r *reporter) report() *statusReport {
	a := r.a
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	rep := &statusReport{Source: sourceHub, AgentVersion: a.opts.Version, Transport: r.l.kind, Product: a.product}
	if a.applied != nil {
		rep.Version, rep.Generation, rep.Source = a.applied.version, a.applied.generation, a.applied.source
	}
	return rep
}

// send posts one report and answers the status.
func (r *reporter) send(ctx context.Context, rep *statusReport) (int, error) {
	body, err := json.Marshal(rep)
	if err != nil {
		return 0, err
	}
	sctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	resp, err := r.l.Do(sctx, http.MethodPost, statusPath, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}

// endOutage forgets an outage without a word: an admin that does not know
// the route answers.
func (a *app) endOutage() {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	a.reportDown = false
}

// reportOutcome logs the first failure of an outage and its end, across
// links.
func (a *app) reportOutcome(err error) {
	a.statusMu.Lock()
	was := a.reportDown
	a.reportDown = err != nil
	a.statusMu.Unlock()
	switch {
	case err != nil && !was:
		a.l.WarnE().Str("reason", errReason(err)).Msg("status not reported to the admin; trying again")
	case err == nil && was:
		a.l.Info("status reported to the admin again")
	}
}
