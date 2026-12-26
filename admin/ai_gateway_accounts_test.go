package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/nats.go"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAIGatewayAccountsFromAConfiguration: the list of a configuration
// file reaches the gateway as it is, spaces in a name included, and without
// a gateway's URL the key is warned of like the others.
func TestAIGatewayAccountsFromAConfiguration(t *testing.T) {
	read := func(more string) *viper.Viper {
		v := viper.New()
		v.SetConfigType("toml")
		require.NoError(t, v.ReadConfig(strings.NewReader("[ai]\ngateway_accounts = [\"the house\", \"other\"]\n"+more)))
		return v
	}
	gw := newKeyedStandInGateway(t, remoteTestKey)
	rg, err := AIRemoteGateway(read("gateway_url = '"+gw.srv.URL+"/v1'\ngateway_key_file = '"+writeTestFile(t, "gateway-key", remoteTestKey)+"'\n"), nil)
	require.NoError(t, err)
	t.Cleanup(rg.Close)
	assert.Equal(t, []string{"the house", "other"}, rg.Accounts())

	logs := &logCapture{}
	rg, err = AIRemoteGateway(read(""), logger.NewLogger("test", "admin").AttachPublisher(logs, "test", 0))
	require.NoError(t, err)
	assert.Nil(t, rg)
	require.Eventually(t, func() bool { return strings.Contains(logs.all(), AIGatewayAccountsKey) }, 5*time.Second, 5*time.Millisecond)
	assert.NotContains(t, logs.all(), "the house")
}

// TestAIGatewayAccountsPredicate: whom each value of ai.gateway_accounts
// offers the gateway to, what is logged and what is warned of.
func TestAIGatewayAccountsPredicate(t *testing.T) {
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	house, other := makeAccount(t, as, "the house"), makeAccount(t, as, "other")
	all := []string{as.AdminAccountID(), house, other, "NOACCOUNT", ""}
	for name, c := range map[string]struct {
		value   string
		offered []string
		log     string
		warned  []string
	}{
		"unset":                {"", []string{as.AdminAccountID()}, "the admin account", nil},
		"blank":                {" , ", []string{as.AdminAccountID()}, "the admin account", nil},
		"every account":        {"*", nil, "every account", nil},
		"every account beside": {"nobody, * ", nil, "every account", nil},
		"an id":                {house, []string{house}, house, nil},
		"a name":               {"the house", []string{house}, "the house", nil},
		"unknown":              {"nobody", []string{}, "nobody", []string{"nobody"}},
		"a mix":                {"the house, nobody ," + other + ",ADMIN", []string{house, other, as.AdminAccountID()}, "nobody", []string{"nobody"}},
		"another case":         {"The House", []string{}, "The House", []string{"The House"}},
		"a key by mistake":     {remoteTestKey, []string{}, "bgw_...", []string{"bgw_..."}},
	} {
		t.Run(name, func(t *testing.T) {
			logs := &logCapture{}
			as.Logger.AttachPublisher(logs, "admin_server", 0)
			offers := as.aiGatewayAccountsPredicate(mapConfig{AIGatewayAccountsKey: c.value}.GetStringSlice(AIGatewayAccountsKey))
			if c.offered == nil {
				assert.Nil(t, offers)
			} else {
				require.NotNil(t, offers)
				var got []string
				for _, id := range all {
					if offers(id) {
						got = append(got, id)
					}
				}
				assert.ElementsMatch(t, c.offered, got)
			}
			const warning = "names no account"
			require.Eventually(t, func() bool {
				out := logs.all()
				return strings.Contains(out, "the remote model gateway is offered to") && strings.Count(out, warning) >= len(c.warned)
			}, 5*time.Second, 5*time.Millisecond)
			time.Sleep(20 * time.Millisecond)
			out := logs.all()
			assert.Contains(t, out, c.log)
			assert.Equal(t, len(c.warned), strings.Count(out, warning), "each once, at the start")
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, warning) {
					assert.Contains(t, line, c.warned[0])
				}
			}
			assert.NotContains(t, out, remoteTestKey)
		})
	}
}

// TestAIGatewayAccountsFollowTheStore: an account made or renamed while
// the assistant runs counts, a second account of a listed name does not,
// and a store that fails offers the gateway to nobody.
func TestAIGatewayAccountsFollowTheStore(t *testing.T) {
	now := time.Now()
	accounts := []accountRef{{ID: "A", Name: "admin", CreatedAt: now}}
	var fail error
	as := newTestAdminServer(t, t.TempDir()+"/admin.db")
	t.Cleanup(as.Close)
	a := &aiGatewayAccounts{entries: []string{"house", "A"}, log: as.Logger, now: func() time.Time { return now },
		list: func() ([]accountRef, error) { return accounts, fail }}
	assert.True(t, a.offers("A"))
	assert.False(t, a.offers("H"))
	assert.False(t, a.offers(""))

	accounts = append(accounts, accountRef{ID: "H", Name: "house", CreatedAt: now})
	assert.False(t, a.offers("H"), "the accounts read are used for a while")
	now = now.Add(aiGatewayAccountsLife)
	assert.True(t, a.offers("H"), "made later")

	accounts = append(accounts, accountRef{ID: "B", Name: "house", CreatedAt: now}, accountRef{ID: "C", Name: "A", CreatedAt: now.Add(-time.Hour)})
	now = now.Add(aiGatewayAccountsLife)
	assert.True(t, a.offers("H"))
	assert.False(t, a.offers("B"), "a later account that took the name")
	assert.False(t, a.offers("C"), "an account called by another one's id")
	assert.True(t, a.offers("A"))

	accounts = []accountRef{{ID: "H", Name: "cabin", CreatedAt: now}, {ID: "X", Name: "house", CreatedAt: now}}
	now = now.Add(aiGatewayAccountsLife)
	assert.False(t, a.offers("H"), "renamed")
	assert.True(t, a.offers("X"), "renamed")

	fail = errors.New("no store")
	now = now.Add(aiGatewayAccountsLife)
	assert.False(t, a.offers("X"))
	fail = nil
	assert.True(t, a.offers("X"), "a failure is not kept")
}

// TestAIGatewayAccountsOfferTheAliases: whom the assistant and the All
// assistant offer a remote gateway's aliases to, and who can name one.
func TestAIGatewayAccountsOfferTheAliases(t *testing.T) {
	const alias = "claude-opus-5-5"
	for name, c := range map[string]struct {
		accounts      string
		admin, tenant bool
	}{
		"by default the admin account": {"", true, false},
		"every account":                {"*", true, true},
		"the account by name":          {"the house", false, true},
		"both by name":                 {"ADMIN,the house", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			as := newTestAdminServer(t, t.TempDir()+"/admin.db")
			t.Cleanup(as.Close)
			tenant := makeAccount(t, as, "the house")
			srv := startTestNATS(t)
			g := as.MountAssistantGateway(AssistantGatewayOptions{Connect: func(string) (*nats.Conn, func(), error) {
				nc := natsConnect(t, srv)
				return nc, nc.Close, nil
			}})
			as.AddHandlers()
			root := makeTokenTestUser(t, as, as.AdminAccountID(), "root@example.com", []string{user.RoleAdministrator})
			member := makeTokenTestUser(t, as, tenant, "member@tenant.local", []string{user.RoleUser})
			gw := newKeyedStandInGateway(t, remoteTestKey, instance.GatewayAlias{Name: alias, Type: instance.GatewayMessages})
			rg, err := AIRemoteGateway(remoteConfig(t, gw, mapConfig{AIGatewayAccountsKey: c.accounts}), nil)
			require.NoError(t, err)
			require.NoError(t, as.StartAI(AIOptions{Dir: t.TempDir(), RemoteGateway: rg}))
			require.NoError(t, g.Register(AssistantService{ID: "things"}))

			calls := 0
			for _, base := range assistants {
				for _, who := range []struct {
					account string
					u       tokenTestUser
					offered bool
				}{{as.AdminAccountID(), root, c.admin}, {tenant, member, c.tenant}} {
					do := func(method, target, body string) *httptest.ResponseRecorder {
						rr := httptest.NewRecorder()
						r := tokenRequest(t, who.account, who.u, method, target, body, nil)
						if strings.HasSuffix(target, "/messages") {
							r.Header.Set("Accept", "text/event-stream")
						}
						as.Srv.Handler.ServeHTTP(rr, r)
						return rr
					}
					at := base + " " + who.u.user.Email
					rr := do(http.MethodGet, base+"/status", "")
					require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
					var st ai.Status
					require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &st))
					assert.Equal(t, who.offered, st.Enabled, at)
					assert.Equal(t, who.offered, len(st.Models) == 1 && st.Models[0].Name == alias, at)

					rr = do(http.MethodPost, base+"/sessions", `{"title":"x","credential":"`+alias+`"}`)
					if who.offered {
						require.Equal(t, http.StatusCreated, rr.Code, "%s: %s", at, rr.Body.String())
					}
					if rr.Code != http.StatusCreated {
						continue
					}
					var session ai.Session
					require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &session))
					rr = do(http.MethodPost, base+"/sessions/"+session.ID+"/messages", `{"content":"hello"}`)
					assert.Equal(t, who.offered, rr.Code == http.StatusOK, "%s: %s", at, rr.Body.String())
					if who.offered {
						calls++
					}
				}
			}
			gw.mu.Lock()
			defer gw.mu.Unlock()
			assert.Len(t, gw.bearers, calls, "the key is spent for the accounts named alone")
			assert.Empty(t, gw.problems)
		})
	}
}
