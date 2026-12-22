package user

import (
	"strings"

	"github.com/bboxsys/platform/natsapi"
	"github.com/nats-io/jwt/v2"
)

// NATSPermissions restricts what a NATS identity (user, agent, or service)
// may publish and subscribe to. The NATS server enforces them from the
// user JWT. A nil or empty value leaves the identity unrestricted, as every
// identity issued before permissions existed is.
//
// Once an allow list is set, everything not listed is denied, so a
// restricted identity must still be allowed the subjects every agent and
// service relies on; see BaselinePublishSubjects.
type NATSPermissions struct {
	PublishAllow   []string `json:"publish_allow,omitempty"`
	PublishDeny    []string `json:"publish_deny,omitempty"`
	SubscribeAllow []string `json:"subscribe_allow,omitempty"`
	SubscribeDeny  []string `json:"subscribe_deny,omitempty"`
}

// IsEmpty reports whether the permissions restrict nothing.
func (p *NATSPermissions) IsEmpty() bool {
	return p == nil || (len(p.PublishAllow) == 0 && len(p.PublishDeny) == 0 &&
		len(p.SubscribeAllow) == 0 && len(p.SubscribeDeny) == 0)
}

// apply copies the permissions onto the claims. Empty permissions leave the
// claims untouched. A publish allow list is bound to the identity the
// claims are for (claims.Subject): its log and usage subjects are its own
// alone (OwnPublishAllow).
func (p *NATSPermissions) apply(claims *jwt.UserClaims) {
	if p.IsEmpty() || claims == nil {
		return
	}
	claims.Permissions.Pub.Allow = append(jwt.StringList(nil), OwnPublishAllow(p.PublishAllow, claims.Subject)...)
	claims.Permissions.Pub.Deny = append(jwt.StringList(nil), p.PublishDeny...)
	claims.Permissions.Sub.Allow = append(jwt.StringList(nil), p.SubscribeAllow...)
	claims.Permissions.Sub.Deny = append(jwt.StringList(nil), p.SubscribeDeny...)
}

// PermissionsFromClaims reads the permissions back out of a user JWT's
// claims; nil when the claims restrict nothing.
func PermissionsFromClaims(claims *jwt.UserClaims) *NATSPermissions {
	if claims == nil {
		return nil
	}
	p := &NATSPermissions{
		PublishAllow:   append([]string(nil), claims.Permissions.Pub.Allow...),
		PublishDeny:    append([]string(nil), claims.Permissions.Pub.Deny...),
		SubscribeAllow: append([]string(nil), claims.Permissions.Sub.Allow...),
		SubscribeDeny:  append([]string(nil), claims.Permissions.Sub.Deny...),
	}
	if p.IsEmpty() {
		return nil
	}
	return p
}

// APIMethods are the HTTP methods a service answers over NATS, in the
// subject scheme api.{service}.{METHOD}.{resource} of package natsapi: a
// copy of natsapi.Methods.
var APIMethods = append([]string(nil), natsapi.Methods...)

// APIPublishSubjects returns the publish subjects that let an identity call
// the named service's API over NATS with the given methods (all methods
// when none are given): api.{service}.{METHOD}.>.
func APIPublishSubjects(service string, methods ...string) []string {
	if len(methods) == 0 {
		methods = APIMethods
	}
	subjects := make([]string, 0, len(methods))
	for _, m := range methods {
		subjects = append(subjects, "api."+service+"."+m+".>")
	}
	return subjects
}

// BaselinePublishSubjects returns the subjects every agent or service must
// still be allowed to publish once a publish allow list exists: request
// replies and body pulls (_INBOX.>), service discovery ($SRV.>) and its
// store metrics (sys.metrics.>, the prefix of package storemetrics). Its
// logs and AI usage go on subjects that end in its own public key, which
// every JWT with a publish allow list gets (OwnPublishSubjects).
func BaselinePublishSubjects() []string {
	return []string{"_INBOX.>", "$SRV.>", "sys.metrics.>"}
}

// OwnPublishSubjects returns the log and AI usage subjects of the identity
// with the public key: sys.log.{service}.{publicKey},
// sys.ai.usage.{instance}.{publicKey} and
// sys.ai.heartbeat.{instance}.{publicKey} (packages logentry and ai/usage
// write the same strings).
func OwnPublishSubjects(publicKey string) []string {
	return []string{
		"sys.log.*." + publicKey,
		"sys.ai.usage.*." + publicKey,
		"sys.ai.heartbeat.*." + publicKey,
	}
}

// OwnPublishAllow binds a publish allow list to the identity with the
// public key: every subject under sys.log. or sys.ai. goes and
// OwnPublishSubjects(publicKey) comes in their place. A log subject of the
// key's own under one service name (sys.log.{service}.{publicKey}, no
// wildcard) is kept, and then the wildcard log subject is not added: the
// identity logs under that name alone (an agent's, AgentLogSubject). An
// empty list (no restriction) is returned as it is, and so is any list
// with an empty key: removing subjects from it could leave it empty, which
// allows everything.
func OwnPublishAllow(allow []string, publicKey string) []string {
	if len(allow) == 0 || publicKey == "" {
		return allow
	}
	out := make([]string, 0, len(allow)+4)
	narrowed := false
	for _, s := range allow {
		if ownNamedLogSubject(s, publicKey) {
			narrowed = true
			out = appendMissing(out, s)
			continue
		}
		if strings.HasPrefix(s, "sys.log.") || strings.HasPrefix(s, "sys.ai.") {
			continue
		}
		out = append(out, s)
	}
	for _, s := range OwnPublishSubjects(publicKey) {
		if narrowed && s == "sys.log.*."+publicKey {
			continue
		}
		out = appendMissing(out, s)
	}
	return out
}

// ownNamedLogSubject reports whether s is sys.log.{service}.{publicKey}
// with a service name and no wildcard.
func ownNamedLogSubject(s, publicKey string) bool {
	rest, ok := strings.CutPrefix(s, "sys.log.")
	if !ok {
		return false
	}
	name, key, ok := strings.Cut(rest, ".")
	return ok && key == publicKey && name != "" && name != "*" && name != ">" && !strings.ContainsAny(name, "*> \t")
}

// AgentLogService is the service name an agent logs under (package host's
// LogService), and AgentLogSubject the one log subject a restricted
// agent's session JWT allows: it cannot log under a service's name.
const AgentLogService = "agent"

// AgentLogSubject is sys.log.agent.{publicKey}.
func AgentLogSubject(publicKey string) string { return "sys.log." + AgentLogService + "." + publicKey }

// UserPublishDeny are the subjects a user's JWT is denied when it has no
// publish allow list: the log and AI usage subjects, whose last token names
// the sender. A user publishes no logs or usage, and with these denied it
// cannot publish under another identity's key either.
func UserPublishDeny() []string { return []string{"sys.log.>", "sys.ai.>"} }

// UserSubscribeDeny are the subjects the JWT of a user without the
// administrator role is denied to subscribe to: the API's requests
// (api.{service}.{METHOD}.{resource}, package natsapi), which carry the
// bearer of whoever makes them. A user calls the API and never serves it, so
// one who listens there could only collect the tokens of others.
func UserSubscribeDeny() []string { return []string{"api.>"} }

// UserSessionPermissions returns the permissions written into a user's
// JWT: its own, and when they have no publish allow list (nil included),
// UserPublishDeny added to the publish deny list. A list that exists is
// bound to the user's key when the JWT is issued (OwnPublishAllow).
func UserSessionPermissions(p *NATSPermissions) *NATSPermissions {
	out := &NATSPermissions{}
	if p != nil {
		out = &NATSPermissions{
			PublishAllow:   append([]string(nil), p.PublishAllow...),
			PublishDeny:    append([]string(nil), p.PublishDeny...),
			SubscribeAllow: append([]string(nil), p.SubscribeAllow...),
			SubscribeDeny:  append([]string(nil), p.SubscribeDeny...),
		}
	}
	if len(out.PublishAllow) == 0 {
		out.PublishDeny = appendMissing(out.PublishDeny, UserPublishDeny()...)
	}
	return out
}

// ReadOnlyAPIPermissions returns permissions that let an identity read
// (GET and HEAD) the named services over NATS and nothing else, on top of
// the baseline subjects, with each service's cancel subject so that a read
// the caller leaves ends on the service too.
func ReadOnlyAPIPermissions(services ...string) *NATSPermissions {
	allow := BaselinePublishSubjects()
	for _, s := range services {
		allow = append(allow, APIPublishSubjects(s, "GET", "HEAD")...)
		allow = append(allow, natsapi.CancelSubject(s))
	}
	return &NATSPermissions{PublishAllow: allow}
}

// Subjects an agent session needs beyond its own permissions: rotation
// notices and replies to subscribe to, and the baseline every agent
// publishes on (its logs, request replies and body pulls) with the three
// admin API subjects an agent's own routes need
// (docs/AGENT_PAIRING_AND_SECRETS.md): GET agents (agents/me/secrets,
// agents/me/config), POST agents (agents/renew) and GET secrets
// (secrets/{name}/value), and the admin's cancel subject, so that a call
// the agent leaves ends on the admin too. A natsapi subject carries only
// the first path segment, so these also reach GET and POST /api/v1/agents,
// which the admin's wrappers close to agents.
var (
	AgentSessionSubscribeSubjects = []string{"secrets.rotated.>", "_INBOX.>"}
	AgentSessionPublishSubjects   = append(BaselinePublishSubjects(),
		"api.admin_service.GET.agents",
		"api.admin_service.POST.agents",
		"api.admin_service.GET.secrets",
		natsapi.CancelSubject("admin_service"),
	)
)

// AgentConfigSubjectPrefix prefixes the notice that a managed agent's
// product section changed: agents.config.{publicKey}, empty, in the
// agent's account.
const AgentConfigSubjectPrefix = "agents.config."

// AgentConfigSubject is the config notice subject of the agent with the
// public key.
func AgentConfigSubject(publicKey string) string { return AgentConfigSubjectPrefix + publicKey }

// AgentSessionPermissions is AgentSessionPermissionsFor without a public
// key: no config notice subject is added.
func AgentSessionPermissions(p *NATSPermissions) *NATSPermissions {
	return AgentSessionPermissionsFor(p, "")
}

// AgentSessionPermissionsFor returns the permissions written into the JWT
// that pairing, sign-in or renewal issues to the agent with the public
// key: the agent's own, with AgentSessionPublishSubjects added to a
// publish allow list that exists and its log and usage subjects bound to
// the key, its logs to AgentLogSubject alone (OwnPublishAllow), and AgentSessionSubscribeSubjects and
// AgentConfigSubject(publicKey) (when publicKey is set) to a subscribe
// allow list that exists. An unrestricted agent (nil or empty) stays
// unrestricted, since it may use those subjects already. Deny lists are
// kept as they are.
func AgentSessionPermissionsFor(p *NATSPermissions, publicKey string) *NATSPermissions {
	if p.IsEmpty() {
		return nil
	}
	out := &NATSPermissions{
		PublishAllow:   append([]string(nil), p.PublishAllow...),
		PublishDeny:    append([]string(nil), p.PublishDeny...),
		SubscribeAllow: append([]string(nil), p.SubscribeAllow...),
		SubscribeDeny:  append([]string(nil), p.SubscribeDeny...),
	}
	if len(out.PublishAllow) > 0 {
		allow := appendMissing(out.PublishAllow, AgentSessionPublishSubjects...)
		if publicKey != "" {
			allow = appendMissing(allow, AgentLogSubject(publicKey))
		}
		out.PublishAllow = OwnPublishAllow(allow, publicKey)
	}
	if len(out.SubscribeAllow) > 0 {
		if publicKey == "" {
			out.SubscribeAllow = appendMissing(out.SubscribeAllow, AgentSessionSubscribeSubjects...)
		} else {
			// Replies come to the agent's own inbox alone: with the whole
			// of _INBOX.> it could read the replies sent to every other
			// client of its account.
			kept := out.SubscribeAllow[:0]
			for _, s := range out.SubscribeAllow {
				if s != "_INBOX.>" {
					kept = append(kept, s)
				}
			}
			out.SubscribeAllow = appendMissing(kept, "secrets.rotated.>", AgentInboxPrefix(publicKey)+".>", AgentConfigSubject(publicKey))
		}
	}
	return out
}

// AgentInboxPrefix is the inbox prefix of the agent with the public key:
// its connections ask for replies under it (messenger.ClientOptions
// InboxPrefix), and a JWT that restricts subscribing allows only that
// inbox (AgentSessionPermissionsFor).
func AgentInboxPrefix(publicKey string) string { return "_INBOX." + publicKey }

func appendMissing(list []string, subjects ...string) []string {
	for _, s := range subjects {
		found := false
		for _, have := range list {
			if have == s {
				found = true
				break
			}
		}
		if !found {
			list = append(list, s)
		}
	}
	return list
}
