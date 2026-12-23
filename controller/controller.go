////////////////////////////////////////////////////////////////////////
// Embedded NATS Server
////////////////////////////////////////////////////////////////////////

package controller

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"

	"github.com/bboxsys/platform/logger"
)

type ControllerConfig struct {
	// Application names the hosting process in log lines (app.name in a
	// service config). Empty falls back to "platform".
	Application string `json:"application"`
	// Host is the address the client listener (Port) binds: an IP address,
	// "::1" with or without its brackets included, or a name that resolves
	// to one of this machine. Empty, the default, binds every interface.
	// The process's own NATS clients must then dial an address it answers
	// at, and the server's certificate must name what they dial.
	Host               string `json:"host"`
	Port               int    `json:"port"`
	MonitorPort        int    `json:"monitor_port"`
	MonitorHost        string `json:"monitor_host"` // empty is DefaultMonitorHost
	OperatorJWT        string `json:"operator_jwt"`
	SystemAccountID    string `json:"system_account_id"`
	ResolverURL        string `json:"resolver_url"`
	ResolverServerName string `json:"resolver_server_name"` // SNI hostname for TCP proxy
	KeyFile            string `json:"key_file"`
	CertFile           string `json:"cert_file"`
	CAFile             string `json:"ca_file"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
	// NoClientCertificates stops the server asking NATS clients for a TLS
	// certificate. It still serves TLS with CertFile and KeyFile, and every
	// client is still authenticated by its user JWT and nkey. It is off by
	// default: a client must then present a certificate signed by CAFile.
	// Set it where clients have no certificate they can present, as on
	// OpenShift, whose service-serving certificates are for server
	// authentication only.
	NoClientCertificates bool `json:"no_client_certificates"`

	// JetStream turns on JetStream in the embedded server. It is off by
	// default. An account uses it only when its JWT carries JetStream
	// limits; the admin issues every account but SYS with them.
	JetStream bool `json:"jetstream"`
	// StoreDir is the directory JetStream keeps its streams in, under a
	// "jetstream" subdirectory. Required when JetStream is on.
	StoreDir string `json:"store_dir"`
	// JetStreamMaxMemory and JetStreamMaxStore cap the bytes all streams
	// together may hold in memory and on disk. Zero lets the server choose:
	// three quarters of system memory, and the disk space available.
	JetStreamMaxMemory int64 `json:"jetstream_max_memory"`
	JetStreamMaxStore  int64 `json:"jetstream_max_store"`
	// JetStreamDomain names this server's JetStream domain. Empty is the
	// default domain. Set it on a server that joins another as a leaf node,
	// so the streams of each stay apart.
	JetStreamDomain string `json:"jetstream_domain"`

	// NATS from outside (docs/AGENT_PAIRING_AND_SECRETS.md).
	//
	// HandshakeFirst makes the server wait for the client's TLS first,
	// falling back to INFO after HandshakeFirstFallback (300 ms when zero).
	HandshakeFirst         bool          `json:"handshake_first"`
	HandshakeFirstFallback time.Duration `json:"handshake_first_fallback"`
	// ExternalCertPEM and ExternalKeyPEM are a second server pair,
	// presented to clients whose SNI matches its names.
	ExternalCertPEM []byte `json:"-"`
	ExternalKeyPEM  []byte `json:"-"`
	// WebsocketPort, when set, serves NATS over WebSocket with CertFile
	// and KeyFile (and the external pair, by SNI) and no client
	// certificate.
	WebsocketPort int `json:"websocket_port"`
	// WebsocketHost is the address the WebSocket listener binds, as Host is
	// the client listener's. Empty binds every interface, whatever Host is.
	WebsocketHost string `json:"websocket_host"`

	// LeafPort, when > 0, opens a leaf listener (docs/NODES.md) with the
	// server's TLS: the pair from CertFile/KeyFile, the external pair by
	// SNI, client certificates unless NoClientCertificates. The WebSocket
	// port then also accepts leaf links (wss://, no client certificate).
	LeafPort int `json:"leaf_port"`
	// LeafHost is the address the leaf listener binds, as Host is the
	// client listener's. Empty binds every interface, whatever Host is.
	LeafHost string `json:"leaf_host"`
	// LeafHandshakeFirst makes the leaf listener expect TLS first, with
	// INFO after HandshakeFirstFallback for links that wait for it. Nil
	// follows HandshakeFirst.
	LeafHandshakeFirst *bool `json:"leaf_handshake_first,omitempty"`
	// LeafRemotes are the leaf links this server opens to hubs. Each
	// reconnects on its own (nats-server's default interval, a second); an
	// unreachable hub never keeps the server from starting.
	LeafRemotes []LeafRemote `json:"-"`
}

type Controller struct {
	// This includes private key and certificate
	Options     *natsd.Options
	natsdserver *natsd.Server
	Logger      *logger.Logger
	// serverLog writes the server's own lines through Logger.
	serverLog *serverLogger
	mu        sync.Mutex
	ready     bool
}

func (controller *Controller) Ready() bool {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.ready
}
func (controller *Controller) Close() error {
	controller.natsdserver.Shutdown()
	controller.natsdserver.WaitForShutdown()
	return nil
}

// add *opts.Natsd options key fields to server config
func NewController(controllerConfig ControllerConfig) *Controller {
	application := controllerConfig.Application
	if application == "" {
		application = "platform"
	}
	l := logger.NewLogger(application, "nats-server")
	options := &natsd.Options{}
	options.Host = bindHost(controllerConfig.Host)
	options.Port = controllerConfig.Port
	options.HTTPPort = controllerConfig.MonitorPort
	options.HTTPHost = controllerConfig.MonitorHost
	if options.HTTPHost == "" {
		options.HTTPHost = DefaultMonitorHost
	}
	// The hosting process owns SIGINT and SIGTERM and closes the controller
	// in its own order; the server must not exit the process on its own.
	options.NoSigs = true
	if controllerConfig.JetStream {
		if controllerConfig.StoreDir == "" {
			l.Fatal("new controller: JetStream needs StoreDir")
		}
		options.JetStream = true
		options.StoreDir = controllerConfig.StoreDir
		options.JetStreamMaxMemory = controllerConfig.JetStreamMaxMemory
		options.JetStreamMaxStore = controllerConfig.JetStreamMaxStore
		options.JetStreamDomain = controllerConfig.JetStreamDomain
		// The JetStream API stays strict (the server's default): it refuses
		// a request with fields it does not know.
		options.NoJetStreamStrict = false
	}
	options.TrustedOperators = make([]*jwt.OperatorClaims, 0)
	operatorClaims, err := jwt.DecodeOperatorClaims(controllerConfig.OperatorJWT)
	if err != nil {
		l.Fatal(fmt.Sprintf("new controller: error decoding operator claims: %v", err))
	}
	options.TrustedOperators = append(options.TrustedOperators, operatorClaims)
	options.SystemAccount = controllerConfig.SystemAccountID
	accountsResolver, err := natsd.NewURLAccResolver(controllerConfig.ResolverURL)
	if err != nil {
		l.Fatal(fmt.Sprintf("new controller: error creating NewURLAccResolver: %v", err))
	}
	options.AccountResolver = accountsResolver

	// TLS config for the NATS server (client connections). Verify makes the
	// server require a client certificate signed by CAFile; without it the
	// server asks for none. The user JWT authenticates a client either way.
	tlsConfig, err := natsd.GenTLSConfig(&natsd.TLSConfigOpts{
		CertFile: controllerConfig.CertFile,
		KeyFile:  controllerConfig.KeyFile,
		CaFile:   controllerConfig.CAFile,
		Verify:   !controllerConfig.NoClientCertificates,
		Insecure: false,
	})
	if err != nil {
		l.Fatal(fmt.Sprintf("new controller: error generating TLS config: %v", err))
	}
	// The account resolver below is a client: it takes the service pair
	// alone, before the external pair is added.
	resolverBase := tlsConfig.Clone()
	external, err := externalPair(controllerConfig)
	if err != nil {
		l.Fatal(fmt.Sprintf("new controller: error loading the external pair: %v", err))
	}
	if external != nil {
		// Go's tls picks the first certificate whose names match the
		// client's SNI and the first one when none does, so the service
		// pair stays the default and the external pair answers only its
		// own names.
		tlsConfig.Certificates = append(tlsConfig.Certificates, *external)
		l.InfoE().Strs("names", external.Leaf.DNSNames).Msg("external certificate served to clients that name it")
	}
	options.TLSConfig = tlsConfig
	if controllerConfig.HandshakeFirst {
		options.TLSHandshakeFirst = true
		options.TLSHandshakeFirstFallback = controllerConfig.HandshakeFirstFallback
		if options.TLSHandshakeFirstFallback <= 0 {
			options.TLSHandshakeFirstFallback = DefaultHandshakeFirstFallback
		}
	}
	if controllerConfig.WebsocketPort != 0 {
		// NATS over WebSocket: TLS with the same pairs and no client
		// certificate; the user JWT and nkey authenticate in operator mode.
		wsTLS, err := natsd.GenTLSConfig(&natsd.TLSConfigOpts{
			CertFile: controllerConfig.CertFile,
			KeyFile:  controllerConfig.KeyFile,
		})
		if err != nil {
			l.Fatal(fmt.Sprintf("new controller: error generating websocket TLS config: %v", err))
		}
		if external != nil {
			wsTLS.Certificates = append(wsTLS.Certificates, *external)
		}
		options.Websocket.Host = bindHost(controllerConfig.WebsocketHost)
		options.Websocket.Port = controllerConfig.WebsocketPort
		options.Websocket.TLSConfig = wsTLS
	}
	if controllerConfig.LeafPort > 0 {
		// Leaf links from nodes (docs/NODES.md): the client port's TLS,
		// external pair and client certificates included. A leaf user
		// authenticates with its JWT through the account resolver. The
		// WebSocket port, when set, accepts leaf links too (nats-server
		// routes an upgrade on /leafnode to the leaf listener's handling).
		options.LeafNode.Host = bindHost(controllerConfig.LeafHost)
		options.LeafNode.Port = controllerConfig.LeafPort
		options.LeafNode.TLSConfig = tlsConfig.Clone()
		if leafHandshakeFirst(controllerConfig) {
			options.LeafNode.TLSHandshakeFirst = true
			options.LeafNode.TLSHandshakeFirstFallback = controllerConfig.HandshakeFirstFallback
			if options.LeafNode.TLSHandshakeFirstFallback <= 0 {
				options.LeafNode.TLSHandshakeFirstFallback = DefaultHandshakeFirstFallback
			}
		}
	}
	for i, remote := range controllerConfig.LeafRemotes {
		o, err := remoteLeafOpts(remote, controllerConfig.SystemAccountID)
		if err != nil {
			l.Fatal(fmt.Sprintf("new controller: leaf remote %d: %v", i, err))
		}
		options.LeafNode.Remotes = append(options.LeafNode.Remotes, o)
		l.InfoE().Int("remote", i).Str("account", remote.LocalAccount).Int("urls", len(o.URLs)).Msg("leaf remote bound")
	}
	if len(controllerConfig.LeafRemotes) > 0 {
		// A leaf link pings at the server's interval. Through a TLS
		// passthrough the router may hold a dead link open, and NATS's
		// default (2 minutes, 2 missed) takes up to 6 minutes to notice;
		// a node pings its hub more often, so it relinks within a minute.
		options.PingInterval = LeafPingInterval
		options.MaxPingsOut = 2
	}
	if controllerConfig.NoClientCertificates {
		l.Info("clients are not asked for a TLS certificate (NoClientCertificates=true); the user JWT authenticates them")
	}

	// TLS config for account resolver (fetching JWTs from admin server)
	// In test mode, skip certificate verification for self-signed certs
	if controllerConfig.InsecureSkipVerify {
		l.Warn("SECURITY: account resolver TLS verification is DISABLED (InsecureSkipVerify=true). This is for test/self-signed environments only and must never be set in production.")
		options.AccountResolverTLSConfig = &tls.Config{
			InsecureSkipVerify: true,
		}
	} else {
		// Clone the TLS config to avoid modifying the original. ClientAuth
		// comes along and means nothing on an outbound connection, so the
		// resolver is the same with and without NoClientCertificates.
		resolverTLSConfig := resolverBase
		// GenTLSConfig loads CAFile into ClientCAs only, so an outbound
		// resolver connection would verify the admin server against the
		// system roots alone. Trust the configured CA as well, on top of the
		// system roots, so a private or self-signed admin certificate
		// verifies without turning verification off.
		rootCAs, err := rootPoolWithCA(controllerConfig.CAFile)
		if err != nil {
			l.Fatal(fmt.Sprintf("new controller: error loading resolver root CAs: %v", err))
		}
		resolverTLSConfig.RootCAs = rootCAs
		// Set ServerName for SNI if configured (used with TCP proxy)
		if controllerConfig.ResolverServerName != "" {
			l.InfoE().Str("serverName", controllerConfig.ResolverServerName).Msg("using SNI server name for account resolver")
			resolverTLSConfig.ServerName = controllerConfig.ResolverServerName
		}
		options.AccountResolverTLSConfig = resolverTLSConfig
	}

	s, err := natsd.NewServer(options)
	if err != nil {
		l.Fatal(fmt.Sprintf("new controller: error creating NewServer: %v", err))
	}
	// The server's notices, warnings and errors, never its debug or trace.
	serverLog := newServerLogger(l)
	s.SetLoggerV2(serverLog, false, false, false)
	return &Controller{
		Options:     options,
		natsdserver: s,
		Logger:      l,
		serverLog:   serverLog,
	}
}

func (controller *Controller) Start() {
	go controller.natsdserver.Start()
	controller.Logger.Info("attempting to start controller within 10 seconds")
	if !controller.natsdserver.ReadyForConnections(10 * time.Second) {
		controller.Logger.Fatal("not able to start controller in 10 seconds")
	}
	if controller.serverLog != nil {
		// The start-up lines are written; from here the server's lines are
		// capped.
		controller.serverLog.limited.Store(true)
	}
	controller.SetReady()
	controller.Logger.InfoE().Any("host", controller.Options.Host).Any("port", controller.Options.Port).Msg("controller started")
}

func (controller *Controller) SetReady() {
	controller.mu.Lock()
	defer controller.mu.Unlock()
	controller.ready = true
}

// bindHost is a configured listener address as nats-server takes it: without
// spaces around it and without an IPv6 address's brackets. Empty stays
// empty, which nats-server binds on every interface.
func bindHost(host string) string {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return host
}

// DefaultMonitorHost is the address the monitoring listener (MonitorPort)
// binds when ControllerConfig.MonitorHost is empty. Its pages answer
// without a credential, so by default only the machine, or the pod,
// reaches them.
const DefaultMonitorHost = "127.0.0.1"

// DefaultHandshakeFirstFallback is how long a server with HandshakeFirst
// waits for a client's TLS before it sends INFO in the clear.
const DefaultHandshakeFirstFallback = 300 * time.Millisecond

// externalPair parses ExternalCertPEM and ExternalKeyPEM, or answers nil
// when neither is set.
func externalPair(cfg ControllerConfig) (*tls.Certificate, error) {
	if len(cfg.ExternalCertPEM) == 0 && len(cfg.ExternalKeyPEM) == 0 {
		return nil, nil
	}
	pair, err := tls.X509KeyPair(cfg.ExternalCertPEM, cfg.ExternalKeyPEM)
	if err != nil {
		return nil, err
	}
	pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	return &pair, nil
}

// rootPoolWithCA returns the system root pool with the certificates in
// caFile added. An empty caFile returns the system pool unchanged.
func rootPoolWithCA(caFile string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caFile == "" {
		return pool, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("no certificates found in %s", caFile)
	}
	return pool, nil
}

// LeafPingInterval is the ping interval of a server with leaf remotes.
const LeafPingInterval = 15 * time.Second

// LeafRemote is one leaf link this server opens to a hub (docs/NODES.md).
// It binds a single local account; nothing is written to disk.
// ValidateLeafRemotes checks it as NewController does.
type LeafRemote struct {
	// URLs: tls://host:port (TLS first when HandshakeFirst) or
	// wss://host:port (a leaf link over WebSocket), all of one scheme.
	URLs []string
	// LocalAccount is the public key of the one local account bound to the
	// hub. Never the system account.
	LocalAccount string
	// JWT and Seed sign the connection through the remote's signature
	// callback, from memory.
	JWT, Seed string
	// The client pair and the hub's CA, PEM; without CAPEM the system
	// roots. ServerName, when empty, is the URL's host.
	CertPEM, KeyPEM, CAPEM []byte
	ServerName             string
	HandshakeFirst         bool
	// DenyImports and DenyExports as nats-server's. nats-server v2.15.1
	// also applies DenyImports to what this server sends once the hub
	// announces a wildcard interest that overlaps them, so a deny of ">"
	// stops the link both ways; docs/NODES.md section 1.
	DenyImports, DenyExports []string
}
