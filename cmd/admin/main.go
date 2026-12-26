// Command admin runs the admin service on its own, with the admin
// SPA embedded when built with `-tags adminui`.
//
// `admin -init -config <file>` seeds a development profile (self-signed
// localhost certificate plus a minimal config) and exits; see run.sh.
//
// It reads the same configuration keys as a product server so an existing
// server configuration file can be reused: app.*, security.*, admin_server.*,
// logging.max_entries, metrics.max_entries, and controller.* for the
// optional NATS messenger. With controller.embedded = true it also runs the
// NATS controller in-process (operator JWT and system account come from the
// admin server), which is what feeds the Services, Logs, and Store metrics
// pages in a development profile. controller.jetstream = true turns on
// JetStream in it, stored in controller.store_dir (default
// {app.root_path}/jetstream) and capped by controller.jetstream_max_memory
// and controller.jetstream_max_store (bytes; 0 lets the server choose).
// With queue_server.port set it also runs the job queue relay service,
// which feeds the Queue page. With gateway_server.port set it runs the
// model gateway (package ai/gateway, gateway.go), which feeds the AI >
// Gateway page; it needs no controller.
//
// Each of the three HTTPS servers listens on every interface unless
// admin_server.host, queue_server.host or gateway_server.host names the
// address to bind (127.0.0.1 for this machine alone). The embedded
// controller's client port binds controller.host, every interface when
// unset, and its monitoring port binds controller.monitoring_host,
// 127.0.0.1 when unset.
//
// With a controller configured, the admin API is also served over NATS as
// admin_service in every account (admin_server.nats_api, default true), and
// the queue service as queue_server (queue_server.nats_api, default true);
// see package natsapi.
//
// The AI assistant (package ai) is hosted at /api/v1/ai and /mcp unless
// ai.enabled = false; ai.effort, ai.allow_writes, and ai.max_turns tune it
// and the model credentials come from the API token vault (docs/AI.md).
// ai.gateway_url and ai.gateway_key_file add the models of another
// deployment's model gateway, tuned by ai.gateway_alias,
// ai.gateway_offer_credentials, ai.gateway_refresh, ai.gateway_ca_file,
// ai.gateway_attribution and ai.gateway_accounts, the accounts it is
// offered to (startAI). The assistant's budgets per account, group and
// user (ai/budget) are set in the console, not here; a budget store that
// cannot be opened or read refuses the assistant's runs, unless
// ai.budgets_optional = true lets it answer with no limit held.
package main

import (
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/config"
	"github.com/bboxsys/platform/controller"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/pki/servicecerts"
	"github.com/bboxsys/platform/queue"
	"github.com/bboxsys/platform/server"
	"github.com/rs/zerolog"
)

func main() {
	configFile := flag.String("config", os.Getenv("BBOXSYS_CONFIG"), "config file path")
	initOnly := flag.Bool("init", false, "write a self-signed localhost cert and a default config next to -config if missing, then exit")
	initPort := flag.Int("port", 8901, "admin port written by -init")
	flag.Parse()

	if *initOnly {
		if err := initConfig(*configFile, *initPort); err != nil {
			fmt.Fprintf(os.Stderr, "init: %v\n", err)
			os.Exit(1)
		}
		return
	}

	c := config.New("")
	c.Filename = *configFile
	if err := c.FromFile(); err != nil {
		fmt.Fprintf(os.Stderr, "error reading config: %v\n", err)
		os.Exit(1)
	}
	l := logger.NewLogger(c.V.GetString("app.name"), "admin")
	if levelStr := c.V.GetString("logging.level"); levelStr != "" {
		if level, err := zerolog.ParseLevel(levelStr); err == nil {
			zerolog.SetGlobalLevel(level)
		} else {
			l.ErrorE().Str("level", levelStr).Err(err).Msg("ignoring invalid logging.level")
		}
	}

	// The certificates of this start (pki/servicecerts): the bundle of
	// certificate authorities and, with security.issue_client_certificate,
	// the certificate the NATS clients present.
	certConfig := servicecerts.FromViper(c.V, embeddedController(c))
	if created, err := certConfig.EnsureAuthority(); err != nil {
		l.Fatal(err.Error())
	} else if created {
		l.InfoE().Str("dir", servicecerts.AuthorityDir).Msg("made the certificate authority in app.root_path")
	}
	prepared, err := servicecerts.Prepare(certConfig)
	if err != nil {
		l.Fatal(err.Error())
	}
	certs = prepared
	if certs.Issued != nil {
		l.InfoE().Time("notAfter", certs.Issued.NotAfter).Msg("issued the certificate the NATS clients of this start present")
	}
	keyBytes, certBytes, caBytes, err := certs.Client()
	if err != nil {
		l.Fatal(err.Error())
	}

	opts := &server.ServerOptions{
		Application: c.V.GetString("app.name"),
		Component:   "admin_server",
		PrivateKey:  keyBytes,
		Certificate: certBytes,
		CA:          caBytes,
		HTTPHost:    c.V.GetString("admin_server.host"),
		HTTPPort:    c.V.GetInt("admin_server.port"),
		Messenger:   false,
		Metadata: map[string]interface{}{
			"storeLocation":                fmt.Sprintf("%s/%s", c.V.GetString("app.root_path"), "admin.db"),
			"tokenValidMinutes":            60,
			"accountServerURL":             c.V.GetString("admin_server.account_server"),
			"operatorServiceURL":           c.V.GetString("admin_server.url"),
			"defaultAdminEmail":            c.V.GetString("admin_server.admin_email"),
			"defaultAdminPassword":         c.V.GetString("admin_server.admin_temp_password"),
			"intermediate_ca_file":         certConfig.IntermediateCAFile,
			"intermediate_cert_file":       certConfig.IntermediateCertFile,
			"intermediate_key_file":        certConfig.IntermediateKeyFile,
			"oauth_enabled":                c.V.GetBool("admin_server.oauth_enabled"),
			"google_client_id":             c.V.GetString("admin_server.google_client_id"),
			"google_client_secret":         c.V.GetString("admin_server.google_client_secret"),
			"oauth_redirect_uri":           c.V.GetString("admin_server.oauth_redirect_uri"),
			"oauth_state_ttl_minutes":      c.V.GetInt("admin_server.oauth_state_ttl_minutes"),
			"invitation_default_ttl_hours": c.V.GetInt("admin_server.invitation_default_ttl_hours"),
			"allow_self_service_accounts":  c.V.GetBool("admin_server.allow_self_service_accounts"),
			"smtp_host":                    c.V.GetString("admin_server.smtp_host"),
			"smtp_port":                    c.V.GetInt("admin_server.smtp_port"),
			"smtp_username":                c.V.GetString("admin_server.smtp_username"),
			"smtp_password":                c.V.GetString("admin_server.smtp_password"),
			"smtp_from":                    c.V.GetString("admin_server.smtp_from"),
			"smtp_from_name":               c.V.GetString("admin_server.smtp_from_name"),
			"invite_accept_url":            c.V.GetString("admin_server.invite_accept_url"),
		},
	}

	serveFromFiles(c, opts)
	adminServer, err := admin.NewAdminServer(opts)
	if err != nil {
		l.Fatal(fmt.Sprintf("error creating admin server: %v", err))
	}
	if err := adminServer.PutServiceEndpointsMap(serviceEndpoints(c)); err != nil {
		l.Fatal(fmt.Sprintf("error storing service endpoints: %v", err))
	}

	if uiFS := admin.UIFS(); uiFS != nil {
		adminServer.ServeUI(uiFS)
		l.Info("serving embedded admin UI")
	} else {
		l.Info("built without ui tag; serving API only")
	}

	root := c.V.GetString("app.root_path")
	if err := adminServer.InitLogStore(root+"/logs.db", positive(c.V.GetInt("logging.max_entries"), 100000)); err != nil {
		l.ErrorE().Err(err).Msg("error initializing log store")
	}
	if err := adminServer.InitMetricsStore(root+"/metrics.db", positive(c.V.GetInt("metrics.max_entries"), 100000)); err != nil {
		l.ErrorE().Err(err).Msg("error initializing metrics store")
	}
	if err := adminServer.InitAIUsageStore(root+"/ai_usage.db", 0); err != nil {
		l.ErrorE().Err(err).Msg("error initializing ai usage store")
	}
	if port := c.V.GetInt("controller.monitoring_port"); port > 0 {
		adminServer.SetMonitoringPort(port)
		adminServer.SetMonitoringHost(c.V.GetString("controller.monitoring_host"))
	}
	startAI(c, l, adminServer)

	go adminServer.Start()
	ticker := time.NewTicker(10 * time.Millisecond)
	for !adminServer.Ready() {
		<-ticker.C
	}
	ticker.Stop()
	l.InfoE().Int("port", opts.HTTPPort).Msg("admin server ready")

	var controllerServer *controller.Controller
	if embeddedController(c) {
		controllerServer = startController(c, l, adminServer)
	}
	if c.V.IsSet("controller") && c.V.GetInt("controller.port") > 0 && c.V.GetBool("admin_server.messenger") {
		connectMessenger(c, l, adminServer, keyBytes, certBytes, caBytes)
	}
	haveController := c.V.GetInt("controller.port") > 0 || c.V.GetString("controller.url") != ""
	if haveController && boolOr(c, "admin_server.nats_api", true) {
		if err := adminServer.StartNATSAPI(admin.NATSAPIOptions{Description: "admin API over NATS"}); err != nil {
			l.ErrorE().Err(err).Msg("nats api: admin start failed")
		} else {
			l.Info("nats api: admin_service enabled; served on every account connection")
		}
	}
	var queueServer *queue.QueueServer
	if haveController && c.V.GetInt("queue_server.port") > 0 {
		queueServer = startQueue(c, l, adminServer, keyBytes, certBytes, caBytes)
	}
	var gatewayServer *gateway.Server
	if c.V.GetInt("gateway_server.port") > 0 {
		gatewayServer = startGateway(c, l, adminServer, haveController, keyBytes, certBytes, caBytes)
	}
	var col *collectors
	if haveController {
		col = startCollectors(c, l, adminServer, controllerServer, queueServer, gatewayServer, keyBytes, certBytes, caBytes)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	l.Info("shutting down")
	if col != nil {
		col.Close()
	}
	if gatewayServer != nil {
		gatewayServer.Close()
	}
	if queueServer != nil {
		queueServer.Close()
	}
	closeSessions()
	adminServer.Close()
	if controllerServer != nil {
		if err := controllerServer.Close(); err != nil {
			l.ErrorE().Err(err).Msg("error closing controller")
		}
	}
}

// controllerURL is the NATS URL clients use to reach the controller:
// controller.url when set, otherwise the embedded controller at the address
// controller.host binds (controllerDialHost).
func controllerURL(c *config.Config) string {
	if url := c.V.GetString("controller.url"); url != "" {
		return url
	}
	host := controllerDialHost(c.V.GetString("controller.host"))
	return "nats://" + net.JoinHostPort(host, strconv.Itoa(c.V.GetInt("controller.port")))
}

// controllerDialHost is the host this process's NATS clients dial for a
// controller.host: localhost when the listener is on every interface or on
// loopback, since that is the name a profile's certificate carries, and the
// address itself otherwise, which the certificate must then name.
func controllerDialHost(host string) string {
	host = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	if host == "" {
		return "localhost"
	}
	if ip, err := netip.ParseAddr(host); err == nil && (ip.IsUnspecified() || ip == netip.IPv6Loopback() || ip == netip.AddrFrom4([4]byte{127, 0, 0, 1})) {
		return "localhost"
	}
	return host
}

// startController runs the NATS controller in this process, mirroring the
// controller routine of a product binary. The admin server must already be
// serving: the controller resolves account JWTs (including the system
// account, at startup) from its /jwt/v1/accounts/ endpoint.
func startController(c *config.Config, l *logger.Logger, adminServer *admin.AdminServer) *controller.Controller {
	systemAccountID := c.V.GetString("controller.system_account_id")
	if systemAccountID == "" {
		id, err := adminServer.GetSysAccountID()
		if err != nil {
			l.Fatal(fmt.Sprintf("controller: error getting system account id: %v", err))
		}
		systemAccountID = id
	}
	operatorJWT := c.V.GetString("controller.operator_jwt")
	if operatorJWT == "" {
		jwt, err := adminServer.GetOperatorJWT()
		if err != nil {
			l.Fatal(fmt.Sprintf("controller: error getting operator jwt: %v", err))
		}
		operatorJWT = jwt
	}
	resolverURL := c.V.GetString("controller.account_server")
	if resolverURL == "" {
		resolverURL = c.V.GetString("admin_server.url") + "/jwt/v1/accounts/"
	}

	cfg := controller.ControllerConfig{
		Application:          c.V.GetString("app.name"),
		Host:                 c.V.GetString("controller.host"),
		Port:                 c.V.GetInt("controller.port"),
		MonitorPort:          c.V.GetInt("controller.monitoring_port"),
		MonitorHost:          c.V.GetString("controller.monitoring_host"),
		KeyFile:              c.V.GetString("security.key_file"),
		CertFile:             c.V.GetString("security.cert_file"),
		CAFile:               certs.CAFile(),
		OperatorJWT:          operatorJWT,
		SystemAccountID:      systemAccountID,
		ResolverURL:          resolverURL,
		ResolverServerName:   c.V.GetString("controller.account_server_name"),
		InsecureSkipVerify:   c.V.GetBool("controller.insecure_skip_verify"),
		NoClientCertificates: c.V.GetBool("controller.no_client_certificates"),
		JetStream:            c.V.GetBool("controller.jetstream"),
		StoreDir:             jetStreamStoreDir(c),
		JetStreamMaxMemory:   c.V.GetInt64("controller.jetstream_max_memory"),
		JetStreamMaxStore:    c.V.GetInt64("controller.jetstream_max_store"),
		JetStreamDomain:      c.V.GetString("controller.jetstream_domain"),
	}
	if certs.External != nil {
		cfg.ExternalCertPEM, cfg.ExternalKeyPEM = certs.External.Cert, certs.External.Key
		l.InfoE().Time("notAfter", certs.External.NotAfter).Msg("issued the certificate the NATS server presents for controller.external_hosts")
	}
	ctrl := controller.NewController(cfg)
	ctrl.Start() // blocks until ready; Fatal after 10s
	l.InfoE().Int("port", c.V.GetInt("controller.port")).Int("monitoringPort", c.V.GetInt("controller.monitoring_port")).Msg("embedded controller ready")
	return ctrl
}

// jetStreamStoreDir is controller.store_dir, or {app.root_path}/jetstream
// when it is not set.
func jetStreamStoreDir(c *config.Config) string {
	if dir := c.V.GetString("controller.store_dir"); dir != "" {
		return dir
	}
	return c.V.GetString("app.root_path") + "/jetstream"
}

// certs is what servicecerts.Prepare made of this start's configuration.
var certs *servicecerts.Certificates

// embeddedController reports whether this process runs the NATS server.
func embeddedController(c *config.Config) bool {
	return c.V.GetBool("controller.embedded") && c.V.GetInt("controller.port") > 0
}

// serveFromFiles makes a server serve the [security] pair from its files
// when its PrivateKey and Certificate are the issued client pair, which a
// server cannot present.
func serveFromFiles(c *config.Config, o *server.ServerOptions) {
	if certs != nil && certs.Issued != nil {
		o.CertificateFile = c.V.GetString("security.cert_file")
		o.PrivateKeyFile = c.V.GetString("security.key_file")
	}
}

// serviceEndpoints builds the endpoint map a product binary publishes so the
// SPA finds the same service URLs whichever binary hosts admin.
func serviceEndpoints(c *config.Config) map[string]admin.ServiceEndpoint {
	hostname := c.V.GetString("app.hostname")
	endpoints := make(map[string]admin.ServiceEndpoint)
	add := func(kind, scheme, portKey string) {
		url := c.V.GetString("app." + kind)
		if url == "" {
			if port := c.V.GetInt(portKey); port > 0 {
				url = fmt.Sprintf("%s://%s:%d", scheme, hostname, port)
			}
		}
		if url != "" {
			endpoints[kind] = admin.ServiceEndpoint{Kind: kind, URL: url}
		}
	}
	add("login_service", "https", "admin_server.port")
	add("admin_service", "https", "admin_server.port")
	add("proxy_service", "https", "proxy_server.port")
	add("queue_service", "https", "queue_server.port")
	add("blackbox_service", "https", "blackbox_server.port")
	add("media_service", "https", "media_server.port")
	add("host_service", "https", "host_server.port")
	add("comms_service", "https", "comms_server.port")
	add(gateway.EndpointKind, "https", "gateway_server.port")
	if c.V.GetInt("controller.port") > 0 || c.V.GetString("controller.url") != "" {
		endpoints["controller_service"] = admin.ServiceEndpoint{Kind: "controller_service", URL: controllerURL(c)}
	}
	return endpoints
}

func connectMessenger(c *config.Config, l *logger.Logger, adminServer *admin.AdminServer, key, cert, ca []byte) {
	session, err := openSession(adminServer, "blackbox", "admin_server")
	if err != nil {
		l.ErrorE().Err(err).Msg("messenger: service credentials failed")
		return
	}
	sc := session.Credentials()
	err = adminServer.AddMessenger(&messenger.ClientOptions{
		Application:   c.V.GetString("app.name"),
		Component:     "admin_server",
		ControllerURL: controllerURL(c),
		AccountID:     sc.AccountID,
		PrivateKey:    key,
		Certificate:   cert,
		CA:            ca,
		JWT:           sc.JWT,
		Seed:          sc.Seed,
	})
	if err != nil {
		l.ErrorE().Err(err).Msg("messenger: connect failed")
		return
	}
	session.Attach(adminServer.MessengerClient)
	l.Info("messenger client connected")
}

// boolOr reads a boolean key that defaults to def when it is not set.
func boolOr(c *config.Config, key string, def bool) bool {
	if !c.V.IsSet(key) {
		return def
	}
	return c.V.GetBool(key)
}

func positive(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// sessions are the service sessions this process opened (openSession):
// each keeps a service identity's credentials current on its clients.
var (
	sessionsMu sync.Mutex
	sessions   []*admin.ServiceSession
)

// openSession opens a ServiceSession of the service of the account and
// keeps it until closeSessions.
func openSession(adminServer *admin.AdminServer, accountName, serviceName string) (*admin.ServiceSession, error) {
	s, err := adminServer.NewServiceSession(accountName, serviceName)
	if err != nil {
		return nil, err
	}
	sessionsMu.Lock()
	sessions = append(sessions, s)
	sessionsMu.Unlock()
	return s, nil
}

// closeSessions stops every renewal, before the admin server closes.
func closeSessions() {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	for _, s := range sessions {
		s.Close()
	}
	sessions = nil
}
