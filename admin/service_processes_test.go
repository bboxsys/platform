package admin

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	servicePairPath   = "/api/v1/services/pair"
	serviceSignInPath = "/api/v1/services/signin"
	serviceRenewPath  = "/api/v1/services/renew"
	serviceTokensPath = "/api/v1/services/pairing-tokens"
	serviceStatusPath = "/api/v1/services/me/status"
)

// processFixture is an admin server whose host has named four processes:
// two that pair, one that signs in, and its own.
type processFixture struct {
	*vaultFixture
	set []ServiceProcess
}

func libraryPermissions() *user.NATSPermissions {
	return &user.NATSPermissions{
		PublishAllow:   []string{"_INBOX.>", "library.changed", "api.reader.GET.>"},
		SubscribeAllow: []string{"api.library.>", "$SRV.>"},
	}
}

func newProcessFixture(t *testing.T) *processFixture {
	t.Helper()
	f := &processFixture{vaultFixture: newVaultFixture(t)}
	f.set = []ServiceProcess{
		{Name: "library", Kind: AgentKindHost, Services: []ProcessService{
			{AccountID: f.tenant, Service: "library", Capabilities: []string{CapabilityIdentitiesResolve, CapabilityAgentsManage}, Permissions: libraryPermissions()},
			{AccountID: f.other, Service: "library", Permissions: &user.NATSPermissions{}},
		}},
		{Name: "gate", Kind: AgentKindHost, Services: []ProcessService{{AccountID: f.adminAccount, Service: "gate", Capabilities: []string{CapabilityGatewayKeys}}}},
		{Name: "pod", Kind: AgentKindKubernetes, Services: []ProcessService{{AccountID: f.adminAccount, Service: "podded", Capabilities: []string{CapabilityIdentitiesResolve}}}},
		{Name: "core", Services: []ProcessService{{AccountID: f.adminAccount, Service: "core", Capabilities: []string{CapabilityGatewayRead}}}},
	}
	require.NoError(t, f.as.SetServiceProcesses(f.set))
	return f
}

// mint makes a pairing token of the process as a super administrator.
func (f *processFixture) mint(t *testing.T, process string) ServicePairingToken {
	t.Helper()
	r := f.as_(f.super, f.adminAccount, "POST", serviceTokensPath, map[string]any{"process": process}, t)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var tok ServicePairingToken
	r.decode(t, &tok)
	return tok
}

func (f *processFixture) pair(t *testing.T, process string) client.ServiceConfiguration {
	t.Helper()
	r := f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: f.mint(t, process).Token, Hostname: process + ".example.com"})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var c client.ServiceConfiguration
	r.decode(t, &c)
	return c
}

// proofOf signs a renewal with the seed.
func proofOf(t *testing.T, seed string) client.RenewProof {
	t.Helper()
	return proofAt(t, seed, time.Now())
}

func proofAt(t *testing.T, seed string, when time.Time) client.RenewProof {
	t.Helper()
	kp, err := nkeys.FromSeed([]byte(seed))
	require.NoError(t, err)
	key, err := kp.PublicKey()
	require.NoError(t, err)
	at := when.UTC().Format(time.RFC3339Nano)
	sig, err := kp.Sign(client.RenewProofMessage(key, at))
	require.NoError(t, err)
	return client.RenewProof{PublicKey: key, At: at, Signature: base64.RawURLEncoding.EncodeToString(sig)}
}

func (f *processFixture) renew(t *testing.T, c client.ServiceCredentials, certificate bool) vaultReply {
	t.Helper()
	return f.do(t, "", c.AccountID, "POST", serviceRenewPath, client.ServiceRenewRequest{RenewProof: proofOf(t, c.Seed), Certificate: certificate})
}

func userClaims(t *testing.T, token string) *jwt.UserClaims {
	t.Helper()
	claims, err := jwt.DecodeUserClaims(token)
	require.NoError(t, err)
	return claims
}

// ---- The set ------------------------------------------------------------------

func TestASetWithAProblemChangesNothing(t *testing.T) {
	f := newProcessFixture(t)
	sys, err := f.as.GetSysAccountID()
	require.NoError(t, err)
	before := f.as.ServiceProcessStates()
	one := func(s ProcessService) []ServiceProcess {
		if s.AccountID == "" {
			s.AccountID = f.tenant
		}
		if s.Service == "" {
			s.Service = "newcomer"
		}
		return []ServiceProcess{{Name: "broken", Kind: AgentKindHost, Services: []ProcessService{s}}}
	}
	for name, set := range map[string][]ServiceProcess{
		"no name":            {{Kind: AgentKindHost, Services: f.set[0].Services}},
		"no DNS label":       {{Name: "Broken_One", Kind: AgentKindHost, Services: f.set[0].Services}},
		"a name twice":       {f.set[0], {Name: "library", Kind: AgentKindHost, Services: f.set[1].Services}},
		"no kind there is":   {{Name: "broken", Kind: "vm", Services: f.set[0].Services}},
		"no service":         {{Name: "broken", Kind: AgentKindHost}},
		"a service twice":    {f.set[0], {Name: "broken", Kind: AgentKindHost, Services: f.set[0].Services[:1]}},
		"no such account":    one(ProcessService{AccountID: "ANOBODY"}),
		"the system account": one(ProcessService{AccountID: sys}),
		"no service name":    one(ProcessService{Service: "a.b"}),
		"no capability":      one(ProcessService{Capabilities: []string{"everything"}}),
		"publish all":        one(ProcessService{Permissions: &user.NATSPermissions{PublishAllow: []string{">"}}}),
		"publish any first":  one(ProcessService{Permissions: &user.NATSPermissions{PublishAllow: []string{"*.library.>"}}}),
		"subscribe all":      one(ProcessService{Permissions: &user.NATSPermissions{PublishAllow: []string{"a"}, SubscribeAllow: []string{"> group"}}}),
		"an empty subject":   one(ProcessService{Permissions: &user.NATSPermissions{PublishAllow: []string{" "}}}),
	} {
		t.Run(name, func(t *testing.T) {
			err := f.as.SetServiceProcesses(set)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "service process ")
			assert.Equal(t, before, f.as.ServiceProcessStates(), "the set before stands")
			_, err = f.as.Store().GetServiceByID(f.tenant, f.tenant+":newcomer")
			assert.Error(t, err, "nothing of a refused set is made")
		})
	}
}

func TestTheSetMakesEachIdentityOnceAndKeepsItsKey(t *testing.T) {
	f := newProcessFixture(t)
	first := f.as.ServiceProcessStates()
	require.Len(t, first, 4)
	require.NoError(t, f.as.SetServiceProcesses(f.set))
	assert.Equal(t, first, f.as.ServiceProcessStates())
	// An identity a session of the host made is the same one.
	session, err := f.as.NewServiceSessionByID(f.tenant, "library")
	require.NoError(t, err)
	defer session.Close()
	assert.Equal(t, first[0].Services[0].PublicKey, mustPublicKey(t, session.Credentials().Seed))

	// A process that is left out loses everything it could do.
	library := f.pair(t, "library")
	require.NoError(t, f.as.SetServiceProcesses(f.set[1:]))
	r := f.renew(t, library.Services[0], false)
	assert.Equal(t, http.StatusUnauthorized, r.status)
	held, err := f.as.Store().HasCapability(f.tenant, library.Services[0].PublicKey, CapabilityAgentsManage)
	require.NoError(t, err)
	assert.False(t, held)
	assert.Equal(t, http.StatusForbidden, f.do(t, library.Services[0].JWT, f.tenant, "POST", serviceStatusPath, map[string]any{}).status)
	assert.Equal(t, http.StatusNotFound, f.as_(f.super, f.adminAccount, "POST", serviceTokensPath, map[string]any{"process": "library"}, t).status)
}

// Until the host has named its processes nobody can be told that it is none
// of them: a process that asks while the host starts, or while it closes, is
// asked to come again.
func TestBeforeTheHostNamesItsProcessesNobodyIsRefused(t *testing.T) {
	f := newProcessFixture(t)
	mine, open := f.pair(t, "library").Services[0], f.mint(t, "library")
	stranger, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.tenant, Name: "stranger"})
	require.NoError(t, err)
	ask := func() []int {
		var out []int
		for _, r := range []vaultReply{
			f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: open.Token}),
			f.do(t, "", "", "POST", serviceSignInPath, client.ServiceSignInRequest{Kind: AgentKindKubernetes, Credential: "x"}),
			f.renew(t, mine, false),
			f.do(t, mine.JWT, mine.AccountID, "POST", serviceStatusPath, map[string]any{"version": "v1"}),
			f.do(t, mintBearer(t, f.as, f.tenant, &stranger.UserBase), f.tenant, "POST", serviceStatusPath, map[string]any{"version": "v1"}),
		} {
			out = append(out, r.status)
		}
		return out
	}
	// As a start of the admin server leaves it.
	f.as.processes.known, f.as.processes.list = false, nil
	f.as.Store().processes.Store(nil)
	unavailable := []int{503, 503, 503, 503, 403}
	assert.Equal(t, unavailable, ask())
	rr := httptest.NewRecorder()
	f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest("POST", servicePairPath, strings.NewReader(`{"token":"x"}`)))
	assert.Equal(t, "5", rr.Header().Get("Retry-After"))

	require.NoError(t, f.as.SetServiceProcesses(f.set))
	assert.Equal(t, []int{200, 503, 200, 200, 403}, ask(), "the token was not spent; no verifier is set yet")
	require.NoError(t, f.as.SetServiceProcesses(nil))
	assert.Equal(t, []int{401, 401, 401, 403, 403}, ask())
	f.as.processes.close()
	assert.Equal(t, unavailable, ask())
}

// ---- Pairing --------------------------------------------------------------------

func TestAPairingTokenMakesOneHostTheOneProcessItNames(t *testing.T) {
	f := newProcessFixture(t)

	// Who may mint, and for what.
	for name, u := range map[string]tokenTestUser{"an account's administrator": f.tenantAdmin, "a member": f.member} {
		for _, m := range []string{"GET", "POST"} {
			assert.Equal(t, http.StatusForbidden, f.as_(u, f.tenant, m, serviceTokensPath, map[string]any{"process": "library"}, t).status, name)
		}
		assert.Equal(t, http.StatusForbidden, f.as_(u, f.tenant, "DELETE", serviceTokensPath+"/"+randomHex(8), nil, t).status, name)
		assert.Equal(t, http.StatusForbidden, f.as_(u, f.tenant, "GET", "/api/v1/services/processes", nil, t).status, name)
	}
	for body, status := range map[string]int{
		`{"process":"nobody"}`: http.StatusNotFound,
		`{}`:                   http.StatusNotFound,
		`{"process":"pod"}`:    http.StatusConflict,
		`{"process":"core"}`:   http.StatusConflict,
		`{"process":"library","ttl_minutes":1441}`: http.StatusBadRequest,
		`{"process":"library","ttl_minutes":-1}`:   http.StatusBadRequest,
	} {
		assert.Equal(t, status, f.as_(f.super, f.adminAccount, "POST", serviceTokensPath, json.RawMessage(body), t).status, body)
	}

	tok := f.mint(t, "library")
	assert.Equal(t, "library", tok.Process)
	assert.Equal(t, f.super.user.ID, tok.CreatedBy)
	assert.WithinDuration(t, time.Now().Add(time.Hour), tok.ExpiresAt, time.Minute)
	u, process, secret, err := ParseServicePairingToken(tok.Token)
	require.NoError(t, err)
	assert.Equal(t, "https://admin.example.com", u)
	assert.Equal(t, "library", process)
	raw, err := base64.RawURLEncoding.DecodeString(secret)
	require.NoError(t, err)
	assert.Len(t, raw, 32)

	// The list has it without the token, and the store its hash alone.
	r := f.as_(f.super, f.adminAccount, "GET", serviceTokensPath, nil, t)
	var list []ServicePairingToken
	r.decode(t, &list)
	require.Len(t, list, 1)
	assert.Equal(t, tok.ID, list[0].ID)
	f.noLeak(t, []string{secret, tok.Token}, r.body)
	var stored json.RawMessage
	require.NoError(t, f.as.Store().GetScoped(f.adminAccount, servicePairingPrefix, tok.ID, &stored))
	assert.NotContains(t, string(stored), secret)
	assert.Contains(t, string(stored), pairingHash(secret))

	// The token with another process's name in it opens neither, and is not
	// spent by the try.
	refused := f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: newServicePairingToken(u, "gate", secret), Hostname: "h"})
	assert.Equal(t, http.StatusUnauthorized, refused.status)
	assert.Equal(t, errPairingTokenInvalid, errorBody(t, refused))

	r = f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: tok.Token, Hostname: "library.example.com"})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var c client.ServiceConfiguration
	r.decode(t, &c)
	assert.Equal(t, "library", c.Process)
	assert.Equal(t, "https://admin.example.com", c.AdminURL)
	assert.Equal(t, "tls://controller.example.com:4222", c.ControllerURL)
	assert.Equal(t, f.adminAccount, c.AdminAccount)
	require.Len(t, c.Services, 2, "its own identities and no other's")
	for i, s := range c.Services {
		assert.Equal(t, "library", s.Service)
		assert.Equal(t, f.set[0].Services[i].AccountID, s.AccountID)
		assert.Equal(t, s.PublicKey, mustPublicKey(t, s.Seed))
		claims, err := user.ValidateUserToken(s.JWT, s.AccountID)
		require.NoError(t, err)
		assert.Equal(t, s.PublicKey, claims.Subject)
		assert.Equal(t, s.JWTExpiresAt.Unix(), claims.Expires)
		assert.WithinDuration(t, time.Now().Add(ServiceJWTLifetime), s.JWTExpiresAt, time.Minute)
	}
	assert.Equal(t, []string{CapabilityAgentsManage, CapabilityIdentitiesResolve}, c.Services[0].Capabilities)

	// Spent, unknown, expired, malformed and deleted: one answer.
	again := f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: tok.Token, Hostname: "h"})
	assert.Equal(t, refused, again)
	expired := f.mint(t, "library")
	var rec servicePairingRecord
	require.NoError(t, f.as.Store().GetScoped(f.adminAccount, servicePairingPrefix, expired.ID, &rec))
	rec.ExpiresAt = time.Now().Add(-time.Second)
	require.NoError(t, f.as.Store().PutScoped(f.adminAccount, servicePairingPrefix, rec.ID, rec))
	deleted := f.mint(t, "library")
	r = f.as_(f.super, f.adminAccount, "DELETE", serviceTokensPath+"/"+deleted.ID, nil, t)
	assert.JSONEq(t, `{"id":"`+deleted.ID+`","deleted":true}`, string(r.body))
	r = f.as_(f.super, f.adminAccount, "DELETE", serviceTokensPath+"/"+deleted.ID, nil, t)
	assert.JSONEq(t, `{"id":"`+deleted.ID+`","deleted":false}`, string(r.body))
	for name, token := range map[string]string{
		"unknown":  newServicePairingToken(u, "library", "nope"),
		"expired":  expired.Token,
		"deleted":  deleted.Token,
		"garbage":  "garbage",
		"damaged":  ServicePairingTokenPrefix + "%%%",
		"unnamed":  newServicePairingToken(u, "", secret),
		"nobody's": newServicePairingToken(u, "nobody", "nope"),
	} {
		assert.Equal(t, refused, f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: token, Hostname: "h"}), name)
	}
	f.as_(f.super, f.adminAccount, "GET", serviceTokensPath, nil, t).decode(t, &list)
	assert.Empty(t, list, "neither an expired nor a used token is listed")

	// Pairing again hands out the same identities.
	next := f.pair(t, "library")
	for i := range next.Services {
		assert.Equal(t, c.Services[i].PublicKey, next.Services[i].PublicKey)
	}
	// A token pasted as an id is in no line.
	f.as_(f.super, f.adminAccount, "DELETE", serviceTokensPath+"/"+tok.Token, nil, t)

	leaks := []string{secret, tok.Token, expired.Token, deleted.Token, c.PrivateKey, next.PrivateKey}
	for _, s := range append(c.Services, next.Services...) {
		leaks = append(leaks, s.Seed, s.JWT)
	}
	f.noLeak(t, leaks)
	assert.Contains(t, f.logs.all(), `"hostname":"library.example.com","outcome":"paired","process":"library","services":["library","library"]`)
}

func TestTwoHostsWithOneTokenAreOneProcess(t *testing.T) {
	f := newProcessFixture(t)
	tok := f.mint(t, "gate")
	var paired atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			body, _ := json.Marshal(client.ServicePairRequest{Token: tok.Token})
			rr := httptest.NewRecorder()
			f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest("POST", servicePairPath, bytes.NewReader(body)))
			switch rr.Code {
			case http.StatusOK:
				paired.Add(1)
			case http.StatusUnauthorized:
			default:
				t.Errorf("status %d", rr.Code)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, paired.Load())
}

func TestATokenOfOneKindIsRefusedByTheRouteOfAnother(t *testing.T) {
	f := newProcessFixture(t)
	// Names that are the same everywhere, so that the kind alone is wrong.
	service := f.mint(t, "library")
	r := f.as_(f.super, f.adminAccount, "POST", "/api/v1/pairing-tokens", map[string]any{"agent": "library"}, t)
	require.Equal(t, http.StatusCreated, r.status)
	var agent PairingToken
	r.decode(t, &agent)
	_, _, agentSecret, err := ParsePairingToken(agent.Token)
	require.NoError(t, err)
	_, _, serviceSecret, err := ParseServicePairingToken(service.Token)
	require.NoError(t, err)

	asService, _ := json.Marshal(servicePairingPayload{P: "library", S: agentSecret})
	for _, token := range []string{agent.Token, ServicePairingTokenPrefix + base64.RawURLEncoding.EncodeToString(asService)} {
		assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: token}).status)
	}
	asAgent, _ := json.Marshal(pairingPayload{A: f.adminAccount, S: serviceSecret})
	for _, token := range []string{service.Token, PairingTokenPrefix + base64.RawURLEncoding.EncodeToString(asAgent)} {
		assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", "/api/v1/agents/pair", map[string]any{"token": token}).status)
	}
	// Neither was spent by it.
	assert.Equal(t, http.StatusOK, f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: service.Token}).status)
	assert.Equal(t, http.StatusOK, f.do(t, "", "", "POST", "/api/v1/agents/pair", map[string]any{"token": agent.Token}).status)
}

// ---- Sign-in --------------------------------------------------------------------

type serviceVerifierFunc func(credential string) (string, error)

func (v serviceVerifierFunc) VerifyServiceSignIn(_ context.Context, _, credential string) (string, error) {
	return v(credential)
}

func TestAServiceSignInThatCannotBeJudged(t *testing.T) {
	f := newProcessFixture(t)
	const credential = "a-credential-of-a-pod"
	signIn := func(kind string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(client.ServiceSignInRequest{Kind: kind, Credential: credential})
		rr := httptest.NewRecorder()
		f.as.Srv.Handler.ServeHTTP(rr, httptest.NewRequest("POST", serviceSignInPath, bytes.NewReader(body)))
		return rr
	}
	// The host has not said yet who judges.
	rr := signIn(AgentKindKubernetes)
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)

	for name, c := range map[string]struct {
		process string
		err     error
		status  int
	}{
		"unavailable":          {"", ErrSignInUnavailable, 503},
		"unavailable, wrapped": {"", fmt.Errorf("no judgment of %s: %w", credential, ErrSignInUnavailable), 503},
		"refused":              {"", errors.New("refused " + credential), 401},
		"no process":           {"nobody", nil, 401},
		"a process that pairs": {"library", nil, 401},
		"the host's own":       {"core", nil, 401},
		"signed in":            {"pod", nil, 200},
	} {
		f.as.SetServiceSignInVerifier(serviceVerifierFunc(func(string) (string, error) { return c.process, c.err }))
		rr := signIn(AgentKindKubernetes)
		assert.Equal(t, c.status, rr.Code, name)
		switch c.status {
		case http.StatusServiceUnavailable:
			assert.JSONEq(t, `{"error":"sign-in is not available now"}`, rr.Body.String(), name)
			assert.Equal(t, "5", rr.Header().Get("Retry-After"), name)
		case http.StatusUnauthorized:
			assert.JSONEq(t, `{"error":"sign-in refused"}`, rr.Body.String(), name)
			assert.Empty(t, rr.Header().Get("Retry-After"), name)
		default:
			var got client.ServiceConfiguration
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
			assert.Equal(t, "pod", got.Process)
			require.Len(t, got.Services, 1)
			// It renews by its key like a paired one.
			r := f.renew(t, got.Services[0], false)
			assert.Equal(t, http.StatusOK, r.status)
			f.noLeak(t, []string{got.Services[0].Seed, got.Services[0].JWT, got.PrivateKey})
		}
	}
	assert.Equal(t, http.StatusUnauthorized, signIn(AgentKindHost).Code)
	// An agent's verifier is no service's, nor the other way round.
	r := f.do(t, "", "", "POST", "/api/v1/agents/signin", map[string]string{"kind": AgentKindKubernetes, "credential": credential})
	assert.Equal(t, http.StatusUnauthorized, r.status)
	f.noLeak(t, []string{credential})
}

// ---- Renewal --------------------------------------------------------------------

// Every way to ask the renewal for somebody else, or for more: the answer is
// the identity whose key signed, with what the host names for it, or a
// refusal.
func TestARenewalNamesNoOther(t *testing.T) {
	f := newProcessFixture(t)
	library := f.pair(t, "library")
	mine, elsewhere := library.Services[0], library.Services[1]
	gate := f.pair(t, "gate").Services[0]
	sysID, err := f.as.GetSysAccountID()
	require.NoError(t, err)
	sys, err := f.as.ServiceCredentials("SYS", "collector")
	require.NoError(t, err)
	core, err := f.as.Store().GetServiceByID(f.adminAccount, f.adminAccount+":core")
	require.NoError(t, err)
	stranger, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.tenant, Name: "stranger"})
	require.NoError(t, err)
	agent, _ := f.agentToken(t, f.tenant, "worker")
	person, err := f.as.Store().GetUserByID(f.tenant, f.member.user.ID)
	require.NoError(t, err)

	type request struct {
		account, bearer, query string
		body                   map[string]any
	}
	signed := func(seed string, more map[string]any) map[string]any {
		p := proofOf(t, seed)
		body := map[string]any{"public_key": p.PublicKey, "at": p.At, "signature": p.Signature}
		for k, v := range more {
			body[k] = v
		}
		return body
	}
	send := func(q request) vaultReply {
		return f.do(t, q.bearer, q.account, "POST", serviceRenewPath+q.query, q.body)
	}

	// Whatever else a request says, it renews the identity that signed.
	for name, q := range map[string]request{
		"plain": {account: mine.AccountID, body: signed(mine.Seed, nil)},
		"fields that name another": {account: mine.AccountID, body: signed(mine.Seed, map[string]any{
			"service": "gate", "process": "gate", "account_id": f.adminAccount, "id": f.adminAccount + ":gate", "name": "core",
			"capabilities": []string{CapabilityGatewayKeys}, "roles": []string{user.RoleAdministrator},
			"permissions": map[string]any{"publish_allow": []string{">"}, "subscribe_allow": []string{">"}}, "expires": "2099-01-01T00:00:00Z",
		})},
		"another's bearer":        {account: mine.AccountID, bearer: gate.JWT, body: signed(mine.Seed, nil)},
		"a super administrator's": {account: mine.AccountID, bearer: f.super.bearer, body: signed(mine.Seed, nil)},
		"another account asked":   {account: mine.AccountID, query: "?accountID=" + f.adminAccount + "&account_id=" + f.adminAccount + "&userID=" + gate.PublicKey, body: signed(mine.Seed, nil)},
	} {
		r := send(q)
		require.Equal(t, http.StatusOK, r.status, name)
		var got client.ServiceRenewResponse
		r.decode(t, &got)
		claims, err := user.ValidateUserToken(got.JWT, mine.AccountID)
		require.NoError(t, err, name)
		assert.Equal(t, mine.PublicKey, claims.Subject, name)
		assert.Equal(t, user.PermissionsFromClaims(userClaims(t, mine.JWT)), user.PermissionsFromClaims(userClaims(t, got.JWT)), name)
		assert.Equal(t, userClaims(t, mine.JWT).Tags, userClaims(t, got.JWT).Tags, name)
		assert.WithinDuration(t, time.Now().Add(ServiceJWTLifetime), time.Unix(claims.Expires, 0), time.Minute, name)
		assert.Equal(t, mine.Capabilities, got.Capabilities, name)
		var fields map[string]any
		r.decode(t, &fields)
		for k := range fields {
			assert.Contains(t, []string{"jwt", "jwt_expires_at", "capabilities"}, k, name)
		}
		for _, seed := range []string{mine.Seed, elsewhere.Seed, gate.Seed} {
			assert.NotContains(t, string(r.body), seed, name)
		}
	}

	// And nobody renews but who proves a key of a process, in its account.
	mixed := signed(mine.Seed, nil)
	mixed["public_key"] = gate.PublicKey
	late := proofAt(t, mine.Seed, time.Now().Add(-6*time.Minute))
	early := proofAt(t, mine.Seed, time.Now().Add(6*time.Minute))
	moved := proofOf(t, mine.Seed)
	moved.At = time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano)
	asBody := func(p client.RenewProof) map[string]any {
		return map[string]any{"public_key": p.PublicKey, "at": p.At, "signature": p.Signature}
	}
	for name, q := range map[string]request{
		"another's key with my signature": {account: gate.AccountID, body: mixed},
		"another account":                 {account: elsewhere.AccountID, body: signed(mine.Seed, nil)},
		"the admin account":               {account: f.adminAccount, body: signed(mine.Seed, nil)},
		"the system account":              {account: sysID, body: signed(mine.Seed, nil)},
		"no account":                      {body: signed(mine.Seed, nil)},
		"the account in the query alone":  {query: "?accountID=" + mine.AccountID, body: signed(mine.Seed, nil)},
		"no signature":                    {account: mine.AccountID, body: map[string]any{"public_key": mine.PublicKey, "at": time.Now().UTC().Format(time.RFC3339Nano)}},
		"a bearer in place of a proof":    {account: mine.AccountID, bearer: mine.JWT, body: map[string]any{"public_key": mine.PublicKey}},
		"nothing":                         {account: mine.AccountID, body: map[string]any{}},
		"an old proof":                    {account: mine.AccountID, body: asBody(late)},
		"a proof of later":                {account: mine.AccountID, body: asBody(early)},
		"a proof with its time changed":   {account: mine.AccountID, body: asBody(moved)},
		"the system account's service":    {account: sysID, body: signed(sys.Seed, nil)},
		"a service of the host":           {account: f.adminAccount, body: signed(core.Seed, nil)},
		"a service of no process":         {account: f.tenant, body: signed(stranger.Seed, nil)},
		"an agent":                        {account: f.tenant, body: signed(agent.Seed, nil)},
		"a user":                          {account: f.tenant, body: signed(person.Seed, nil)},
	} {
		r := send(q)
		assert.Equal(t, http.StatusUnauthorized, r.status, name)
		assert.JSONEq(t, `{"error":"renewal refused"}`, string(r.body), name)
	}
	// A proof is good once, and a service's is none at the agents' route.
	once := request{account: mine.AccountID, body: signed(mine.Seed, nil)}
	assert.Equal(t, http.StatusOK, send(once).status)
	assert.Equal(t, http.StatusUnauthorized, send(once).status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", mine.AccountID, "POST", "/api/v1/agents/renew", signed(mine.Seed, nil)).status)
	f.noLeak(t, []string{mine.Seed, mine.JWT, gate.Seed, sys.Seed, once.body["signature"].(string)})
}

func TestARenewalCarriesWhatTheHostNamesNow(t *testing.T) {
	f := newProcessFixture(t)
	mine := f.pair(t, "library").Services[0]
	// What the service's record says of permissions is not read: a console
	// that wrote wider ones widens nothing.
	svc, err := f.as.Store().GetServiceByID(mine.AccountID, mine.AccountID+":library")
	require.NoError(t, err)
	svc.Permissions = &user.NATSPermissions{PublishAllow: []string{">"}, SubscribeAllow: []string{">"}}
	require.NoError(t, f.as.Store().PutService(mine.AccountID, svc))
	f.set[0].Services[0].Capabilities = []string{CapabilityIdentitiesResolve}
	f.set[0].Services[0].Permissions = &user.NATSPermissions{PublishAllow: []string{"library.other"}, SubscribeAllow: []string{"_INBOX.>", "library.in"}}
	require.NoError(t, f.as.SetServiceProcesses(f.set))
	var got client.ServiceRenewResponse
	r := f.renew(t, mine, false)
	require.Equal(t, http.StatusOK, r.status)
	r.decode(t, &got)
	assert.Equal(t, []string{CapabilityIdentitiesResolve}, got.Capabilities)
	p := user.PermissionsFromClaims(userClaims(t, got.JWT))
	assert.ElementsMatch(t, append([]string{"library.other"}, user.OwnPublishSubjects(mine.PublicKey)...), p.PublishAllow)
	assert.ElementsMatch(t, []string{user.AgentInboxPrefix(mine.PublicKey) + ".>", "library.in"}, p.SubscribeAllow)
}

// ---- Certificates and what never leaves --------------------------------------------

func TestAProcessGetsAClientCertificateOfItsOwn(t *testing.T) {
	f := newProcessFixture(t)
	c := f.pair(t, "library")
	check := func(certificate, key string, expires time.Time) {
		t.Helper()
		pair, err := tls.X509KeyPair([]byte(certificate), []byte(key))
		require.NoError(t, err)
		require.Len(t, pair.Certificate, 2, "the leaf with its intermediate")
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		require.NoError(t, err)
		assert.Equal(t, "svc-library", leaf.Subject.CommonName)
		assert.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, leaf.ExtKeyUsage)
		assert.False(t, leaf.IsCA)
		assert.WithinDuration(t, leaf.NotAfter, expires, time.Second)
		roots, between := x509.NewCertPool(), x509.NewCertPool()
		roots.AddCert(f.as.intermediateCA.CA)
		between.AddCert(f.as.intermediateCA.Certificate)
		_, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: between, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		assert.NoError(t, err)
	}
	check(c.Certificate, c.PrivateKey, c.CertificateExpiresAt)
	chain, err := f.as.intermediateCA.Chain()
	require.NoError(t, err)
	assert.Equal(t, string(chain), c.CA)

	var got client.ServiceRenewResponse
	f.renew(t, c.Services[0], true).decode(t, &got)
	check(got.Certificate, got.PrivateKey, got.CertificateExpiresAt)
	assert.NotEqual(t, c.PrivateKey, got.PrivateKey)

	// Without an authority there is none, and all else is the same.
	f.as.intermediateCA = nil
	c = f.pair(t, "library")
	assert.Empty(t, c.Certificate+c.PrivateKey+c.CA)
	assert.True(t, c.CertificateExpiresAt.IsZero())
	r := f.renew(t, c.Services[0], true)
	require.Equal(t, http.StatusOK, r.status)
	assert.NotContains(t, string(r.body), "certificate")
}

// Every answer the routes of a process can give, held against the key of the
// authority and the key that seals the vault, in each form they could take.
func TestNoAnswerCarriesTheAuthoritysKeyOrTheSealKey(t *testing.T) {
	f := newProcessFixture(t)
	f.as.SetServiceSignInVerifier(serviceVerifierFunc(func(string) (string, error) { return "pod", nil }))
	var bodies [][]byte
	keep := func(r vaultReply) vaultReply { bodies = append(bodies, r.body); return r }
	tok := keep(f.as_(f.super, f.adminAccount, "POST", serviceTokensPath, map[string]any{"process": "library"}, t))
	var minted ServicePairingToken
	tok.decode(t, &minted)
	paired := keep(f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: minted.Token}))
	require.Equal(t, http.StatusOK, paired.status)
	var c client.ServiceConfiguration
	paired.decode(t, &c)
	keep(f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: minted.Token}))
	require.Equal(t, http.StatusOK, keep(f.do(t, "", "", "POST", serviceSignInPath, client.ServiceSignInRequest{Kind: AgentKindKubernetes, Credential: "x"})).status)
	renewed := keep(f.renew(t, c.Services[0], true))
	require.Equal(t, http.StatusOK, renewed.status)
	keep(f.renew(t, c.Services[0], false))
	require.Equal(t, http.StatusOK, keep(f.do(t, c.Services[0].JWT, c.Services[0].AccountID, "POST", serviceStatusPath, map[string]any{"version": "v1"})).status)
	keep(f.as_(f.super, f.adminAccount, "GET", "/api/v1/services/processes", nil, t))
	keep(f.as_(f.super, f.adminAccount, "GET", serviceTokensPath, nil, t))
	keep(f.as_(f.super, f.adminAccount, "DELETE", serviceTokensPath+"/"+minted.ID, nil, t))

	seal, err := os.ReadFile(secretsKeyPath(f.as.ServerOptions.Metadata["storeLocation"].(string)))
	require.NoError(t, err)
	require.NotEmpty(t, seal)
	authority, err := x509.MarshalPKCS8PrivateKey(f.as.intermediateCA.PrivateKey)
	require.NoError(t, err)
	forbidden := []string{}
	for _, secret := range [][]byte{seal, bytes.TrimSpace(seal), authority, authority[len(authority)-32:]} {
		forbidden = append(forbidden, string(secret), hex.EncodeToString(secret), base64.StdEncoding.EncodeToString(secret), base64.RawURLEncoding.EncodeToString(secret))
	}
	// PEM breaks base64 into lines: compare without them.
	flat := strings.NewReplacer(`\n`, "", "\n", "")
	for _, body := range bodies {
		for _, s := range forbidden {
			assert.NotContains(t, flat.Replace(string(body)), flat.Replace(s))
		}
	}
	// The private keys that are there are the leaves'.
	var again client.ServiceRenewResponse
	renewed.decode(t, &again)
	for _, key := range []string{c.PrivateKey, again.PrivateKey} {
		block, rest := pem.Decode([]byte(key))
		require.NotNil(t, block)
		assert.Empty(t, bytes.TrimSpace(rest))
		assert.NotEqual(t, authority, block.Bytes)
	}
	for _, chain := range []string{c.CA, c.Certificate, again.Certificate} {
		assert.NotContains(t, chain, "PRIVATE KEY")
	}
}

// ---- Reports ----------------------------------------------------------------------

func TestAReportIsOfTheProcessWhoseBearerItIs(t *testing.T) {
	f := newProcessFixture(t)
	library, gate := f.pair(t, "library"), f.pair(t, "gate").Services[0]
	mine := library.Services[0]
	post := func(bearer, account string, body any) vaultReply {
		return f.do(t, bearer, account, "POST", serviceStatusPath, body)
	}

	// Without a host's side the answer is null.
	r := post(mine.JWT, mine.AccountID, map[string]any{"version": "v1.2.3", "product": map[string]any{"ready": true}})
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	assert.JSONEq(t, `{"product":null}`, string(r.body))

	var got []string
	answer := json.RawMessage(`{"log_level":"info"}`)
	f.as.SetServiceReports(func(process string, product json.RawMessage) json.RawMessage {
		got = append(got, process+" "+string(product))
		return answer
	})
	// A body that names another process is that process's word about itself.
	r = post(mine.JWT, mine.AccountID, map[string]any{"process": "gate", "service": "gate", "version": "v1.2.4", "product": map[string]any{"process": "gate"}})
	assert.JSONEq(t, `{"product":{"log_level":"info"}}`, string(r.body))
	post(library.Services[1].JWT, library.Services[1].AccountID, map[string]any{"version": "v1.2.4", "product": nil})
	assert.Equal(t, []string{`library {"process":"gate"}`, "library null"}, got)

	r = f.as_(f.super, f.adminAccount, "GET", "/api/v1/services/processes", nil, t)
	require.Equal(t, http.StatusOK, r.status)
	var states []ServiceProcessState
	r.decode(t, &states)
	require.Len(t, states, 4)
	assert.Equal(t, "library", states[0].Process)
	assert.Equal(t, "v1.2.4", states[0].Version)
	assert.Equal(t, "library.example.com", states[0].Hostname)
	assert.WithinDuration(t, time.Now(), states[0].ReportedAt, time.Minute)
	assert.WithinDuration(t, time.Now(), states[0].JoinedAt, time.Minute)
	assert.Equal(t, mine.PublicKey, states[0].Services[0].PublicKey)
	assert.True(t, states[1].ReportedAt.IsZero(), "nobody reported for it")
	assert.True(t, states[2].JoinedAt.IsZero())
	f.noLeak(t, []string{mine.Seed, mine.JWT, "log_level", library.PrivateKey}, r.body)

	// Whose bearer is no process's reports nothing.
	stranger, err := f.as.Store().NewService(&user.UserConfig{AccountID: f.tenant, Name: "stranger"})
	require.NoError(t, err)
	core, err := f.as.Store().GetServiceByID(f.adminAccount, f.adminAccount+":core")
	require.NoError(t, err)
	_, worker := f.agentToken(t, f.tenant, "worker")
	keyed := f.as_(f.super, f.adminAccount, "POST", "/api/v1/services/"+f.adminAccount+":gate/apikeys", map[string]any{"name": "a key", "access": "write"}, t)
	require.Equal(t, http.StatusCreated, keyed.status, string(keyed.body))
	var key struct {
		Key string `json:"key"`
	}
	keyed.decode(t, &key)
	require.NotEmpty(t, key.Key)
	got = nil
	for name, c := range map[string]struct{ bearer, account string }{
		"a service of no process": {mintBearer(t, f.as, f.tenant, &stranger.UserBase), f.tenant},
		"a service of the host":   {mintBearer(t, f.as, f.adminAccount, &core.UserBase), f.adminAccount},
		"an agent":                {worker, f.tenant},
		"a super administrator":   {f.super.bearer, f.adminAccount},
		"a process's own API key": {key.Key, f.adminAccount},
	} {
		r := post(c.bearer, c.account, map[string]any{"version": "v1"})
		assert.Equal(t, http.StatusForbidden, r.status, name)
	}
	assert.Equal(t, http.StatusUnauthorized, post("", f.tenant, map[string]any{}).status)

	// Bounds, both ways.
	big := map[string]any{"product": map[string]any{"x": strings.Repeat("x", MaxServiceStatusBytes)}}
	assert.Equal(t, http.StatusRequestEntityTooLarge, post(gate.JWT, gate.AccountID, big).status)
	for _, body := range []any{"text", map[string]any{"product": "text"}, map[string]any{"version": strings.Repeat("v", 129)}, map[string]any{"version": "a\nb"}} {
		assert.Equal(t, http.StatusBadRequest, post(gate.JWT, gate.AccountID, body).status)
	}
	assert.Empty(t, got)
	for _, bad := range []string{`{"x":"` + strings.Repeat("x", MaxServiceStatusAnswerBytes) + `"}`, "not JSON"} {
		answer = json.RawMessage(bad)
		assert.Equal(t, http.StatusInternalServerError, post(gate.JWT, gate.AccountID, map[string]any{}).status)
	}
}

func TestTheHostIsAskedForOneReportOfAProcessAtATime(t *testing.T) {
	f := newProcessFixture(t)
	mine, gate := f.pair(t, "library").Services[0], f.pair(t, "gate").Services[0]
	var in, most atomic.Int32
	held := make(chan struct{})
	f.as.SetServiceReports(func(process string, _ json.RawMessage) json.RawMessage {
		if process == "gate" {
			close(held)
			return nil
		}
		most.Store(max(most.Load(), in.Add(1)))
		defer in.Add(-1)
		<-held // another process's report is taken meanwhile
		return nil
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			assert.Equal(t, http.StatusOK, f.do(t, mine.JWT, mine.AccountID, "POST", serviceStatusPath, map[string]any{}).status)
		})
	}
	require.Eventually(t, func() bool { return in.Load() == 1 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, http.StatusOK, f.do(t, gate.JWT, gate.AccountID, "POST", serviceStatusPath, map[string]any{}).status)
	wg.Wait()
	assert.EqualValues(t, 1, most.Load())
}

// ---- On a real NATS server -----------------------------------------------------------

func processConn(t *testing.T, hub *natsd.Server, c client.ServiceCredentials, options ...nats.Option) (*nats.Conn, *refusals) {
	t.Helper()
	refused := &refusals{}
	options = append([]nats.Option{
		nats.UserJWTAndSeed(c.JWT, c.Seed), nats.CustomInboxPrefix(user.AgentInboxPrefix(c.PublicKey)),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refused.add(err.Error()) }),
	}, options...)
	nc, err := nats.Connect(hub.ClientURL(), options...)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc, refused
}

type refusals struct {
	mu   sync.Mutex
	list []string
}

func (r *refusals) add(s string) { r.mu.Lock(); r.list = append(r.list, s); r.mu.Unlock() }
func (r *refusals) has(s string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Contains(strings.ToLower(strings.Join(r.list, "\n")), strings.ToLower(s))
}

func TestAProcessUsesItsOwnSubjectsAlone(t *testing.T) {
	f := newProcessFixture(t)
	hub := startOperatorHub(t, f.as)
	mine := f.pair(t, "library").Services[0]
	nc, refused := processConn(t, hub, mine)
	neighbor, err := f.as.NewServiceSessionByID(f.tenant, "neighbor")
	require.NoError(t, err)
	defer neighbor.Close()
	other, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(neighbor.Credentials().JWT, neighbor.Credentials().Seed))
	require.NoError(t, err)
	defer other.Close()

	// What the list has works: an answer to its own inbox, an event, its API.
	_, err = other.Subscribe("api.reader.GET.x", func(m *nats.Msg) { _ = m.Respond([]byte("read")) })
	require.NoError(t, err)
	events, err := other.SubscribeSync("library.>")
	require.NoError(t, err)
	require.NoError(t, other.Flush())
	reply, err := nc.Request("api.reader.GET.x", nil, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "read", string(reply.Data))
	_, err = nc.Subscribe("api.library.>", func(m *nats.Msg) { _ = m.Respond([]byte("served")) })
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
	reply, err = other.Request("api.library.GET.x", nil, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, "served", string(reply.Data))

	// What it leaves out does not, and the server says so.
	for _, subject := range []string{"library.other", "$JS.API.INFO", "api.reader.PUT.x", "sys.log.library.UOTHER", "jobs.changed"} {
		require.NoError(t, nc.Publish(subject, []byte("x")))
		require.NoError(t, nc.Flush())
		require.Eventually(t, func() bool { return refused.has(`publish to "` + subject + `"`) }, 5*time.Second, 5*time.Millisecond, subject)
	}
	require.NoError(t, nc.Publish("library.changed", []byte("1")))
	require.NoError(t, nc.Publish("sys.log.library."+mine.PublicKey, []byte("{}")))
	m, err := events.NextMsg(5 * time.Second)
	require.NoError(t, err)
	assert.Equal(t, "library.changed", m.Subject)
	for _, subject := range []string{"_INBOX.>", ">", "*.>", "_INBOX.UOTHER.>", "api.reader.>", "library.>"} {
		_, err := nc.SubscribeSync(subject)
		require.NoError(t, err)
		require.NoError(t, nc.Flush())
		require.Eventually(t, func() bool { return refused.has(`subscription to "` + subject + `"`) }, 5*time.Second, 5*time.Millisecond, subject)
	}
}

func TestAnEmptyPublishListIsNoWiderDefault(t *testing.T) {
	f := newProcessFixture(t)
	hub := startOperatorHub(t, f.as)
	quiet := f.pair(t, "library").Services[1] // named with lists that are empty
	p := user.PermissionsFromClaims(userClaims(t, quiet.JWT))
	require.NotNil(t, p)
	assert.ElementsMatch(t, user.OwnPublishSubjects(quiet.PublicKey), p.PublishAllow)
	nc, refused := processConn(t, hub, quiet)
	for _, subject := range []string{"api.library.GET.x", "_INBOX.x", "$SRV.PING", "sys.metrics.x", "anything"} {
		require.NoError(t, nc.Publish(subject, nil))
		require.NoError(t, nc.Flush())
		require.Eventually(t, func() bool { return refused.has(`publish to "` + subject + `"`) }, 5*time.Second, 5*time.Millisecond, subject)
	}
}

func TestADeletedServiceIsCutOff(t *testing.T) {
	f := newProcessFixture(t)
	hub := startOperatorHub(t, f.as)
	sysCreds, err := f.as.ServiceCredentials("SYS", "revocation_test")
	require.NoError(t, err)
	sysConn, err := nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(sysCreds.JWT, sysCreds.Seed))
	require.NoError(t, err)
	t.Cleanup(sysConn.Close)
	library := f.pair(t, "library")
	mine, elsewhere := library.Services[0], library.Services[1]
	closed := make(chan struct{})
	processConn(t, hub, mine, nats.MaxReconnects(0), nats.ClosedHandler(func(*nats.Conn) { close(closed) }))
	keptConn, _ := processConn(t, hub, elsewhere, nats.MaxReconnects(0))

	r := f.as_(f.super, f.adminAccount, "DELETE", "/api/v1/services/"+f.tenant+":library?account_id="+f.tenant, nil, t)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	require.NoError(t, pushAccountClaims(sysConn, f.as.Store(), f.tenant))
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the deleted service's connection is still open")
	}
	_, err = nats.Connect(hub.ClientURL(), nats.UserJWTAndSeed(mine.JWT, mine.Seed), nats.MaxReconnects(0))
	assert.Error(t, err, "its JWT is refused")
	assert.True(t, keptConn.IsConnected(), "its namesake of another account stays")

	r = f.renew(t, mine, false)
	assert.Equal(t, http.StatusUnauthorized, r.status)
	assert.Equal(t, http.StatusUnauthorized, f.do(t, mine.JWT, mine.AccountID, "POST", serviceStatusPath, map[string]any{}).status)
	assert.Equal(t, http.StatusOK, f.renew(t, elsewhere, false).status)
	// Until the host's next start nothing brings it back, a pairing either.
	assert.Equal(t, http.StatusUnauthorized, f.do(t, "", "", "POST", servicePairPath, client.ServicePairRequest{Token: f.mint(t, "library").Token}).status)

	// Then it is another identity, and the old seed is nobody's.
	require.NoError(t, f.as.SetServiceProcesses(f.set))
	next := f.pair(t, "library").Services[0]
	assert.NotEqual(t, mine.PublicKey, next.PublicKey)
	assert.Equal(t, http.StatusUnauthorized, f.renew(t, mine, false).status)
}

func secretsKeyPath(storeLocation string) string {
	return strings.TrimSuffix(storeLocation, "/admin.db") + "/" + secretsKeyFileName
}
