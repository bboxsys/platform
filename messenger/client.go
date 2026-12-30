package messenger

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/bboxsys/platform/internal/natsnonce"
	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

var (
	QUEUE_GROUP = "workers"
)

type ClientOptions struct {
	Application string `json:"application"`
	Component   string `json:"component"`
	// can get the account id from the JWT, but adding
	// here for convenience
	AccountID     string `json:"account_id"`
	PrivateKey    []byte `json:"private_key"`
	Certificate   []byte `json:"certificate"`
	CA            []byte `json:"ca"`
	JWT           string `json:"jwt"`
	Seed          string `json:"seed"`
	ControllerURL string `json:"controller_url"`
	// HandshakeFirst starts TLS before reading the server's INFO.
	HandshakeFirst bool `json:"handshake_first,omitempty"`
	// ServerName is the TLS server name, when it is not the URL's host.
	ServerName string `json:"server_name,omitempty"`
	// SystemRoots adds the system's roots to CA.
	//
	// A ControllerURL of scheme wss:// connects over WebSocket, where the
	// server asks for no certificate: Certificate and PrivateKey may then
	// be empty.
	SystemRoots bool `json:"system_roots,omitempty"`

	// PingInterval and MaxPingsOut decide how soon a dead connection is
	// noticed: a ping every PingInterval, and the connection is dropped
	// when more than MaxPingsOut are unanswered. MaxReconnects is how
	// many times in a row it is then tried again, ReconnectWait apart,
	// before it closes. Zero keeps the defaults: nats.go's pings, and a
	// second between reconnects for ten minutes.
	PingInterval  time.Duration `json:"-"`
	MaxPingsOut   int           `json:"-"`
	MaxReconnects int           `json:"-"`
	ReconnectWait time.Duration `json:"-"`
	// ReconnectForever keeps the connection trying for as long as the
	// client is open, in place of MaxReconnects: after the first
	// MaxReconnects tries it tries every ReconnectForeverWait, and a
	// refused authorization (an expired JWT) does not close it either.
	// Reconnect after SetJWT tries at once.
	ReconnectForever bool `json:"-"`
	// InboxPrefix replaces nats.go's _INBOX for the replies this client
	// asks for: an identity whose JWT may subscribe to its own inbox
	// alone (_INBOX.{publicKey}.>) must use that prefix.
	InboxPrefix string `json:"-"`
}

// ReconnectForeverWait is how long a client with ReconnectForever waits
// between tries once its first MaxReconnects have failed.
const ReconnectForeverWait = 30 * time.Second

type Client struct {
	o         *ClientOptions
	l         *logger.Logger
	AccountID string
	Client    *nats.EncodedConn

	// jwt is the user JWT presented at each connect and reconnect;
	// SetJWT replaces it.
	jwtMu sync.Mutex
	jwt   string

	// signing is held for reading while a message is signed and published:
	// Close waits for those that have begun, so that a signature does not
	// lose the last lines of a logger.
	signing sync.RWMutex
}

func NewClient(options *ClientOptions) (*Client, error) {
	client := newClient(options)
	err := client.Connect()
	return client, err

}

func newClient(options *ClientOptions) *Client {
	return &Client{
		o:         options,
		l:         logger.NewLogger(options.Application, options.Component),
		AccountID: options.AccountID,
		jwt:       options.JWT,
	}
}

// PublicKey answers the public key of the client's seed, the identity its
// JWT names, or "" when the client has no seed or the seed does not parse.
// Log and usage publishers use it for their per-key subjects.
func (mc *Client) PublicKey() string {
	if mc == nil || mc.o == nil || mc.o.Seed == "" {
		return ""
	}
	kp, err := nkeys.FromSeed([]byte(mc.o.Seed))
	if err != nil {
		return ""
	}
	defer kp.Wipe()
	pk, err := kp.PublicKey()
	if err != nil {
		return ""
	}
	return pk
}

// Dial connects once and answers the error instead of retrying: it is for
// a caller that chooses among several ways to the controller. Once
// connected the client reconnects as NewClient's does.
func Dial(options *ClientOptions) (*Client, error) {
	mc := newClient(options)
	nc, err := nats.Connect(options.ControllerURL, mc.natsOptions(false)...)
	if err != nil {
		return nil, err
	}
	c, err := nats.NewEncodedConn(nc, nats.JSON_ENCODER)
	if err != nil {
		nc.Close()
		return nil, err
	}
	mc.Client = c
	return mc, nil
}

func (options *ClientOptions) GetCertificate() (tls.Certificate, error) {
	certificate, err := tls.X509KeyPair(options.Certificate, options.PrivateKey)
	return certificate, err
}

// GetTLSConfig is the client's TLS: its certificate when it has one (a
// WebSocket connection needs none), CA as roots (with the system's when
// SystemRoots is set) and ServerName, or the URL's host.
func (options *ClientOptions) GetTLSConfig() (*tls.Config, error) {
	tlsConfig := tls.Config{}
	if len(options.Certificate) > 0 || len(options.PrivateKey) > 0 {
		certificate, err := options.GetCertificate()
		if err != nil {
			return &tlsConfig, err
		}
		tlsConfig.Certificates = append(tlsConfig.Certificates, certificate)
	}
	var pool *x509.CertPool
	if options.SystemRoots {
		pool, _ = x509.SystemCertPool()
	}
	if pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(options.CA)
	tlsConfig.RootCAs = pool
	tlsConfig.MinVersion = tls.VersionTLS12

	if options.ServerName != "" {
		tlsConfig.ServerName = options.ServerName
		return &tlsConfig, nil
	}
	u, err := url.Parse(options.ControllerURL)
	if err != nil {
		return &tlsConfig, err
	}
	if host := u.Hostname(); host != "" {
		tlsConfig.ServerName = host
	} else {
		tlsConfig.ServerName = "localhost"
	}

	return &tlsConfig, nil
}

// natsOptions are the connection options; retry keeps trying a first
// connect that fails.
func (mc *Client) natsOptions(retry bool) []nats.Option {
	options := make([]nats.Option, 0)
	totalWait := 10 * time.Minute
	reconnectDelay := time.Second
	if mc.o.ReconnectWait > 0 {
		reconnectDelay = mc.o.ReconnectWait
	}
	maxReconnects := int(totalWait / reconnectDelay)
	if mc.o.MaxReconnects > 0 {
		maxReconnects = mc.o.MaxReconnects
	}
	options = append(options, nats.Name(fmt.Sprintf("%s_%s", mc.o.Application, mc.o.Component)))
	if mc.o.InboxPrefix != "" {
		options = append(options, nats.CustomInboxPrefix(mc.o.InboxPrefix))
	}
	if retry {
		options = append(options, nats.RetryOnFailedConnect(true))
	}
	options = append(options, nats.ReconnectWait(reconnectDelay))
	if mc.o.ReconnectForever {
		options = append(options, nats.MaxReconnects(-1), nats.IgnoreAuthErrorAbort(),
			nats.CustomReconnectDelay(func(attempts int) time.Duration {
				if attempts <= maxReconnects {
					return reconnectDelay
				}
				return ReconnectForeverWait
			}))
	} else {
		options = append(options, nats.MaxReconnects(maxReconnects))
	}
	if mc.o.PingInterval > 0 {
		options = append(options, nats.PingInterval(mc.o.PingInterval))
	}
	if mc.o.MaxPingsOut > 0 {
		options = append(options, nats.MaxPingsOutstanding(mc.o.MaxPingsOut))
	}
	options = append(options, nats.ReconnectHandler(func(_ *nats.Conn) {
		mc.l.Info("reconnected")
	}))
	if mc.o.HandshakeFirst {
		options = append(options, nats.TLSHandshakeFirst())
	}
	options = append(options, func(o *nats.Options) error {
		tls, err := mc.o.GetTLSConfig()
		if err != nil {
			return err
		}
		return nats.Secure(tls)(o)
	})
	options = append(options, mc.NATSCreds())
	return options
}

func (mc *Client) Connect() error {
	nc, err := nats.Connect(mc.o.ControllerURL, mc.natsOptions(true)...)
	if err != nil {
		mc.l.Fatal(fmt.Sprintf("messenger_client: unexpected error on connect: %v", err))
		return err
	}
	c, err := nats.NewEncodedConn(nc, nats.JSON_ENCODER)
	if err != nil {
		mc.l.Fatal(fmt.Sprintf("messenger_client: unexpected error on connect with encoder: %v", err))
		return err
	}
	mc.Client = c
	return nil
}

// SetJWT replaces the user JWT the client presents from its next connect
// or reconnect on. The server closes a connection when the JWT it was
// opened with expires; Reconnect after SetJWT moves it to the new one.
func (mc *Client) SetJWT(jwt string) {
	mc.jwtMu.Lock()
	defer mc.jwtMu.Unlock()
	mc.jwt = jwt
}

// JWT is the user JWT the client presents.
func (mc *Client) JWT() string {
	mc.jwtMu.Lock()
	defer mc.jwtMu.Unlock()
	return mc.jwt
}

// Reconnect closes the connection to the server and opens it again, with
// the JWT SetJWT gave. Subscriptions carry over.
func (mc *Client) Reconnect() error {
	if mc.Client == nil || mc.Client.Conn == nil {
		return fmt.Errorf("not connected")
	}
	return mc.Client.Conn.ForceReconnect()
}

func (mc *Client) Publish(subject string, msg interface{}) {
	err := mc.Client.Publish(subject, msg)
	if err != nil {
		mc.l.ErrorE().Str("subject", subject).Err(err).Msg("messenger_client: error publishing message to subject")
	}
	return
}

// PublishRaw publishes raw bytes to a NATS subject. An AI usage record or
// heartbeat (a subject under sys.ai.) and a log line (sys.log.) go signed with
// the client's seed (SenderMsg).
func (mc *Client) PublishRaw(subject string, data []byte) error {
	if mc.Client == nil || mc.Client.Conn == nil {
		return fmt.Errorf("not connected")
	}
	if mc.signs(subject) {
		mc.signing.RLock()
		defer mc.signing.RUnlock()
		msg, err := SenderMsg(mc.o.Seed, subject, data)
		if err != nil {
			return err
		}
		return mc.Client.Conn.PublishMsg(msg)
	}
	return mc.Client.Conn.Publish(subject, data)
}

// Flush waits until the server has what was published before it, at most
// timeout.
func (mc *Client) Flush(timeout time.Duration) error {
	if mc.Client == nil || mc.Client.Conn == nil {
		return nats.ErrConnectionClosed
	}
	return mc.Client.Conn.FlushTimeout(timeout)
}

// IsConnected returns true if the NATS connection is established and not closed.
func (mc *Client) IsConnected() bool {
	if mc.Client == nil || mc.Client.Conn == nil {
		return false
	}
	return mc.Client.Conn.IsConnected()
}

// SubscribeRaw subscribes to a NATS subject and receives raw byte messages.
func (mc *Client) SubscribeRaw(subject string, cb func(data []byte)) {
	_, err := mc.Client.Conn.Subscribe(subject, func(msg *nats.Msg) {
		cb(msg.Data)
	})
	if err != nil {
		mc.l.ErrorE().Str("subject", subject).Err(err).Msg("messenger_client: error subscribing raw to subject")
	}
}

// Close closes the connection, once the messages that PublishRaw is signing
// have been published.
func (mc *Client) Close() {
	mc.l.Info("messenger_client: closing messenger client")
	mc.signing.Lock()
	defer mc.signing.Unlock()
	mc.Client.Close()
	return
}

func (mc *Client) Subscribe(subject string, cb func(obj interface{})) {
	_, err := mc.Client.Subscribe(subject, cb)
	if err != nil {
		mc.l.ErrorE().Str("subject", subject).Err(err).Msg("messenger_client: error subscribing to subject")
	}
	return
}

func (mc *Client) UnSubscribe() {
}

func (mc *Client) RegisterWorker(subject string, cb func(obj interface{})) {
	mc.Client.QueueSubscribe(subject, QUEUE_GROUP, cb)
	return
}

func (mc *Client) NATSCreds() nats.Option {
	return func(o *nats.Options) error {
		userCB := func() (string, error) {
			return mc.JWT(), nil
		}
		sigCB := func(nonce []byte) ([]byte, error) {
			kp, err := nkeys.FromSeed([]byte(mc.o.Seed))
			if err != nil {
				return nil, err
			}
			defer kp.Wipe()
			return natsnonce.Sign(kp, nonce)
		}
		o.UserJWT = userCB
		o.SignatureCB = sigCB
		return nil
	}
}

// NewClientFromConn wraps an already established NATS connection, for a
// process that runs its own embedded server or a test that does not need the
// mTLS and JWT handshake of NewClient. Closing the client closes nc.
func NewClientFromConn(nc *nats.Conn, application, component string) (*Client, error) {
	c, err := nats.NewEncodedConn(nc, nats.JSON_ENCODER)
	if err != nil {
		return nil, err
	}
	return &Client{
		o:      &ClientOptions{Application: application, Component: component},
		l:      logger.NewLogger(application, component),
		Client: c,
	}, nil
}
