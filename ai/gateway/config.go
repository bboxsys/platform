package gateway

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mitchellh/mapstructure"
)

// Upstream kinds.
const (
	// KindOpenAICompatible is an API that serves the OpenAI /embeddings
	// route and the Cohere and Jina /rerank route under one base URL:
	// OpenRouter, and local servers such as llama.cpp and vLLM.
	KindOpenAICompatible = "openai_compatible"
)

// Alias types.
const (
	TypeEmbedding = "embedding"
	TypeRerank    = "rerank"
)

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
}

// Upstream is one model API the gateway calls.
type Upstream struct {
	// Kind is the API dialect; KindOpenAICompatible is the only one.
	Kind string `mapstructure:"kind"`
	// BaseURL is the base the routes hang off, for example
	// https://openrouter.ai/api/v1. No user info, query or fragment.
	BaseURL string `mapstructure:"base_url"`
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
	// "provider" object. Nil means true; set it false for a local server
	// that refuses unknown fields.
	ProviderPolicy *bool `mapstructure:"provider_policy"`
}

// SendsProviderPolicy reports whether calls carry the provider object.
func (u Upstream) SendsProviderPolicy() bool {
	return u.ProviderPolicy == nil || *u.ProviderPolicy
}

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
	// Type is TypeEmbedding or TypeRerank.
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
}

// DataPolicy is the data collection policy the alias sends: its
// DataCollection, or DataCollectionDeny when it names none.
func (a Alias) DataPolicy() string {
	if a.DataCollection == "" {
		return DataCollectionDeny
	}
	return a.DataCollection
}

// hostKeys are keys of the [gateway_server] section that the host reads
// itself; ParseConfig neither decodes nor reports them.
var hostKeys = map[string]bool{
	"port":               true,
	"trusted_accounts":   true,
	"trust_all_accounts": true,
	"nats_api":           true,
}

// ParseConfig decodes the [gateway_server] section (viper's
// GetStringMap("gateway_server")) and returns the keys it did not know,
// sorted. The host's own keys (port, trusted_accounts, trust_all_accounts,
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
		if u.Kind != KindOpenAICompatible {
			errs = append(errs, fmt.Errorf("%s.kind must be %s", key, KindOpenAICompatible))
		}
		if err := checkBaseURL(u.BaseURL); err != nil {
			errs = append(errs, fmt.Errorf("%s.base_url %s", key, err))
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
		case TypeRerank:
			if a.Dimensions != 0 {
				errs = append(errs, fmt.Errorf("%s.dimensions applies to an embedding alias only", key))
			}
			if a.InputType != "" {
				errs = append(errs, fmt.Errorf("%s.input_type applies to an embedding alias only", key))
			}
		default:
			errs = append(errs, fmt.Errorf("%s.type must be %s or %s", key, TypeEmbedding, TypeRerank))
		}
		if a.Upstream == "" {
			errs = append(errs, fmt.Errorf("%s.upstream is required", key))
		} else if _, ok := c.Upstreams[a.Upstream]; !ok {
			errs = append(errs, fmt.Errorf("%s.upstream names no upstream under gateway_server.upstreams", key))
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
	return errors.Join(errs...)
}

// checkBaseURL says what is wrong with a base URL, never quoting it.
func checkBaseURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("is required")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("must be an http or https URL")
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
