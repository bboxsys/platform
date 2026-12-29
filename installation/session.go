package installation

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

const (
	// maxRenewalBytes bounds the answer of a renewal.
	maxRenewalBytes = 256 << 10
	// sessionLook is how often a session compares the wall clock with its
	// next renewal: a timer may not count the time a host sleeps.
	sessionLook = time.Minute
	// shortestRenewal keeps a session from renewing without a pause.
	shortestRenewal = time.Second
)

// sessionRetry is how soon a renewal that failed is tried again. A variable
// for the tests alone.
var sessionRetry = time.Minute

// Session is a service's renewed credentials in a process without the
// admin server: the methods of admin.ServiceSession.
//
// It renews at half the lifetime by proving its own key, a failure again
// every minute, and at once when it is opened on a JWT past half its life or
// expired. While the admin server is away the credentials in hand go on
// until they expire.
type Session struct {
	o      SessionOptions
	cancel context.CancelFunc
	ctx    context.Context
	done   chan struct{}
	// renewing serializes the renewals: the loop's and RenewCertificate's.
	renewing sync.Mutex
	refused  sync.Once

	mu      sync.Mutex
	creds   client.ServiceCredentials
	clients []*messenger.Client
}

// SessionOptions configure NewSession.
type SessionOptions struct {
	AdminURL    string
	Client      *http.Client
	Credentials client.ServiceCredentials
	// Renewed, when set, is given each new JWT, to be written back. It must
	// not call Close, which waits for it.
	Renewed func(service, accountID, jwt string, expires time.Time)
	// Refused, when set, is called once when a renewal is answered 401, in a
	// goroutine of its own. The session goes on trying until it is closed.
	Refused func(service string)
	Log     *logger.Logger
}

// NewSession opens a session on the credentials.
func NewSession(o SessionOptions) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{o: o, ctx: ctx, cancel: cancel, done: make(chan struct{}), creds: o.Credentials}
	go s.loop()
	return s
}

// Credentials are the credentials as they are now.
func (s *Session) Credentials() user.Credentials {
	s.mu.Lock()
	defer s.mu.Unlock()
	return user.Credentials{AccountID: s.creds.AccountID, JWT: s.creds.JWT, Seed: s.creds.Seed, Expires: s.creds.JWTExpiresAt}
}

// Token is the JWT as it is now: the service's bearer. It fails once the JWT
// has expired, which happens only while renewals fail.
func (s *Session) Token() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.creds.JWT == "" || !time.Now().Before(s.creds.JWTExpiresAt) {
		return "", errors.New("installation: session: the credentials have expired")
	}
	return s.creds.JWT, nil
}

// Attach moves a connected client onto each new JWT. A client that presents
// another JWT than the current one is moved at once.
func (s *Session) Attach(mc *messenger.Client) {
	if mc == nil {
		return
	}
	// Under the lock, so that a renewal that comes now does not have its JWT
	// replaced by the one before it.
	s.mu.Lock()
	s.clients = append(s.clients, mc)
	moved := mc.JWT() != s.creds.JWT
	if moved {
		mc.SetJWT(s.creds.JWT)
	}
	s.mu.Unlock()
	if moved {
		_ = mc.Reconnect()
	}
}

// Close ends the renewals, one in progress with them. The clients are the
// caller's to close.
func (s *Session) Close() {
	s.cancel()
	<-s.done
	// A renewal of RenewCertificate's leaves on the ended context.
	s.renewing.Lock()
	defer s.renewing.Unlock()
}

// RenewCertificate renews the session now and asks for a new client
// certificate of the process with it. The certificate of the answer is ""
// when the admin server has no authority to issue one.
func (s *Session) RenewCertificate(ctx context.Context) (client.ServiceRenewResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()
	return s.renew(ctx, true)
}

// firstRenewal is when the credentials a session is opened on are renewed:
// half way between their issue and their expiry, at once when they do not
// say.
func firstRenewal(c client.ServiceCredentials) time.Time {
	claims, err := jwt.DecodeUserClaims(c.JWT)
	if err != nil || claims.IssuedAt == 0 || c.JWTExpiresAt.IsZero() {
		return time.Time{}
	}
	issued := time.Unix(claims.IssuedAt, 0)
	return issued.Add(c.JWTExpiresAt.Sub(issued) / 2)
}

// nextRenewal is when a JWT that came now is renewed: after half of its own
// lifetime by this host's clock, so that a clock that disagrees with the
// admin server's makes no session renew without a pause.
func nextRenewal(r client.ServiceRenewResponse, now time.Time) time.Time {
	life := time.Until(r.JWTExpiresAt)
	if claims, err := jwt.DecodeUserClaims(r.JWT); err == nil && claims.IssuedAt > 0 {
		life = r.JWTExpiresAt.Sub(time.Unix(claims.IssuedAt, 0))
	}
	return now.Add(max(life/2, shortestRenewal))
}

func (s *Session) loop() {
	defer close(s.done)
	// Those it was opened on: RenewCertificate may be changing the others.
	next := firstRenewal(s.o.Credentials)
	failing := false
	for {
		for {
			left := time.Until(next.Round(0))
			if left <= 0 {
				break
			}
			timer := time.NewTimer(min(left, sessionLook))
			select {
			case <-s.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if s.ctx.Err() != nil {
			return
		}
		renewed, err := s.renew(s.ctx, false)
		if s.ctx.Err() != nil {
			return
		}
		now := time.Now()
		if err != nil {
			// Said once, not at every try.
			if !failing && s.o.Log != nil {
				s.o.Log.WarnE().Err(err).Str("service", s.o.Credentials.Service).Str("outcome", "failed").Msg("service session renewal")
			}
			failing = true
			next = now.Add(sessionRetry)
			continue
		}
		failing = false
		if s.o.Log != nil {
			s.o.Log.InfoE().Str("service", s.o.Credentials.Service).Str("outcome", "renewed").Msg("service session renewal")
		}
		next = nextRenewal(renewed, now)
	}
}

// renew gets a new JWT, hands it to the host to be kept, and moves every
// attached client onto it.
func (s *Session) renew(ctx context.Context, certificate bool) (client.ServiceRenewResponse, error) {
	s.renewing.Lock()
	defer s.renewing.Unlock()
	if s.ctx.Err() != nil {
		return client.ServiceRenewResponse{}, errors.New("installation: session: closed")
	}
	s.mu.Lock()
	creds := s.creds
	s.mu.Unlock()
	renewed, err := renew(ctx, ClientOptions{BaseURL: s.o.AdminURL, Client: s.o.Client}, creds, certificate)
	if err != nil {
		if errors.Is(err, ErrRefused) && s.o.Refused != nil {
			s.refused.Do(func() { go s.o.Refused(creds.Service) })
		}
		return client.ServiceRenewResponse{}, err
	}
	if s.ctx.Err() != nil {
		return client.ServiceRenewResponse{}, errors.New("installation: session: closed")
	}
	s.mu.Lock()
	s.creds.JWT, s.creds.JWTExpiresAt, s.creds.Capabilities = renewed.JWT, renewed.JWTExpiresAt, renewed.Capabilities
	clients := append([]*messenger.Client(nil), s.clients...)
	s.mu.Unlock()
	if s.o.Renewed != nil {
		s.o.Renewed(creds.Service, creds.AccountID, renewed.JWT, renewed.JWTExpiresAt)
	}
	for _, mc := range clients {
		mc.SetJWT(renewed.JWT)
		// A client that is not connected takes the JWT at its next connect.
		_ = mc.Reconnect()
	}
	return renewed, nil
}

// renew asks once for a new JWT of the identity, proving its key. The answer
// is held to that identity: a JWT of another key or account is no answer.
func renew(ctx context.Context, o ClientOptions, c client.ServiceCredentials, certificate bool) (client.ServiceRenewResponse, error) {
	var out client.ServiceRenewResponse
	proof, err := renewProof(c.Seed, time.Now())
	if err != nil {
		return out, err
	}
	answer, err := Send(ctx, o, Call{
		Method: http.MethodPost, Path: renewPath, Open: true, Account: c.AccountID, MaxAnswer: maxRenewalBytes,
		Body: client.ServiceRenewRequest{RenewProof: proof, Certificate: certificate},
	})
	if err != nil {
		return out, err
	}
	if answer.Status != http.StatusOK {
		return out, statusError("POST "+renewPath, answer.Status)
	}
	if err := answer.Decode(&out); err != nil {
		return client.ServiceRenewResponse{}, err
	}
	claims, err := user.ValidateUserToken(out.JWT, c.AccountID)
	if err != nil || claims.Subject != proof.PublicKey || out.JWTExpiresAt.IsZero() {
		return client.ServiceRenewResponse{}, fmt.Errorf("POST %s: %w: the answer is no credential of this service", renewPath, ErrUnavailable)
	}
	return out, nil
}

// renewProof is the proof of a seed for one request: the time carries
// nanoseconds, so that no two requests have the same.
func renewProof(seed string, now time.Time) (client.RenewProof, error) {
	kp, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return client.RenewProof{}, errors.New("installation: the seed is not valid")
	}
	defer kp.Wipe()
	key, err := kp.PublicKey()
	if err != nil {
		return client.RenewProof{}, errors.New("installation: the seed is not valid")
	}
	at := now.UTC().Format(time.RFC3339Nano)
	signature, err := kp.Sign(client.RenewProofMessage(key, at))
	if err != nil {
		return client.RenewProof{}, errors.New("installation: the seed does not sign")
	}
	return client.RenewProof{PublicKey: key, At: at, Signature: base64.RawURLEncoding.EncodeToString(signature)}, nil
}
