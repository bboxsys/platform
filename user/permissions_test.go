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
		"sys.log.>":                true,
		"sys.metrics.>":            true,
		"sys.ai.>":                 true,
		"api.admin_service.GET.>":  true,
		"api.admin_service.HEAD.>": true,
		"api.media_service.GET.>":  true,
		"api.media_service.HEAD.>": true,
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
	if c := decode(t, svc.Token); len(c.Permissions.Pub.Allow) != 0 || len(c.Permissions.Sub.Allow) != 0 {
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
	c := decode(t, agent.Token)
	if len(c.Permissions.Pub.Allow) != len(perms.PublishAllow) {
		t.Errorf("pub allow %v", c.Permissions.Pub.Allow)
	}
	if len(c.Permissions.Sub.Deny) != 1 || c.Permissions.Sub.Deny[0] != "secret.>" {
		t.Errorf("sub deny %v", c.Permissions.Sub.Deny)
	}
	if !c.Tags.Contains(RoleViewer) {
		t.Errorf("roles should be tags in the token: %v", c.Tags)
	}
	if got := PermissionsFromClaims(c); got == nil || len(got.PublishAllow) != len(perms.PublishAllow) {
		t.Errorf("PermissionsFromClaims = %+v", got)
	}

	u, _, err := NewUser(&UserConfig{Email: "p@test.local", AccountID: accountID, Permissions: &NATSPermissions{PublishAllow: []string{"x.>"}}}, kp)
	if err != nil {
		t.Fatal(err)
	}
	if c := decode(t, u.Token); len(c.Permissions.Pub.Allow) != 1 {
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
	oldToken, pk := agent.Token, agent.PublicKey
	agent.Roles = []string{RoleAdministrator}
	agent.Permissions = ReadOnlyAPIPermissions("admin_service")
	if err := agent.Reissue(kp); err != nil {
		t.Fatal(err)
	}
	if agent.Token == oldToken || agent.PublicKey != pk {
		t.Error("reissue must change the token and keep the key")
	}
	c := decode(t, agent.Token)
	if c.Subject != pk || !c.Tags.Contains(RoleAdministrator) || len(c.Permissions.Pub.Allow) == 0 {
		t.Errorf("reissued claims %+v", c)
	}
	if _, err := ValidateUserToken(agent.Token, accountID); err != nil {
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
	if !claims.Tags.Contains(RoleUser) || len(claims.Permissions.Pub.Allow) != 1 {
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
	)
	if !slices.Equal(AgentSessionPublishSubjects, want) {
		t.Fatalf("AgentSessionPublishSubjects = %v, want %v", AgentSessionPublishSubjects, want)
	}
	out := AgentSessionPermissionsFor(&NATSPermissions{PublishAllow: []string{"api.brian.>"}}, "UAGENTKEY")
	if slices.Contains(out.PublishAllow, "api.admin_service.>") {
		t.Fatalf("publish allow %v has the whole admin API", out.PublishAllow)
	}
}
