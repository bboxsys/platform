package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A host's tools join the admin API's in every run, built per caller.
func TestAIHostTools(t *testing.T) {
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	tenant := makeAccount(t, adminServer, "tenant")
	adminServer.AddHandlers()
	tenantAdmin := makeTokenTestUser(t, adminServer, tenant, "admin@tenant.local", []string{user.RoleAdministrator})
	gw := newStandInGateway(t, mustAccountKey(t, adminServer))

	var callers []string
	require.NoError(t, adminServer.StartAI(AIOptions{
		Dir:          t.TempDir(),
		ModelGateway: &instance.ModelGateway{URL: gw.srv.URL + "/v1", Alias: "claude-opus-5-5", HTTPClient: gw.srv.Client()},
		Tools: func(_ context.Context, c ai.Caller) ([]ai.Tool, error) {
			callers = append(callers, c.UserID)
			return []ai.Tool{ai.NewTool("brian_search_knowledge", "Search notes.", json.RawMessage(`{"type":"object"}`), true,
				func(context.Context, json.RawMessage) (ai.Result, error) { return ai.Result{Content: "none"}, nil })}, nil
		},
		Instructions: []string{"Brian's knowledge tools answer questions about notes."},
	}))
	rr := httptest.NewRecorder()
	adminServer.Srv.Handler.ServeHTTP(rr, tokenRequest(t, tenant, tenantAdmin, http.MethodGet, "/api/v1/ai/status", "", nil))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var st ai.Status
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &st))
	assert.Contains(t, st.Tools, "brian_search_knowledge")
	assert.NotEmpty(t, callers, "the tools are built for the caller")
}

func mustAccountKey(t *testing.T, s *AdminServer) string {
	t.Helper()
	k, err := s.Store().GetAccountPublicKey(s.AdminAccountID())
	require.NoError(t, err)
	return k
}
