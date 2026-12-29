package installation

import (
	"net/http"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
)

// Session is a service's renewed credentials in a process without the
// admin server: the methods of admin.ServiceSession.
type Session struct{ o SessionOptions }

// SessionOptions configure NewSession.
type SessionOptions struct {
	AdminURL    string
	Client      *http.Client
	Credentials client.ServiceCredentials
	// Renewed, when set, is given each new JWT, to be written back.
	Renewed func(service, accountID, jwt string, expires time.Time)
	// Refused, when set, is called once when a renewal is answered 401.
	Refused func(service string)
	Log     *logger.Logger
}

// NewSession opens a session on the credentials.
func NewSession(o SessionOptions) *Session { return &Session{o: o} }

// Credentials are the credentials as they are now.
func (s *Session) Credentials() user.Credentials {
	c := s.o.Credentials
	return user.Credentials{AccountID: c.AccountID, JWT: c.JWT, Seed: c.Seed, Expires: c.JWTExpiresAt}
}

// Token is the JWT as it is now: the service's bearer.
func (s *Session) Token() (string, error) { return "", errNotBuilt }

// Attach moves a connected client onto each new JWT.
func (s *Session) Attach(mc *messenger.Client) {}

// Close ends the renewals.
func (s *Session) Close() {}
