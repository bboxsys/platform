package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/nats-io/nats.go"
)

// Outcome kinds: what went wrong with a call, as the usage record's error,
// the call's log line and the upstreams view say it. None carries a text,
// a URL or a key.
const (
	OutcomeNoKey        = "no_key"
	OutcomeKeyType      = "key_type"
	OutcomeNoVault      = "no_vault"
	OutcomeVault        = "vault_error"
	OutcomeFile         = "credential_file_unreadable"
	OutcomeImport       = "credential_import_failed"
	OutcomeUpstreamAuth = "upstream_auth"
	OutcomeTimeout      = "timeout"
	OutcomeUnreachable  = "unreachable"
	OutcomeMalformed    = "malformed"
	OutcomeCanceled     = "canceled"
	// An upstream answer other than 200 that is not about the key is
	// "status_" and the code, for example status_429.
	outcomeStatusPrefix = "status_"
)

const (
	// maxAnswerBytes bounds an upstream answer: 1000 embeddings of 4096
	// dimensions as JSON numbers is about 50 MB.
	maxAnswerBytes = 64 << 20
	// keyFileInterval is how often a credential file is read again when
	// keys are looked up.
	keyFileInterval = 30 * time.Second
)

// upstream is one configured upstream and what the gateway last saw of it.
type upstream struct {
	name    string
	cfg     Upstream
	base    string
	timeout time.Duration
	http    *http.Client
	file    *keyFile
	// nats is set for an upstream reached over natsapi (base_url
	// nats://{service}/api/v1).
	nats bool
	// rankBase is a cloud upstream's rerank host (cloud.go); tokens its
	// Vertex token source.
	rankBase string
	tokens   tokenCache

	mu        sync.Mutex
	lastError string
	lastErrAt time.Time
	lastOKAt  time.Time
	keyState  string
	// savedKind and savedAt are the outcome kind and time last written
	// to the store (laststate.go), dirty is true while outcomes noted
	// since are not, and persist writes the record. saveMu orders the
	// writes.
	savedKind string
	savedAt   time.Time
	dirty     bool
	persist   func(lastState) error
	saveMu    sync.Mutex

	balance balanceCache
}

// keyFile follows an upstream's credential_file.
type keyFile struct {
	path string

	mu       sync.Mutex
	checked  time.Time
	imported [sha256.Size]byte
	done     bool
	problem  string
}

// newUpstream builds an upstream. Over HTTPS its calls go through a copy
// of client (a new one when nil); over NATS through natsapi on the
// connection conn returns at each call, inside wrap when the host gave
// one (Options.NATSTransport). No client follows a redirect: a 3xx is
// the upstream's answer (noRedirects).
func newUpstream(name string, u Upstream, client *http.Client, conn func() *nats.Conn, wrap func(http.RoundTripper) http.RoundTripper) *upstream {
	up := &upstream{
		name:    name,
		cfg:     u,
		base:    strings.TrimRight(strings.TrimSpace(u.BaseURL), "/"),
		timeout: u.TimeoutOrDefault(),
		nats:    u.OverNATS(),
	}
	switch {
	case up.nats:
		var rt http.RoundTripper = &natsTransport{conn: conn, timeout: up.timeout}
		if wrap != nil {
			if wrapped := wrap(rt); wrapped != nil {
				rt = wrapped
			}
		}
		up.http = &http.Client{Transport: rt}
	case client != nil:
		// A copy: the host's own client is left as it is.
		c := *client
		up.http = &c
	default:
		up.http = &http.Client{}
	}
	up.http.CheckRedirect = noRedirects
	if cloudKind(u.Kind) {
		up.base, up.rankBase = cloudBases(u)
	}
	if u.CredentialFile != "" {
		up.file = &keyFile{path: u.CredentialFile}
	}
	return up
}

// noRedirects keeps an upstream client from following a redirect: the
// 3xx answer itself comes back, and the call fails with its status.
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// natsTransport carries an upstream's calls over natsapi on the gateway's
// own NATS connection, in the gateway's account. The connection is looked
// up for each call: a host may attach its messenger after NewServer. The
// upstream's timeout is the wait for each message of the answer, so a long
// first answer is not cut at natsapi's default.
type natsTransport struct {
	conn    func() *nats.Conn
	timeout time.Duration
}

func (t *natsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var nc *nats.Conn
	if t.conn != nil {
		nc = t.conn()
	}
	if nc == nil || !nc.IsConnected() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, natsapi.ErrNotConnected
	}
	return (&natsapi.Transport{Conn: nc, Timeout: t.timeout}).RoundTrip(req)
}

// natsUnavailable reports whether a call over NATS failed because there is
// no connection or no instance of the service answered: the upstream is
// unavailable (503) and its alias's fallback applies.
func natsUnavailable(err error) bool {
	return errors.Is(err, natsapi.ErrNoService) || errors.Is(err, natsapi.ErrNotConnected) ||
		errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrConnectionDraining)
}

// syncKeyFile imports the upstream's credential file into the vault when
// its content changed since the last import. Unless force is set it reads
// the file at most every keyFileInterval. Failures are logged by kind,
// with the credential's name and never the file's content.
func (s *Server) syncKeyFile(ctx context.Context, up *upstream, force bool) {
	f := up.file
	f.mu.Lock()
	defer f.mu.Unlock()
	if !force && time.Since(f.checked) < keyFileInterval {
		return
	}
	f.checked = time.Now()
	report := func(problem string, err error) {
		if problem == f.problem {
			return
		}
		f.problem = problem
		ev := s.Logger.WarnE().Str("upstream", up.name).Str("credential", up.cfg.Credential).Str("reason", problem)
		if err != nil {
			ev = ev.Str("error", safeErr(err))
		}
		ev.Msg("gateway: the credential file was not imported; the upstream answers 503 until the vault holds a key")
	}
	raw, err := os.ReadFile(f.path)
	if err != nil {
		report(OutcomeFile, nil)
		return
	}
	value := strings.TrimSpace(string(raw))
	if value == "" {
		report(OutcomeFile, nil)
		return
	}
	sum := sha256.Sum256([]byte(value))
	if f.done && sum == f.imported {
		return
	}
	if s.opts.Keys == nil {
		report(OutcomeNoVault, nil)
		return
	}
	if err := s.opts.Keys.Import(ctx, up.cfg.Credential, value); err != nil {
		if errors.Is(err, ErrKeyType) {
			report(OutcomeKeyType, nil)
		} else {
			report(OutcomeImport, err)
		}
		return
	}
	f.imported = sum
	f.done = true
	f.problem = ""
	s.Logger.InfoE().Str("upstream", up.name).Str("credential", up.cfg.Credential).Msg("gateway: imported the credential file into the vault")
}

// resolveKey returns the upstream's key, or the reason there is none. An
// upstream without a credential needs no key.
func (s *Server) resolveKey(ctx context.Context, up *upstream) (string, string) {
	if up.cfg.Credential == "" {
		return "", ""
	}
	if up.file != nil {
		s.syncKeyFile(ctx, up, false)
	}
	reason := ""
	key := ""
	if s.opts.Keys == nil {
		reason = OutcomeNoVault
	} else {
		k, err := s.opts.Keys.Key(ctx, up.cfg.Credential)
		switch {
		case err == nil && k != "":
			key = k
		case err == nil || errors.Is(err, ErrNoKey):
			reason = OutcomeNoKey
		case errors.Is(err, ErrKeyType):
			reason = OutcomeKeyType
		default:
			reason = OutcomeVault
		}
	}
	if reason == OutcomeNoKey && up.file != nil {
		up.file.mu.Lock()
		if up.file.problem != "" {
			reason = up.file.problem
		}
		up.file.mu.Unlock()
	}
	up.mu.Lock()
	changed := up.keyState != reason
	up.keyState = reason
	up.mu.Unlock()
	if changed && reason != "" {
		s.Logger.WarnE().Str("upstream", up.name).Str("credential", up.cfg.Credential).Str("reason", reason).Msg("gateway: no key for the upstream; it answers 503")
	}
	return key, reason
}

// upstreamUsage is the usage an upstream reports. Cost is OpenRouter's
// usage.cost, in credits, which are US dollars.
type upstreamUsage struct {
	PromptTokens int64           `json:"prompt_tokens"`
	TotalTokens  int64           `json:"total_tokens"`
	Cost         json.RawMessage `json:"cost"`
}

// tokens is the input token count: prompt_tokens, else total_tokens.
func (u *upstreamUsage) tokens() int64 {
	if u == nil {
		return 0
	}
	if u.PromptTokens > 0 {
		return u.PromptTokens
	}
	return u.TotalTokens
}

// reportsCost reports whether the answer carries a cost.
func (u *upstreamUsage) reportsCost() bool {
	if u == nil {
		return false
	}
	raw := bytes.TrimSpace(u.Cost)
	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}

// costMicros is the cost in millionths of a US dollar, 0 when the answer
// has none or it is not a finite, non-negative number.
func (u *upstreamUsage) costMicros() int64 {
	if u == nil || len(u.Cost) == 0 {
		return 0
	}
	raw := strings.Trim(strings.TrimSpace(string(u.Cost)), `"`)
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return int64(math.Round(v * 1e6))
}

// callError is a failed upstream call: the status to answer and the kind.
type callError struct {
	status int
	kind   string
	// msg, when set, is what the caller is told; it names keys, never
	// values.
	msg string
}

func (e *callError) Error() string { return "gateway: upstream call failed: " + e.kind }

// post sends one call to the upstream and decodes a 200 answer into out.
// The key is resolved for every call, so a key entered in the console
// applies at once. Nothing from the request, the answer body, the URL or
// the key goes into the error.
func (s *Server) post(ctx context.Context, up *upstream, route string, body any, out any) *callError {
	key, reason := s.resolveKey(ctx, up)
	if reason != "" {
		up.noteResult(reason)
		return &callError{status: http.StatusServiceUnavailable, kind: reason}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return &callError{status: http.StatusInternalServerError, kind: "encode"}
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, up.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, up.base+route, bytes.NewReader(payload))
	if err != nil {
		up.noteResult(OutcomeUnreachable)
		return &callError{status: http.StatusBadGateway, kind: OutcomeUnreachable}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	fail := func(kind string, status int) *callError {
		if kind != OutcomeCanceled {
			up.noteResult(kind)
		}
		return &callError{status: status, kind: kind}
	}
	transport := func(err error) *callError {
		switch {
		case parent.Err() != nil:
			return fail(OutcomeCanceled, 499)
		case ctx.Err() != nil, errors.Is(err, context.DeadlineExceeded):
			return fail(OutcomeTimeout, http.StatusGatewayTimeout)
		case natsUnavailable(err):
			return fail(OutcomeUnreachable, http.StatusServiceUnavailable)
		}
		return fail(OutcomeUnreachable, http.StatusBadGateway)
	}
	resp, err := up.http.Do(req)
	if err != nil {
		return transport(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The body is not read into anything: an upstream may quote the
		// request in it.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fail(OutcomeUpstreamAuth, http.StatusBadGateway)
		}
		return fail(fmt.Sprintf("%s%d", outcomeStatusPrefix, resp.StatusCode), http.StatusBadGateway)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return transport(err)
	}
	if len(raw) > maxAnswerBytes || json.Unmarshal(raw, out) != nil {
		return fail(OutcomeMalformed, http.StatusBadGateway)
	}
	return nil
}

// safeErr is an error's text for a log line: the kind of failure, cut
// short. Vault errors name the credential, never its value.
func safeErr(err error) string {
	msg := err.Error()
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}
