package admin

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/logger"
)

// Configuration keys of the assistant's remote model gateway, the same in
// every product that hosts the admin's assistant.
const (
	// AIGatewayURLKey is the remote gateway's /v1 base. Unset, the
	// assistant uses the vault's model credentials alone.
	AIGatewayURLKey = "ai.gateway_url"
	// AIGatewayKeyFileKey is the file that holds the gateway key.
	// Required with AIGatewayURLKey.
	AIGatewayKeyFileKey = "ai.gateway_key_file"
	// AIGatewayAliasKey is the default model of a new conversation.
	// Optional.
	AIGatewayAliasKey = "ai.gateway_alias"
	// AIGatewayOfferCredentialsKey offers the vault's model credentials
	// beside the aliases. Default true.
	AIGatewayOfferCredentialsKey = "ai.gateway_offer_credentials"
	// AIGatewayRefreshKey is how often the aliases are read again, a
	// duration with its unit ("1m"), a second or more. Unset or zero,
	// instance.DefaultRemoteGatewayRefresh.
	AIGatewayRefreshKey = "ai.gateway_refresh"
	// AIGatewayCAFileKey is a PEM file of the roots the gateway's
	// certificate is checked against, for a gateway behind a private CA.
	// Unset, the system roots.
	AIGatewayCAFileKey = "ai.gateway_ca_file"
	// AIGatewayAttributionKey names the caller of each run to the gateway
	// (the account, the caller and the session, as headers the gateway
	// records on the call). Default false: they are this deployment's ids.
	AIGatewayAttributionKey = "ai.gateway_attribution"
	// AIGatewayAccountsKey lists the accounts whose callers are offered
	// the gateway's aliases: account ids or names, or "*" for every
	// account. Unset or empty, the admin account alone: a deployment
	// whose other accounts belong to other people does not pay for their
	// questions by default. It is a list, so a name may hold spaces. An
	// entry is looked up while the assistant runs, so an account made
	// later counts; one that names no account is warned of at the start.
	// Names are not unique: one means the oldest account that has it. An
	// id is exact.
	AIGatewayAccountsKey = "ai.gateway_accounts"
)

// minAIGatewayRefresh is the shortest AIGatewayRefreshKey taken. A number
// without a unit is read as nanoseconds, which would ask the gateway
// without a pause.
const minAIGatewayRefresh = time.Second

// AIConfig is the part of a host's configuration AIRemoteGateway reads; a
// *viper.Viper is one.
type AIConfig interface {
	IsSet(key string) bool
	GetString(key string) string
	GetBool(key string) bool
	GetDuration(key string) time.Duration
	GetStringSlice(key string) []string
}

// AIRemoteGateway reads the assistant's remote model gateway from a
// host's configuration (the AIGateway keys above) and starts it. It
// answers nil and no error when AIGatewayURLKey is unset. An error names
// the key at fault, never a value. The host passes the result as
// AIOptions.RemoteGateway; StartAI then owns it.
//
// It reads the gateway's aliases once before it answers, so a gateway
// that cannot be reached holds the start for up to
// instance.RemoteGatewayStartTimeout. Another gateway key set without
// AIGatewayURLKey is not an error: one warning names it, since the
// gateway is then not used.
func AIRemoteGateway(c AIConfig, l *logger.Logger) (*instance.RemoteGateway, error) {
	if c == nil {
		return nil, nil
	}
	base := ""
	if c.IsSet(AIGatewayURLKey) {
		base = strings.TrimSpace(c.GetString(AIGatewayURLKey))
	}
	if base == "" {
		warnAIGatewayWithoutURL(c, l)
		return nil, nil
	}
	keyFile := strings.TrimSpace(c.GetString(AIGatewayKeyFileKey))
	if keyFile == "" {
		return nil, fmt.Errorf("%s is required with %s", AIGatewayKeyFileKey, AIGatewayURLKey)
	}
	refresh, err := aiGatewayRefresh(c)
	if err != nil {
		return nil, err
	}
	offer := true
	if c.IsSet(AIGatewayOfferCredentialsKey) {
		offer = c.GetBool(AIGatewayOfferCredentialsKey)
	}
	var client *http.Client
	if caFile := strings.TrimSpace(c.GetString(AIGatewayCAFileKey)); caFile != "" {
		if client, err = aiGatewayClient(caFile); err != nil {
			return nil, err
		}
	}
	rg, err := instance.NewRemoteGateway(instance.RemoteGatewayOptions{
		URL:              base,
		KeyFile:          keyFile,
		Alias:            strings.TrimSpace(c.GetString(AIGatewayAliasKey)),
		OfferCredentials: offer,
		Attribution:      c.IsSet(AIGatewayAttributionKey) && c.GetBool(AIGatewayAttributionKey),
		Accounts:         c.GetStringSlice(AIGatewayAccountsKey),
		Refresh:          refresh,
		HTTPClient:       client,
		Logger:           l,
	})
	if err != nil {
		// The other options are checked above, so what is left to refuse is
		// the URL. The error names the option, never its value; here the
		// option is named as the configuration has it.
		return nil, fmt.Errorf("%s %s", AIGatewayURLKey, strings.TrimPrefix(err.Error(), "RemoteGatewayOptions.URL "))
	}
	return rg, nil
}

// warnAIGatewayWithoutURL warns of gateway keys that are set while
// AIGatewayURLKey is not, naming the keys and none of their values.
func warnAIGatewayWithoutURL(c AIConfig, l *logger.Logger) {
	if l == nil {
		return
	}
	var set []string
	for _, key := range []string{AIGatewayKeyFileKey, AIGatewayAliasKey, AIGatewayOfferCredentialsKey, AIGatewayRefreshKey, AIGatewayCAFileKey, AIGatewayAttributionKey, AIGatewayAccountsKey} {
		value := c.GetString(key)
		if key == AIGatewayAccountsKey {
			value = strings.Join(c.GetStringSlice(key), "")
		}
		if c.IsSet(key) && strings.TrimSpace(value) != "" {
			set = append(set, key)
		}
	}
	if len(set) > 0 {
		l.WarnE().Strs("keys", set).Msg("ai: gateway keys are set without " + AIGatewayURLKey + "; the remote model gateway is not used")
	}
}

// aiGatewayRefresh reads AIGatewayRefreshKey; zero means the default.
func aiGatewayRefresh(c AIConfig) (time.Duration, error) {
	if !c.IsSet(AIGatewayRefreshKey) {
		return 0, nil
	}
	d := c.GetDuration(AIGatewayRefreshKey)
	switch {
	case d < 0:
		return 0, fmt.Errorf("%s must not be negative", AIGatewayRefreshKey)
	case d == 0:
		// A configuration reads text that is no duration as zero.
		if s := strings.TrimSpace(c.GetString(AIGatewayRefreshKey)); s != "" {
			if _, err := time.ParseDuration(s); err != nil {
				return 0, fmt.Errorf("%s is not a duration such as 1m", AIGatewayRefreshKey)
			}
		}
	case d < minAIGatewayRefresh:
		return 0, fmt.Errorf("%s must be a second or more, with its unit, such as 1m", AIGatewayRefreshKey)
	}
	return d, nil
}

// aiGatewayClient is the HTTP client of a gateway whose certificate is
// checked against the roots in caFile alone. It has no timeout of its own:
// a turn streams for as long as its run's context allows.
func aiGatewayClient(caFile string) (*http.Client, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		// Without the path, which is a configured value.
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return nil, fmt.Errorf("%s: the file cannot be read: %w", AIGatewayCAFileKey, err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s: the file holds no PEM certificate", AIGatewayCAFileKey)
	}
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
	}}, nil
}
