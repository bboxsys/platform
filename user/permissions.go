package user

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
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

// AccessVersion is the version of what a user JWT lets its holder do: the
// lowercase hex SHA-256 of its roles and its NATS permissions, in any order.
// The issue time, the expiry and everything else are no part of it, so a
// renewal that changes no right keeps it. The admin answers an agent the
// version of the JWT it would issue now, and the agent compares it with its
// own JWT's: both compute it here, and a change of the form makes each agent
// of the other release renew once more. "" is no claims.
func AccessVersion(claims *jwt.UserClaims) string {
	if claims == nil {
		return ""
	}
	h := sha256.New()
	for _, list := range [][]string{
		claims.Tags,
		claims.Permissions.Pub.Allow, claims.Permissions.Pub.Deny,
		claims.Permissions.Sub.Allow, claims.Permissions.Sub.Deny,
	} {
		list = slices.Clone(list)
		slices.Sort(list)
		list = slices.Compact(list)
		// Counts and lengths keep one list's end apart from the next one's
		// beginning. No JSON: its escapes differ between Go versions.
		fmt.Fprintf(h, "%d\n", len(list))
		for _, s := range list {
			fmt.Fprintf(h, "%d:%s\n", len(s), s)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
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

// MemberPublishSubjects are what a user without the administrator role may
// publish when it has no publish allow list: calls of the API (api.>), the
// messages of a call's body and its pulls (_INBOX.>) and service discovery
// ($SRV.>). The JetStream API ($JS.API.>) is not among them: through it a
// user could have the messages it may not subscribe to read back to its own
// inbox out of a stream.
func MemberPublishSubjects() []string { return []string{"api.>", "_INBOX.>", "$SRV.>"} }

// MemberSessionPermissions returns the permissions written into the JWT of
// a user without the administrator role, with the public key: those of
// UserSessionPermissions, and
//
//   - it subscribes to its own inbox (AgentInboxPrefix) and to the subjects
//     its subscribe allow list names, nothing else. A subject of the list
//     that takes in the inboxes of others (_INBOX.>, >, *.>) is left out,
//     since NATS cannot allow it without them; UserSubscribeDeny holds
//     whatever the list says.
//   - it publishes on MemberPublishSubjects, or on its own publish allow
//     list, as an administrator wrote it, when it has one.
func MemberSessionPermissions(p *NATSPermissions, publicKey string) *NATSPermissions {
	out := UserSessionPermissions(p)
	if len(out.PublishAllow) == 0 {
		out.PublishAllow = MemberPublishSubjects()
	}
	own := AgentInboxPrefix(publicKey) + ".>"
	allow := []string{own}
	for _, s := range out.SubscribeAllow {
		if !reachesInboxes(s) {
			allow = appendMissing(allow, s)
		}
	}
	out.SubscribeAllow = allow
	out.SubscribeDeny = appendMissing(out.SubscribeDeny, UserSubscribeDeny()...)
	return out
}

// reachesInboxes reports whether a subscribe subject, which may name a queue
// group after a space, matches subjects under _INBOX.
func reachesInboxes(subject string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(subject), " ")
	first, _, _ = strings.Cut(first, ".")
	return first == "_INBOX" || first == "*" || first == ">"
}

// inboxSubject reports whether a subscribe subject, which may name a queue
// group after a space, is under _INBOX: _INBOX.>, _INBOX.*.> or the inbox of
// another identity.
func inboxSubject(subject string) bool {
	first, _, _ := strings.Cut(strings.TrimSpace(subject), " ")
	first, _, _ = strings.Cut(first, ".")
	return first == "_INBOX"
}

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
// agents/me/config), POST agents (agents/renew, agents/me/status) and GET
// secrets (secrets/{name}/value), and the admin's cancel subject, so that a
// call the agent leaves ends on the admin too. A natsapi subject carries
// only the first path segment, so these also reach GET and POST
// /api/v1/agents, which the admin's wrappers close to agents.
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
// key: no inbox or config notice subject is named, and an agent with no
// permissions stays unrestricted. A JWT is issued with
// AgentSessionPermissionsFor.
func AgentSessionPermissions(p *NATSPermissions) *NATSPermissions {
	return AgentSessionPermissionsFor(p, "")
}

// MachinePublishSubjects are what an agent, or the holder of a service's
// credentials file, may publish when it has no publish allow list of its
// own: what a user without the administrator role may (MemberPublishSubjects:
// calls of the API, the messages of a call and service discovery) and its
// store metrics. Its log and usage subjects are added bound to its key when
// the JWT is issued (OwnPublishAllow). The JetStream API is not among them,
// for the reason MemberPublishSubjects gives.
func MachinePublishSubjects() []string {
	return append(MemberPublishSubjects(), "sys.metrics.>")
}

// AgentSessionPermissionsFor returns the permissions written into the JWT
// that pairing, sign-in, registration or renewal issues to the agent with
// the public key. The JWT always has both allow lists, so an agent hears
// its own messages and no other client's:
//
//   - it publishes on its own publish allow list, or on
//     MachinePublishSubjects when it has none, with
//     AgentSessionPublishSubjects added and its log and usage subjects bound
//     to the key, its logs to AgentLogSubject alone (OwnPublishAllow);
//   - it subscribes to its own subscribe allow list (without any subject under
//     _INBOX, which would take in the replies sent to other clients of its
//     account),
//     with secrets.rotated.>, its own inbox (AgentInboxPrefix) and
//     AgentConfigSubject(publicKey) added. An agent without a list
//     subscribes to those three alone.
//
// Deny lists are kept as they are. An administrator who means an agent to
// use every subject writes ">" in its lists. Without a public key (""), as
// AgentSessionPermissions calls it, no inbox or config subject can be named:
// the session subjects are added to the lists that exist, and an agent with
// no permissions stays unrestricted.
func AgentSessionPermissionsFor(p *NATSPermissions, publicKey string) *NATSPermissions {
	if publicKey == "" && p.IsEmpty() {
		return nil
	}
	out := &NATSPermissions{}
	if p != nil {
		out = &NATSPermissions{
			PublishAllow:   append([]string(nil), p.PublishAllow...),
			PublishDeny:    append([]string(nil), p.PublishDeny...),
			SubscribeAllow: append([]string(nil), p.SubscribeAllow...),
			SubscribeDeny:  append([]string(nil), p.SubscribeDeny...),
		}
	}
	if publicKey == "" {
		if len(out.PublishAllow) > 0 {
			out.PublishAllow = appendMissing(out.PublishAllow, AgentSessionPublishSubjects...)
		}
		if len(out.SubscribeAllow) > 0 {
			out.SubscribeAllow = appendMissing(out.SubscribeAllow, AgentSessionSubscribeSubjects...)
		}
		return out
	}
	if len(out.PublishAllow) == 0 {
		out.PublishAllow = MachinePublishSubjects()
	}
	allow := appendMissing(out.PublishAllow, AgentSessionPublishSubjects...)
	out.PublishAllow = OwnPublishAllow(appendMissing(allow, AgentLogSubject(publicKey)), publicKey)
	// Replies come to the agent's own inbox alone: with the whole of
	// _INBOX.> it could read the replies sent to every other client of its
	// account.
	kept := out.SubscribeAllow[:0]
	for _, s := range out.SubscribeAllow {
		if !inboxSubject(s) {
			kept = append(kept, s)
		}
	}
	out.SubscribeAllow = appendMissing(kept, "secrets.rotated.>", AgentInboxPrefix(publicKey)+".>", AgentConfigSubject(publicKey))
	return out
}

// ServiceFilePermissions returns the permissions written into the JWT of a
// service's credentials file (POST /api/v1/services/{id}/credentials), for
// the service with the public key and the name. The file leaves the
// process, so its JWT always has both allow lists:
//
//   - it publishes on the service's own publish allow list, or on
//     MachinePublishSubjects when it has none, its log and usage subjects
//     bound to the key (OwnPublishAllow);
//   - it subscribes to the service's own subscribe allow list (without
//     any subject under _INBOX), or, when it has none, to the API of its own name
//     (api.{name}.>, with its cancel subject) and service discovery
//     ($SRV.>), and always to its own inbox (AgentInboxPrefix).
//
// A name that is not one subject token serves no API. Deny lists are kept.
// The JWT a service session mints inside the admin's process
// (AdminServer.NewServiceSession) is not this one: it carries the service's
// permissions as they are written.
func ServiceFilePermissions(p *NATSPermissions, publicKey, name string) *NATSPermissions {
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
		out.PublishAllow = MachinePublishSubjects()
	}
	if len(out.SubscribeAllow) == 0 {
		if subjectToken(name) {
			out.SubscribeAllow = append(out.SubscribeAllow, "api."+name+".>")
		}
		out.SubscribeAllow = append(out.SubscribeAllow, "$SRV.>")
	}
	kept := out.SubscribeAllow[:0]
	for _, s := range out.SubscribeAllow {
		if !inboxSubject(s) {
			kept = append(kept, s)
		}
	}
	out.SubscribeAllow = appendMissing(kept, AgentInboxPrefix(publicKey)+".>")
	return out
}

// ServiceProcessPermissions returns the permissions written into the JWT of a
// service that runs in a process of its own (docs/INSTALLATION.md), for the
// service with the public key and the name. They are ServiceFilePermissions
// of the lists the host names for it, and two things are stricter, since the
// host means what it wrote:
//
//   - lists that are given (p is not nil) with an empty publish allow list
//     publish the identity's own log and usage subjects and nothing else,
//     never MachinePublishSubjects;
//   - a subscribe subject that takes in the inboxes of others (_INBOX.>, >,
//     *.>) is left out, since NATS cannot allow it without them. Its own
//     inbox (AgentInboxPrefix) is always among its subjects.
//
// Nil is the default lists of ServiceFilePermissions.
func ServiceProcessPermissions(p *NATSPermissions, publicKey, name string) *NATSPermissions {
	out := ServiceFilePermissions(p, publicKey, name)
	if p != nil && len(p.PublishAllow) == 0 {
		out.PublishAllow = OwnPublishSubjects(publicKey)
	}
	allow := []string{AgentInboxPrefix(publicKey) + ".>"}
	for _, s := range out.SubscribeAllow {
		if !reachesInboxes(s) {
			allow = append(allow, s)
		}
	}
	out.SubscribeAllow = allow
	return out
}

// subjectToken reports whether s is one literal token of a NATS subject.
func subjectToken(s string) bool {
	return s != "" && !strings.ContainsAny(s, ".*> \t\r\n")
}

// AgentInboxPrefix is the inbox prefix of the agent, the user or the
// holder of a service's credentials file with the public key: its
// connections ask for replies under it (messenger.ClientOptions
// InboxPrefix), and its JWT allows only that inbox
// (AgentSessionPermissionsFor, MemberSessionPermissions,
// ServiceFilePermissions).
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
