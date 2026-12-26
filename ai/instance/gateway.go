package instance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/bboxsys/platform/ai"
	"github.com/bboxsys/platform/ai/anthropic"
	"github.com/bboxsys/platform/ai/openai"
	"github.com/bboxsys/platform/logger"
)

// The types of a gateway alias the assistant can call (GatewayAlias.Type),
// as the gateway names them (ai/gateway TypeMessages and TypeChat).
const (
	// GatewayMessages is an alias of the gateway's POST /v1/messages, the
	// Anthropic Messages API passed through; the assistant calls it with
	// the anthropic provider in gateway mode (anthropic.Options.GatewayToken).
	GatewayMessages = "messages"
	// GatewayChat is an alias of the gateway's POST /v1/chat/completions,
	// the OpenAI chat completions API passed through (any model an
	// openai_compatible, bedrock or vertex upstream serves); the assistant
	// calls it with the openai provider in gateway mode
	// (openai.Options.GatewayToken).
	GatewayChat = "chat"
)

// GatewayAlias is one alias of the model gateway the assistant offers.
type GatewayAlias struct {
	// Name is the alias as the gateway names it; the model credential the
	// assistant offers for it has this name and this model.
	Name string
	// Type is GatewayMessages (also when empty) or GatewayChat.
	Type string
}

// ModelGateway sends the assistant's model calls through the platform's
// model gateway (ai/gateway) instead of with a model credential: the
// model is a gateway alias, the bearer a platform identity token the
// gateway checks against its grants, and the gateway holds the provider
// key and records each call with its cost. A messages alias is called on
// the gateway's POST /v1/messages (the Anthropic Messages API passed
// through), a chat alias on its POST /v1/chat/completions (the OpenAI
// chat completions API passed through, tools and streaming included).
//
// The assistant offers one model credential per alias (Alias first, then
// Offered, then Aliases), each named and modelled after its alias with
// provider ai.ProviderGateway, so a session can be started on any of them
// or switched between them. A session's provider kind is the wire format
// of its history: a messages alias is "anthropic", like a vault anthropic
// credential, and a chat alias "openai_compat", like a vault openai_compat
// credential, so a conversation switches between those and only those.
//
// Without OfferCredentials the gateway is all there is: no model
// credential is read, and a session that names no offered alias (one
// created with a vault credential, or with GatewayCredentialName before
// there was a choice) goes on with the gateway's default (see
// legacyAlias). With OfferCredentials the model credentials of
// Options.Credentials are offered beside the aliases; see
// gatewayCredentials for how names resolve. Either way embedding, rerank
// and MCP server credentials come from Options.Credentials, and the
// credential test still tests the vault's.
//
// The token goes to URL and nowhere else: the provider of a gateway alias
// is built from URL and an offered alias alone, whatever credential it is
// handed, and a model credential of Options.Credentials whose provider is
// ai.ProviderGateway is never offered or resolved. With Accounts, all of
// this is for the callers of the accounts it accepts; a caller of any
// other has the model credentials of Options.Credentials and no gateway,
// with OfferCredentials on or off.
type ModelGateway struct {
	// URL is the gateway's /v1 base, for example
	// https://gateway.example.com:9930/v1; the assistant posts to
	// {URL}/messages or {URL}/chat/completions. Required.
	URL string
	// Alias is the default model when set: a gateway alias, named after
	// the model it serves (for example claude-opus-5-5). Its type is its
	// entry's in Offered, else in what More answers, else
	// GatewayMessages. Without it the default is
	// the default model credential of Options.Credentials with
	// OfferCredentials, else the first alias offered. At least one of
	// Alias, Offered and Aliases names an alias.
	Alias string
	// Offered are the aliases a conversation may choose, with their types
	// (the host grants the assistant's identity each of them). Optional.
	Offered []GatewayAlias
	// Aliases are more messages aliases a conversation may choose: the
	// earlier shape of Offered, kept for hosts that offer messages aliases
	// alone. Optional.
	Aliases []string
	// More, when set, adds the aliases it answers after Offered and
	// Aliases, asked again at every listing and every resolution: for a
	// host whose gateway's aliases change while it runs (the gateway's
	// console aliases), so a new one is offered without a restart. Only
	// messages and chat aliases are taken; the host grants the
	// assistant's identity each of them. It must be quick and must not
	// block. Optional.
	More func() []GatewayAlias
	// OfferCredentials offers the model credentials of Options.Credentials
	// (the vault's, in the admin) beside the aliases, so a conversation can
	// use either. Off: the aliases alone, and no model credential is read,
	// for the accounts the gateway is offered to; a caller of an account
	// Accounts refuses has the model credentials either way.
	OfferCredentials bool
	// Token returns the bearer of one request: the identity token the
	// gateway authenticates and grants. It is called for every request,
	// so a renewed token is used from the next request on. It must not
	// block for long, and its error must not carry a token. Required.
	Token func(ctx context.Context) (string, error)
	// HTTPClient sends the requests; its transport carries the TLS roots
	// the gateway's certificate is checked against. Nil uses the system
	// roots. Timeouts are the run's, through the context.
	HTTPClient *http.Client
	// Remote says the gateway belongs to another deployment
	// (RemoteGateway sets it): the cost the gateway answers for each call
	// stays on this deployment's run records. Off, the run records leave
	// the cost to the gateway's own, which this deployment's usage store
	// holds too. Either way the cost is read from the answers, so the
	// instance's budgets (Options.Budgets) hold it.
	Remote bool
	// Accounts, when set, says for which accounts' callers the gateway's
	// aliases are offered and resolved: a caller of another account is
	// answered as if there were no gateway (the host's model credentials
	// alone, whatever OfferCredentials says), so the host's own bearer for
	// the gateway is never spent for an account it was not meant for. Nil
	// offers them to every account. It is asked at every resolution and
	// every listing, so a change holds from the next run on, and with the
	// caller's account id as it is, "" for a caller without one. It must be
	// quick and safe for concurrent use.
	Accounts func(accountID string) bool
	// Attribution names the caller of each run to the gateway
	// (ai.GatewayCallerHeaders: the account, the caller and the session),
	// which records them on the call. Off by default: they are this
	// deployment's ids, and a gateway of another deployment is another
	// party.
	Attribution bool
}

// GatewayCredentialName was the Name of the gateway's one model
// credential before a conversation could choose among aliases; sessions
// that carry it go on with the gateway's default (legacyAlias). It is
// reserved: a model credential of that name in Options.Credentials is
// never offered beside the gateway.
const GatewayCredentialName = "gateway"

// offered are the aliases offered, Alias first, then Offered, then
// Aliases, without repeats or empty names.
func (g *ModelGateway) offered() []GatewayAlias {
	var out []GatewayAlias
	seen := map[string]bool{}
	add := func(a GatewayAlias) {
		if a.Name == "" || seen[a.Name] {
			return
		}
		if a.Type == "" {
			a.Type = GatewayMessages
		}
		seen[a.Name] = true
		out = append(out, a)
	}
	// More is asked once, so the list is one reading of it.
	var more []GatewayAlias
	if g.More != nil {
		for _, a := range g.More() {
			if a.Type == GatewayMessages || a.Type == GatewayChat {
				more = append(more, a)
			}
		}
	}
	if g.Alias != "" {
		// The default's type is its entry's in Offered, else in More (a
		// gateway that names its aliases itself), else messages.
		a := GatewayAlias{Name: g.Alias}
		found := false
		for _, o := range g.Offered {
			if o.Name == g.Alias {
				a.Type, found = o.Type, true
				break
			}
		}
		for _, m := range more {
			if found {
				break
			}
			if m.Name == g.Alias {
				a.Type, found = m.Type, true
			}
		}
		add(a)
	}
	for _, o := range g.Offered {
		add(o)
	}
	for _, name := range g.Aliases {
		add(GatewayAlias{Name: name, Type: GatewayMessages})
	}
	for _, a := range more {
		add(a)
	}
	return out
}

// lookup returns the offered alias of that name.
func (g *ModelGateway) lookup(name string) (GatewayAlias, bool) {
	if name == "" {
		return GatewayAlias{}, false
	}
	for _, a := range g.offered() {
		if a.Name == name {
			return a, true
		}
	}
	return GatewayAlias{}, false
}

// offeredTo reports whether the aliases are for the callers of an account.
func (g *ModelGateway) offeredTo(accountID string) bool {
	return g.Accounts == nil || g.Accounts(accountID)
}

// legacyAlias is the alias a session goes on with when it names none the
// gateway offers (GatewayCredentialName, an alias since removed, or, in
// the gateway-only mode, a vault credential): Alias, else the first
// messages alias, since such a session was an Anthropic one, else the
// first alias.
func (g *ModelGateway) legacyAlias() GatewayAlias {
	list := g.offered()
	if len(list) == 0 {
		return GatewayAlias{}
	}
	if g.Alias != "" {
		return list[0]
	}
	for _, a := range list {
		if a.Type == GatewayMessages {
			return a
		}
	}
	return list[0]
}

// credential is the model credential of one offered alias: no bearer (the
// provider asks Token for one per request).
func (g *ModelGateway) credential(a GatewayAlias) ai.Credential {
	return ai.Credential{
		Name:         a.Name,
		ResourceType: ai.ResourceTypeModel,
		Provider:     ai.ProviderGateway,
		Endpoint:     g.URL,
		Model:        a.Name,
	}
}

// validate names the field at fault, never its value.
func (g *ModelGateway) validate() error {
	switch {
	case g.URL == "":
		return errors.New("ModelGateway.URL is required")
	case g.Token == nil:
		return errors.New("ModelGateway.Token is required")
	}
	for i, o := range g.Offered {
		switch {
		case o.Name == "":
			return fmt.Errorf("ModelGateway.Offered[%d].Name is required", i)
		case o.Type != "" && o.Type != GatewayMessages && o.Type != GatewayChat:
			return fmt.Errorf("ModelGateway.Offered[%d].Type must be %s or %s", i, GatewayMessages, GatewayChat)
		}
	}
	if len(g.offered()) == 0 && g.More == nil {
		return errors.New("ModelGateway.Alias is required: the gateway offers no alias")
	}
	return nil
}

// factory is the provider factory of the gateway: for a messages alias
// the Anthropic provider in gateway mode (anthropic.Options.GatewayToken)
// with the options the instance gives its own anthropic factory, for a
// chat alias the OpenAI provider in gateway mode
// (openai.Options.GatewayToken). It builds from the gateway's own
// credential for the alias it is handed and refuses an alias the gateway
// does not offer, so the token goes to the configured URL and nowhere
// else, for no alias but those offered. It is not told whose call it is:
// gatewayCredentials keeps it from the accounts Accounts refuses, by never
// answering them a credential of ai.ProviderGateway, the only kind the
// service builds, or takes from its cache, a provider of this factory for.
func (g *ModelGateway) factory(effort string, cacheConversation bool, l *logger.Logger) ai.ProviderFactory {
	// A redirect is not followed: the prompt, and the caller headers of
	// Attribution, go to the configured URL and nowhere a redirect names.
	client := &http.Client{}
	if g.HTTPClient != nil {
		*client = *g.HTTPClient
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	aopts := anthropic.Options{
		Effort:             effort,
		Fallbacks:          true,
		CacheConversation:  cacheConversation,
		HTTPClient:         client,
		GatewayToken:       g.Token,
		GatewayCost:        true,
		GatewayLocal:       !g.Remote,
		GatewayAttribution: g.Attribution,
		Logger:             l,
	}
	oopts := openai.Options{
		Effort:             effort,
		HTTPClient:         client,
		GatewayToken:       g.Token,
		GatewayCost:        true,
		GatewayLocal:       !g.Remote,
		GatewayAttribution: g.Attribution,
		Logger:             l,
	}
	return func(c ai.Credential) (ai.Provider, error) {
		a, ok := g.lookup(c.Model)
		if !ok {
			return nil, errors.New("the model gateway does not offer that alias")
		}
		if a.Type == GatewayChat {
			return openai.New(g.credential(a), oopts)
		}
		return anthropic.New(g.credential(a), aopts)
	}
}

// gatewayCredentials is the service's resolver with a gateway: it answers
// the gateway's model credentials and leaves the other kinds to the
// host's resolver.
//
// Gateway only (OfferCredentials off): every model lookup is an alias,
// the named one when offered, the default for "", and legacyAlias for any
// other name.
//
// Beside the host's credentials (OfferCredentials on), a name resolves in
// this order:
//
//  1. "" is the default: Alias when set, else the host's default model
//     credential, else the first alias offered.
//  2. An offered alias is the gateway's, whatever the host holds: the
//     sessions the gateway-only mode stored name their alias, and they
//     stay on the gateway. A host credential of the same name is not
//     offered and cannot be named; one warning per name says so, naming
//     only the name.
//  3. GatewayCredentialName is legacyAlias.
//  4. A host credential of that name, unless its provider is
//     ai.ProviderGateway: such a credential is never offered or resolved
//     (one warning per name), so no stored credential can point the
//     gateway's token, or the gateway, at anything.
//  5. Any other name, one the host does not hold (an alias since
//     removed, a credential since deleted), goes on with legacyAlias.
//
// A caller of an account ModelGateway.Accounts refuses gets none of the
// above, whatever OfferCredentials says: Model and Models answer what the
// host's resolver answers (hostModel, hostList), a credential named like
// an alias or GatewayCredentialName included, but never one whose provider
// is ai.ProviderGateway. A session such a caller started on an alias
// before the account was refused names a credential the host does not
// hold, so its next message is refused (412, ai.ErrNoCredential) until the
// caller switches it to a credential of theirs. It does not go on with the
// host's default as a removed alias goes on with legacyAlias: that keeps a
// conversation with the same payer, this would move it to another
// provider and another key without anyone choosing it.
type gatewayCredentials struct {
	inner ai.CredentialResolver
	gw    *ModelGateway
	log   *logger.Logger
	// warned are the names already warned of, "shadowed:" or
	// "provider:" before each.
	warned *sync.Map
}

var (
	_ ai.CredentialResolver = gatewayCredentials{}
	_ ai.CredentialLister   = gatewayCredentials{}
	_ ai.RerankResolver     = gatewayCredentials{}
)

// Model resolves a model credential by name; see gatewayCredentials.
func (g gatewayCredentials) Model(ctx context.Context, accountID, userID, name string) (ai.Credential, error) {
	if !g.gw.offeredTo(accountID) {
		return g.hostModel(ctx, accountID, userID, name)
	}
	if a, ok := g.gw.lookup(name); ok {
		return g.gw.credential(a), nil
	}
	if !g.gw.OfferCredentials {
		list := g.gw.offered()
		if len(list) == 0 {
			return ai.Credential{}, ai.ErrNoCredential
		}
		if name == "" {
			return g.gw.credential(list[0]), nil
		}
		// The list is read again here and may have emptied since.
		a := g.gw.legacyAlias()
		if a.Name == "" {
			return ai.Credential{}, ai.ErrNoCredential
		}
		return g.gw.credential(a), nil
	}
	if name == "" {
		return g.defaultCredential(ctx, accountID, userID)
	}
	if a := g.gw.legacyAlias(); name == GatewayCredentialName && a.Name != "" {
		return g.gw.credential(a), nil
	}
	c, err := g.inner.Model(ctx, accountID, userID, name)
	switch {
	case err == nil && g.usable(c):
		return c, nil
	case err != nil && !errors.Is(err, ai.ErrNoCredential):
		return ai.Credential{}, err
	}
	if a := g.gw.legacyAlias(); a.Name != "" {
		return g.gw.credential(a), nil
	}
	return ai.Credential{}, ai.ErrNoCredential
}

// hostModel is Model for a caller the gateway is not offered to: the
// host's answer, unless its provider is ai.ProviderGateway. Such a
// credential is as good as absent: the default is then the next one the
// host lists.
func (g gatewayCredentials) hostModel(ctx context.Context, accountID, userID, name string) (ai.Credential, error) {
	c, err := g.inner.Model(ctx, accountID, userID, name)
	if err != nil {
		return ai.Credential{}, err
	}
	if !g.namesGateway(c) {
		return c, nil
	}
	if _, ok := g.inner.(ai.CredentialLister); ok && name == "" {
		list, err := g.hostList(ctx, accountID, userID)
		if err != nil {
			return ai.Credential{}, err
		}
		if len(list) > 0 {
			return list[0], nil
		}
	}
	return ai.Credential{}, ai.ErrNoCredential
}

// hostList is Models for a caller the gateway is not offered to: what the
// host lists (its default alone when it lists nothing), without the
// credentials whose provider is ai.ProviderGateway.
func (g gatewayCredentials) hostList(ctx context.Context, accountID, userID string) ([]ai.Credential, error) {
	all, err := g.hostAll(ctx, accountID, userID)
	if err != nil {
		return nil, err
	}
	out := make([]ai.Credential, 0, len(all))
	for _, c := range all {
		if !g.namesGateway(c) {
			out = append(out, c)
		}
	}
	return out, nil
}

// hostAll are the host's model credentials as it answers them: its list,
// or its default alone when it is no ai.CredentialLister.
func (g gatewayCredentials) hostAll(ctx context.Context, accountID, userID string) ([]ai.Credential, error) {
	if lister, ok := g.inner.(ai.CredentialLister); ok {
		return lister.Models(ctx, accountID, userID)
	}
	c, err := g.inner.Model(ctx, accountID, userID, "")
	switch {
	case errors.Is(err, ai.ErrNoCredential):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return []ai.Credential{c}, nil
}

// defaultCredential is the default of OfferCredentials: Alias, else the
// host's first usable model credential, else the first alias, else
// ai.ErrNoCredential (More may answer nothing yet).
func (g gatewayCredentials) defaultCredential(ctx context.Context, accountID, userID string) (ai.Credential, error) {
	list := g.gw.offered()
	if g.gw.Alias != "" {
		return g.gw.credential(list[0]), nil
	}
	if hosts := g.hostModels(ctx, accountID, userID); len(hosts) > 0 {
		return hosts[0], nil
	}
	if len(list) == 0 {
		return ai.Credential{}, ai.ErrNoCredential
	}
	return g.gw.credential(list[0]), nil
}

// hostModels are the host's model credentials that are offered: those
// whose name no alias takes and whose provider is not the gateway, in the
// host's order. A host error is logged and offers none, so the gateway's
// aliases stay usable.
func (g gatewayCredentials) hostModels(ctx context.Context, accountID, userID string) []ai.Credential {
	all, err := g.hostAll(ctx, accountID, userID)
	if err != nil {
		g.warnErr(err)
		return nil
	}
	var out []ai.Credential
	for _, c := range all {
		if g.usable(c) {
			out = append(out, c)
		}
	}
	return out
}

// usable reports whether a host credential may be offered and resolved
// beside the gateway, and warns once per name of one that may not.
func (g gatewayCredentials) usable(c ai.Credential) bool {
	if g.namesGateway(c) {
		return false
	}
	if _, ok := g.gw.lookup(c.Name); ok || c.Name == GatewayCredentialName {
		g.warnOnce("shadowed:"+c.Name, c.Name, "ai: a model credential has the name of a model gateway alias; the alias is offered and resolved under that name, the credential is not")
		return false
	}
	return true
}

// namesGateway reports whether a host credential names the gateway as its
// provider, and warns once per name of one that does: it is never offered
// or resolved, for any account.
func (g gatewayCredentials) namesGateway(c ai.Credential) bool {
	if c.Provider != ai.ProviderGateway {
		return false
	}
	g.warnOnce("provider:"+c.Name, c.Name, "ai: a model credential names the model gateway as its provider; it is not offered")
	return true
}

func (g gatewayCredentials) warnOnce(key, name, msg string) {
	if g.log == nil || g.warned == nil {
		return
	}
	if _, seen := g.warned.LoadOrStore(key, true); seen {
		return
	}
	g.log.WarnE().Str("name", name).Msg(msg)
}

func (g gatewayCredentials) warnErr(err error) {
	if g.log != nil {
		g.log.WarnE().Err(err).Msg("ai: the model credentials could not be read; the model gateway's aliases are offered alone")
	}
}

// Models returns every model credential a session may name: the aliases
// in their order and, with OfferCredentials, the host's usable ones, the
// group of the default first. A caller the gateway is not offered to is
// answered hostList.
func (g gatewayCredentials) Models(ctx context.Context, accountID, userID string) ([]ai.Credential, error) {
	if !g.gw.offeredTo(accountID) {
		return g.hostList(ctx, accountID, userID)
	}
	var aliases []ai.Credential
	for _, a := range g.gw.offered() {
		aliases = append(aliases, g.gw.credential(a))
	}
	if !g.gw.OfferCredentials {
		return aliases, nil
	}
	hosts := g.hostModels(ctx, accountID, userID)
	if g.gw.Alias != "" || len(hosts) == 0 {
		return append(aliases, hosts...), nil
	}
	return append(hosts, aliases...), nil
}

func (g gatewayCredentials) Embedding(ctx context.Context, accountID, userID, name string) (ai.Credential, error) {
	return g.inner.Embedding(ctx, accountID, userID, name)
}

func (g gatewayCredentials) Rerank(ctx context.Context, accountID, userID, name string) (ai.Credential, error) {
	if rr, ok := g.inner.(ai.RerankResolver); ok {
		return rr.Rerank(ctx, accountID, userID, name)
	}
	return ai.Credential{}, ai.ErrNoCredential
}

func (g gatewayCredentials) MCPServers(ctx context.Context, accountID, userID string) ([]ai.Credential, error) {
	return g.inner.MCPServers(ctx, accountID, userID)
}
