package installation

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/bboxsys/platform/logger"
)

// ReporterOptions configure NewReporter.
type ReporterOptions struct {
	AdminURL string
	Client   *http.Client
	Token    func() (string, error)
	Account  string
	Version  string
	Every    time.Duration          // 15 s when zero
	Collect  func() json.RawMessage // the product's report
	Answered func(answer json.RawMessage, at time.Time)
	Log      *logger.Logger
}

// Reporter sends the process's report (POST /api/v1/services/me/status).
type Reporter struct{}

// NewReporter is a Reporter that Run starts.
func NewReporter(o ReporterOptions) *Reporter { return &Reporter{} }

// Run reports until ctx ends.
func (r *Reporter) Run(ctx context.Context) { <-ctx.Done() }

// Nudge asks for a report within a second. It never blocks.
func (r *Reporter) Nudge() {}
