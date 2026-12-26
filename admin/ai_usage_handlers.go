package admin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/server"
)

const aiUsageNotInitialized = `{"error":"ai usage store not initialized"}`

// aiUsageRunsResponse is the body of GET /api/v1/ai/usage/runs: one page,
// whether another match follows it, and how many match in all.
type aiUsageRunsResponse struct {
	Records []usage.Record `json:"records"`
	More    bool           `json:"more"`
	Total   int            `json:"total"`
}

func writeAIUsageJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// GetAIUsageInstances lists every AI instance that has reported usage.
// GET /api/v1/ai/usage/instances
func (adminServer *AdminServer) GetAIUsageInstances(w http.ResponseWriter, r *http.Request) {
	us := adminServer.aiUsageStore
	if us == nil {
		http.Error(w, aiUsageNotInitialized, http.StatusServiceUnavailable)
		return
	}
	instances, err := us.Instances()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("get ai usage instances: error")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	writeAIUsageJSON(w, instances)
}

// GetAIUsageRuns lists collected run records, newest first.
// GET /api/v1/ai/usage/runs
// Query params: instance, host, account_id, model, limit (default 100, max
// 500), offset
func (adminServer *AdminServer) GetAIUsageRuns(w http.ResponseWriter, r *http.Request) {
	us := adminServer.aiUsageStore
	if us == nil {
		http.Error(w, aiUsageNotInitialized, http.StatusServiceUnavailable)
		return
	}
	v := r.URL.Query()
	q := AIRunQuery{
		Instance:  v.Get("instance"),
		Host:      v.Get("host"),
		AccountID: v.Get("account_id"),
		Model:     v.Get("model"),
	}
	if n, err := strconv.Atoi(v.Get("limit")); err == nil && n > 0 {
		q.Limit = n
	}
	if n, err := strconv.Atoi(v.Get("offset")); err == nil && n >= 0 {
		q.Offset = n
	}
	records, more, err := us.RunsPage(q)
	var total int
	if err == nil {
		total, err = us.CountRuns(q)
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("get ai usage runs: error")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	writeAIUsageJSON(w, aiUsageRunsResponse{Records: records, More: more, Total: total})
}

// GetAIUsageSummary totals the records since a time by a grouping.
// GET /api/v1/ai/usage/summary
// Query params: since (RFC 3339, default 30 days ago), until (RFC 3339,
// after since; default none), group (one field or
// up to 8 comma-separated, each once, of instance, model, account, day,
// identity, alias, operation, provider, sender, on_behalf_account and
// on_behalf_user; default instance)
func (adminServer *AdminServer) GetAIUsageSummary(w http.ResponseWriter, r *http.Request) {
	us := adminServer.aiUsageStore
	if us == nil {
		http.Error(w, aiUsageNotInitialized, http.StatusServiceUnavailable)
		return
	}
	v := r.URL.Query()
	since := time.Now().Add(-30 * 24 * time.Hour)
	if s := v.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			http.Error(w, `{"error":"since must be an RFC 3339 time"}`, http.StatusBadRequest)
			return
		}
		since = t
	}
	until, ok := usageUntil(w, v, since)
	if !ok {
		return
	}
	group := v.Get("group")
	if group == "" {
		group = AIUsageGroupInstance
	}
	if _, err := ParseAIUsageGroups(group); err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}
	groups, err := us.SummaryBetween(since, until, group)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("get ai usage summary: error")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	writeAIUsageJSON(w, groups)
}

// GetAIUsageSessions totals the model gateway's calls per client session,
// newest last call first.
// GET /api/v1/ai/usage/sessions
// Query params: since (RFC 3339, default 30 days ago), until (RFC 3339,
// after since; default none), identity, limit (default and max 200)
func (adminServer *AdminServer) GetAIUsageSessions(w http.ResponseWriter, r *http.Request) {
	us := adminServer.aiUsageStore
	if us == nil {
		http.Error(w, aiUsageNotInitialized, http.StatusServiceUnavailable)
		return
	}
	v := r.URL.Query()
	q := AISessionQuery{Since: time.Now().Add(-30 * 24 * time.Hour), Identity: v.Get("identity")}
	if s := v.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			http.Error(w, `{"error":"since must be an RFC 3339 time"}`, http.StatusBadRequest)
			return
		}
		q.Since = t
	}
	var ok bool
	if q.Until, ok = usageUntil(w, v, q.Since); !ok {
		return
	}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			http.Error(w, `{"error":"limit must be a positive integer"}`, http.StatusBadRequest)
			return
		}
		q.Limit = n
	}
	sessions, err := us.Sessions(q)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("get ai usage sessions: error")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	writeAIUsageJSON(w, sessions)
}

// usageUntil reads the until parameter: an RFC 3339 time after since, or
// the zero time when it is absent. ok is false once it has answered 400.
func usageUntil(w http.ResponseWriter, v url.Values, since time.Time) (time.Time, bool) {
	s := v.Get("until")
	if s == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		http.Error(w, `{"error":"until must be an RFC 3339 time"}`, http.StatusBadRequest)
		return time.Time{}, false
	}
	if !t.After(since) {
		http.Error(w, `{"error":"until must be after since"}`, http.StatusBadRequest)
		return time.Time{}, false
	}
	return t, true
}
