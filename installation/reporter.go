package installation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
)

const (
	statusPath = "/api/v1/services/me/status"
	// DefaultReportEvery is how often a process reports.
	DefaultReportEvery = 15 * time.Second
	// nudgeGap is the least time between two reports: nudges that come
	// together are one report, within a second.
	nudgeGap = 500 * time.Millisecond
	// maxReportAnswer bounds the answer read: the admin server's own bound
	// with its envelope.
	maxReportAnswer = 256<<10 + 1<<10
)

// ReporterOptions configure NewReporter.
type ReporterOptions struct {
	AdminURL string
	Client   *http.Client
	Token    func() (string, error)
	Account  string
	Version  string
	// Process is this process's name for the log lines alone: the admin
	// server goes by the bearer.
	Process  string
	Every    time.Duration          // DefaultReportEvery when zero
	Collect  func() json.RawMessage // the product's report
	Answered func(answer json.RawMessage, at time.Time)
	Log      *logger.Logger
}

// Reporter sends the process's report (POST /api/v1/services/me/status).
type Reporter struct {
	o     ReporterOptions
	nudge chan struct{}
	// good is the last time the admin server answered, or when Run began.
	// failing says that the reports since then had no answer. Run's alone.
	good    time.Time
	failing bool
}

// NewReporter is a Reporter that Run starts.
func NewReporter(o ReporterOptions) *Reporter {
	if o.Every <= 0 {
		o.Every = DefaultReportEvery
	}
	return &Reporter{o: o, nudge: make(chan struct{}, 1)}
}

// Nudge asks for a report within a second. It never blocks.
func (r *Reporter) Nudge() {
	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// Run reports at once, then every Every and after a nudge, until ctx ends.
// A report without an answer is not kept: the next one is collected anew.
// The log has one line when the admin server stops answering and one when it
// answers again.
func (r *Reporter) Run(ctx context.Context) {
	r.good, r.failing = time.Now(), false
	for ctx.Err() == nil {
		began := time.Now()
		err := r.report(ctx)
		if ctx.Err() != nil {
			return
		}
		r.said(err)
		timer := time.NewTimer(r.o.Every)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			continue
		case <-r.nudge:
			timer.Stop()
		}
		if left := nudgeGap - time.Since(began); left > 0 {
			gap := time.NewTimer(left)
			select {
			case <-ctx.Done():
				gap.Stop()
				return
			case <-gap.C:
			}
		}
		// What was asked for meanwhile is in the report that comes now.
		select {
		case <-r.nudge:
		default:
		}
	}
}

func (r *Reporter) report(ctx context.Context) error {
	var product json.RawMessage
	if r.o.Collect != nil {
		product = r.o.Collect()
	}
	if len(product) == 0 {
		product = json.RawMessage("null")
	}
	answer, err := Send(ctx, ClientOptions{BaseURL: r.o.AdminURL, Token: r.o.Token, Account: r.o.Account, Client: r.o.Client}, Call{
		Method: http.MethodPost, Path: statusPath, MaxAnswer: maxReportAnswer,
		Body: client.ServiceReport{Version: r.o.Version, Product: product},
	})
	if err != nil {
		return err
	}
	if answer.Status != http.StatusOK {
		return fmt.Errorf("POST %s: status %d", statusPath, answer.Status)
	}
	var out client.ServiceReportAnswer
	if err := answer.Decode(&out); err != nil {
		return err
	}
	if r.o.Answered != nil {
		r.o.Answered(out.Product, time.Now())
	}
	return nil
}

// said writes the lines of a change: the admin server that no longer answers
// (an error line when it refuses this process or its report, which is about
// this process), and the one that answers again.
func (r *Reporter) said(err error) {
	now := time.Now()
	if err == nil {
		if r.failing && r.o.Log != nil {
			r.o.Log.InfoE().Str("process", r.o.Process).Int64("for_seconds", int64(now.Sub(r.good).Seconds())).Msg("installation: the admin server answers again")
		}
		r.good, r.failing = now, false
		return
	}
	if r.failing {
		return
	}
	r.failing = true
	if r.o.Log == nil {
		return
	}
	var refused *RefusedError
	if errors.As(err, &refused) || !errors.Is(err, ErrUnavailable) {
		r.o.Log.ErrorE().Err(err).Str("process", r.o.Process).Msg("installation: the admin server does not take this process's report")
		return
	}
	r.o.Log.WarnE().Str("process", r.o.Process).Int64("since_unix", r.good.Unix()).Msg("installation: the admin server does not answer")
}
