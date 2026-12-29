package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

// An agent's report of the product section it runs:
// docs/AGENT_PAIRING_AND_SECRETS.md, "The section's generation and the
// agent's report".

// Where the section an agent runs came from: read from the admin on its
// link, or the copy the agent keeps for the time without one.
const (
	AgentReportSourceHub  = "hub"
	AgentReportSourceCopy = "copy"
)

// MaxAgentStatusBytes is the largest body of POST /api/v1/agents/me/status.
const MaxAgentStatusBytes = 32 << 10

// MaxAgentReportProductBytes is the largest product object of a report, as
// it is kept (compacted).
const MaxAgentReportProductBytes = 16 << 10

// AgentStatusReport is the body of POST /api/v1/agents/me/status.
type AgentStatusReport struct {
	// Version and Generation are the section the product runs, "" and 0 for
	// none.
	Version    string `json:"version"`
	Generation int64  `json:"generation"`
	// Source is AgentReportSourceHub or AgentReportSourceCopy.
	Source       string `json:"source"`
	AgentVersion string `json:"agent_version"`
	Transport    string `json:"transport"`
	// Product is the product's own report: one JSON object of at most
	// MaxAgentReportProductBytes, or null. The platform never reads it.
	Product json.RawMessage `json:"product"`
}

// AgentReport is an agent's last report as the admin keeps it, in memory
// alone: after a start of the admin there is none until the agent reports
// again.
type AgentReport struct {
	Version      string          `json:"version"`
	Generation   int64           `json:"generation"`
	Source       string          `json:"source"`
	AgentVersion string          `json:"agent_version"`
	Transport    string          `json:"transport"`
	Product      json.RawMessage `json:"product"`
	// ReportedAt is when the report arrived, by the admin's clock.
	ReportedAt time.Time `json:"reported_at"`
}

// agentReports are the last reports, by account and public key.
type agentReports struct {
	mu   sync.Mutex
	last map[string]map[string]AgentReport
}

func (a *agentReports) put(accountID, publicKey string, r AgentReport) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.last == nil {
		a.last = map[string]map[string]AgentReport{}
	}
	if a.last[accountID] == nil {
		a.last[accountID] = map[string]AgentReport{}
	}
	a.last[accountID][publicKey] = r
}

// get answers a copy of the agent's last report, nil when there is none.
func (a *agentReports) get(accountID, publicKey string) *AgentReport {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, ok := a.last[accountID][publicKey]
	if !ok {
		return nil
	}
	r.Product = bytes.Clone(r.Product)
	return &r
}

func (a *agentReports) drop(accountID, publicKey string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.last[accountID], publicKey)
}

func (a *agentReports) dropAccount(accountID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.last, accountID)
}

// markFirstReport stores at as the time of the agent's first report, unless
// its record has one. The record is read again under agentNames, which every
// write of an agent's record holds while the admin serves, so neither write
// undoes the other and a deleted agent is not stored again.
func (s *Store) markFirstReport(accountID, publicKey string, at time.Time) error {
	s.agentNames.Lock()
	defer s.agentNames.Unlock()
	agent, err := s.GetAgentByPublicKey(accountID, publicKey)
	if errors.Is(err, errAgentNotFound) {
		return nil
	}
	if err != nil || !agent.FirstReportAt.IsZero() {
		return err
	}
	agent.FirstReportAt = at
	return s.PutAgent(accountID, agent)
}

// PostMyStatus serves POST /api/v1/agents/me/status: the calling agent's
// report of the section it runs, kept as its last one. A report counts as
// the agent being seen, and the time of the first is stored with the agent.
// No answer and no log line holds anything of the body: the product object
// is the product's own.
func (adminServer *AdminServer) PostMyStatus(w http.ResponseWriter, r *http.Request) {
	// Read whole before it is decoded, so that a body over the limit is a
	// 413 whatever it holds, and before the caller is looked up, so that an
	// agent deleted while its body arrived leaves no report.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxAgentStatusBytes))
	c := adminServer.callerOf(r)
	if !c.onRecord() {
		writeErrorJSON(w, http.StatusUnauthorized, "the identity is not on record")
		return
	}
	if c.agent == nil {
		writeErrorJSON(w, http.StatusForbidden, "an agent is required")
		return
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErrorJSON(w, http.StatusRequestEntityTooLarge, "the request body is larger than 32 KiB")
			return
		}
		writeErrorJSON(w, http.StatusBadRequest, "the request body could not be read")
		return
	}
	var in AgentStatusReport
	if err := json.Unmarshal(body, &in); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "the request body is not the expected JSON")
		return
	}
	if in.Source != AgentReportSourceHub && in.Source != AgentReportSourceCopy {
		writeErrorJSON(w, http.StatusBadRequest, "source is hub or copy")
		return
	}
	product, err := normalizeReportProduct(in.Product)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UTC()
	adminServer.agentReports.put(c.Account, c.PublicKey, AgentReport{
		Version:      in.Version,
		Generation:   in.Generation,
		Source:       in.Source,
		AgentVersion: in.AgentVersion,
		Transport:    in.Transport,
		Product:      product,
		ReportedAt:   now,
	})
	if c.agent.FirstReportAt.IsZero() {
		// One that could not be written is written at the next report.
		if err := adminServer.st.markFirstReport(c.Account, c.PublicKey, now); err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("accountID", c.Account).Str("agent", c.Name).Msg("agent report: the time of the first one was not stored")
		}
	}
	adminServer.st.touchAgent(c.Account, c.PublicKey)
	w.WriteHeader(http.StatusNoContent)
}

// normalizeReportProduct answers the product object as it is kept: nil for
// none (absent or null), else the object compacted. raw is a value the
// decoder of the body has passed, so it is valid JSON. The error names no
// value.
func normalizeReportProduct(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	if raw[0] != '{' {
		return nil, errors.New("product is a JSON object or null")
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return nil, errors.New("product is a JSON object or null")
	}
	if b.Len() > MaxAgentReportProductBytes {
		return nil, errors.New("product is larger than 16 KiB")
	}
	return json.RawMessage(b.Bytes()), nil
}
