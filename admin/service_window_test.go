package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/natsapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// asAfterAStart leaves the admin server as a start does before the host has
// named its processes: what is on record stays.
func (f *processFixture) asAfterAStart() {
	f.as.processes.mu.Lock()
	f.as.processes.known, f.as.processes.list = false, nil
	f.as.processes.mu.Unlock()
	f.as.Store().processes.Store(nil)
}

// TestBetweenAStartAndTheSetNobodyGainsOrLosesARight: until the host has
// named its processes after a start, a service it named before is told to
// ask again where its capability is asked for, and its credentials file is
// not given to its account's administrator, who would hold the capability
// from then on. Everybody else is answered as at any other time.
func TestBetweenAStartAndTheSetNobodyGainsOrLosesARight(t *testing.T) {
	f := newProcessFixture(t)
	library := f.pair(t, "library").Services[0]
	bearer := func(service string) string {
		t.Helper()
		svc, err := f.as.Store().GetServiceByID(f.adminAccount, f.adminAccount+":"+service)
		require.NoError(t, err)
		return mintBearer(t, f.as, f.adminAccount, &svc.UserBase)
	}
	gate, core := bearer("gate"), bearer("core") // named, and neither ever paired
	_, stranger := f.service(t, f.adminAccount, "stranger")
	upstream := "/api/v1/ai/upstream-keys/none"
	file := func(service string) string { return "/api/v1/services/" + f.tenant + ":" + service + "/credentials" }

	type ask struct {
		name, bearer, account, method, path string
		body                                any
		before, between                     int
	}
	_, _ = f.service(t, f.tenant, "plain")
	for _, a := range []ask{
		{"a holder that has paired", library.JWT, f.tenant, "POST", "/api/v1/identities/resolve", map[string]any{"account_id": f.tenant}, 200, 503},
		{"and in the list it reads", library.JWT, f.tenant, "GET", "/api/v1/managed-agents", nil, 200, 503},
		{"a holder that has not", gate, f.adminAccount, "GET", upstream, nil, 404, 503},
		{"a service in no process", stranger, f.adminAccount, "GET", upstream, nil, 403, 403},
		{"a service in no process, of the list", stranger, f.adminAccount, "GET", "/api/v1/managed-agents", nil, 403, 403},
		{"a super administrator", f.super.bearer, f.adminAccount, "GET", upstream, nil, 403, 403},
		{"an administrator, of the list", f.tenantAdmin.bearer, f.tenant, "GET", "/api/v1/managed-agents", nil, 200, 200},
		{"an administrator, of the file", f.tenantAdmin.bearer, f.tenant, "POST", file("library"), nil, 403, 403},
		{"an administrator, of another file", f.tenantAdmin.bearer, f.tenant, "POST", file("plain"), nil, 200, 200},
		{"a super administrator, of the file", f.super.bearer, f.adminAccount, "POST", file("library") + "?account_id=" + f.tenant, nil, 200, 200},
	} {
		require.NoError(t, f.as.SetServiceProcesses(f.set))
		got := f.send(t, a.bearer, a.account, a.method, a.path, a.body)
		assert.Equal(t, a.before, got.Code, "%s: %s", a.name, got.Body)
		f.asAfterAStart()
		got = f.send(t, a.bearer, a.account, a.method, a.path, a.body)
		assert.Equal(t, a.between, got.Code, "%s, before the set: %s", a.name, got.Body)
		if a.between == http.StatusServiceUnavailable {
			assert.Equal(t, "5", got.Header().Get("Retry-After"), a.name)
		}
		if a.between != http.StatusOK {
			assert.NotContains(t, got.Body.String(), library.Seed, a.name)
		}
	}
	held, err := f.as.Store().HasCapability(f.adminAccount, mustSubject(t, core), CapabilityGatewayRead)
	assert.ErrorIs(t, err, ErrIdentitiesUnavailable, "the host's own identity")
	assert.False(t, held)

	// A host that names an empty set has said so: nothing is waited for. The
	// file stays as it was, since a later set may name the service again.
	require.NoError(t, f.as.SetServiceProcesses(nil))
	assert.Equal(t, http.StatusForbidden, f.do(t, gate, f.adminAccount, "GET", upstream, nil).status)
	assert.Equal(t, http.StatusForbidden, f.do(t, f.tenantAdmin.bearer, f.tenant, "POST", file("library"), nil).status)
}

// send is do with the headers of the answer.
func (f *vaultFixture) send(t *testing.T, bearer, account, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("X-Blackbox-AccountID", account)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, r)
	return rr
}

func mustSubject(t *testing.T, token string) string {
	t.Helper()
	return userClaims(t, token).Subject
}

// TestAProcesssCredentialsAreAskedOverHTTPSAlone: an answer over NATS is a
// message of the account, and these answers hold seeds and keys. Nothing is
// spent by the asking.
func TestAProcesssCredentialsAreAskedOverHTTPSAlone(t *testing.T) {
	f := newProcessFixture(t)
	library, token := f.pair(t, "library").Services[0], f.mint(t, "library").Token
	require.NoError(t, f.as.StartNATSAPI(NATSAPIOptions{}))
	srv := startTestNATS(t)
	require.NoError(t, f.as.NATSAPI().Serve(f.tenant, natsConnect(t, srv)))
	overNATS := natsapi.NewClient(natsConnect(t, srv))
	for path, body := range map[string]any{
		servicePairPath:   client.ServicePairRequest{Token: token},
		serviceSignInPath: client.ServiceSignInRequest{Kind: AgentKindKubernetes, Credential: "x"},
		serviceRenewPath:  client.ServiceRenewRequest{RenewProof: proofOf(t, library.Seed), Certificate: true},
	} {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		r, err := natsapi.NewRequest(context.Background(), http.MethodPost, AdminNATSService, path, bytes.NewReader(raw))
		require.NoError(t, err)
		resp, err := overNATS.Do(r)
		require.NoError(t, err, path)
		answer, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, path)
		assert.NotContains(t, string(answer), "seed", path)
		assert.NotContains(t, string(answer), "jwt", path)
	}
	assert.Equal(t, http.StatusOK, f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: token}).status, "the token is not spent")
	assert.Equal(t, http.StatusOK, f.renew(t, library, false).status)
}

// TestTheFileOfAServiceBeingNamedWaits: the identity a set makes is on
// record before the set is there, and its file is not given out meanwhile.
func TestTheFileOfAServiceBeingNamedWaits(t *testing.T) {
	f := newProcessFixture(t)
	f.service(t, f.tenant, "newcomer")
	set := append(slices.Clone(f.set), ServiceProcess{Name: "newcomer", Kind: AgentKindHost,
		Services: []ProcessService{{AccountID: f.tenant, Service: "newcomer", Capabilities: []string{CapabilityAgentsManage}}}})
	path := "/api/v1/services/" + f.tenant + ":newcomer/credentials"
	f.as.processes.setting.Lock() // as SetServiceProcesses holds it
	answered := make(chan int, 1)
	go func() {
		answered <- f.do(t, f.tenantAdmin.bearer, f.tenant, http.MethodPost, path, nil).status
	}()
	select {
	case status := <-answered:
		t.Errorf("answered %d while the set was being named", status)
	case <-time.After(100 * time.Millisecond):
	}
	assert.Equal(t, http.StatusOK, f.do(t, f.super.bearer, f.adminAccount, http.MethodPost, path+"?account_id="+f.tenant, nil).status, "a super administrator waits for nothing")
	// What the rest of SetServiceProcesses does, under the lock it holds.
	svc, err := f.as.Store().GetServiceByID(f.tenant, f.tenant+":newcomer")
	require.NoError(t, err)
	require.NoError(t, f.as.recordNamed([]namedProcess{{name: "newcomer", kind: AgentKindHost, keys: []identityKey{{f.tenant, svc.PublicKey}}}}))
	f.as.processes.setting.Unlock()
	select {
	case status := <-answered:
		assert.Equal(t, http.StatusForbidden, status)
	case <-time.After(10 * time.Second):
		t.Fatal("not answered")
	}
	require.NoError(t, f.as.SetServiceProcesses(set))
	assert.Equal(t, http.StatusForbidden, f.do(t, f.tenantAdmin.bearer, f.tenant, http.MethodPost, path, nil).status)
}
