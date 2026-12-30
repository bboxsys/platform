package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
)

// SignInKubernetes is the --signin kind of an agent on Kubernetes.
const SignInKubernetes = "kubernetes"

// DefaultTokenFile is the ServiceAccount token a pod has by default.
const DefaultTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// renewFraction is how far into its lifetime a JWT is renewed.
const renewFraction = 0.75

// session holds the agent's configuration and keeps its JWT current: a
// paired host reads it from its file and renews it there; an agent that
// signs in keeps it in memory and signs in again.
type session struct {
	a *app

	// signIn is the --signin kind, empty for a paired host.
	signIn    string
	adminURL  string
	tokenFile string
	// bearerFlags are the --bearer-file flags as given; bearerFile is where
	// the JWT is kept for programs beside the agent, empty for none, and
	// serviceBearers the files of tokens that are good at one service.
	bearerFlags    []string
	bearerFile     string
	serviceBearers []*serviceBearer
	// bearerTokens are the tokens in those files and bearersOf the agent
	// they are of; one link after the other has them.
	bearerTokens *serviceTokens
	bearersOf    string

	mu  sync.Mutex
	cfg *host.AgentConfig
	// loadedAt stands in for a JWT's issue time when it has none.
	loadedAt time.Time
	// written is the file content this process wrote last, so the file
	// watcher can tell its own renewal from an edit.
	written []byte
	// bearerWritten is set while the bearer file holds the current JWT.
	bearerWritten bool
	// accessMissed is the access version a renewal was made for and did not
	// bring, "" for none (access.go).
	accessMissed string
}

// errSignInRefused is the admin's 401 to a sign-in.
var errSignInRefused = errors.New("sign-in refused")

// callError is a call of the agent to the admin that did not get what it
// asked for: the status it was answered, 0 when no answer came.
type callError struct {
	err    error
	status int
}

func (e *callError) Error() string { return e.err.Error() }
func (e *callError) Unwrap() error { return e.err }

// identityRefused reports whether err is the admin's 401: what it answers an
// agent that is not on record. It has no 403 for one, so a 403 is somebody
// else's, as a 5xx is.
func identityRefused(err error) bool {
	var call *callError
	return errors.As(err, &call) && call.status == http.StatusUnauthorized
}

// cannotTell reports whether err says nothing of the agent: no answer came,
// or a 5xx, the admin's own when it cannot judge a sign-in yet included.
func cannotTell(err error) bool {
	var call *callError
	return errors.As(err, &call) && (call.status == 0 || call.status >= 500)
}

// load reads the paired configuration, or signs in.
func (s *session) load(ctx context.Context) error {
	if s.signIn != "" {
		cfg, err := s.doSignIn(ctx)
		if err != nil {
			return err
		}
		s.set(cfg)
		s.writeBearer()
		return nil
	}
	cfg, err := host.AgentConfigFromFile(s.a.configFile)
	if err != nil {
		return err
	}
	s.set(cfg)
	s.writeBearer()
	return nil
}

func (s *session) set(cfg *host.AgentConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	s.loadedAt = time.Now()
}

// current is a copy of the configuration.
func (s *session) current() *host.AgentConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := *s.cfg
	return &c
}

// token is the agent's JWT, the bearer of every API call.
func (s *session) token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.JWT
}

// expiry answers when the JWT expires and when to renew it; both are zero
// for a JWT that does not expire.
func (s *session) expiry() (expires, renewAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	issued := s.loadedAt
	expires = s.cfg.JWTExpiresAt
	if claims, err := jwt.DecodeUserClaims(s.cfg.JWT); err == nil {
		if claims.Expires > 0 {
			expires = time.Unix(claims.Expires, 0)
		}
		if claims.IssuedAt > 0 {
			issued = time.Unix(claims.IssuedAt, 0)
		}
	}
	if expires.IsZero() {
		return time.Time{}, time.Time{}
	}
	lifetime := expires.Sub(issued)
	if lifetime < 0 {
		lifetime = 0
	}
	return expires, issued.Add(time.Duration(float64(lifetime) * renewFraction))
}

// expired reports whether the JWT's own time is over.
func (s *session) expired() bool {
	expires, _ := s.expiry()
	return !expires.IsZero() && !time.Now().Before(expires)
}

// renewDue reports whether the JWT should be renewed now.
func (s *session) renewDue() bool {
	_, at := s.expiry()
	return !at.IsZero() && !time.Now().Before(at)
}

// adminBase is the admin's HTTPS URL for sign-in and renewal.
func (s *session) adminBase() string {
	if s.signIn != "" {
		return strings.TrimRight(s.adminURL, "/")
	}
	cfg := s.current()
	if cfg.AdminURL != "" {
		return strings.TrimRight(cfg.AdminURL, "/")
	}
	for _, t := range cfg.Transports {
		if t.Kind == user.TransportHTTPS {
			return strings.TrimRight(t.URL, "/")
		}
	}
	return ""
}

// renewed reports what a renewal changed.
type renewed struct {
	// identity is set when a sign-in answered another agent, trust or
	// transports: the connection must be opened again, and the product with
	// it.
	identity bool
}

// renew gets a new JWT: a sign-in again, or a renewal by bearer (through
// the admin URL, else over l) or, once the JWT has expired, by proof of the
// seed. A paired host writes the result back to its file.
func (s *session) renew(ctx context.Context, l *link) (renewed, error) {
	if s.signIn != "" {
		cfg, err := s.doSignIn(ctx)
		if err != nil {
			return renewed{}, err
		}
		old := s.current()
		s.set(cfg)
		s.writeBearer()
		return renewed{identity: identityChanged(old, cfg)}, nil
	}

	expires, _ := s.expiry()
	var (
		ans renewAnswer
		err error
	)
	if !expires.IsZero() && time.Until(expires) < 30*time.Second {
		ans, err = s.renewByProof(ctx)
	} else {
		ans, err = s.renewByBearer(ctx, l)
		if errors.Is(err, errUnauthorized) {
			ans, err = s.renewByProof(ctx)
		}
	}
	if err != nil {
		return renewed{}, err
	}
	s.mu.Lock()
	s.cfg.JWT = ans.JWT
	s.cfg.JWTExpiresAt = ans.ExpiresAt
	s.loadedAt = time.Now()
	s.mu.Unlock()
	s.writeBearer()
	if err := s.save(ans); err != nil {
		return renewed{}, fmt.Errorf("renewed, but the configuration was not written: %w", err)
	}
	return renewed{}, nil
}

// identityChanged reports whether a sign-in answered more than fresh
// credentials for the same agent. The certificate is no part of it: the
// admin issues a new one at every sign-in, and a sign-in follows every
// config notice, so it would end the product at each change of its section.
// The link keeps the one it was opened with, and the next one takes the
// current one; a link whose certificate the server refuses at a reconnect is
// lost and opened again.
func identityChanged(old, cfg *host.AgentConfig) bool {
	if old.Seed != cfg.Seed || old.AccountID != cfg.AccountID || !bytes.Equal(old.CA, cfg.CA) ||
		len(old.Transports) != len(cfg.Transports) {
		return true
	}
	for i := range old.Transports {
		if old.Transports[i] != cfg.Transports[i] {
			return true
		}
	}
	return false
}

// renewAnswer is the answer of POST /api/v1/agents/renew.
type renewAnswer struct {
	JWT       string    `json:"jwt"`
	ExpiresAt time.Time `json:"jwt_expires_at"`
}

var errUnauthorized = errors.New("renewal refused")

// renewByBearer renews with the JWT as bearer, over HTTPS when the admin
// URL answers and over the NATS link otherwise. Each request carries a
// fresh proof of the seed as its body (renewProof): an admin that requires
// one renews only with it, an older one reads the bearer alone.
func (s *session) renewByBearer(ctx context.Context, l *link) (renewAnswer, error) {
	cfg := s.current()
	base := s.adminBase()
	var httpErr error
	if base != "" {
		client, err := s.a.httpClient(cfg.CA, "")
		if err != nil {
			return renewAnswer{}, err
		}
		proof, _ := renewProof(cfg.Seed)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/agents/renew", bodyOf(proof))
		if err != nil {
			return renewAnswer{}, err
		}
		req.Header.Set("Authorization", "Bearer "+cfg.JWT)
		req.Header.Set(natsapi.HeaderAccountID, cfg.AccountID)
		if proof != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err == nil {
			return readRenewAnswer(resp)
		}
		httpErr = err
	}
	if l != nil && l.mc != nil {
		proof, _ := renewProof(cfg.Seed)
		resp, err := l.Do(ctx, http.MethodPost, "/api/v1/agents/renew", bodyOf(proof))
		if err != nil {
			return renewAnswer{}, err
		}
		return readRenewAnswer(resp)
	}
	if httpErr != nil {
		return renewAnswer{}, httpErr
	}
	return renewAnswer{}, errors.New("no admin URL to renew at")
}

// renewByProof renews an expired JWT with a signature of the seed over
// renew:{public_key}:{at}. Only HTTPS can carry it: NATS refuses the
// expired JWT.
func (s *session) renewByProof(ctx context.Context) (renewAnswer, error) {
	cfg := s.current()
	base := s.adminBase()
	if base == "" {
		return renewAnswer{}, errors.New("the JWT has expired and there is no admin URL to renew at")
	}
	body, err := renewProof(cfg.Seed)
	if err != nil {
		return renewAnswer{}, err
	}
	client, err := s.a.httpClient(cfg.CA, "")
	if err != nil {
		return renewAnswer{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/agents/renew", bytes.NewReader(body))
	if err != nil {
		return renewAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(natsapi.HeaderAccountID, cfg.AccountID)
	resp, err := client.Do(req)
	if err != nil {
		return renewAnswer{}, err
	}
	return readRenewAnswer(resp)
}

// renewProof is the admin's RenewProof as JSON (host.RenewProof).
func renewProof(seed string) ([]byte, error) { return host.RenewProof(seed) }

// bodyOf is a request body for b, nil for none.
func bodyOf(b []byte) io.Reader {
	if b == nil {
		return nil
	}
	return bytes.NewReader(b)
}

func readRenewAnswer(resp *http.Response) (renewAnswer, error) {
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		io.Copy(io.Discard, resp.Body)
		return renewAnswer{}, &callError{errUnauthorized, resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return renewAnswer{}, fmt.Errorf("renewal answered %d", resp.StatusCode)
	}
	var ans renewAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ans); err != nil {
		return renewAnswer{}, fmt.Errorf("renewal answer: %w", err)
	}
	if ans.JWT == "" {
		return renewAnswer{}, errors.New("renewal answered no JWT")
	}
	return ans, nil
}

// doSignIn signs in with the ServiceAccount token, read again from its
// file each time: the kubelet replaces it before it expires.
func (s *session) doSignIn(ctx context.Context) (*host.AgentConfig, error) {
	if s.signIn != SignInKubernetes {
		return nil, fmt.Errorf("unknown --signin kind %q", s.signIn)
	}
	credential, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("error reading the token file: %w", err)
	}
	body, _ := json.Marshal(map[string]string{
		"kind":       s.signIn,
		"credential": strings.TrimSpace(string(credential)),
	})
	var configCA []byte
	s.mu.Lock()
	if s.cfg != nil {
		configCA = s.cfg.CA
	}
	s.mu.Unlock()
	client, err := s.a.httpClient(configCA, "")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.adminURL, "/")+"/api/v1/agents/signin", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, &callError{err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		io.Copy(io.Discard, resp.Body)
		return nil, &callError{errSignInRefused, resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return nil, &callError{fmt.Errorf("sign-in answered %d", resp.StatusCode), resp.StatusCode}
	}
	var cfg host.AgentConfig
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("sign-in answer: %w", err)
	}
	if cfg.JWT == "" || cfg.Seed == "" {
		return nil, errors.New("sign-in answered no credentials")
	}
	return &cfg, nil
}

// save writes the renewed JWT into the paired configuration file, keeping
// every other key as it is.
func (s *session) save(ans renewAnswer) error {
	data, err := os.ReadFile(s.a.configFile)
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return err
	}
	doc["jwt"], _ = json.Marshal(ans.JWT)
	if ans.ExpiresAt.IsZero() {
		delete(doc, "jwt_expires_at")
	} else {
		doc["jwt_expires_at"], _ = json.Marshal(ans.ExpiresAt)
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.written = out
	s.mu.Unlock()
	return writeFileAtomic(s.a.configFile, out)
}

// reloadIfChanged reads the paired configuration file again and answers
// whether it holds something other than what this process wrote.
func (s *session) reloadIfChanged() (bool, error) {
	if s.signIn != "" {
		return false, nil
	}
	data, err := os.ReadFile(s.a.configFile)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	own := bytes.Equal(data, s.written)
	s.mu.Unlock()
	if own {
		return false, nil
	}
	cfg, err := host.AgentConfigFromFile(s.a.configFile)
	if err != nil {
		return false, err
	}
	s.set(cfg)
	s.writeBearer()
	return true, nil
}

// writeBearer writes the current JWT to the bearer file, when one is set:
// the JWT alone, mode 0600, replaced by a rename.
func (s *session) writeBearer() {
	if s.bearerFile == "" {
		return
	}
	err := writeFileAtomic(s.bearerFile, []byte(s.token()))
	s.mu.Lock()
	s.bearerWritten = err == nil
	s.mu.Unlock()
	if err != nil {
		s.a.l.WarnE().Err(err).Msg("bearer file not written")
		return
	}
	s.a.l.DebugE().Str("bearerFile", s.bearerFile).Msg("bearer file written")
}

// bearerReady reports whether each bearer file, if any, holds its token.
func (s *session) bearerReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.serviceBearers {
		if b.written == "" {
			return false
		}
	}
	return s.bearerFile == "" || s.bearerWritten
}

// removeBearer removes the bearer files when the agent stops.
func (s *session) removeBearer() {
	if s.bearerFile != "" {
		s.removeBearerFile(s.bearerFile)
	}
	s.removeServiceBearers()
}

// removeServiceBearers removes the files of tokens for one service.
func (s *session) removeServiceBearers() {
	for _, b := range s.serviceBearers {
		s.removeBearerFile(b.file)
	}
}

func (s *session) removeBearerFile(file string) {
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.a.l.WarnE().Err(err).Msg("bearer file not removed")
	}
}

// writeFileAtomic writes data to path (mode 0600) through a temporary file
// beside it and a rename.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
