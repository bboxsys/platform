package installation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/nkeys"
)

// JoinOptions configure Join.
type JoinOptions struct {
	Process string
	// AdminURL is https://host[:port] of the admin server; "" takes the one
	// the file names.
	AdminURL string
	Client   *http.Client
	// One of the two. File: a paired host's, read at each try. TokenFile:
	// a ServiceAccount token, read at each try.
	File, TokenFile string
	Log             *logger.Logger
}

// Why a process still waits, as its log says it.
const (
	waitNotPaired = "not paired" // no file, or none of this process
	waitNoAnswer  = "no answer"
	waitNotNow    = "not now" // the admin server cannot judge it yet
	waitRefused   = "refused" // a 401: in no configuration, or deleted
)

const (
	pairPath   = "/api/v1/services/pair"
	signInPath = "/api/v1/services/signin"
	renewPath  = "/api/v1/services/renew"

	// serviceTokenPrefix starts a pairing token of a service process
	// (admin.ServicePairingTokenPrefix).
	serviceTokenPrefix = "bbs1."

	pairTimeout = 20 * time.Second
	// maxConfigurationBytes bounds a ServiceConfiguration, read or answered.
	maxConfigurationBytes = 1 << 20
	maxServiceTokenBytes  = 16 << 10
)

// How long Join waits after a try that failed: the first wait, doubled up to
// the last. Variables for the tests alone.
var (
	joinFirstWait = 2 * time.Second
	joinLastWait  = 30 * time.Second
)

// ErrRefused is wrapped by what a 401 to a pairing, a sign-in or a renewal
// gives: the token is not valid, or the process or its identity is not one
// the admin server knows.
var ErrRefused = errors.New("the admin server refuses this process")

// waiting is a try of Join that failed, and the word for why.
type waiting struct {
	why string
	err error
}

func (w *waiting) Error() string { return w.why + ": " + w.err.Error() }
func (w *waiting) Unwrap() error { return w.err }

// Join gets the ServiceConfiguration of this process. It tries until it has
// it or ctx ends: 2 s, then twice as long each time up to 30 s. A file that
// is not there yet is a try that failed.
//
// Either way the admin server has answered for every identity when Join
// returns: a sign-in hands them out, and those of a paired host's file are
// each renewed first, so the JWTs and the certificate of the answer are new
// (the admin server's client certificate is asked for with them) and the
// file's are not. Join never writes the file: the caller does, with
// WriteConfiguration.
//
// It logs one line for each reason it waits for and one when it has joined,
// never a credential.
func Join(ctx context.Context, o JoinOptions) (*client.ServiceConfiguration, error) {
	if o.Process == "" || (o.File == "") == (o.TokenFile == "") {
		return nil, errors.New("installation: join: a process and one of a file and a token file are needed")
	}
	began := time.Now()
	said := map[string]bool{}
	wait := joinFirstWait
	for {
		configuration, err := o.try(ctx)
		if err == nil {
			if o.Log != nil {
				names := make([]string, 0, len(configuration.Services))
				for _, s := range configuration.Services {
					names = append(names, s.Service)
				}
				o.Log.InfoE().Str("process", o.Process).Strs("services", names).Int64("for_seconds", int64(time.Since(began).Seconds())).Msg("installation: joined")
			}
			return configuration, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var w *waiting
		if !errors.As(err, &w) {
			return nil, err
		}
		if o.Log != nil && !said[w.why] {
			said[w.why] = true
			o.Log.InfoE().Str("process", o.Process).Str("why", w.why).Msg("installation: waiting for the admin server")
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		wait = min(2*wait, joinLastWait)
	}
}

func (o JoinOptions) try(ctx context.Context) (*client.ServiceConfiguration, error) {
	if o.File != "" {
		return o.fromFile(ctx)
	}
	return o.signIn(ctx)
}

// fromFile renews every identity of a paired host's file. One that is
// refused refuses the whole: a process never starts with half of what it is.
func (o JoinOptions) fromFile(ctx context.Context) (*client.ServiceConfiguration, error) {
	configuration, err := ReadConfiguration(o.File)
	if err != nil {
		return nil, &waiting{waitNotPaired, err}
	}
	if configuration.Process != o.Process {
		return nil, &waiting{waitNotPaired, errors.New("the file is another process's")}
	}
	if o.AdminURL != "" {
		configuration.AdminURL = o.AdminURL
	} else if _, err := (Call{Path: renewPath}).target(configuration.AdminURL); err != nil {
		return nil, &waiting{waitNotPaired, errors.New("the file names no address of the admin server")}
	}
	for i := range configuration.Services {
		s := &configuration.Services[i]
		renewed, err := renew(ctx, ClientOptions{BaseURL: configuration.AdminURL, Client: o.Client}, *s, i == 0)
		if err != nil {
			return nil, whyOf(err)
		}
		s.JWT, s.JWTExpiresAt, s.Capabilities = renewed.JWT, renewed.JWTExpiresAt, renewed.Capabilities
		if renewed.Certificate != "" {
			configuration.Certificate, configuration.PrivateKey = renewed.Certificate, renewed.PrivateKey
			configuration.CertificateExpiresAt = renewed.CertificateExpiresAt
		}
	}
	return configuration, nil
}

// signIn presents the ServiceAccount token.
func (o JoinOptions) signIn(ctx context.Context) (*client.ServiceConfiguration, error) {
	token, err := readBounded(o.TokenFile, maxServiceTokenBytes)
	if err != nil {
		return nil, &waiting{waitNotPaired, errors.New("the token file could not be read")}
	}
	answer, err := Send(ctx, ClientOptions{BaseURL: o.AdminURL, Client: o.Client}, Call{
		Method: http.MethodPost, Path: signInPath, Open: true, MaxAnswer: maxConfigurationBytes,
		Body: client.ServiceSignInRequest{Kind: "kubernetes", Credential: strings.TrimSpace(string(token))},
	})
	if err != nil {
		return nil, whyOf(err)
	}
	configuration, err := configurationOf(answer)
	if err != nil {
		return nil, whyOf(err)
	}
	if configuration.Process != o.Process {
		// Another process's ServiceAccount: its credentials are not used.
		return nil, &waiting{waitRefused, errors.New("the sign-in is another process's")}
	}
	return configuration, nil
}

// whyOf puts a call's failure in the one word the log has for it. What is no
// failure of a call (an address that is none) ends the join: no later try
// changes it.
func whyOf(err error) error {
	var unanswered *UnansweredError
	switch {
	case errors.Is(err, ErrRefused):
		return &waiting{waitRefused, err}
	case errors.As(err, &unanswered) && unanswered.Status == http.StatusServiceUnavailable:
		return &waiting{waitNotNow, err}
	case errors.Is(err, ErrUnavailable):
		return &waiting{waitNoAnswer, err}
	}
	return err
}

// statusError is what an answer that is not a 200 means: a 401 is a refusal,
// anything else no answer to what was asked.
func statusError(route string, status int) error {
	if status == http.StatusUnauthorized {
		return fmt.Errorf("%s: %w", route, ErrRefused)
	}
	return fmt.Errorf("%s: %w: status %d", route, ErrUnavailable, status)
}

// configurationOf reads the answer of a pairing or a sign-in.
func configurationOf(answer Answer) (*client.ServiceConfiguration, error) {
	if answer.Status != http.StatusOK {
		return nil, statusError("the credentials", answer.Status)
	}
	var configuration client.ServiceConfiguration
	if err := answer.Decode(&configuration); err != nil {
		return nil, err
	}
	if err := checkConfiguration(&configuration); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return &configuration, nil
}

// checkConfiguration says whether a configuration holds what a process can
// run on. Its errors name a service and never a value.
func checkConfiguration(c *client.ServiceConfiguration) error {
	if c.Process == "" || len(c.Services) == 0 {
		return errors.New("the credentials name no process or no service")
	}
	for _, s := range c.Services {
		kp, err := nkeys.FromSeed([]byte(s.Seed))
		if err != nil {
			return fmt.Errorf("the seed of %q is not valid", s.Service)
		}
		key, err := kp.PublicKey()
		kp.Wipe()
		if err != nil || key != s.PublicKey || s.AccountID == "" || s.Service == "" {
			return fmt.Errorf("the credentials of %q are not whole", s.Service)
		}
	}
	return nil
}

// ReadConfiguration reads the file Pair wrote. Its errors never quote it.
func ReadConfiguration(file string) (*client.ServiceConfiguration, error) {
	raw, err := readBounded(file, maxConfigurationBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("the credentials file: %w", os.ErrNotExist)
		}
		return nil, errors.New("the credentials file could not be read")
	}
	var c client.ServiceConfiguration
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("the credentials file does not decode")
	}
	if err := checkConfiguration(&c); err != nil {
		return nil, err
	}
	return &c, nil
}

func readBounded(file string, limit int64) ([]byte, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("not a regular file of the expected size")
	}
	return os.ReadFile(file)
}

// WriteConfiguration writes a process's credentials file: mode 0600, in a
// directory of mode 0700 when it makes one, replaced whole by a rename, so a
// reader finds the old one or the new one. The file holds seeds.
func WriteConfiguration(file string, c *client.ServiceConfiguration) error {
	pending, err := newPendingFile(file)
	if err != nil {
		return err
	}
	return pending.commit(c)
}

// pendingFile is a file beside its target, to be renamed onto it.
type pendingFile struct {
	target string
	f      *os.File
}

func newPendingFile(file string) (*pendingFile, error) {
	if file == "" {
		return nil, errors.New("the credentials file has no name")
	}
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errors.New("the directory of the credentials file could not be made")
	}
	// CreateTemp makes it 0600.
	f, err := os.CreateTemp(dir, "."+filepath.Base(file)+".*")
	if err != nil {
		return nil, errors.New("the credentials file could not be written")
	}
	return &pendingFile{target: file, f: f}, nil
}

func (p *pendingFile) discard() {
	_ = p.f.Close()
	_ = os.Remove(p.f.Name())
}

func (p *pendingFile) commit(c *client.ServiceConfiguration) error {
	failed := errors.New("the credentials file could not be written")
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		p.discard()
		return failed
	}
	if _, err := p.f.Write(append(raw, '\n')); err != nil {
		p.discard()
		return failed
	}
	if err := errors.Join(p.f.Sync(), p.f.Close()); err != nil {
		p.discard()
		return failed
	}
	if err := os.Rename(p.f.Name(), p.target); err != nil {
		p.discard()
		return failed
	}
	return nil
}

// PairingTokenProcess is the process a pairing token is for, so that a
// command can refuse another one's before it is spent. Its errors never
// quote the token.
func PairingTokenProcess(token string) (string, error) {
	_, process, err := parsePairingToken(token)
	return process, err
}

func parsePairingToken(token string) (adminURL, process string, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(token), serviceTokenPrefix)
	if !ok {
		return "", "", errors.New("this is no pairing token of a service process")
	}
	raw, err := base64.RawURLEncoding.DecodeString(rest)
	if err != nil {
		return "", "", errors.New("the pairing token is damaged")
	}
	var p struct {
		U string `json:"u"`
		P string `json:"p"`
		S string `json:"s"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.U == "" || p.P == "" || p.S == "" {
		return "", "", errors.New("the pairing token is damaged")
	}
	return p.U, p.P, nil
}

// Pair spends a token and writes the file (0600, atomically). The file's
// place is tried before the token is sent, so that a directory that cannot
// be written spends none. An error says when the token may be spent, and
// quotes neither it nor what was answered.
func Pair(ctx context.Context, token, hostname, file string, c *http.Client) (*client.ServiceConfiguration, error) {
	adminURL, process, err := parsePairingToken(token)
	if err != nil {
		return nil, err
	}
	pending, err := newPendingFile(file)
	if err != nil {
		return nil, err
	}
	answer, err := Send(ctx, ClientOptions{BaseURL: adminURL, Client: c}, Call{
		Method: http.MethodPost, Path: pairPath, Open: true, Timeout: pairTimeout, MaxAnswer: maxConfigurationBytes,
		Body: client.ServicePairRequest{Token: strings.TrimSpace(token), Hostname: hostname},
	})
	if err != nil {
		pending.discard()
		return nil, fmt.Errorf("pairing: %w (the token may be spent)", err)
	}
	if answer.Status == http.StatusUnauthorized {
		pending.discard()
		return nil, fmt.Errorf("pairing: %w: the token is wrong, used or expired", ErrRefused)
	}
	configuration, err := configurationOf(answer)
	if err == nil && configuration.Process != process {
		err = errors.New("the credentials are another process's")
	}
	if err != nil {
		pending.discard()
		return nil, fmt.Errorf("pairing: %w (the token may be spent)", err)
	}
	if configuration.AdminURL == "" {
		configuration.AdminURL = adminURL
	}
	if err := pending.commit(configuration); err != nil {
		return nil, fmt.Errorf("pairing: %w; the token is spent", err)
	}
	return configuration, nil
}
