package host

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bboxsys/platform/natsapi"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

const (
	// renewRetry is how long the agent waits after a failed renewal before
	// it tries again.
	renewRetry = time.Minute
	// renewTimeout bounds one call to the admin server.
	renewTimeout = 30 * time.Second
	// proofAloneWithin is how close to its expiry a JWT is no longer sent
	// as the bearer: the renewal goes by the proof alone.
	proofAloneWithin = 30 * time.Second
	// renewPath is the admin's renewal route.
	renewPath = "/api/v1/agents/renew"
)

// RenewProof is the body of POST /api/v1/agents/renew: the seed's public
// key, the time, and the seed's signature of renew:{public_key}:{at},
// base64url, as JSON. The time carries nanoseconds, so that every request
// has a proof of its own and a second within the admin's window is never
// taken for a replay. The agent package and Agent both send it.
func RenewProof(seed string) ([]byte, error) {
	kp, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return nil, errors.New("the configuration's seed is not valid")
	}
	defer kp.Wipe()
	publicKey, err := kp.PublicKey()
	if err != nil {
		return nil, err
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	sig, err := kp.Sign([]byte("renew:" + publicKey + ":" + at))
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{
		"public_key": publicKey,
		"at":         at,
		"signature":  base64.RawURLEncoding.EncodeToString(sig),
	})
}

// renewAnswer is the answer of POST /api/v1/agents/renew.
type renewAnswer struct {
	JWT       string    `json:"jwt"`
	ExpiresAt time.Time `json:"jwt_expires_at"`
}

var errRenewalRefused = errors.New("renewal refused")

// JWT answers the agent's current JWT and when it expires. Renewal
// replaces both; read them here rather than from Config while the agent
// runs.
func (a *Agent) JWT() (token string, expiresAt time.Time) {
	a.renewMu.Lock()
	defer a.renewMu.Unlock()
	return a.Config.JWT, a.Config.JWTExpiresAt
}

// adminURL is where the agent renews: the configuration's admin URL, else
// its HTTPS transport.
func (a *Agent) adminURL() string {
	if a.Config.AdminURL != "" {
		return strings.TrimRight(a.Config.AdminURL, "/")
	}
	for _, t := range a.Config.Transports {
		if t.Kind == user.TransportHTTPS {
			return strings.TrimRight(t.URL, "/")
		}
	}
	return ""
}

// startRenewal keeps the JWT current while the agent runs, when the
// configuration says when it expires. A configuration without
// jwt_expires_at runs as before: its JWT is not renewed.
func (a *Agent) startRenewal() {
	_, expires := a.JWT()
	if expires.IsZero() {
		return
	}
	base := a.adminURL()
	if base == "" {
		agentLogger.Warn("no admin URL in agent configuration; the JWT will not be renewed and the connection ends when it expires")
		return
	}
	client := renewClient(a.Config.CA)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.renewMu.Lock()
	a.stopRenew, a.renewDone = cancel, done
	a.renewMu.Unlock()
	go a.renewLoop(ctx, done, client, base)
}

// stopRenewal stops the renewal and waits until it has left.
func (a *Agent) stopRenewal() {
	a.renewMu.Lock()
	cancel, done := a.stopRenew, a.renewDone
	a.stopRenew, a.renewDone = nil, nil
	a.renewMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// renewDelay is half of the time left before expires.
func renewDelay(expires, now time.Time) time.Duration {
	left := expires.Sub(now)
	if left <= 0 {
		return 0
	}
	return left / 2
}

// renewLoop renews at half of the remaining lifetime, moves the NATS
// connection to the new JWT, and after a failure tries again every
// renewRetry.
func (a *Agent) renewLoop(ctx context.Context, done chan struct{}, client *http.Client, base string) {
	defer close(done)
	_, expires := a.JWT()
	timer := time.NewTimer(renewDelay(expires, time.Now()))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		ans, err := a.renew(ctx, client, base)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			agentLogger.WarnE().Str("reason", renewReason(err)).Msg("renewal failed; trying again")
			timer.Reset(a.retryAfter())
			continue
		}
		a.renewMu.Lock()
		a.Config.JWT = ans.JWT
		a.Config.JWTExpiresAt = ans.ExpiresAt
		mc := a.Messenger
		a.renewMu.Unlock()
		if mc != nil && mc.Client != nil {
			// The server ends a connection when the JWT it was opened with
			// expires; open it again with the new one now.
			mc.SetJWT(ans.JWT)
			if err := mc.Reconnect(); err != nil {
				agentLogger.WarnE().Err(err).Msg("reconnect with the renewed JWT failed")
			}
		}
		agentLogger.InfoE().Time("expiresAt", ans.ExpiresAt).Msg("JWT renewed")
		timer.Reset(renewDelay(ans.ExpiresAt, time.Now()))
	}
}

func (a *Agent) retryAfter() time.Duration {
	if a.renewRetry > 0 {
		return a.renewRetry
	}
	return renewRetry
}

// renew asks the admin for a new JWT: with the current one as the bearer
// and a proof of the seed as the body, or, once the JWT is about to expire
// or the bearer is refused, with the proof alone.
func (a *Agent) renew(ctx context.Context, client *http.Client, base string) (renewAnswer, error) {
	token, expires := a.JWT()
	within := proofAloneWithin
	if a.proofWithin > 0 {
		within = a.proofWithin
	}
	if time.Until(expires) > within {
		ans, err := a.renewOnce(ctx, client, base, token)
		if !errors.Is(err, errRenewalRefused) {
			return ans, err
		}
	}
	return a.renewOnce(ctx, client, base, "")
}

func (a *Agent) renewOnce(ctx context.Context, client *http.Client, base, bearer string) (renewAnswer, error) {
	proof, err := RenewProof(a.Config.Seed)
	if err != nil {
		return renewAnswer{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, renewTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+renewPath, bytes.NewReader(proof))
	if err != nil {
		return renewAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(natsapi.HeaderAccountID, a.Config.AccountID)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return renewAnswer{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		io.Copy(io.Discard, resp.Body)
		return renewAnswer{}, errRenewalRefused
	}
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return renewAnswer{}, fmt.Errorf("renewal answered %d", resp.StatusCode)
	}
	var ans renewAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ans); err != nil {
		return renewAnswer{}, errors.New("renewal answer is not the expected JSON")
	}
	if ans.JWT == "" {
		return renewAnswer{}, errors.New("renewal answered no JWT")
	}
	if ans.ExpiresAt.IsZero() {
		if claims, err := jwt.DecodeUserClaims(ans.JWT); err == nil && claims.Expires > 0 {
			ans.ExpiresAt = time.Unix(claims.Expires, 0).UTC()
		}
	}
	if ans.ExpiresAt.IsZero() {
		return renewAnswer{}, errors.New("renewal answered a JWT without an expiry")
	}
	return ans, nil
}

// renewReason is a failure as the log may show it. Only the HTTP client's
// errors can quote the request's URL; they are reduced to their kind.
func renewReason(err error) string {
	if errors.Is(err, errRenewalRefused) {
		return "refused"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "timeout"
		}
		return "transport"
	}
	return err.Error()
}

// renewClient is an HTTPS client that trusts the system roots and the
// configuration's CA bundle. Verification is never turned off.
func renewClient(ca []byte) *http.Client {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(ca)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: transport, Timeout: renewTimeout}
}
