package admin

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// remoteTestKey is a gateway key no error or log line may carry.
const remoteTestKey = "bgw_test-remote-key-value"

// mapConfig is an AIConfig over text, reading a value that does not parse
// as its zero, as viper does.
type mapConfig map[string]string

func (m mapConfig) IsSet(key string) bool       { _, ok := m[key]; return ok }
func (m mapConfig) GetString(key string) string { return m[key] }
func (m mapConfig) GetBool(key string) bool {
	b, _ := strconv.ParseBool(m[key])
	return b
}
func (m mapConfig) GetDuration(key string) time.Duration {
	s := m[key]
	if _, err := strconv.Atoi(s); err == nil {
		s += "ns"
	}
	d, _ := time.ParseDuration(s)
	return d
}

func (m mapConfig) GetStringSlice(key string) []string {
	if m[key] == "" {
		return nil
	}
	return strings.Split(m[key], ",")
}

func writeTestFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func gatewayCAPEM(g *standInGateway) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: g.srv.Certificate().Raw}))
}

// remoteConfig configures gw, key and CA in files, with more keys on top.
func remoteConfig(t *testing.T, gw *standInGateway, more mapConfig) mapConfig {
	t.Helper()
	c := mapConfig{
		AIGatewayURLKey:     gw.srv.URL + "/v1",
		AIGatewayKeyFileKey: writeTestFile(t, "gateway-key", remoteTestKey+"\n"),
		AIGatewayCAFileKey:  writeTestFile(t, "ca.pem", gatewayCAPEM(gw)),
	}
	for k, v := range more {
		c[k] = v
	}
	return c
}

// fastRemote is a RemoteGateway of gw that reads the aliases often enough
// for a test to see it stop.
func fastRemote(t *testing.T, gw *standInGateway) *instance.RemoteGateway {
	t.Helper()
	rg, err := instance.NewRemoteGateway(instance.RemoteGatewayOptions{
		URL: gw.srv.URL + "/v1", KeyFile: writeTestFile(t, "gateway-key", remoteTestKey),
		Refresh: 20 * time.Millisecond, HTTPClient: gw.srv.Client(),
	})
	require.NoError(t, err)
	t.Cleanup(rg.Close)
	return rg
}

func requireRefreshing(t *testing.T, gw *standInGateway) {
	t.Helper()
	from := gw.listed()
	require.Eventually(t, func() bool { return gw.listed() > from+1 }, 5*time.Second, 5*time.Millisecond, "the aliases are read again")
}

func requireClosed(t *testing.T, gw *standInGateway) {
	t.Helper()
	// A read under way when it closed may still arrive.
	time.Sleep(100 * time.Millisecond)
	from := gw.listed()
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, from, gw.listed(), "a closed remote gateway asks for nothing")
}

func TestAIRemoteGatewayUnset(t *testing.T) {
	for name, c := range map[string]AIConfig{
		"no configuration": nil,
		"nothing set":      mapConfig{},
		"an empty url":     mapConfig{AIGatewayURLKey: " ", AIGatewayKeyFileKey: "/nonexistent"},
		"no url":           mapConfig{AIGatewayKeyFileKey: "/nonexistent", AIGatewayRefreshKey: "-1m"},
	} {
		t.Run(name, func(t *testing.T) {
			rg, err := AIRemoteGateway(c, nil)
			require.NoError(t, err)
			assert.Nil(t, rg)
		})
	}
}

// TestAIRemoteGatewayRefuses: every refusal names the configuration key at
// fault and carries no configured value.
func TestAIRemoteGatewayRefuses(t *testing.T) {
	keyFile := writeTestFile(t, "gateway-key", remoteTestKey)
	notPEM := writeTestFile(t, "not-a-ca.pem", "private-file-content")
	const base = "https://gateway.example.com/v1"
	for name, tc := range map[string]struct {
		key string
		c   mapConfig
	}{
		"no key file":           {AIGatewayKeyFileKey, mapConfig{AIGatewayURLKey: base}},
		"a blank key file":      {AIGatewayKeyFileKey, mapConfig{AIGatewayURLKey: base, AIGatewayKeyFileKey: " "}},
		"a negative refresh":    {AIGatewayRefreshKey, mapConfig{AIGatewayURLKey: base, AIGatewayKeyFileKey: keyFile, AIGatewayRefreshKey: "-17m"}},
		"a refresh of no unit":  {AIGatewayRefreshKey, mapConfig{AIGatewayURLKey: base, AIGatewayKeyFileKey: keyFile, AIGatewayRefreshKey: "6017"}},
		"a refresh of no sense": {AIGatewayRefreshKey, mapConfig{AIGatewayURLKey: base, AIGatewayKeyFileKey: keyFile, AIGatewayRefreshKey: "sometimes"}},
		"a missing CA file":     {AIGatewayCAFileKey, mapConfig{AIGatewayURLKey: base, AIGatewayKeyFileKey: keyFile, AIGatewayCAFileKey: filepath.Join(t.TempDir(), "absent.pem")}},
		"a CA directory":        {AIGatewayCAFileKey, mapConfig{AIGatewayURLKey: base, AIGatewayKeyFileKey: keyFile, AIGatewayCAFileKey: t.TempDir()}},
		"no certificate":        {AIGatewayCAFileKey, mapConfig{AIGatewayURLKey: base, AIGatewayKeyFileKey: keyFile, AIGatewayCAFileKey: notPEM}},
		"http elsewhere":        {AIGatewayURLKey, mapConfig{AIGatewayURLKey: "http://gateway.example.com/v1", AIGatewayKeyFileKey: keyFile}},
		"user info":             {AIGatewayURLKey, mapConfig{AIGatewayURLKey: "https://someone:hunter2@gateway.example.com/v1", AIGatewayKeyFileKey: keyFile}},
		"no /v1 base":           {AIGatewayURLKey, mapConfig{AIGatewayURLKey: "https://gateway.example.com/secret-path", AIGatewayKeyFileKey: keyFile}},
	} {
		t.Run(name, func(t *testing.T) {
			rg, err := AIRemoteGateway(tc.c, nil)
			if rg != nil {
				rg.Close()
			}
			require.Error(t, err)
			assert.Nil(t, rg)
			assert.True(t, strings.HasPrefix(err.Error(), tc.key), err.Error())
			assert.NotContains(t, err.Error(), "RemoteGatewayOptions", "the configuration's name, not the Go field's")
			for _, v := range tc.c {
				if v = strings.TrimSpace(v); v != "" {
					assert.NotContains(t, err.Error(), v)
				}
			}
			for _, v := range []string{remoteTestKey, "private-file-content", "hunter2", "secret-path", "gateway.example.com"} {
				assert.NotContains(t, err.Error(), v)
			}
		})
	}
}

// TestAIRemoteGatewayOptions reads each key into the gateway, over a
// certificate only the CA file vouches for.
func TestAIRemoteGatewayOptions(t *testing.T) {
	gw := newKeyedStandInGateway(t, remoteTestKey, instance.GatewayAlias{Name: "claude", Type: instance.GatewayMessages})

	rg, err := AIRemoteGateway(remoteConfig(t, gw, nil), nil)
	require.NoError(t, err)
	t.Cleanup(rg.Close)
	mg := rg.ModelGateway()
	assert.Equal(t, gw.srv.URL+"/v1", mg.URL)
	assert.Empty(t, mg.Alias)
	assert.True(t, mg.OfferCredentials, "the default")
	require.NotNil(t, mg.HTTPClient)
	tr, ok := mg.HTTPClient.Transport.(*http.Transport)
	require.True(t, ok)
	assert.False(t, tr.TLSClientConfig.InsecureSkipVerify)
	assert.NotNil(t, tr.TLSClientConfig.RootCAs)
	assert.Equal(t, []instance.GatewayAlias{{Name: "claude", Type: instance.GatewayMessages}}, rg.Aliases())
	assert.Empty(t, rg.State().Error)

	for value, want := range map[string]bool{"true": true, "false": false} {
		rg, err := AIRemoteGateway(remoteConfig(t, gw, mapConfig{
			AIGatewayOfferCredentialsKey: value, AIGatewayAliasKey: "claude", AIGatewayRefreshKey: "5m",
		}), nil)
		require.NoError(t, err)
		t.Cleanup(rg.Close)
		assert.Equal(t, want, rg.ModelGateway().OfferCredentials)
		assert.Equal(t, "claude", rg.ModelGateway().Alias)
	}

	// Without the CA file the certificate is checked against the system
	// roots, which do not hold it: no error, and no aliases.
	c := remoteConfig(t, gw, nil)
	delete(c, AIGatewayCAFileKey)
	rg, err = AIRemoteGateway(c, nil)
	require.NoError(t, err)
	t.Cleanup(rg.Close)
	assert.Empty(t, rg.Aliases())
	assert.NotEmpty(t, rg.State().Error)
}

// TestAIGatewayClient: the CA file's roots are the only ones trusted.
func TestAIGatewayClient(t *testing.T) {
	gw := newKeyedStandInGateway(t, remoteTestKey)
	client, err := aiGatewayClient(writeTestFile(t, "ca.pem", gatewayCAPEM(gw)))
	require.NoError(t, err)
	t.Cleanup(client.CloseIdleConnections)
	resp, err := client.Get(gw.srv.URL + "/v1/models")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "TLS holds; no key was sent")

	_, otherCert := selfSignedCert(t)
	other, err := aiGatewayClient(writeTestFile(t, "other.pem", string(otherCert)))
	require.NoError(t, err)
	resp, err = other.Get(gw.srv.URL + "/v1/models")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err, "another root does not vouch for the gateway")
}

// TestAIThroughRemoteGateway runs a turn of the admin's assistant, and of
// the All assistant, through the gateway of another deployment: every call
// carries the gateway key and never a token of the admin's own identity.
func TestAIThroughRemoteGateway(t *testing.T) {
	const alias = "claude-opus-5-5"
	gw := newKeyedStandInGateway(t, remoteTestKey, instance.GatewayAlias{Name: alias, Type: instance.GatewayMessages}, instance.GatewayAlias{Name: "gemini-pro", Type: instance.GatewayChat})
	adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(adminServer.Close)
	logs := &logCapture{}
	adminServer.Logger.AttachPublisher(logs, "admin_server", 0)
	tenant := makeAccount(t, adminServer, "tenant")
	srv := startTestNATS(t)
	g := adminServer.MountAssistantGateway(AssistantGatewayOptions{
		Connect: func(string) (*nats.Conn, func(), error) {
			nc := natsConnect(t, srv)
			return nc, nc.Close, nil
		},
	})
	adminServer.AddHandlers()
	tenantAdmin := makeTokenTestUser(t, adminServer, tenant, "admin@tenant.local", []string{user.RoleAdministrator})

	rg, err := AIRemoteGateway(remoteConfig(t, gw, mapConfig{AIGatewayAliasKey: alias, AIGatewayAccountsKey: "tenant"}), adminServer.Logger)
	require.NoError(t, err)
	require.NoError(t, adminServer.StartAI(AIOptions{Dir: t.TempDir(), RemoteGateway: rg}))
	// The coordinator exists once a service is registered.
	require.NoError(t, g.Register(AssistantService{ID: "things"}))
	require.NotNil(t, adminServer.AIAllStore())

	do := func(method, target, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		r := tokenRequest(t, tenant, tenantAdmin, method, target, body, nil)
		if strings.HasSuffix(target, "/messages") {
			r.Header.Set("Accept", "text/event-stream")
		}
		adminServer.Srv.Handler.ServeHTTP(rr, r)
		return rr
	}
	for _, base := range []string{AIMountPrefix, AssistantServicesPath + "/" + AllAssistantID} {
		rr := do(http.MethodGet, base+"/status", "")
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		var st ai.Status
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &st))
		assert.True(t, st.Enabled, "no vault credential is needed")
		var names []string
		for _, m := range st.Models {
			names = append(names, m.Name)
		}
		assert.Equal(t, []string{alias, "gemini-pro"}, names, "the aliases the gateway listed")

		rr = do(http.MethodPost, base+"/sessions", `{"title":"remote"}`)
		require.Equal(t, http.StatusCreated, rr.Code, rr.Body.String())
		var session ai.Session
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
		rr = do(http.MethodPost, base+"/sessions/"+session.ID+"/messages", `{"content":"hello"}`)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Equal(t, []string{"text", "text", "usage", "done"}, aiEventTypes(parseAISSE(t, rr.Body.String())))
	}

	gw.mu.Lock()
	assert.Empty(t, gw.problems)
	assert.Equal(t, []string{remoteTestKey, remoteTestKey}, gw.bearers, "the gateway key, never an identity token")
	assert.Equal(t, []string{alias, alias}, gw.models)
	gw.mu.Unlock()
	adminServer.aiSessionMu.Lock()
	assert.Nil(t, adminServer.aiSession, "the admin's own identity was never asked for a token")
	adminServer.aiSessionMu.Unlock()

	require.Eventually(t, func() bool { return strings.Contains(logs.all(), "uses a remote model gateway") }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	assert.Contains(t, logs.all(), strings.TrimPrefix(gw.srv.URL, "https://"), "the log names the gateway's host")
	assert.NotContains(t, logs.all(), remoteTestKey)
}

// TestStartAIClosesRemoteGateway: StartAI owns the remote gateway it is
// handed, whether it fails, already ran, or runs until the server closes.
func TestStartAIClosesRemoteGateway(t *testing.T) {
	gateway := func(t *testing.T) (*standInGateway, *instance.RemoteGateway) {
		gw := newKeyedStandInGateway(t, remoteTestKey, instance.GatewayAlias{Name: "claude", Type: instance.GatewayMessages})
		rg := fastRemote(t, gw)
		requireRefreshing(t, gw)
		return gw, rg
	}

	t.Run("a failed start", func(t *testing.T) {
		adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
		t.Cleanup(adminServer.Close)
		adminServer.AddHandlers()

		gw, rg := gateway(t)
		require.Error(t, adminServer.StartAI(AIOptions{RemoteGateway: rg}), "Dir is required")
		requireClosed(t, gw)

		gw, rg = gateway(t)
		err := adminServer.StartAI(AIOptions{Dir: t.TempDir(), RemoteGateway: rg,
			ModelGateway: &instance.ModelGateway{URL: "https://gateway.example.com/v1", Alias: "a"}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "AIOptions.RemoteGateway and AIOptions.ModelGateway")
		requireClosed(t, gw)

		gw, rg = gateway(t)
		require.Error(t, adminServer.StartAI(AIOptions{Dir: writeTestFile(t, "a-file", ""), RemoteGateway: rg}), "the instance cannot make its directory")
		requireClosed(t, gw)
		assert.Nil(t, adminServer.AI())
	})

	t.Run("a second start, then the server", func(t *testing.T) {
		adminServer := newTestAdminServer(t, t.TempDir()+"/admin.db")
		closed := false
		t.Cleanup(func() {
			if !closed {
				adminServer.Close()
			}
		})
		adminServer.AddHandlers()

		gw, rg := gateway(t)
		require.NoError(t, adminServer.StartAI(AIOptions{Dir: t.TempDir(), RemoteGateway: rg}))
		second, other := gateway(t)
		require.NoError(t, adminServer.StartAI(AIOptions{Dir: t.TempDir(), RemoteGateway: other}))
		requireClosed(t, second)
		requireRefreshing(t, gw)

		require.NoError(t, adminServer.StartAI(AIOptions{Dir: t.TempDir(), RemoteGateway: rg}), "the running one passed again")
		requireRefreshing(t, gw)

		closed = true
		adminServer.Close()
		requireClosed(t, gw)
	})
}
