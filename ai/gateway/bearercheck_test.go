package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/natsapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBearerOfAnIdentityNoLongerOnRecord: the gateway's bearer check asks
// the identity store, so a token stays good only while its identity is on
// record, was issued at or after the identity's not-before, and carries an
// expiry. The administrator routes and the static grants follow it.
func TestBearerOfAnIdentityNoLongerOnRecord(t *testing.T) {
	f := newFixture(t)
	rerank := map[string]any{"model": "rerank", "query": "q", "documents": []string{"a"}}
	assert.Equal(t, http.StatusOK, f.do(t, f.user, "GET", "/v1/models", nil, true).status)
	assert.Equal(t, http.StatusOK, f.do(t, f.agent, "POST", "/v1/rerank", rerank, true).status)
	assert.Equal(t, http.StatusOK, f.do(t, f.admin, "GET", "/api/v1/gateway/grants", nil, true).status)

	// Not-before after the token's issue time: refused.
	f.ids.users[f.user.key].TokensValidAfter = time.Now().Add(time.Minute).Unix()
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.user, "GET", "/v1/models", nil, true).status)

	// An administrator's revoked token reaches no administrator route.
	f.ids.users[f.admin.key].TokensValidAfter = time.Now().Add(time.Minute).Unix()
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.admin, "GET", "/api/v1/gateway/grants", nil, true).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.admin, "PUT", "/api/v1/gateway/grants/UNKNOWNIDENTITY",
		GrantInput{Aliases: []string{"*"}}, true).status)
	stored, err := f.gw.storedGrants()
	require.NoError(t, err)
	for _, g := range stored {
		assert.NotEqual(t, "UNKNOWNIDENTITY", g.Identity, "nothing is stored")
	}

	// Deleted, with a static grant: refused.
	delete(f.ids.users, f.agent.key)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.agent, "GET", "/v1/models", nil, true).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, f.agent, "POST", "/v1/rerank", rerank, true).status)

	// A token with no expiry: refused, though its identity is on record.
	nobody := f.ids.users[f.nobody.key]
	noExp := *nobody.Claims
	noExp.Expires = 0
	tok, err := noExp.Encode(f.home.kp)
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, identity{account: f.home.id, token: tok}, "GET", "/v1/models", nil, true).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, f.nobody, "GET", "/v1/models", nil, true).status,
		"the same identity's token with an expiry passes the check; it has no grant")
}

// TestBearerCheckOverNATS: a request bridged by natsapi passes the same
// check.
func TestBearerCheckOverNATS(t *testing.T) {
	connect := testNATS(t)
	f := newFixture(t, func(o *Options) { o.Server.NATSAPI = true })
	f.gw.ServerOptions.MessengerAccountID = f.home.id
	mc, err := messenger.NewClientFromConn(connect(), "unit_testing", ServiceName)
	require.NoError(t, err)
	f.gw.MessengerClient = mc
	require.NoError(t, f.gw.StartNATSAPI())
	require.NoError(t, mc.Client.Conn.Flush())
	client := natsapi.NewClient(connect())

	call := func(id identity, method, path, body string) int {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, err := natsapi.NewRequest(context.Background(), method, ServiceName, path, rd)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+id.token)
		req.Header.Set(AccountHeader, id.account)
		resp, err := client.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusOK, call(f.admin, "GET", "/api/v1/gateway/grants", ""))
	assert.Equal(t, http.StatusOK, call(f.agent, "GET", "/api/v1/models", ""))

	f.ids.users[f.admin.key].TokensValidAfter = time.Now().Add(time.Minute).Unix()
	assert.Equal(t, http.StatusUnauthorized, call(f.admin, "GET", "/api/v1/gateway/grants", ""))
	assert.Equal(t, http.StatusUnauthorized, call(f.admin, "PUT", "/api/v1/gateway/grants/UNKNOWNIDENTITY", `{"aliases":["*"]}`))

	delete(f.ids.users, f.agent.key)
	assert.Equal(t, http.StatusUnauthorized, call(f.agent, "GET", "/api/v1/models", ""))
}
