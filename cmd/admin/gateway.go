package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/ai/gateway"
	"github.com/bboxsys/platform/config"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/server"
)

// startGateway runs the model gateway (package ai/gateway) in this process
// on gateway_server.port, from the [gateway_server] section: upstreams and
// aliases, plus trusted_accounts, trust_all_accounts and nats_api. Its
// account is the admin account; upstream keys are ai_upstream credentials
// there (admin.NewGatewayKeyVault) and its usage goes straight into the
// admin's AI usage store. The admin publishes it as model_gateway, which
// the AI > Gateway page reads through the admin's proxy. With a controller
// and gateway_server.nats_api (default true) its API is also served over
// NATS as gateway_server inside the admin account.
func startGateway(c *config.Config, l *logger.Logger, adminServer *admin.AdminServer, haveController bool, key, cert, ca []byte) *gateway.Server {
	cfg, unknown, err := gateway.ParseConfig(c.V.GetStringMap("gateway_server"))
	if err != nil {
		l.Fatal(err.Error())
	}
	if len(unknown) > 0 {
		l.WarnE().Strs("keys", unknown).Msg("gateway_server: ignoring unknown config keys")
	}
	adminID := adminServer.AdminAccountID()
	so := &server.ServerOptions{
		Application:        c.V.GetString("app.name"),
		Component:          gateway.ServiceName,
		PrivateKey:         key,
		Certificate:        cert,
		CA:                 ca,
		HTTPHost:           c.V.GetString("gateway_server.host"),
		HTTPPort:           c.V.GetInt("gateway_server.port"),
		NATSAPIDescription: "model gateway API over NATS",
	}
	serveFromFiles(c, so)
	var session *admin.ServiceSession
	if haveController && boolOr(c, "gateway_server.nats_api", true) {
		acct, err := adminServer.Store().GetAccountByID(adminID)
		if err != nil || acct.Name == "" {
			l.ErrorE().Msg("gateway: the admin account was not found; serving HTTPS only")
		} else if session, err = openSession(adminServer, acct.Name, gateway.ServiceName); err != nil {
			l.ErrorE().Err(err).Msg("gateway: service credentials failed; serving HTTPS only")
		} else {
			sc := session.Credentials()
			so.Messenger = true
			so.MessengerServerURL = controllerURL(c)
			so.MessengerAccountID = sc.AccountID
			so.MessengerJWT = sc.JWT
			so.MessengerSeed = sc.Seed
			so.NATSAPI = true
		}
	}
	opts := gateway.Options{
		Server:           so,
		Config:           cfg,
		AdminAccountID:   adminID,
		IdentityStore:    adminServer.Store(),
		TrustedKeys:      c.V.GetStringSlice("gateway_server.trusted_accounts"),
		TrustAllAccounts: c.V.GetBool("gateway_server.trust_all_accounts"),
		StorePath:        c.V.GetString("app.root_path") + "/gateway.db",
		Keys:             admin.NewGatewayKeyVault(adminServer.Store(), adminID),
	}
	// The admin is the collector here: hand records over in process rather
	// than publishing them to itself.
	if us := adminServer.AIUsageStore(); us != nil {
		opts.UsageLocal = us
	}
	gw, err := gateway.NewServer(opts)
	if err != nil {
		l.Fatal(fmt.Sprintf("gateway: %v", err))
	}
	if session != nil {
		session.Attach(gw.MessengerClient)
	}
	go gw.Start()
	deadline := time.Now().Add(10 * time.Second)
	for !gw.Ready() {
		if time.Now().After(deadline) {
			l.Fatal("gateway: server did not become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	l.InfoE().Int("port", so.HTTPPort).Int("upstreams", len(cfg.Upstreams)).Int("aliases", len(cfg.Aliases)).Bool("nats", so.NATSAPI).Msg("model gateway ready")
	return gw
}

// gatewaySection is the model gateway for a development profile, on the
// port after the queue's, with an OpenRouter upstream and two aliases left
// commented: enter the key on the Credentials page (Gateway keys) or name a
// file in credential_file, then uncomment.
func gatewaySection(adminPort int) string {
	return fmt.Sprintf(`[gateway_server]
port = %d
nats_api = true

# [gateway_server.upstreams.openrouter]
# kind = "openai_compatible"
# base_url = "https://openrouter.ai/api/v1"
# credential = "openrouter"
#
# [gateway_server.aliases.embed]
# type = "embedding"
# upstream = "openrouter"
# model = "qwen/qwen3-embedding-8b"
# dimensions = 1024
# data_collection = "deny"
#
# [gateway_server.aliases.rerank]
# type = "rerank"
# upstream = "openrouter"
# model = "qwen/qwen3-reranker-8b"
# data_collection = "deny"
`, adminPort+4)
}

// ensureGatewayConfig adds the model gateway to an existing profile written
// before -init seeded one. Profiles that already have a [gateway_server]
// section are left alone.
func ensureGatewayConfig(configFile string, adminPort int) error {
	raw, err := os.ReadFile(configFile)
	if err != nil {
		return err
	}
	body := string(raw)
	if strings.Contains(body, "[gateway_server]") {
		return nil
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	body += "\n" + gatewaySection(adminPort)
	if err := os.WriteFile(configFile, []byte(body), 0644); err != nil {
		return err
	}
	fmt.Printf("added model gateway to %s\n", configFile)
	return nil
}
