package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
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

// agentReports are the last reports, by account and public key.
type agentReports struct {
	mu       sync.Mutex
	arrivals uint64
	last     map[string]map[string]keptReport
}

// keptReport is a report with its place among those that arrived.
type keptReport struct {
	AgentReport
	arrival uint64
}

// arrive answers the place of a report that arrives now, for put. The clock
// is not asked: it can be set back.
func (a *agentReports) arrive() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.arrivals++
	return a.arrivals
}

// put keeps the agent's report as its last one, unless one that arrived after
// it is kept already.
func (a *agentReports) put(accountID, publicKey string, r AgentReport, arrival uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.last[accountID][publicKey].arrival > arrival {
		return
	}
	if a.last == nil {
		a.last = map[string]map[string]keptReport{}
	}
	if a.last[accountID] == nil {
		a.last[accountID] = map[string]keptReport{}
	}
	a.last[accountID][publicKey] = keptReport{r, arrival}
}

// get answers a copy of the agent's last report, nil when there is none.
func (a *agentReports) get(accountID, publicKey string) *AgentReport {
	a.mu.Lock()
	defer a.mu.Unlock()
	return reportOf(a.last[accountID], publicKey)
}

// ofAccount answers the last reports of the account's agents, by public key.
// reportOf copies one for a caller.
func (a *agentReports) ofAccount(accountID string) map[string]keptReport {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.last[accountID])
}

// all is ofAccount for every account, by account.
func (a *agentReports) all() map[string]map[string]keptReport {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]map[string]keptReport, len(a.last))
	for accountID, reports := range a.last {
		out[accountID] = maps.Clone(reports)
	}
	return out
}

// reportOf answers a copy of the agent's report, nil when there is none.
func reportOf(reports map[string]keptReport, publicKey string) *AgentReport {
	kept, ok := reports[publicKey]
	if !ok {
		return nil
	}
	r := kept.AgentReport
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
// The report is kept last, so that a state with a report has the time of the
// first, unless that could not be stored; and the agent is noted as seen
// before the time is stored, so that one with the time and no report yet does
// not look silent. One that arrived later may be kept meanwhile, and stays.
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
	now, arrival := time.Now().UTC(), adminServer.agentReports.arrive()
	adminServer.st.touchAgent(c.Account, c.PublicKey)
	if c.agent.FirstReportAt.IsZero() {
		// One that could not be written is written at the next report.
		if err := adminServer.st.markFirstReport(c.Account, c.PublicKey, now); err != nil {
			adminServer.Logger.ErrorE().Err(err).Str("accountID", c.Account).Str("agent", c.Name).Msg("agent report: the time of the first one was not stored")
		}
	}
	adminServer.agentReports.put(c.Account, c.PublicKey, AgentReport{
		Version:      in.Version,
		Generation:   in.Generation,
		Source:       in.Source,
		AgentVersion: in.AgentVersion,
		Transport:    in.Transport,
		Product:      product,
		ReportedAt:   now,
	}, arrival)
	// A deletion drops the report after the record. One that came between the
	// look for the caller and here had nothing to drop yet.
	// An agent made since may have its host id, under another key.
	if agent, err := adminServer.st.GetAgentByHostID(c.Account, c.agent.HostID); notOnRecord(err) || err == nil && agent.PublicKey != c.PublicKey {
		adminServer.agentReports.drop(c.Account, c.PublicKey)
	}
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
