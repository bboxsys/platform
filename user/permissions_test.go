package user

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

func accountKey(t *testing.T) nkeys.KeyPair {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	return kp
}

func decode(t *testing.T, token string) *jwt.UserClaims {
	t.Helper()
	claims, err := jwt.DecodeUserClaims(token)
	if err != nil {
		t.Fatal(err)
	}
	return claims
}

// mint is a token of the identity for an hour.
func mint(t *testing.T, u *UserBase, kp nkeys.KeyPair) string {
	t.Helper()
	tok, err := u.MintToken(kp, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestAPIPublishSubjects(t *testing.T) {
	all := APIPublishSubjects("admin_service")
	if len(all) != len(APIMethods) {
		t.Fatalf("got %d subjects, want %d", len(all), len(APIMethods))
	}
	if all[0] != "api.admin_service.GET.>" {
		t.Errorf("first subject %q", all[0])
	}
	some := APIPublishSubjects("media_service", "GET", "POST")
	if len(some) != 2 || some[1] != "api.media_service.POST.>" {
		t.Errorf("subjects %v", some)
	}
}

func TestReadOnlyAPIPermissions(t *testing.T) {
	p := ReadOnlyAPIPermissions("admin_service", "media_service")
	want := map[string]bool{
		"_INBOX.>":                 true,
		"$SRV.>":                   true,
		"sys.metrics.>":            true,
		"api.admin_service.GET.>":  true,
		"api.admin_service.HEAD.>": true,
		"api.media_service.GET.>":  true,
		"api.media_service.HEAD.>": true,
		"api.admin_service.CANCEL": true,
		"api.media_service.CANCEL": true,
	}
	if len(p.PublishAllow) != len(want) {
		t.Fatalf("allow %v", p.PublishAllow)
	}
	for _, s := range p.PublishAllow {
		if !want[s] {
			t.Errorf("unexpected subject %q", s)
		}
	}
	if len(p.SubscribeAllow) != 0 || len(p.PublishDeny) != 0 {
		t.Errorf("read-only permissions should only set a publish allow list: %+v", p)
	}
	if p.IsEmpty() || (*NATSPermissions)(nil).IsEmpty() == false || (&NATSPermissions{}).IsEmpty() == false {
		t.Error("IsEmpty wrong")
	}
}

func TestPermissionsWrittenIntoJWT(t *testing.T) {
	kp := accountKey(t)
	accountID, _ := kp.PublicKey()

	// Unrestricted identities stay unrestricted.
	svc, err := NewService(&UserConfig{Name: "plain", AccountID: accountID}, kp)
	if err != nil {
		t.Fatal(err)
	}
	if svc.Token != "" {
		t.Error("a new identity keeps no token")
	}
	if c := decode(t, mint(t, &svc.UserBase, kp)); len(c.Permissions.Pub.Allow) != 0 || len(c.Permissions.Sub.Allow) != 0 {
		t.Errorf("unrestricted service got permissions: %+v", c.Permissions)
	}
	if PermissionsFromClaims(svc.Claims) != nil {
		t.Error("PermissionsFromClaims should be nil for an unrestricted identity")
	}

	perms := ReadOnlyAPIPermissions("admin_service")
	perms.SubscribeDeny = []string{"secret.>"}
	agent, err := NewAgent(&UserConfig{HostID: "h1", Hostname: "host1", AccountID: accountID, Roles: []string{RoleViewer}, Permissions: perms}, kp)
	if err != nil {
		t.Fatal(err)
	}
	c := decode(t, mint(t, &agent.UserBase, kp))
	if want := OwnPublishAllow(perms.PublishAllow, agent.PublicKey); !slices.Equal([]string(c.Permissions.Pub.Allow), want) {
		t.Errorf("pub allow %v", c.Permissions.Pub.Allow)
	}
	if len(c.Permissions.Sub.Deny) != 1 || c.Permissions.Sub.Deny[0] != "secret.>" {
		t.Errorf("sub deny %v", c.Permissions.Sub.Deny)
	}
	if !c.Tags.Contains(RoleViewer) {
		t.Errorf("roles should be tags in the token: %v", c.Tags)
	}
	if got := PermissionsFromClaims(c); got == nil || len(got.PublishAllow) != len(perms.PublishAllow)+len(OwnPublishSubjects(agent.PublicKey)) {
		t.Errorf("PermissionsFromClaims = %+v", got)
	}

	u, _, err := NewUser(&UserConfig{Email: "p@test.local", AccountID: accountID, Permissions: &NATSPermissions{PublishAllow: []string{"x.>"}}}, kp)
	if err != nil {
		t.Fatal(err)
	}
	if c := decode(t, mint(t, &u.UserBase, kp)); len(c.Permissions.Pub.Allow) != 1+len(OwnPublishSubjects(u.PublicKey)) {
		t.Errorf("user permissions %v", c.Permissions.Pub.Allow)
	}
}

func TestReissue(t *testing.T) {
	kp := accountKey(t)
	accountID, _ := kp.PublicKey()
	agent, err := NewAgent(&UserConfig{HostID: "h1", Hostname: "host1", AccountID: accountID}, kp)
	if err != nil {
		t.Fatal(err)
	}
	pk := agent.PublicKey
	agent.Token = "a stored token of an earlier version"
	agent.Roles = []string{RoleAdministrator}
	agent.Permissions = ReadOnlyAPIPermissions("admin_service")
	if err := agent.Reissue(kp); err != nil {
		t.Fatal(err)
	}
	if agent.Token != "" || agent.PublicKey != pk {
		t.Error("reissue keeps the key and no token")
	}
	if agent.Claims.Subject != pk || agent.Claims.Issuer != accountID || !agent.Claims.Tags.Contains(RoleAdministrator) || len(agent.Claims.Permissions.Pub.Allow) == 0 {
		t.Errorf("reissued claims %+v", agent.Claims)
	}
	if _, err := ValidateUserToken(mint(t, &agent.UserBase, kp), accountID); err != nil {
		t.Errorf("reissued token invalid: %v", err)
	}
	if err := (&UserBase{}).Reissue(kp); err == nil {
		t.Error("reissue without a key should fail")
	}
}

func TestAgentSessionPermissions(t *testing.T) {
	if AgentSessionPermissions(nil) != nil {
		t.Fatal("an unrestricted agent stays unrestricted")
	}
	if AgentSessionPermissions(&NATSPermissions{}) != nil {
		t.Fatal("empty permissions stay unrestricted")
	}
	in := &NATSPermissions{PublishAllow: []string{"_INBOX.>", "api.x.GET.>"}, SubscribeAllow: []string{"_INBOX.>"}, PublishDeny: []string{"a.>"}}
	out := AgentSessionPermissions(in)
	want := func(list []string, s string) {
		t.Helper()
		for _, have := range list {
			if have == s {
				return
			}
		}
		t.Fatalf("%v lacks %s", list, s)
	}
	want(out.PublishAllow, "api.admin_service.GET.agents")
	want(out.PublishAllow, "api.x.GET.>")
	want(out.SubscribeAllow, "secrets.rotated.>")
	if len(out.SubscribeAllow) != 2 {
		t.Fatalf("no duplicates: %v", out.SubscribeAllow)
	}
	if len(in.PublishAllow) != 2 {
		t.Fatal("the input is not changed")
	}
	if len(out.PublishDeny) != 1 {
		t.Fatal("deny lists are kept")
	}
	// Only publish restricted: subscribe stays open.
	out = AgentSessionPermissions(&NATSPermissions{PublishAllow: []string{"x"}})
	if len(out.SubscribeAllow) != 0 {
		t.Fatalf("subscribe stays unrestricted: %v", out.SubscribeAllow)
	}
}

func TestIssueTokenExpires(t *testing.T) {
	kp := accountKey(t)
	agent, err := NewAgent(&UserConfig{AccountID: "A", HostID: "h", Roles: []string{RoleUser}}, kp)
	if err != nil {
		t.Fatal(err)
	}
	stored := agent.Token
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	tok, err := agent.IssueToken(kp, &NATSPermissions{PublishAllow: []string{"x"}}, exp)
	if err != nil {
		t.Fatal(err)
	}
	if agent.Token != stored {
		t.Fatal("the stored token is not replaced")
	}
	claims, err := jwt.DecodeUserClaims(tok)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Expires != exp.Unix() || claims.Subject != agent.PublicKey {
		t.Fatalf("expires %d subject %s", claims.Expires, claims.Subject)
	}
	if !claims.Tags.Contains(RoleUser) || !slices.Equal([]string(claims.Permissions.Pub.Allow), OwnPublishAllow([]string{"x"}, agent.PublicKey)) {
		t.Fatal("roles and permissions are carried")
	}
}

func TestAgentSessionPermissionsFor(t *testing.T) {
	const pk = "UAGENTKEY"
	if AgentSessionPermissionsFor(nil, pk) != nil {
		t.Fatal("an unrestricted agent stays unrestricted")
	}
	out := AgentSessionPermissionsFor(&NATSPermissions{PublishAllow: []string{"api.brian.>"}, SubscribeAllow: []string{"jobs.>", "_INBOX.>"}}, pk)
	for _, s := range append(BaselinePublishSubjects(), "api.admin_service.GET.agents", "api.brian.>") {
		if !slices.Contains(out.PublishAllow, s) {
			t.Fatalf("publish allow %v lacks %s", out.PublishAllow, s)
		}
	}
	for _, s := range []string{"jobs.>", "secrets.rotated.>", "_INBOX." + pk + ".>", AgentConfigSubject(pk)} {
		if !slices.Contains(out.SubscribeAllow, s) {
			t.Fatalf("subscribe allow %v lacks %s", out.SubscribeAllow, s)
		}
	}
	// Replies come to the agent's own inbox alone, even when the product
	// asked for every inbox.
	if slices.Contains(out.SubscribeAllow, "_INBOX.>") {
		t.Fatalf("subscribe allow %v has every inbox", out.SubscribeAllow)
	}
	if AgentInboxPrefix(pk) != "_INBOX."+pk {
		t.Fatal(AgentInboxPrefix(pk))
	}
	if AgentConfigSubject(pk) != "agents.config."+pk {
		t.Fatal(AgentConfigSubject(pk))
	}
	// Without a subscribe allow list nothing is added there.
	out = AgentSessionPermissionsFor(&NATSPermissions{PublishAllow: []string{"x"}}, pk)
	if len(out.SubscribeAllow) != 0 {
		t.Fatalf("subscribe stays unrestricted: %v", out.SubscribeAllow)
	}
	// Without a key, as AgentSessionPermissions: no config subject.
	out = AgentSessionPermissions(&NATSPermissions{SubscribeAllow: []string{"jobs.>"}})
	if slices.ContainsFunc(out.SubscribeAllow, func(s string) bool { return strings.HasPrefix(s, AgentConfigSubjectPrefix) }) {
		t.Fatalf("a config subject without a key: %v", out.SubscribeAllow)
	}
}

// TestAgentSessionPublishSubjects: an agent's session reaches the admin API
// on exactly the subjects of its own routes, never api.admin_service.>.
func TestAgentSessionPublishSubjects(t *testing.T) {
	want := append(BaselinePublishSubjects(),
		"api.admin_service.GET.agents",
		"api.admin_service.POST.agents",
		"api.admin_service.GET.secrets",
		"api.admin_service.CANCEL",
	)
	if !slices.Equal(AgentSessionPublishSubjects, want) {
		t.Fatalf("AgentSessionPublishSubjects = %v, want %v", AgentSessionPublishSubjects, want)
	}
	out := AgentSessionPermissionsFor(&NATSPermissions{PublishAllow: []string{"api.brian.>"}}, "UAGENTKEY")
	if slices.Contains(out.PublishAllow, "api.admin_service.>") {
		t.Fatalf("publish allow %v has the whole admin API", out.PublishAllow)
	}
}

// TestOwnPublishSubjects: a JWT with a publish allow list publishes logs
// and usage on its own key's subjects alone, whatever log or usage
// subjects its permissions name; one without stays unrestricted.
func TestOwnPublishSubjects(t *testing.T) {
	const pk = "UOWNKEY"
	want := []string{"sys.log.*." + pk, "sys.ai.usage.*." + pk, "sys.ai.heartbeat.*." + pk}
	if got := OwnPublishSubjects(pk); !slices.Equal(got, want) {
		t.Fatalf("OwnPublishSubjects = %v, want %v", got, want)
	}
	for _, s := range BaselinePublishSubjects() {
		if strings.HasPrefix(s, "sys.log.") || strings.HasPrefix(s, "sys.ai.") {
			t.Fatalf("the baseline has %s", s)
		}
	}
	got := OwnPublishAllow([]string{"sys.log.>", "api.x.>", "sys.ai.>", "sys.log.admin_server", "sys.ai.usage.gateway.UOTHER", "sys.metrics.>"}, pk)
	if !slices.Equal(got, append([]string{"api.x.>", "sys.metrics.>"}, want...)) {
		t.Fatalf("OwnPublishAllow = %v", got)
	}
	if got := OwnPublishAllow(nil, pk); got != nil {
		t.Fatalf("no restriction stays none: %v", got)
	}
	if got := OwnPublishAllow([]string{"sys.log.>"}, ""); !slices.Equal(got, []string{"sys.log.>"}) {
		t.Fatalf("without a key the list is kept, never emptied: %v", got)
	}

	kp := accountKey(t)
	accountID, _ := kp.PublicKey()
	svc, err := NewService(&UserConfig{Name: "bound", AccountID: accountID, Permissions: &NATSPermissions{PublishAllow: []string{"sys.log.>", "sys.ai.>", "api.y.>"}}}, kp)
	if err != nil {
		t.Fatal(err)
	}
	c := decode(t, mint(t, &svc.UserBase, kp))
	if !slices.Equal([]string(c.Permissions.Pub.Allow), append([]string{"api.y.>"}, OwnPublishSubjects(svc.PublicKey)...)) {
		t.Fatalf("a service's JWT publishes %v", c.Permissions.Pub.Allow)
	}
	out := AgentSessionPermissionsFor(&NATSPermissions{PublishAllow: append(BaselinePublishSubjects(), "sys.log.>", "sys.ai.>")}, pk)
	for _, s := range out.PublishAllow {
		if s == "sys.log.>" || s == "sys.ai.>" {
			t.Fatalf("an agent session publishes %s", s)
		}
	}
	// An agent logs under its own name alone: sys.log.agent.{key}, never a
	// service's name.
	agentWant := []string{AgentLogSubject(pk), "sys.ai.usage.*." + pk, "sys.ai.heartbeat.*." + pk}
	for _, s := range agentWant {
		if !slices.Contains(out.PublishAllow, s) {
			t.Fatalf("an agent session lacks %s: %v", s, out.PublishAllow)
		}
	}
	if slices.Contains(out.PublishAllow, "sys.log.agent") {
		t.Fatalf("an agent session publishes the legacy subject: %v", out.PublishAllow)
	}
	if slices.Contains(out.PublishAllow, "sys.log.*."+pk) {
		t.Fatalf("an agent session logs under any name: %v", out.PublishAllow)
	}
	// Issued, the list stays as narrow (apply binds it again).
	a, err := NewAgent(&UserConfig{HostID: "narrow", AccountID: accountID}, kp)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := a.IssueToken(kp, AgentSessionPermissionsFor(&NATSPermissions{PublishAllow: []string{"api.y.>"}}, a.PublicKey), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pub := []string(decode(t, tok).Permissions.Pub.Allow)
	if !slices.Contains(pub, AgentLogSubject(a.PublicKey)) || slices.Contains(pub, "sys.log.*."+a.PublicKey) {
		t.Fatalf("an agent's JWT publishes %v", pub)
	}
	// A named log subject of another key is dropped like any other.
	if got := OwnPublishAllow([]string{"api.x.>", "sys.log.agent.UOTHER"}, pk); slices.Contains(got, "sys.log.agent.UOTHER") || !slices.Contains(got, "sys.log.*."+pk) {
		t.Fatalf("OwnPublishAllow = %v", got)
	}
}

// TestNewKeepsNoToken: a new user, agent or service has its key, seed and
// claims (issuer filled in) but no stored token.
func TestNewKeepsNoToken(t *testing.T) {
	kp := accountKey(t)
	accountID, _ := kp.PublicKey()
	u, _, err := NewUser(&UserConfig{Email: "n@test.local", AccountID: accountID}, kp)
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAgent(&UserConfig{HostID: "n", AccountID: accountID}, kp)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewService(&UserConfig{Name: "n", AccountID: accountID}, kp)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []*UserBase{&u.UserBase, &a.UserBase, &s.UserBase} {
		if b.Token != "" || b.Seed == "" || b.PublicKey == "" || b.Claims == nil || b.Claims.Issuer != accountID || b.Claims.Subject != b.PublicKey {
			t.Fatalf("new identity %+v", b)
		}
	}
}

// TestUserSessionPermissions: a user's JWT without a publish allow list is
// denied the log and usage subjects; one with a list keeps it (it is bound
// to the key when issued) and nothing is denied in its place.
// TestAUserHearsNoAPIRequests: the requests on api.> carry their caller's
// bearer. Only an administrator's session may subscribe to them; a deny wins
// over a user's own allow list.
func TestAUserHearsNoAPIRequests(t *testing.T) {
	kp, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		roles  []string
		perms  *NATSPermissions
		denied bool
	}{
		{roles: nil, denied: true},
		{roles: []string{RoleUser}, denied: true},
		{roles: []string{RoleViewer}, perms: &NATSPermissions{SubscribeAllow: []string{">"}}, denied: true},
		{roles: []string{RoleAdministrator}},
		{roles: []string{"administrators"}},
	} {
		u, _, err := NewUser(&UserConfig{Email: "u@example.com", Roles: tc.roles, Permissions: tc.perms}, kp)
		if err != nil {
			t.Fatal(err)
		}
		tok, err := u.MintToken(kp, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains([]string(decode(t, tok).Permissions.Sub.Deny), "api.>"); got != tc.denied {
			t.Errorf("roles %v: api.> denied %v, want %v", tc.roles, got, tc.denied)
		}
	}
}

func TestUserSessionPermissions(t *testing.T) {
	if got := UserSessionPermissions(nil); !slices.Equal(got.PublishDeny, []string{"sys.log.>", "sys.ai.>"}) || got.PublishAllow != nil {
		t.Fatalf("nil: %+v", got)
	}
	if got := UserSessionPermissions(&NATSPermissions{PublishDeny: []string{"x.>"}, SubscribeAllow: []string{"a"}}); !slices.Equal(got.PublishDeny, []string{"x.>", "sys.log.>", "sys.ai.>"}) || !slices.Equal(got.SubscribeAllow, []string{"a"}) {
		t.Fatalf("deny kept: %+v", got)
	}
	if got := UserSessionPermissions(&NATSPermissions{PublishAllow: []string{"api.x.>"}}); !slices.Equal(got.PublishAllow, []string{"api.x.>"}) || len(got.PublishDeny) != 0 {
		t.Fatalf("an allow list: %+v", got)
	}
}
