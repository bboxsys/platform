package instance

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
)

// Defaults of a RemoteGateway.
const (
	// DefaultRemoteGatewayRefresh is how often the aliases are read again
	// when RemoteGatewayOptions.Refresh is zero.
	DefaultRemoteGatewayRefresh = time.Minute
	// RemoteGatewayStartTimeout bounds the first read of the aliases, made
	// by NewRemoteGateway before it returns.
	RemoteGatewayStartTimeout = 5 * time.Second
)

const (
	// remoteGatewayReadTimeout bounds each later read of the aliases.
	remoteGatewayReadTimeout = 15 * time.Second
	// maxRemoteModelsBytes bounds the answer of GET /models.
	maxRemoteModelsBytes = 1 << 20
	// maxGatewayKeyFileBytes bounds the key file.
	maxGatewayKeyFileBytes = 4 << 10
)

// RemoteGatewayOptions configures NewRemoteGateway.
type RemoteGatewayOptions struct {
	// URL is the remote gateway's /v1 base, for example
	// https://gateway.example.com/v1: an https URL (http only for a
	// loopback host) with no user info, query or fragment. Required.
	URL string
	// KeyFile is a file that holds the gateway key (the bgw_ secret a
	// gateway's console makes) and nothing else but white space. It is
	// read again when it changes, so a rotated key is used without a
	// restart. Exactly one of KeyFile and Key is set.
	KeyFile string
	// Key returns the gateway key of one request, for a host that keeps
	// it somewhere else. It must not block for long, and its error must
	// not carry the key.
	Key func(ctx context.Context) (string, error)
	// Alias is the default model of a new conversation when set
	// (ModelGateway.Alias). It need not be offered yet when the gateway
	// cannot be reached at the start.
	Alias string
	// OfferCredentials offers the host's model credentials beside the
	// aliases (ModelGateway.OfferCredentials), so a conversation still
	// has a model while the gateway cannot be reached.
	OfferCredentials bool
	// Attribution names the caller of each run to the gateway
	// (ModelGateway.Attribution). Off by default.
	Attribution bool
	// Accounts are the accounts whose callers are offered the gateway's
	// aliases, as the host's configuration names them: account ids or
	// names, or "*" for every account. The RemoteGateway only carries
	// them (RemoteGateway.Accounts); the host turns them into
	// ModelGateway.Accounts, since it is the host that knows its accounts.
	// The admin's StartAI offers the aliases to the admin account alone
	// when this is empty.
	Accounts []string
	// Refresh is how often the aliases are read again; zero means
	// DefaultRemoteGatewayRefresh.
	Refresh time.Duration
	// HTTPClient sends every request, the alias listing included; its
	// transport carries the TLS roots the gateway's certificate is
	// checked against. Nil uses the system roots.
	HTTPClient *http.Client
	// Logger receives one line when the gateway stops answering and one
	// when it answers again, never a line per refresh. Optional.
	Logger *logger.Logger
}

// RemoteGatewayState is what a RemoteGateway last learned of its gateway.
// It carries no key and no URL beyond the configured base.
type RemoteGatewayState struct {
	// URL is the configured /v1 base.
	URL string
	// Aliases is how many messages and chat aliases are offered now.
	Aliases int
	// CheckedAt is when the aliases were last asked for; zero before the
	// first attempt.
	CheckedAt time.Time
	// Error says why the last attempt failed, "" when it succeeded. It
	// never carries the key, a response body or a header.
	Error string
}

// RemoteGateway is the model gateway of another deployment as an
// assistant uses it: a ModelGateway whose bearer is a gateway key instead
// of a platform identity of the gateway's own trust, and whose aliases
// are the ones the gateway's GET /v1/models answers for that key (the
// messages and chat aliases its identity is granted), read at the start
// and again every Refresh. The last list read stays offered while the
// gateway cannot be reached. Make one with NewRemoteGateway and Close it
// when the assistant stops.
type RemoteGateway struct {
	opts RemoteGatewayOptions
	// client lists the aliases: HTTPClient, but following no redirect.
	client *http.Client
	keys   gatewayKeyFile
	// cancel stops the refresh; done is closed when it has ended.
	cancel context.CancelFunc
	done   chan struct{}

	mu      sync.RWMutex
	aliases []GatewayAlias
	state   RemoteGatewayState
}

// NewRemoteGateway checks the options (an error names the field at fault,
// never its value), reads the aliases once, bounded by
// RemoteGatewayStartTimeout, and starts the refresh. A gateway that
// cannot be reached, or a key file that cannot be read yet, is not an
// error: it is logged, the state says so, and the next refresh tries
// again.
func NewRemoteGateway(o RemoteGatewayOptions) (*RemoteGateway, error) {
	o.URL = strings.TrimRight(strings.TrimSpace(o.URL), "/")
	if err := o.validate(); err != nil {
		return nil, err
	}
	if o.Refresh == 0 {
		o.Refresh = DefaultRemoteGatewayRefresh
	}
	client := &http.Client{}
	if o.HTTPClient != nil {
		*client = *o.HTTPClient
	}
	// The key goes to the configured URL and nowhere a redirect names.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithCancel(context.Background())
	r := &RemoteGateway{
		opts:   o,
		client: client,
		keys:   gatewayKeyFile{path: o.KeyFile, log: o.Logger},
		cancel: cancel,
		done:   make(chan struct{}),
		state:  RemoteGatewayState{URL: o.URL},
	}
	r.refresh(ctx, RemoteGatewayStartTimeout)
	go r.run(ctx)
	return r, nil
}

// validate names the field at fault, never its value.
func (o RemoteGatewayOptions) validate() error {
	if o.URL == "" {
		return errors.New("RemoteGatewayOptions.URL is required")
	}
	u, err := url.Parse(o.URL)
	switch {
	case err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return errors.New("RemoteGatewayOptions.URL must be an https URL")
	case u.Scheme == "http" && !loopbackHost(u.Hostname()):
		return errors.New("RemoteGatewayOptions.URL must be https: http is for a loopback host alone")
	case u.User != nil || strings.ContainsAny(o.URL, "?#"):
		return errors.New("RemoteGatewayOptions.URL must not carry user info, a query or a fragment")
	case !strings.HasSuffix(u.Path, "/v1"):
		return errors.New("RemoteGatewayOptions.URL must be the gateway's /v1 base")
	case o.KeyFile == "" && o.Key == nil:
		return errors.New("RemoteGatewayOptions.KeyFile or RemoteGatewayOptions.Key is required")
	case o.KeyFile != "" && o.Key != nil:
		return errors.New("RemoteGatewayOptions.KeyFile and RemoteGatewayOptions.Key exclude each other")
	case o.Refresh < 0:
		return errors.New("RemoteGatewayOptions.Refresh must not be negative")
	}
	return nil
}

// loopbackHost reports whether host is this machine: localhost or a
// loopback address. No name is looked up.
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// run reads the aliases again every Refresh until Close.
func (r *RemoteGateway) run(ctx context.Context) {
	defer close(r.done)
	t := time.NewTicker(r.opts.Refresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.refresh(ctx, remoteGatewayReadTimeout)
		}
	}
}

// refresh reads the aliases once and records what it found. A failed read
// keeps the last list; one that Close interrupted records nothing. Only
// a change between answering and not answering is logged.
func (r *RemoteGateway) refresh(ctx context.Context, timeout time.Duration) {
	at := time.Now()
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	aliases, err := r.read(readCtx)
	if ctx.Err() != nil {
		return
	}
	r.mu.Lock()
	before := r.state.Error
	r.state.CheckedAt = at
	if err != nil {
		r.state.Error = err.Error()
	} else {
		r.state.Error = ""
		r.aliases = aliases
		r.state.Aliases = len(aliases)
	}
	now := r.state
	r.mu.Unlock()

	if r.opts.Logger == nil {
		return
	}
	switch {
	case before == "" && now.Error != "":
		r.opts.Logger.WarnE().Str("reason", now.Error).Int("aliases", now.Aliases).Msg("ai: the remote model gateway does not answer; the aliases last read stay offered")
	case before != "" && now.Error == "":
		r.opts.Logger.InfoE().Int("aliases", now.Aliases).Msg("ai: the remote model gateway answers again")
	}
}

// read asks the gateway for the aliases of the key. Its errors are fixed
// descriptions, fit for the state and the log: a transport's, a decoder's
// or the host's own error may quote what must not be there.
func (r *RemoteGateway) read(ctx context.Context) ([]GatewayAlias, error) {
	key, err := r.token(ctx)
	if err != nil {
		if r.opts.Key != nil {
			return nil, errors.New("the gateway key could not be read")
		}
		return nil, err // gatewayKeyFile's errors are fixed descriptions
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.opts.URL+"/models", nil)
	if err != nil {
		return nil, errors.New("the gateway's URL cannot be used")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		var cert *tls.CertificateVerificationError
		switch {
		case errors.As(err, &cert):
			return nil, errors.New("the gateway's certificate could not be verified")
		case ctx.Err() != nil:
			return nil, errors.New("the gateway did not answer in time")
		}
		return nil, errors.New("the gateway could not be reached")
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("the gateway refused the key (HTTP %d)", resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the gateway answered HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteModelsBytes+1))
	switch {
	case err != nil:
		return nil, errors.New("the gateway's answer could not be read")
	case len(body) > maxRemoteModelsBytes:
		return nil, errors.New("the gateway's answer is too large")
	}
	var list struct {
		Data []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"data"`
	}
	// Without data it is some other server's answer, not an empty list.
	if json.Unmarshal(body, &list) != nil || list.Data == nil {
		return nil, errors.New("the gateway's answer is not a list of models")
	}
	var out []GatewayAlias
	seen := map[string]bool{}
	for _, m := range list.Data {
		if m.ID == "" || seen[m.ID] || (m.Type != GatewayMessages && m.Type != GatewayChat) {
			continue
		}
		seen[m.ID] = true
		out = append(out, GatewayAlias{Name: m.ID, Type: m.Type})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// token is the gateway key of one request.
func (r *RemoteGateway) token(ctx context.Context) (string, error) {
	if r.opts.Key == nil {
		return r.keys.read()
	}
	key, err := r.opts.Key(ctx)
	if err != nil {
		return "", err
	}
	key = strings.TrimSpace(key)
	if !bearerKey(key) {
		return "", errors.New("the gateway key is empty or not a key")
	}
	return key, nil
}

// bearerKey reports whether key can be sent as a bearer: printable ASCII
// without white space, and not empty.
func bearerKey(key string) bool {
	return key != "" && !strings.ContainsFunc(key, func(c rune) bool { return c <= ' ' || c > '~' })
}

// gatewayKeyFile reads the gateway key from a file, again when the file
// changes. Its errors are fixed descriptions without the path: a key
// configured where the path belongs must not reach an error either.
type gatewayKeyFile struct {
	path string
	log  *logger.Logger

	mu     sync.Mutex
	info   os.FileInfo // of the file key was read from; nil before
	key    string
	warned bool
}

func (f *gatewayKeyFile) read() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// The file is looked at before it is read, so a change in between is
	// seen by the next request.
	info, err := os.Stat(f.path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("the key file could not be read")
	}
	f.warnMode(info)
	if f.info != nil && os.SameFile(f.info, info) && f.info.ModTime().Equal(info.ModTime()) && f.info.Size() == info.Size() {
		return f.key, nil
	}
	if info.Size() > maxGatewayKeyFileBytes {
		return "", errors.New("the key file is too large to hold a key")
	}
	b, err := os.ReadFile(f.path)
	if err != nil {
		return "", errors.New("the key file could not be read")
	}
	key := strings.TrimSpace(string(b))
	switch {
	case key == "":
		return "", errors.New("the key file is empty")
	case !bearerKey(key):
		return "", errors.New("the key file must hold the key and nothing else")
	}
	f.info, f.key = info, key
	return key, nil
}

// warnMode warns once of a key file others than its owner can read.
// Windows has no such mode.
func (f *gatewayKeyFile) warnMode(info os.FileInfo) {
	if f.warned || f.log == nil || runtime.GOOS == "windows" || info.Mode().Perm()&0o044 == 0 {
		return
	}
	f.warned = true
	f.log.WarnE().Str("mode", info.Mode().Perm().String()).Msg("ai: the gateway key file is readable by its group or by others; it should be mode 600")
}

// ModelGateway is the gateway as instance.Options.ModelGateway and
// admin.AIOptions take it: URL, Alias, OfferCredentials and HTTPClient
// from the options, More the aliases last read, Token the gateway key,
// Remote set and Attribution as the options have it. Accounts is not set,
// which offers the aliases to every account: a host whose accounts are not
// all to spend this gateway's key sets it on the value answered, from
// RemoteGateway.Accounts.
// Every call answers a new value that shares this RemoteGateway.
func (r *RemoteGateway) ModelGateway() *ModelGateway {
	return &ModelGateway{
		URL:              r.opts.URL,
		Alias:            r.opts.Alias,
		OfferCredentials: r.opts.OfferCredentials,
		HTTPClient:       r.opts.HTTPClient,
		More:             r.Aliases,
		Token:            r.token,
		Remote:           true,
		Attribution:      r.opts.Attribution,
	}
}

// Accounts are RemoteGatewayOptions.Accounts, for the host that turns them
// into ModelGateway.Accounts.
func (r *RemoteGateway) Accounts() []string { return slices.Clone(r.opts.Accounts) }

// Aliases are the messages and chat aliases last read, sorted by name. It
// never blocks and never calls the gateway.
func (r *RemoteGateway) Aliases() []GatewayAlias {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.aliases)
}

// State is what the last read of the aliases found.
func (r *RemoteGateway) State() RemoteGatewayState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state
}

// Close stops the refresh. It is safe to call more than once.
func (r *RemoteGateway) Close() {
	r.cancel()
	<-r.done
}
