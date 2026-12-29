package server

import (
	"crypto/tls"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/bboxsys/platform/config"
	"github.com/bboxsys/platform/letsencrypt"
)

// Logger per server
type ServerOptions struct {
	Application string `json:"application"`
	Component   string `json:"component"`

	// Static TLS certificates (used when LetsEncrypt is not enabled)
	PrivateKey  []byte `json:"private_key"`
	Certificate []byte `json:"certificate"`
	CA          []byte `json:"ca"`

	// TLS certificate from files (used when LetsEncrypt is not enabled;
	// overrides PrivateKey and Certificate for the HTTP server). Set both.
	// The server loads the pair when it is built and, while it serves,
	// reads the files again every CertificateReloadInterval: a changed pair
	// is used for new handshakes without a restart, and a pair that does
	// not parse or match leaves the earlier one in place. This is what a
	// certificate mounted from a Kubernetes Secret, such as an OpenShift
	// service-serving certificate, needs. The messenger clients still take
	// their certificate from PrivateKey and Certificate, read once: a host
	// that runs one passes those bytes as well.
	CertificateFile string `json:"certificate_file"`
	PrivateKeyFile  string `json:"private_key_file"`
	// CertificateReloadInterval is the time between two reads of the
	// files. Default pki.DefaultFilePairInterval (30 seconds).
	CertificateReloadInterval time.Duration `json:"certificate_reload_interval"`

	// Let's Encrypt configuration (optional - if enabled, overrides static certs)
	LetsEncrypt *config.LetsEncryptConfig `json:"lets_encrypt,omitempty"`

	// Shared Let's Encrypt manager (preferred over LetsEncrypt config for all-in-one deployments)
	LetsEncryptManager *letsencrypt.Manager `json:"-"`

	// HTTPHost is the address the listener binds: an IP address, "::1"
	// with or without its brackets included, or a name that resolves to one
	// of this machine. Empty, the default, binds every interface. It is the
	// bind address alone: what the certificate names and what a service
	// endpoint publishes are the host's to set.
	HTTPHost            string `json:"http_host"`
	HTTPPort            int    `json:"http_port"`
	PublicKey           string `json:"public_key"`
	Messenger           bool   `json:"messenger"`
	MessengerAccountID  string `json:"messenger_account_id"`
	MessengerServerURL  string `json:"messenger_server_url"`
	MessengerServerName string `json:"messenger_server_name"`
	MessengerJWT        string `json:"messenger_jwt"`
	MessengerSeed       string `json:"messenger_seed"`
	// MessengerInboxPrefix is the subject prefix under which the messenger
	// connection asks for replies (messenger.ClientOptions.InboxPrefix),
	// natsapi's included. It must be _INBOX or under it. When it is empty and
	// MessengerJWT may subscribe to its own inbox by name (_INBOX.{publicKey}.>,
	// as a service's downloaded credentials file since v0.54.0), the server
	// uses that inbox; otherwise nats.go's _INBOX. An account connection of
	// FollowAccounts has an identity of its own: it uses the inbox its own
	// JWT names, and this prefix when it names none.
	MessengerInboxPrefix string `json:"messenger_inbox_prefix"`
	// MessengerReconnectForever keeps the messenger connection, and each
	// account connection of FollowAccounts, trying for as long as it is open
	// (messenger.ClientOptions.ReconnectForever), for a controller in another
	// process. Without it a connection closes for good after ten minutes
	// without the controller. Nothing but its close ends the tries.
	MessengerReconnectForever bool     `json:"messenger_reconnect_forever"`
	TrustedAccounts           []string `json:"trusted_accounts"`
	BasicAuth                 bool     `json:"basic_auth"`
	// NATSAPI serves the HTTP API over NATS as well (package natsapi):
	// the same routes, verbs, payloads, and auth wrappers, reachable by
	// any caller inside the messenger account with only the controller URL
	// and its own credentials. It needs a messenger client.
	NATSAPI bool `json:"nats_api"`
	// NATSAPIService is the subject token and micro service name
	// (api.{service}.{METHOD}.{resource}). Default: Component.
	NATSAPIService string `json:"nats_api_service"`
	// NATSAPIVersion is the micro service version (semver). Default 1.0.0.
	NATSAPIVersion string `json:"nats_api_version"`
	// NATSAPIDescription is published in the micro service info.
	NATSAPIDescription string `json:"nats_api_description"`
	// AllowedOrigins configures the CORS allowlist. When empty it defaults to
	// ["*"]. Auth is header-based (bearer/basic, not cookies) so a wildcard
	// does not leak credentials, but production deployments should pin their
	// own origins here to narrow the surface.
	AllowedOrigins []string `json:"allowed_origins"`
	// this is for http authZ
	Metadata map[string]interface{} `json:"metadata"`
}

// UseLetsEncrypt returns true if Let's Encrypt is configured and enabled
func (options *ServerOptions) UseLetsEncrypt() bool {
	// Check for shared manager first (preferred for all-in-one deployments)
	if options.LetsEncryptManager != nil {
		return true
	}
	return options.LetsEncrypt != nil && options.LetsEncrypt.Enabled
}

// UseCertificateFiles returns true if the TLS certificate comes from
// CertificateFile and PrivateKeyFile. Let's Encrypt, when enabled, still
// takes precedence.
func (options *ServerOptions) UseCertificateFiles() bool {
	return options.CertificateFile != "" || options.PrivateKeyFile != ""
}

// certificateFiles returns the two paths, or an error when only one is set.
func (options *ServerOptions) certificateFiles() (certFile, keyFile string, err error) {
	if options.CertificateFile == "" || options.PrivateKeyFile == "" {
		return "", "", errors.New("server: CertificateFile and PrivateKeyFile must be set together")
	}
	return options.CertificateFile, options.PrivateKeyFile, nil
}

func DefaultServerOptions() *ServerOptions {
	options := ServerOptions{}
	return &options
}

// Get metadata value from key. Returns nil if key does not exist.
func (options *ServerOptions) GetMetadata(key string) interface{} {
	if options.Metadata == nil {
		return nil
	}
	if val, ok := options.Metadata[key]; ok {
		return val
	}
	return nil
}

// This is for HTTP server
// GetConnectionString returns the address Serve listens on: HTTPHost and
// HTTPPort, and ":port", every interface, without a host.
func (options *ServerOptions) GetConnectionString() string {
	host := strings.TrimSpace(options.HTTPHost)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return net.JoinHostPort(host, strconv.Itoa(options.HTTPPort))
}

// GetCertificate parses the static pair in Certificate and PrivateKey. It
// does not read CertificateFile and PrivateKeyFile; a server built from
// those serves Server.CertificateFiles.
func (options *ServerOptions) GetCertificate() (tls.Certificate, error) {
	certificate, err := tls.X509KeyPair(options.Certificate, options.PrivateKey)
	return certificate, err
}

// GetTLSConfig returns a *tls.Config for the static certificate. It returns a
// pointer (not a value) because tls.Config contains a sync.RWMutex and must not
// be copied.
func (options *ServerOptions) GetTLSConfig() (*tls.Config, error) {
	tlsConfig := &tls.Config{}
	certificate, err := options.GetCertificate()
	if err != nil {
		return nil, err
	}
	tlsConfig.Certificates = append(tlsConfig.Certificates, certificate)
	return tlsConfig, nil
}

type WebsocketOptions struct {
	Application string `json:"application"`
}
