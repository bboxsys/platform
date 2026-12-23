package gateway

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/mitchellh/mapstructure"
)

// Upstream kinds.
const (
	// KindOpenAICompatible is an API that serves the OpenAI /embeddings
	// and /chat/completions routes and the Cohere and Jina /rerank route
	// under one base URL: OpenRouter, and local servers such as llama.cpp
	// and vLLM.
	KindOpenAICompatible = "openai_compatible"
	// KindAnthropic is the Anthropic Messages API: /messages and
	// /messages/count_tokens under a base URL such as
	// https://api.anthropic.com/v1. The key goes upstream as x-api-key.
	KindAnthropic = "anthropic"
	// KindBedrock is Amazon Bedrock: InvokeModel for embeddings and
	// messages, the Rerank API for rerank and Bedrock's OpenAI-compatible
	// endpoint for chat (cloud.go). The credential is a Bedrock API key or
	// an access key, whose calls are signed with SigV4.
	KindBedrock = "bedrock"
	// KindVertex is Google Cloud Vertex AI: predict for embeddings,
	// rawPredict for Anthropic models, the OpenAI-compatible endpoint for
	// chat and the Discovery Engine ranking API for rerank (cloud.go). The
	// credential is a Google credentials JSON.
	KindVertex = "vertex"
)

// cloudKind reports whether an upstream kind is a cloud the gateway
// translates its routes for: bedrock or vertex.
func cloudKind(k string) bool { return k == KindBedrock || k == KindVertex }

// Alias types.
const (
	TypeEmbedding = "embedding"
	TypeRerank    = "rerank"
	// TypeChat is an OpenAI chat completions alias on an
	// openai_compatible upstream (POST /v1/chat/completions).
	TypeChat = "chat"
	// TypeMessages is an Anthropic Messages alias on an anthropic
	// upstream (POST /v1/messages and /v1/messages/count_tokens). Name it
	// after the Claude model id it serves, so Claude Code needs no model
	// overrides.
	TypeMessages = "messages"
)

// upstreamKindsOf are the upstream kinds that serve each alias type, as
// a validation message names them.
var upstreamKindsOf = map[string]string{
	TypeEmbedding: KindOpenAICompatible + ", " + KindBedrock + " or " + KindVertex,
	TypeRerank:    KindOpenAICompatible + ", " + KindBedrock + " or " + KindVertex,
	TypeChat:      KindOpenAICompatible + ", " + KindBedrock + " or " + KindVertex,
	TypeMessages:  KindAnthropic + ", " + KindBedrock + " or " + KindVertex,
}

// kindServes reports whether an upstream of kind k serves aliases of
// type typ.
func kindServes(k, typ string) bool {
	switch k {
	case KindBedrock, KindVertex:
		return true
	case KindAnthropic:
		return typ == TypeMessages
	case KindOpenAICompatible:
		return typ == TypeEmbedding || typ == TypeRerank || typ == TypeChat
	}
	return false
}

// Embedding input types an alias may fix or a caller may send.
const (
	InputTypeQuery    = "query"
	InputTypeDocument = "document"
)

// Data collection policies sent to the upstream.
const (
	DataCollectionDeny  = "deny"
	DataCollectionAllow = "allow"
)

// DefaultUpstreamTimeout bounds one upstream call when the upstream names
// no timeout.
const DefaultUpstreamTimeout = 60 * time.Second

// Config is the gateway section of a host's configuration: the upstreams it
// calls and the aliases callers name. The mapstructure tags are the keys
// under [gateway_server] (ParseConfig).
type Config struct {
	Upstreams map[string]Upstream `mapstructure:"upstreams"`
	Aliases   map[string]Alias    `mapstructure:"aliases"`
	// Budget is the spend limit of every caller whose grant sets none,
	// account administrators included. Unset means no limit.
	Budget Budget `mapstructure:"budget"`
	// BudgetOverrides lets administrators override budgets from the
	// console (overrides.go); unset is true. False refuses writes and
	// applies none of the stored overrides, so the configuration is the
	// only source.
	BudgetOverrides *bool `mapstructure:"budget_overrides"`
}

// Budget limits what one identity may spend through the gateway, in US
// dollars written as decimal strings ("25", "2.50"). A day and a month
// are UTC. Empty or "0" means no limit. A call is refused once the spend
// recorded in the period has reached the limit. The calls already in
// flight are not cut short, and one identity has at most max_in_flight of
// them, so a period can end above its limit by at most max_in_flight
// calls of one identity.
type Budget struct {
	DailyUSD   string `mapstructure:"daily_usd" json:"daily_usd,omitempty"`
	MonthlyUSD string `mapstructure:"monthly_usd" json:"monthly_usd,omitempty"`
	// MaxInFlight is how many calls one identity may have in flight at
	// once, 1 to MaxInFlightLimit; 0 is DefaultMaxInFlight. A call past it
	// is a 429 the client retries. It applies to every caller, account
	// administrators included, and only from the configuration: it is not
	// part of a grant's budget.
	MaxInFlight int `mapstructure:"max_in_flight" json:"-"`
}

// InFlight is the bound on one identity's calls in flight.
func (b Budget) InFlight() int {
	if b.MaxInFlight <= 0 {
		return DefaultMaxInFlight
	}
	return b.MaxInFlight
}

// Limits is the budget in millionths of a US dollar; 0 is no limit. The
// budget must have passed Validate.
func (b Budget) Limits() (daily, monthly int64) {
	daily, _ = ParseUSD(b.DailyUSD)
	monthly, _ = ParseUSD(b.MonthlyUSD)
	return daily, monthly
}

// Prices are what an alias's tokens cost, in US dollars per million
// tokens, written as decimal strings ("4", "0.10"). They price calls whose
// upstream reports no cost (Anthropic never does). Input and output are
// required once any price is set; cache_read too for a messages alias.
// cache_write_5m and cache_write_1h default to 1.25 and 2 times input,
// Anthropic's multipliers. Request is a price per call, for calls that
// count no tokens (a rerank on a cloud), and WebSearch a price per web
// search; either may be set alone. An alias that is free on purpose sets
// request = "0": it is then priced, and not listed as unpriced.
type Prices struct {
	Input        string `mapstructure:"input" json:"input,omitempty"`
	Output       string `mapstructure:"output" json:"output,omitempty"`
	CacheRead    string `mapstructure:"cache_read" json:"cache_read,omitempty"`
	CacheWrite5m string `mapstructure:"cache_write_5m" json:"cache_write_5m,omitempty"`
	CacheWrite1h string `mapstructure:"cache_write_1h" json:"cache_write_1h,omitempty"`
	// LongPromptTokens and LongPromptFactor price long prompts: a call
	// whose prompt (input, cache reads and cache writes together) has more
	// than LongPromptTokens tokens pays every rate times LongPromptFactor
	// (a decimal string). Claude Haiku 5.5, for one, costs five times as
	// much above 100,000 tokens. Both or neither.
	LongPromptTokens int64  `mapstructure:"long_prompt_tokens" json:"long_prompt_tokens,omitempty"`
	LongPromptFactor string `mapstructure:"long_prompt_factor" json:"long_prompt_factor,omitempty"`
	// FastFactor multiplies every rate of a call the upstream ran in fast
	// mode (Anthropic's usage.speed "fast"), a decimal string: "2" for
	// Claude Opus 5.5. Unset prices fast calls at the standard rates.
	FastFactor string `mapstructure:"fast_factor" json:"fast_factor,omitempty"`
	// Request is US dollars per call, added to the token prices: what a
	// rerank on bedrock or vertex costs, or an embedding whose upstream
	// counts no tokens.
	Request string `mapstructure:"request" json:"request,omitempty"`
	// WebSearch is US dollars per web search a messages call ran
	// (Anthropic's usage.server_tool_use.web_search_requests), added to the
	// token prices: "0.01" for Anthropic's $10 per 1,000 searches.
	WebSearch string `mapstructure:"web_search" json:"web_search,omitempty"`
	// USFactor multiplies every rate of a call that asked for US-only
	// inference (a top-level inference_geo "us" in the request), a decimal
	// string: "1.1" for Claude models that charge 1.1 times for it. It
	// needs input and output. Unset prices such calls at the standard rates.
	USFactor string `mapstructure:"us_factor" json:"us_factor,omitempty"`
}

// set reports whether any price is given.
func (p Prices) set() bool {
	return p.tokenPrices() || p.Request != "" || p.WebSearch != "" || p.USFactor != ""
}

// tokenPrices reports whether any price per token is given.
func (p Prices) tokenPrices() bool {
	return p.Input != "" || p.Output != "" || p.CacheRead != "" || p.CacheWrite5m != "" || p.CacheWrite1h != ""
}

// Rates are prices in millionths of a US dollar per million tokens, which
// is also picodollars per token: cost in micros = tokens * rate / 1e6.
type Rates struct {
	Input, Output, CacheRead, CacheWrite5m, CacheWrite1h int64
	// LongPromptTokens is the prompt size above which every rate is
	// multiplied by LongPromptFactor, in millionths; 0 is no tier.
	LongPromptTokens int64
	LongPromptFactor int64
	// FastFactor, in millionths, multiplies a fast call's cost; 0 is none.
	FastFactor int64
	// USFactor, in millionths, multiplies the cost of a call that asked for
	// US-only inference; 0 is none.
	USFactor int64
	// Request is the price of one call in millionths of a US dollar.
	Request int64
	// WebSearch is the price of one web search in millionths of a US
	// dollar.
	WebSearch int64
	// Known is false for an alias without prices: its cost is unknown,
	// recorded as 0.
	Known bool
}

// Rates converts the prices. They must have passed Validate.
func (p Prices) Rates() Rates {
	if !p.set() {
		return Rates{}
	}
	r := Rates{Known: true}
	r.Input, _ = ParseUSD(p.Input)
	r.Output, _ = ParseUSD(p.Output)
	r.CacheRead, _ = ParseUSD(p.CacheRead)
	r.CacheWrite5m = r.Input * 5 / 4
	if p.CacheWrite5m != "" {
		r.CacheWrite5m, _ = ParseUSD(p.CacheWrite5m)
	}
	r.CacheWrite1h = r.Input * 2
	if p.CacheWrite1h != "" {
		r.CacheWrite1h, _ = ParseUSD(p.CacheWrite1h)
	}
	if p.LongPromptTokens > 0 {
		r.LongPromptTokens = p.LongPromptTokens
		r.LongPromptFactor, _ = ParseUSD(p.LongPromptFactor)
	}
	r.FastFactor, _ = ParseUSD(p.FastFactor)
	r.USFactor, _ = ParseUSD(p.USFactor)
	r.Request, _ = ParseUSD(p.Request)
	r.WebSearch, _ = ParseUSD(p.WebSearch)
	return r
}

// TokenCounts are the tokens of one call, as an upstream reports them.
// Input excludes the cache reads and writes.
type TokenCounts struct {
	Input, Output, CacheRead, CacheWrite5m, CacheWrite1h int64
	// Thinking is the part of Output the model spent thinking (Anthropic's
	// usage.output_tokens_details.thinking_tokens, OpenAI's
	// completion_tokens_details.reasoning_tokens). It is priced as output,
	// as part of Output: never added to it.
	Thinking int64
	// WebSearches is how many web searches the upstream ran for the call
	// (Anthropic's usage.server_tool_use.web_search_requests).
	WebSearches int64
	// Fast is set for a call the upstream ran in fast mode.
	Fast bool
	// USGeo is set for a call whose request asked for US-only inference
	// (a top-level inference_geo "us").
	USGeo bool
}

// Cost is the cost of one call with these tokens in millionths of a US
// dollar, rounded to the nearest: the tokens at their rates, times the
// long-prompt, fast and US factors that apply, plus the web searches at
// their price and the price per call. Zero when the rates are not known.
func (r Rates) Cost(t TokenCounts) int64 {
	if !r.Known {
		return 0
	}
	pico := t.Input*r.Input + t.Output*r.Output + t.CacheRead*r.CacheRead +
		t.CacheWrite5m*r.CacheWrite5m + t.CacheWrite1h*r.CacheWrite1h
	micros := float64(pico) / 1e6
	// The factors are in millionths.
	if r.LongPromptTokens > 0 && t.Input+t.CacheRead+t.CacheWrite5m+t.CacheWrite1h > r.LongPromptTokens {
		micros = micros * float64(r.LongPromptFactor) / 1e6
	}
	if t.Fast && r.FastFactor > 0 {
		micros = micros * float64(r.FastFactor) / 1e6
	}
	if t.USGeo && r.USFactor > 0 {
		micros = micros * float64(r.USFactor) / 1e6
	}
	return int64(math.Round(micros)) + max(t.WebSearches, 0)*r.WebSearch + r.Request
}

// usdPattern is a non-negative decimal amount of US dollars with at most
// six decimals: the precision of a millionth.
var usdPattern = regexp.MustCompile(`^[0-9]{1,9}(\.[0-9]{1,6})?$`)

// ParseUSD reads a decimal amount of US dollars ("4", "0.10") into
// millionths. Empty is 0. It refuses negatives, exponents and more than
// six decimals.
func ParseUSD(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if !usdPattern.MatchString(s) {
		return 0, errors.New("must be a decimal amount of US dollars with at most six decimals")
	}
	whole, frac, _ := strings.Cut(s, ".")
	frac += strings.Repeat("0", 6-len(frac))
	w, _ := strconv.ParseInt(whole, 10, 64)
	f, _ := strconv.ParseInt(frac, 10, 64)
	return w*1_000_000 + f, nil
}

// FormatUSD writes millionths of a US dollar as a decimal string without
// trailing zeros ("4", "0.1", "0.000125").
func FormatUSD(micros int64) string {
	neg := micros < 0
	if neg {
		micros = -micros
	}
	s := strconv.FormatInt(micros/1_000_000, 10)
	if f := micros % 1_000_000; f != 0 {
		s += "." + strings.TrimRight(fmt.Sprintf("%06d", f), "0")
	}
	if neg {
		s = "-" + s
	}
	return s
}

// Upstream is one model API the gateway calls.
type Upstream struct {
	// Kind is the API dialect: KindOpenAICompatible, KindAnthropic,
	// KindBedrock or KindVertex.
	Kind string `mapstructure:"kind"`
	// BaseURL is the base the routes hang off, for example
	// https://openrouter.ai/api/v1. No user info, query or fragment.
	// nats://{service}/api/v1 reaches an openai_compatible API served as
	// that natsapi service, over the gateway's own NATS connection. On
	// bedrock and vertex it is optional and overrides the hosts derived
	// from the region or location: every call then goes to it plus the
	// cloud's own path.
	BaseURL string `mapstructure:"base_url"`
	// Region is a bedrock upstream's AWS region, for example us-east-1.
	Region string `mapstructure:"region"`
	// Project is a vertex upstream's Google Cloud project id.
	Project string `mapstructure:"project"`
	// Location is a vertex upstream's location, for example us-central1
	// or global.
	Location string `mapstructure:"location"`
	// Credential names the vault credential (resource type ai_upstream, in
	// the gateway's account) that holds the API key. Empty for a server
	// that takes no key.
	Credential string `mapstructure:"credential"`
	// CredentialFile, when set, is a file whose content is imported into
	// the vault under Credential at start and again whenever the file
	// changes. A missing or unreadable file does not fail the start.
	CredentialFile string `mapstructure:"credential_file"`
	// Timeout bounds one call; zero means DefaultUpstreamTimeout.
	Timeout time.Duration `mapstructure:"timeout"`
	// ProviderPolicy sends each alias's data policy as OpenRouter's
	// "provider" object. Nil means true for an openai_compatible upstream;
	// set it false for a local server that refuses unknown fields. An
	// anthropic upstream never sends one.
	ProviderPolicy *bool `mapstructure:"provider_policy"`
	// MonthlyLimitUSD, a decimal amount of US dollars, is the spend limit
	// set at the provider for a month (Anthropic's, for one, which no
	// API reports). The upstreams view then shows it less the cost the
	// gateway recorded for the upstream this UTC month, as an estimate.
	// OpenRouter's limit is read from its API instead.
	MonthlyLimitUSD string `mapstructure:"monthly_limit_usd"`
	// BalanceAPI names the provider API the upstream's balance is read
	// from: "openrouter" (GET {base_url}/key), "none", or empty to use
	// OpenRouter's when base_url is openrouter.ai.
	BalanceAPI string `mapstructure:"balance_api"`
}

// SendsProviderPolicy reports whether calls carry the provider object.
func (u Upstream) SendsProviderPolicy() bool {
	if u.Kind == KindAnthropic || cloudKind(u.Kind) {
		return false
	}
	return u.ProviderPolicy == nil || *u.ProviderPolicy
}

// OverNATS reports whether the upstream is reached over natsapi: its
// base URL has the nats scheme.
func (u Upstream) OverNATS() bool { return isNATSBase(u.BaseURL) }

// TimeoutOrDefault is Timeout, or DefaultUpstreamTimeout when it is zero.
func (u Upstream) TimeoutOrDefault() time.Duration {
	if u.Timeout <= 0 {
		return DefaultUpstreamTimeout
	}
	return u.Timeout
}

// Alias is a name callers use: one upstream, one model, its fixed
// parameters and its data policy.
type Alias struct {
	// Type is TypeEmbedding, TypeRerank, TypeChat or TypeMessages.
	Type string `mapstructure:"type"`
	// Upstream names an entry of Config.Upstreams.
	Upstream string `mapstructure:"upstream"`
	// Model is the upstream's model id, for example mongodb/voyage-4.
	Model string `mapstructure:"model"`
	// Dimensions, when set, is the embedding size every call asks for.
	Dimensions int `mapstructure:"dimensions"`
	// InputType, when set, is the input_type every embedding call sends
	// (InputTypeQuery or InputTypeDocument).
	InputType string `mapstructure:"input_type"`
	// DataCollection is DataCollectionDeny (the default) or
	// DataCollectionAllow.
	DataCollection string `mapstructure:"data_collection"`
	// ZDR asks the upstream for zero data retention endpoints only.
	ZDR bool `mapstructure:"zdr"`
	// Providers, when set, are the OpenRouter provider slugs a call may be
	// routed to, in order of preference. They are sent as the provider
	// object's order and only, with allow_fallbacks false, so a call never
	// reaches a provider outside the list.
	Providers []string `mapstructure:"providers"`
	// Prices price the alias's calls when the upstream reports no cost.
	Prices Prices `mapstructure:"prices"`
	// Fallback names another alias of the same type, tried once when this
	// one fails with a 429, a 5xx, a timeout or an unreachable upstream,
	// before anything has been sent to the caller. The fallback's own
	// fallback is not followed. Unless FallbackPolicy says otherwise, a
	// fallback must send at least the data policy this alias sends
	// (Validate).
	Fallback string `mapstructure:"fallback"`
	// FallbackPolicy, set to FallbackPolicyAccount, accepts a fallback that
	// sends a looser data policy than this alias: one on an upstream whose
	// policy is the account's (anthropic, bedrock, vertex) or that sends
	// none. It needs Fallback.
	FallbackPolicy string `mapstructure:"fallback_policy"`
}

// FallbackPolicyAccount is the one value of Alias.FallbackPolicy.
const FallbackPolicyAccount = "account"

// DataPolicy is the data collection policy the alias sends: its
// DataCollection, or DataCollectionDeny when it names none.
func (a Alias) DataPolicy() string {
	if a.DataCollection == "" {
		return DataCollectionDeny
	}
	return a.DataCollection
}

// UnpricedAliases are the aliases, sorted, whose calls are recorded at no
// cost: they set no price, and their upstream is not one known to report
// its cost (an openai_compatible upstream that sends the provider policy,
// as OpenRouter's does). Their calls count nothing against a budget. An
// alias that is free on purpose sets prices.request = "0".
func (c Config) UnpricedAliases() []string {
	var out []string
	for _, name := range sortedKeys(c.Aliases) {
		if c.unpriced(c.Aliases[name]) {
			out = append(out, name)
		}
	}
	return out
}

// unpriced reports whether an alias's calls are recorded at no cost.
func (c Config) unpriced(a Alias) bool {
	if a.Prices.set() {
		return false
	}
	u, ok := c.Upstreams[a.Upstream]
	return !ok || u.Kind != KindOpenAICompatible || !u.SendsProviderPolicy()
}

// looserFallback names the keys in which the fallback f sends a looser
// data policy than the alias a, in a fixed order; none when it sends at
// least as much. An alias whose upstream sends no provider policy sends
// none, and no fallback is looser than it.
func (c Config) looserFallback(a, f Alias) []string {
	if !c.Upstreams[a.Upstream].SendsProviderPolicy() {
		return nil
	}
	var keys []string
	if !c.Upstreams[f.Upstream].SendsProviderPolicy() {
		keys = append(keys, "provider_policy")
	}
	if a.DataPolicy() == DataCollectionDeny && f.DataPolicy() != DataCollectionDeny {
		keys = append(keys, "data_collection")
	}
	if a.ZDR && !f.ZDR {
		keys = append(keys, "zdr")
	}
	if len(a.Providers) > 0 {
		allowed := map[string]bool{}
		for _, p := range a.Providers {
			allowed[p] = true
		}
		subset := len(f.Providers) > 0
		for _, p := range f.Providers {
			subset = subset && allowed[p]
		}
		if !subset {
			keys = append(keys, "providers")
		}
	}
	return keys
}

// hostKeys are keys of the [gateway_server] section that the host reads
// itself; ParseConfig neither decodes nor reports them.
var hostKeys = map[string]bool{
	"host":               true,
	"port":               true,
	"trusted_accounts":   true,
	"trust_all_accounts": true,
	"nats_api":           true,
}

// ParseConfig decodes the [gateway_server] section (viper's
// GetStringMap("gateway_server")) and returns the keys it did not know,
// sorted. The host's own keys (host, port, trusted_accounts, trust_all_accounts,
// nats_api) are skipped without being reported. Durations are strings such
// as "60s". It does not validate; call Config.Validate.
func ParseConfig(m map[string]any) (Config, []string, error) {
	var cfg Config
	raw := make(map[string]any, len(m))
	for k, v := range m {
		if !hostKeys[strings.ToLower(k)] {
			raw[k] = v
		}
	}
	var md mapstructure.Metadata
	dec, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook:       mapstructure.StringToTimeDurationHookFunc(),
		Metadata:         &md,
		Result:           &cfg,
		WeaklyTypedInput: true,
	})
	if err != nil {
		return cfg, nil, err
	}
	if err := dec.Decode(raw); err != nil {
		return cfg, nil, fmt.Errorf("gateway_server: %w", err)
	}
	unknown := append([]string(nil), md.Unused...)
	sort.Strings(unknown)
	return cfg, unknown, nil
}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
	// providerPattern is an OpenRouter provider slug.
	providerPattern = regexp.MustCompile(`^[a-z0-9_./-]{1,128}$`)
	// credentialName is the admin vault's rule for a token name.
	credentialForbidden = ":/\\?#"
)

// Validate checks the configuration. Its errors name keys, never values.
func (c Config) Validate() error {
	var errs []error
	for _, name := range sortedKeys(c.Upstreams) {
		key := "gateway_server.upstreams." + name
		if !namePattern.MatchString(name) {
			errs = append(errs, fmt.Errorf("gateway_server.upstreams: an upstream name must be 1 to 64 lower-case letters, digits, '-', '_' or '.'"))
			continue
		}
		u := c.Upstreams[name]
		if !validKind(u.Kind) {
			errs = append(errs, fmt.Errorf("%s.kind must be %s, %s, %s or %s", key, KindOpenAICompatible, KindAnthropic, KindBedrock, KindVertex))
		}
		if (u.Kind == KindAnthropic || cloudKind(u.Kind)) && u.ProviderPolicy != nil && *u.ProviderPolicy {
			errs = append(errs, fmt.Errorf("%s.provider_policy applies to an %s upstream only", key, KindOpenAICompatible))
		}
		if cloudKind(u.Kind) {
			errs = append(errs, u.validateCloud(key)...)
		} else {
			if err := checkBaseURL(u.BaseURL); err != nil {
				errs = append(errs, fmt.Errorf("%s.base_url %s", key, err))
			}
			for _, f := range []struct{ name, v string }{{"region", u.Region}, {"project", u.Project}, {"location", u.Location}} {
				if f.v != "" {
					errs = append(errs, fmt.Errorf("%s.%s applies to a %s or %s upstream only", key, f.name, KindBedrock, KindVertex))
				}
			}
		}
		if u.OverNATS() {
			if u.Kind != KindOpenAICompatible {
				errs = append(errs, fmt.Errorf("%s.kind must be %s for a nats base_url", key, KindOpenAICompatible))
			}
			// Nothing about its balance can be read over NATS.
			if u.BalanceAPI == BalanceOpenRouter {
				errs = append(errs, fmt.Errorf("%s.balance_api must not be %s for a nats base_url", key, BalanceOpenRouter))
			}
			if u.MonthlyLimitUSD != "" {
				errs = append(errs, fmt.Errorf("%s.monthly_limit_usd does not apply to a nats base_url", key))
			}
		}
		if u.Credential != "" && !validCredentialName(u.Credential) {
			errs = append(errs, fmt.Errorf("%s.credential must be 1 to 128 characters without ':', '/', '\\', '?' or '#'", key))
		}
		if u.CredentialFile != "" && u.Credential == "" {
			errs = append(errs, fmt.Errorf("%s.credential_file needs %s.credential", key, key))
		}
		if u.Timeout < 0 {
			errs = append(errs, fmt.Errorf("%s.timeout must not be negative", key))
		}
		if u.BalanceAPI != "" && u.BalanceAPI != BalanceOpenRouter && u.BalanceAPI != "none" {
			errs = append(errs, fmt.Errorf("%s.balance_api must be %s or none", key, BalanceOpenRouter))
		}
		if _, err := ParseUSD(u.MonthlyLimitUSD); err != nil {
			errs = append(errs, fmt.Errorf("%s.monthly_limit_usd %s", key, err))
		}
	}
	for _, name := range sortedKeys(c.Aliases) {
		key := "gateway_server.aliases." + name
		if !namePattern.MatchString(name) {
			errs = append(errs, fmt.Errorf("gateway_server.aliases: an alias name must be 1 to 64 lower-case letters, digits, '-', '_' or '.'"))
			continue
		}
		a := c.Aliases[name]
		switch a.Type {
		case TypeEmbedding:
		case TypeRerank, TypeChat, TypeMessages:
			if a.Dimensions != 0 {
				errs = append(errs, fmt.Errorf("%s.dimensions applies to an embedding alias only", key))
			}
			if a.InputType != "" {
				errs = append(errs, fmt.Errorf("%s.input_type applies to an embedding alias only", key))
			}
		default:
			errs = append(errs, fmt.Errorf("%s.type must be %s, %s, %s or %s", key, TypeEmbedding, TypeRerank, TypeChat, TypeMessages))
		}
		if a.Upstream == "" {
			errs = append(errs, fmt.Errorf("%s.upstream is required", key))
		} else if u, ok := c.Upstreams[a.Upstream]; !ok {
			errs = append(errs, fmt.Errorf("%s.upstream names no upstream under gateway_server.upstreams", key))
		} else if want, known := upstreamKindsOf[a.Type]; known && validKind(u.Kind) && !kindServes(u.Kind, a.Type) {
			errs = append(errs, fmt.Errorf("%s.upstream must be an %s upstream for a %s alias", key, want, a.Type))
		} else if cloudKind(u.Kind) {
			// A messages alias is told below.
			if a.Type != TypeMessages && (a.DataCollection != "" || a.ZDR || len(a.Providers) > 0) {
				errs = append(errs, fmt.Errorf("%s: data_collection, zdr and providers do not apply to a %s or %s upstream; the data policy is the cloud account's", key, KindBedrock, KindVertex))
			}
			if u.Kind == KindBedrock && a.Type == TypeEmbedding && bedrockEmbedFamily(a.Model) == "" {
				errs = append(errs, fmt.Errorf("%s.model must be a Cohere Embed (cohere.embed-*) or Titan text embeddings (amazon.titan-embed-text-*) model on a %s upstream", key, KindBedrock))
			}
		}
		if a.Type == TypeMessages {
			if a.DataCollection != "" || a.ZDR || len(a.Providers) > 0 {
				errs = append(errs, fmt.Errorf("%s: data_collection, zdr and providers apply to OpenRouter-style upstreams, not a messages alias", key))
			}
		}
		errs = append(errs, a.Prices.validate(key+".prices", a.Type == TypeMessages)...)
		if a.Fallback != "" {
			f, ok := c.Aliases[a.Fallback]
			switch {
			case a.Fallback == name:
				errs = append(errs, fmt.Errorf("%s.fallback must name another alias", key))
			case !ok:
				errs = append(errs, fmt.Errorf("%s.fallback names no alias under gateway_server.aliases", key))
			case f.Type != a.Type:
				errs = append(errs, fmt.Errorf("%s.fallback must name an alias of the same type", key))
			case a.Type == TypeEmbedding && (f.Model != a.Model || f.Dimensions != a.Dimensions):
				// Vectors of two models are never comparable.
				errs = append(errs, fmt.Errorf("%s.fallback of an embedding alias must serve the same model and dimensions", key))
			case a.FallbackPolicy == "":
				if keys := c.looserFallback(a, f); len(keys) > 0 {
					errs = append(errs, fmt.Errorf("%s.fallback sends a looser data policy than the alias (%s); set fallback_policy = %q to accept it", key, strings.Join(keys, ", "), FallbackPolicyAccount))
				}
			}
		}
		switch {
		case a.FallbackPolicy != "" && a.FallbackPolicy != FallbackPolicyAccount:
			errs = append(errs, fmt.Errorf("%s.fallback_policy must be %s", key, FallbackPolicyAccount))
		case a.FallbackPolicy != "" && a.Fallback == "":
			errs = append(errs, fmt.Errorf("%s.fallback_policy needs %s.fallback", key, key))
		}
		if strings.TrimSpace(a.Model) == "" {
			errs = append(errs, fmt.Errorf("%s.model is required", key))
		}
		if a.Dimensions < 0 {
			errs = append(errs, fmt.Errorf("%s.dimensions must not be negative", key))
		}
		if a.InputType != "" && a.InputType != InputTypeQuery && a.InputType != InputTypeDocument {
			errs = append(errs, fmt.Errorf("%s.input_type must be %s or %s", key, InputTypeQuery, InputTypeDocument))
		}
		if a.DataCollection != "" && a.DataCollection != DataCollectionDeny && a.DataCollection != DataCollectionAllow {
			errs = append(errs, fmt.Errorf("%s.data_collection must be %s or %s", key, DataCollectionDeny, DataCollectionAllow))
		}
		seen := map[string]bool{}
		for _, p := range a.Providers {
			if !providerPattern.MatchString(p) {
				errs = append(errs, fmt.Errorf("%s.providers: a provider must be 1 to 128 lower-case letters, digits, '-', '_', '.' or '/'", key))
				break
			}
			if seen[p] {
				errs = append(errs, fmt.Errorf("%s.providers lists a provider twice", key))
				break
			}
			seen[p] = true
		}
	}
	if _, err := ParseUSD(c.Budget.DailyUSD); err != nil {
		errs = append(errs, fmt.Errorf("gateway_server.budget.daily_usd %s", err))
	}
	if _, err := ParseUSD(c.Budget.MonthlyUSD); err != nil {
		errs = append(errs, fmt.Errorf("gateway_server.budget.monthly_usd %s", err))
	}
	if c.Budget.MaxInFlight < 0 || c.Budget.MaxInFlight > MaxInFlightLimit {
		errs = append(errs, fmt.Errorf("gateway_server.budget.max_in_flight must be a whole number from 1 to %d", MaxInFlightLimit))
	}
	return errors.Join(errs...)
}

func validKind(k string) bool {
	return k == KindOpenAICompatible || k == KindAnthropic || cloudKind(k)
}

var (
	// regionPattern is an AWS region or a Google Cloud location.
	regionPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// projectPattern is a Google Cloud project id, domain-scoped ones
	// (example.com:project) included.
	projectPattern = regexp.MustCompile(`^([a-z0-9.-]{1,63}:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

// validateCloud checks the keys of a bedrock or vertex upstream; key names
// the upstream.
func (u Upstream) validateCloud(key string) []error {
	var errs []error
	if strings.TrimSpace(u.BaseURL) != "" {
		if err := checkBaseURL(u.BaseURL); err != nil {
			errs = append(errs, fmt.Errorf("%s.base_url %s", key, err))
		} else if u.OverNATS() {
			errs = append(errs, fmt.Errorf("%s.base_url must be an http or https URL on a %s upstream", key, u.Kind))
		}
	}
	if u.Credential == "" {
		errs = append(errs, fmt.Errorf("%s.credential is required on a %s upstream", key, u.Kind))
	}
	if u.BalanceAPI == BalanceOpenRouter {
		errs = append(errs, fmt.Errorf("%s.balance_api must be none on a %s upstream", key, u.Kind))
	}
	switch u.Kind {
	case KindBedrock:
		if u.Region == "" {
			errs = append(errs, fmt.Errorf("%s.region is required on a %s upstream", key, KindBedrock))
		} else if len(u.Region) > 32 || !regionPattern.MatchString(u.Region) {
			errs = append(errs, fmt.Errorf("%s.region must be an AWS region such as us-east-1", key))
		}
		if u.Project != "" || u.Location != "" {
			errs = append(errs, fmt.Errorf("%s: project and location apply to a %s upstream, not %s", key, KindVertex, KindBedrock))
		}
	case KindVertex:
		if u.Project == "" {
			errs = append(errs, fmt.Errorf("%s.project is required on a %s upstream", key, KindVertex))
		} else if !projectPattern.MatchString(u.Project) {
			errs = append(errs, fmt.Errorf("%s.project must be a Google Cloud project id", key))
		}
		if u.Location == "" {
			errs = append(errs, fmt.Errorf("%s.location is required on a %s upstream", key, KindVertex))
		} else if len(u.Location) > 32 || !regionPattern.MatchString(u.Location) {
			errs = append(errs, fmt.Errorf("%s.location must be a Google Cloud location such as us-central1 or global", key))
		}
		if u.Region != "" {
			errs = append(errs, fmt.Errorf("%s.region applies to a %s upstream, not %s", key, KindBedrock, KindVertex))
		}
	}
	return errs
}

// validate checks the prices of an alias; key names the prices table.
func (p Prices) validate(key string, messages bool) []error {
	if !p.set() {
		return nil
	}
	var errs []error
	for _, f := range []struct{ name, v string }{
		{"input", p.Input}, {"output", p.Output}, {"cache_read", p.CacheRead},
		{"cache_write_5m", p.CacheWrite5m}, {"cache_write_1h", p.CacheWrite1h},
	} {
		if _, err := ParseUSD(f.v); err != nil {
			errs = append(errs, fmt.Errorf("%s.%s %s", key, f.name, err))
		}
	}
	if _, err := ParseUSD(p.FastFactor); err != nil {
		errs = append(errs, fmt.Errorf("%s.fast_factor %s", key, err))
	}
	if _, err := ParseUSD(p.LongPromptFactor); err != nil {
		errs = append(errs, fmt.Errorf("%s.long_prompt_factor %s", key, err))
	}
	if _, err := ParseUSD(p.Request); err != nil {
		errs = append(errs, fmt.Errorf("%s.request %s", key, err))
	}
	if _, err := ParseUSD(p.WebSearch); err != nil {
		errs = append(errs, fmt.Errorf("%s.web_search %s", key, err))
	}
	if _, err := ParseUSD(p.USFactor); err != nil {
		errs = append(errs, fmt.Errorf("%s.us_factor %s", key, err))
	}
	if p.USFactor != "" && (p.Input == "" || p.Output == "") {
		errs = append(errs, fmt.Errorf("%s.us_factor needs %s.input and %s.output", key, key, key))
	}
	if p.LongPromptTokens < 0 {
		errs = append(errs, fmt.Errorf("%s.long_prompt_tokens must not be negative", key))
	}
	if (p.LongPromptTokens > 0) != (p.LongPromptFactor != "") {
		errs = append(errs, fmt.Errorf("%s.long_prompt_tokens and %s.long_prompt_factor go together", key, key))
	}
	if !p.tokenPrices() {
		// A price per call or per search alone: no token rates to check.
		return errs
	}
	if p.Input == "" || p.Output == "" {
		errs = append(errs, fmt.Errorf("%s needs input and output once any price per token is set", key))
	}
	if messages && p.CacheRead == "" {
		errs = append(errs, fmt.Errorf("%s.cache_read is required for a messages alias", key))
	}
	return errs
}

// natsBasePath is the only path of a nats base URL.
const natsBasePath = "/api/v1"

// isNATSBase reports whether a base URL has the nats scheme.
func isNATSBase(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Scheme == "nats"
}

// checkBaseURL says what is wrong with a base URL, never quoting it.
func checkBaseURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("is required")
	}
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "nats" {
		if !natsapi.ValidService(u.Host) || strings.TrimSuffix(u.Path, "/") != natsBasePath || u.RawPath != "" {
			return errors.New("must be nats://{service}/api/v1 with a natsapi service name")
		}
	} else if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an http or https URL, or nats://{service}/api/v1")
	}
	if u.User != nil {
		return errors.New("must not carry user info; the key is a vault credential")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("must not carry a query or a fragment")
	}
	return nil
}

func validCredentialName(name string) bool {
	return name != "" && len(name) <= 128 && !strings.ContainsAny(name, credentialForbidden)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
