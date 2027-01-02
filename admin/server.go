// Server for Admin Service
package admin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/admin/email"
	"github.com/bboxsys/platform/ai/instance"
	"github.com/bboxsys/platform/clientip"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/bboxsys/store"
	"github.com/gorilla/mux"
	"github.com/nats-io/jwt/v2"
	"github.com/rs/zerolog"
	"golang.org/x/image/draw"
)

type AdminServer struct {
	uiFS fs.FS
	*server.Server
	st                   *Store
	auth                 *Auth
	operatorID           string
	adminAccountID       string
	intermediateCA       *pki.Intermediate
	tokenMinutes         int
	mu                   sync.Mutex
	serviceCredentialsMu sync.Mutex
	// hostAccountNames are the names the host reserves (ReserveAccountNames),
	// under serviceCredentialsMu.
	hostAccountNames []string
	// accountHooks are the host's callbacks for accounts made and deleted
	// while it runs (OnAccountCreated, OnAccountDeleted).
	accountHooks accountHooks
	// build is the release of the process, when the host said it (SetBuild).
	build atomic.Pointer[server.Build]
	// accountClaimsMu orders the read, change and signing of an account's
	// JWT by revokeIdentity.
	accountClaimsMu sync.Mutex
	// namesakesTold are the names the log has said several accounts have
	// (findNamedAccount).
	namesakesTold sync.Map
	// legacyRevoke is the timer of the next legacy JWT revocation that is
	// due (sessions.go, revokeLegacyJWTs); nil when none is pending.
	legacyRevoke   *time.Timer
	legacyRevokeMu sync.Mutex
	legacyClosed   bool
	// aiSession keeps the assistant's gateway identity's credentials
	// (ai_gateway.go); nil until first used.
	aiSession                 *ServiceSession
	aiSessionMu               sync.Mutex
	ready                     bool
	googleOAuth               *GoogleOAuth
	oauthConfig               *OAuthConfig
	oidc                      *OIDCProvider
	invitationDefaultTTLHours int
	emailSender               email.Sender
	inviteAcceptURL           string
	logStore                  *LogStore
	logStopChan               chan struct{}
	metricsStore              *MetricsStore
	metricsStopChan           chan struct{}
	aiUsageStore              *AIUsageStore
	aiUsageStopChan           chan struct{}
	monitoringPort            int
	monitoringHost            string
	configPersist             func(key string, value interface{})
	branding                  Branding
	collectors                *Collectors
	natsAPI                   *adminNATSAPI
	natsAPIMu                 sync.Mutex
	ai                        *instance.Instance
	aiOpts                    AIOptions
	aiMu                      sync.Mutex
	assistants                *AssistantGateway
	// claimUpdates are the accounts migrateAccountsJetStream signed again
	// that PushAccountClaims has not yet sent to the controller.
	claimUpdates []string
	// deletedClaims are the last JWTs of deleted accounts, revoking every
	// user, whose push is queued: their records are gone, so the push
	// takes the JWT from here.
	deletedClaims  map[string]string
	claimUpdatesMu sync.Mutex
	// claimsPush is the admin's own system-account connection
	// (StartClaimsPush, claimspush.go); nil when none was started.
	claimsPush atomic.Pointer[claimsPusher]
	// Agent pairing, sign-in and secrets (managed_agents.go, pairing.go,
	// secrets_vault.go).
	signIn        SignInVerifier
	signInMu      sync.RWMutex
	pairingMu     sync.Mutex
	renewProofs   map[string]time.Time
	vaultMu       sync.Mutex
	secretOverlap atomic.Int64
	// agentReports are the agents' last status reports (agent_report.go).
	agentReports agentReports
	// Nodes (nodes.go): nil until EnableNodes.
	nodesHub      atomic.Pointer[nodeHub]
	nodesEnableMu sync.Mutex
	// Telegram links and TOTP (telegram.go, totp.go; docs/TELEGRAM.md):
	// telegram is nil until EnableTelegram.
	telegram atomic.Pointer[telegramState]
	totp     totpState
	// The processes beside this one (docs/INSTALLATION.md): what each part
	// keeps in memory. The set itself is the store's (capabilities.go).
	resolves  identityResolves
	stepUp    stepUpBook
	audiences tokenAudiences
	// keyServices are the services an API key may name (SetAPIKeyServices).
	keyServices keyServices
	processes   serviceProcesses
	upstreams   upstreamKeys
}

func (adminServer *AdminServer) Ready() bool {
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	return adminServer.ready
}

func (adminServer *AdminServer) Close() {
	adminServer.stopLegacyRevocations()
	// No renewal of the assistant's identity runs while the store closes.
	adminServer.closeAISession()
	// Before the collectors: the gateway's default connections are theirs.
	adminServer.closeAssistantGateway()
	adminServer.closeNATSAPI()
	if adminServer.collectors != nil {
		adminServer.collectors.Close()
	}
	// Before the store: its renewals and pushes read it.
	adminServer.stopClaimsPush()
	if adminServer.logStopChan != nil {
		close(adminServer.logStopChan)
	}
	if adminServer.metricsStopChan != nil {
		close(adminServer.metricsStopChan)
	}
	if adminServer.aiUsageStopChan != nil {
		close(adminServer.aiUsageStopChan)
	}
	err := adminServer.Srv.Close()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("error closing admin server")
	}
	adminServer.resolves.close()
	adminServer.processes.close()
	err = adminServer.st.Close()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("error closing admin store")
	}
	if adminServer.logStore != nil {
		err = adminServer.logStore.Close()
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("error closing log store")
		}
	}
	if adminServer.metricsStore != nil {
		err = adminServer.metricsStore.Close()
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("error closing metrics store")
		}
	}
	adminServer.closeAI()
	// After the assistant: its usage recorder may report to this store
	// (usage.Local) while it shuts down.
	if adminServer.aiUsageStore != nil {
		err = adminServer.aiUsageStore.Close()
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("error closing ai usage store")
		}
	}
}
func (adminServer *AdminServer) GetUserIDByEmail(email string) (string, string, error) {
	u, accountID, err := adminServer.st.GetUserByEmail(email)
	if err != nil {
		return "", "", err
	}
	return u.ID, accountID, nil

}
func (adminServer *AdminServer) PutServiceEndpointsMap(serviceEndpoints map[string]ServiceEndpoint) error {
	return adminServer.st.PutServiceEndpointsMap(serviceEndpoints)
}

func (adminServer *AdminServer) AddTrustedAccount(id string) {
	adminServer.auth.AddTrustedAccount(id)
}

// Store returns the admin server's data store.
func (adminServer *AdminServer) Store() *Store {
	return adminServer.st
}

type InitializerData struct {
	OperatorID     string `json:"operator_id"`
	AdminAccountID string `json:"admin_account_id"`
}

func (adminServer *AdminServer) GetSysAccountID() (string, error) {
	account, err := adminServer.st.GetAccountByName(systemAccountName)
	if err != nil {
		return "", err
	}
	return account.ID, nil
}

func (adminServer *AdminServer) GetOperatorJWT() (string, error) {
	operator, err := adminServer.st.GetOperatorByID(adminServer.OperatorID())
	if err != nil {
		return "", err
	}
	return operator.Token, nil
}

// ServiceCredentials is for bootstrapping services (the queue server, a
// product's own services): the service identity serviceName of the
// account accountName, both made on first use (the account stays the one it
// was, whoever makes another of its name), with its seed and a JWT
// minted now that expires after ServiceJWTLifetime (Credentials.Expires);
// its nkey and permissions are kept. Every account is a trusted account of
// the answer. A process that keeps a connection or a bearer for longer
// uses NewServiceSession, which renews it.
func (adminServer *AdminServer) ServiceCredentials(accountName string, serviceName string) (*user.Credentials, error) {
	// Serialize get-or-create so concurrent callers (e.g. two
	// services' bootstrap goroutines both calling with the same
	// accountName) cannot race past the existence check and both create
	// duplicate accounts with the same name.
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()

	var credentials user.Credentials
	// Check if account exists
	var account user.Account
	var err error
	account, err = adminServer.findNamedAccount(accountName)
	if err != nil {
		return &credentials, err
	}
	// Account does not exist - create
	if account.ID == "" {
		account, err = adminServer.st.NewAccount(user.AccountConfig{
			Name:        accountName,
			OperatorID:  adminServer.OperatorID(),
			NoJetStream: accountName == systemAccountName,
		})
		if err != nil {
			return &credentials, err
		}
		if err := adminServer.st.keepNamedAccount(accountName, account.ID); err != nil {
			return &credentials, err
		}
	}
	// Add all accounts as trusted so services can accept requests from any user
	allAccounts, err := adminServer.st.GetAccounts()
	if err == nil {
		for _, acc := range *allAccounts {
			credentials.AddTrustedAccount(acc.ID)
		}
	}
	sc, err := adminServer.serviceCredentialsForAccount(account.ID, serviceName)
	if err != nil {
		return &credentials, err
	}
	credentials.AccountID = sc.AccountID
	credentials.AddTrustedAccount(sc.AccountID)
	credentials.JWT = sc.JWT
	credentials.Seed = sc.Seed
	credentials.Expires = sc.Expires
	return &credentials, nil
}

// serviceCredentialsForAccount returns the NATS credentials of the named
// service user in an existing account, creating the user on first use,
// with a JWT minted now (mintServiceToken). It does not fill
// TrustedAccounts; ServiceCredentials does that for services that also
// authenticate HTTP requests.
func (adminServer *AdminServer) serviceCredentialsForAccount(accountID string, serviceName string) (*user.Credentials, error) {
	credentials := &user.Credentials{AccountID: accountID}
	var service *user.Service
	services, err := adminServer.st.GetServices(accountID)
	if err == nil {
		for i := range *services {
			uu := &(*services)[i]
			if uu.ID == fmt.Sprintf("%v:%v", accountID, serviceName) && uu.Claims.Issuer == accountID {
				service = uu
				break
			}
		}
	}
	if service == nil {
		service, err = adminServer.st.NewService(&user.UserConfig{
			Name:      serviceName,
			AccountID: accountID,
		})
		if err != nil {
			return credentials, err
		}
	}
	token, expires, err := adminServer.mintServiceToken(accountID, service)
	if err != nil {
		return credentials, err
	}
	credentials.JWT = token
	credentials.Expires = expires
	credentials.Seed = service.Seed
	return credentials, nil
}

// publishTenantNotification publishes a tenant lifecycle notification over
// NATS. It is a no-op when the admin service has no messenger client
// (e.g., controller not configured), so callers don't need to guard.
// accountCreated runs the bookkeeping every new account needs: trust its
// tokens, start collecting its logs and metrics, and notify services.
func (adminServer *AdminServer) accountCreated(account user.Account) {
	adminServer.auth.AddTrustedAccount(account.ID)
	adminServer.accountHooks.created(account.ID, account.Name)
	if adminServer.collectors != nil {
		go adminServer.collectors.AddAccount(account.ID, account.Name)
	}
	adminServer.publishTenantNotification(SubjectTenantCreated, &TenantCreatedNotification{
		AccountID:   account.ID,
		AccountName: account.Name,
		Timestamp:   time.Now().Unix(),
	})
}

func (adminServer *AdminServer) publishTenantNotification(subject string, msg interface{}) {
	if adminServer == nil || adminServer.MessengerClient == nil {
		return
	}
	adminServer.MessengerClient.Publish(subject, msg)
}

// configuration required for agent to run standalone
func (adminServer *AdminServer) AgentConfiguration(aco *user.AgentConfigurationOptions) (*user.AgentConfiguration, error) {
	var ac user.AgentConfiguration
	// check if account exists
	var account user.Account
	var err error
	account, err = adminServer.st.GetAccountByID(aco.AccountID)
	if err != nil {
		return &ac, err
	}
	// account does not exist
	if account.ID == "" {
		return &ac, errors.New("agent: configuration: account does not exist")
	}
	// check if agent exists
	agent := &user.Agent{}
	agentExists := false
	if aco.HostID != "" {
		agent, err = adminServer.st.GetAgentByHostID(account.ID, aco.HostID)
		if err != nil {
			adminServer.Logger.Info("agent id provided but no agent exists in db")
			agentExists = false
		} else if agent.Claims.Issuer == account.ID {
			adminServer.Logger.Info("agent id provided and exists in db")
			agentExists = true
		}
	} else if aco.HostID != "" {
		agent, err = adminServer.st.GetAgentByHostID(account.ID, aco.HostID)
		if err != nil {
			adminServer.Logger.Info("host id provided but no agent exits in db")
			agentExists = false
		} else if agent.Claims.Issuer == account.ID {
			adminServer.Logger.Info("host id provided and exists in db")
			agentExists = true
		}
	} else {
		return &ac, errors.New("no account id or host id provided")
	}
	if err := validateRoles(aco.Roles); err != nil {
		return &ac, err
	}
	if !agentExists {
		userConfig := user.UserConfig{
			HostID:      aco.HostID,
			Hostname:    aco.Hostname,
			AccountID:   account.ID,
			Roles:       aco.Roles,
			Permissions: aco.Permissions,
		}
		adminServer.Logger.InfoE().Str("hostID", aco.HostID).Str("hostname", aco.Hostname).Strs("roles", aco.Roles).Msg("the agent does not exist so creating")
		agent, err = adminServer.st.NewAgent(&userConfig)
		if err != nil {
			return &ac, err
		}
		adminServer.Logger.InfoE().Str("agentID", agent.ID).Msg("AgentConfiguration: created agent")
	} else if aco.Roles != nil || aco.Permissions != nil {
		// A re-registration that names roles or permissions updates the
		// agent and reissues its token so the JWT carries them.
		agent, err = adminServer.updateAgentAccess(account.ID, aco)
		if err != nil {
			return &ac, err
		}
		adminServer.Logger.InfoE().Str("agentID", agent.ID).Strs("roles", agent.Roles).Msg("AgentConfiguration: updated agent roles and permissions")
	}
	serviceEndpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return &ac, err
	}
	ac.ControllerURL = serviceEndpoints[endpointController].URL
	ac.HostID = agent.HostID
	ac.AccountID = account.ID
	ac.Name = agent.Name
	ac.Kind = agent.Kind
	ac.Transports, ac.AdminURL = agentTransports(serviceEndpoints, agent.Kind)
	// Registration, like pairing, sign-in and renewal, hands out a JWT
	// minted now that expires after the agent kind's lifetime.
	token, expires, err := adminServer.issueAgentJWT(account.ID, agent)
	if err != nil {
		return &ac, err
	}
	ac.JWT = token
	ac.JWTExpiresAt = expires
	ac.Seed = agent.Seed
	if err := adminServer.addAgentTLS(&ac, aco.Hostname); err != nil {
		return &ac, err
	}
	return &ac, nil
}

// updateAgentAccess gives the agent with the host id the roles and
// permissions aco names. It reads the record under agentNames, as every
// write of one does, so that a first report stored meanwhile
// (Store.markFirstReport) is not lost, nor these to it.
func (adminServer *AdminServer) updateAgentAccess(accountID string, aco *user.AgentConfigurationOptions) (*user.Agent, error) {
	kp, err := adminServer.st.GetAccountKeyPair(accountID)
	if err != nil {
		return nil, err
	}
	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	agent, err := adminServer.st.GetAgentByHostID(accountID, aco.HostID)
	if err != nil {
		return nil, err
	}
	if aco.Roles != nil {
		agent.Roles = aco.Roles
	}
	if aco.Permissions != nil {
		agent.Permissions = aco.Permissions
		if agent.Permissions.IsEmpty() {
			agent.Permissions = nil
		}
	}
	if err := agent.Reissue(kp); err != nil {
		return nil, err
	}
	return agent, adminServer.st.PutAgent(accountID, agent)
}

func NewAdminServer(options *server.ServerOptions) (*AdminServer, error) {
	storeOptions := &AdminStoreOptions{
		Location:    options.GetMetadata("storeLocation").(string),
		Application: options.Application,
		Component:   "idp_store",
	}
	// Optional: where the AES key that seals stored API token secrets lives.
	// Defaults to secrets.key beside the store directory.
	if keyFile, ok := options.GetMetadata("secretsKeyFile").(string); ok && keyFile != "" {
		storeOptions.SecretsKeyFile = keyFile
	}
	st, err := NewStore(storeOptions)
	if err != nil {
		return &AdminServer{}, err
	}
	s, err := server.NewServer(options)
	if err != nil {
		_ = st.Close()
		return &AdminServer{}, err
	}
	// Reads of sealed values that do not open are logged where the
	// server's lines go.
	st.log = s.Logger
	adminServer := &AdminServer{
		Server:                    s,
		st:                        st,
		auth:                      &Auth{},
		operatorID:                "",
		adminAccountID:            "",
		intermediateCA:            nil,
		tokenMinutes:              options.GetMetadata("tokenValidMinutes").(int),
		mu:                        sync.Mutex{},
		ready:                     false,
		googleOAuth:               nil,
		oauthConfig:               nil,
		invitationDefaultTTLHours: 72,
	}
	st.namedBefore, st.namedAny = adminServer.namedBefore, adminServer.namedAny

	// Branding lets each host application (any product) present the
	// shared admin console under its own name and mark. Defaults to Black Box
	// when the host sets nothing.
	adminServer.branding = Branding{Name: defaultBrandingName}
	if name, ok := options.GetMetadata("branding_name").(string); ok && name != "" {
		adminServer.branding.Name = name
	}
	if logoURL, ok := options.GetMetadata("branding_logo_url").(string); ok && logoURL != "" {
		adminServer.branding.LogoURL = logoURL
	}
	if brand, ok := options.GetMetadata("branding_brand").(string); ok && brand != "" {
		adminServer.branding.Brand = brand
	}
	if css, ok := options.GetMetadata("branding_css").(string); ok && css != "" {
		adminServer.branding.CSS = css
	}

	// Initialize OAuth if configured
	if oauthEnabled, ok := options.GetMetadata("oauth_enabled").(bool); ok && oauthEnabled {
		clientID, _ := options.GetMetadata("google_client_id").(string)
		clientSecret, _ := options.GetMetadata("google_client_secret").(string)
		redirectURI, _ := options.GetMetadata("oauth_redirect_uri").(string)

		stateTTLMinutes := 10 // default
		if ttl, ok := options.GetMetadata("oauth_state_ttl_minutes").(int); ok && ttl > 0 {
			stateTTLMinutes = ttl
		}

		allowSelfService := false
		if allow, ok := options.GetMetadata("allow_self_service_accounts").(bool); ok {
			allowSelfService = allow
		}

		if clientID != "" && clientSecret != "" && redirectURI != "" {
			oauthConfig := &OAuthConfig{
				Enabled:                  true,
				GoogleClientID:           clientID,
				GoogleClientSecret:       clientSecret,
				RedirectURI:              redirectURI,
				StateTTL:                 time.Duration(stateTTLMinutes) * time.Minute,
				AllowSelfServiceAccounts: allowSelfService,
			}
			adminServer.oauthConfig = oauthConfig
			adminServer.googleOAuth = NewGoogleOAuth(oauthConfig, st)
		}
	}

	// The OIDC provider drives both per-tenant OIDC connections and the
	// deprecated Google shims (Google is modeled as an OIDC connection). It is
	// always available, independent of whether Google OAuth is configured.
	oidcStateTTL := 10 * time.Minute
	if adminServer.oauthConfig != nil && adminServer.oauthConfig.StateTTL > 0 {
		oidcStateTTL = adminServer.oauthConfig.StateTTL
	}
	adminServer.oidc = NewOIDCProvider(st, oidcStateTTL)

	// Initialize invitation TTL if configured
	if ttlHours, ok := options.GetMetadata("invitation_default_ttl_hours").(int); ok && ttlHours > 0 {
		adminServer.invitationDefaultTTLHours = ttlHours
	}

	// Initialize email sender. Uses SMTP submission when configured;
	// otherwise NoopSender logs the invitation's id and address, never its
	// token, so dev environments work without any provider configured.
	inviteAcceptURL, _ := options.GetMetadata("invite_accept_url").(string)
	appDisplayName, _ := options.GetMetadata("app_display_name").(string)
	adminServer.inviteAcceptURL = inviteAcceptURL

	smtpHost, _ := options.GetMetadata("smtp_host").(string)
	smtpUsername, _ := options.GetMetadata("smtp_username").(string)
	smtpPassword, _ := options.GetMetadata("smtp_password").(string)
	smtpFrom, _ := options.GetMetadata("smtp_from").(string)
	if smtpHost != "" && smtpUsername != "" && smtpPassword != "" && smtpFrom != "" && inviteAcceptURL != "" {
		smtpPort, _ := options.GetMetadata("smtp_port").(int)
		smtpFromName, _ := options.GetMetadata("smtp_from_name").(string)
		sender, err := email.NewSMTPSender(email.SMTPConfig{
			Host:            smtpHost,
			Port:            smtpPort,
			Username:        smtpUsername,
			Password:        smtpPassword,
			FromEmail:       smtpFrom,
			FromName:        smtpFromName,
			InviteAcceptURL: inviteAcceptURL,
			AppDisplayName:  appDisplayName,
		}, adminServer.Logger)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("email: failed to init SMTP sender, falling back to noop")
		} else {
			adminServer.emailSender = sender
		}
	}

	if adminServer.emailSender == nil {
		adminServer.emailSender = email.NewNoopSender(adminServer.Logger)
	}
	if options.GetMetadata("intermediate_cert_file") != nil && options.GetMetadata("intermediate_key_file") != nil && options.GetMetadata("intermediate_cert_file").(string) != "" && options.GetMetadata("intermediate_key_file").(string) != "" {
		intermediate, err := pki.NewIntermediate(
			options.GetMetadata("intermediate_ca_file").(string),
			options.GetMetadata("intermediate_cert_file").(string),
			options.GetMetadata("intermediate_key_file").(string),
			"blackbox",
		)
		if err != nil {
			return adminServer, err
		}
		adminServer.intermediateCA = intermediate
	}
	/////////////////////////////////////////////////////////////////////////////////////////
	// Initialize
	/////////////////////////////////////////////////////////////////////////////////////////
	initialized, err := adminServer.st.GetInitialized()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("initialize: error getting initialized")
	}
	// If not initialized:
	// * Create Operator and add to store
	// * Create SYS Account and add to store
	// * Create ADMIN account and add to store
	// * Create default ADMIN user and add to store
	if initialized {
		adminServer.Logger.Info("initializer: this is NOT first run... initializing...")
		initializerData, err := adminServer.st.GetInitializerData()
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error getting initializerData")
		}
		adminServer.SetOperatorID(initializerData.OperatorID)
		adminServer.SetAdminAccountID(initializerData.AdminAccountID)
		adminServer.Logger.InfoE().Str("operatorID", adminServer.OperatorID()).Str("adminAccountID", adminServer.AdminAccountID()).Msg("initialize: already initialized")
		adminServer.warnWithoutSuperAdministrator()
	} else {
		adminServer.Logger.Info("initializing: first run.... initializing admin server")
		operator, err := adminServer.st.NewOperator(user.OperatorConfig{
			Name:             "operator",
			ServiceURL:       adminServer.ServerOptions.GetMetadata("operatorServiceURL").(string),
			AccountServerURL: adminServer.ServerOptions.GetMetadata("accountServerURL").(string),
		})
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error inititializing operator")
		}
		adminServer.SetOperatorID(operator.ID)
		adminServer.Logger.InfoE().Str("operatorID", adminServer.OperatorID()).Msg("initialize: initialized operator")

		// Create ADMIN Account
		adminAccount, err := adminServer.st.NewAccount(user.AccountConfig{
			Name:        "ADMIN",
			Description: "base administrative account for admin service",
			Owner:       adminServer.ServerOptions.GetMetadata("defaultAdminEmail").(string),
			OperatorID:  operator.ID,
		})
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error inititializing ADMIN account")
		}
		adminServer.SetAdminAccountID(adminAccount.ID)
		adminServer.Logger.InfoE().Str("adminAccountID", adminServer.AdminAccountID()).Msg("initialize: initialized ADMIN account")

		// Create default ADMIN user
		adminUserConfig := user.UserConfig{
			Email:    adminServer.ServerOptions.GetMetadata("defaultAdminEmail").(string),
			Password: adminServer.ServerOptions.GetMetadata("defaultAdminPassword").(string),
		}
		adminUserConfig.AccountID = adminAccount.ID
		adminUserConfig.Roles = []string{user.RoleAdministrator}
		adminUser, err := adminServer.st.NewUser(&adminUserConfig)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error inititializing default ADMIN user")
		}
		adminServer.Logger.InfoE().Str("email", adminUser.Email).Str("userID", adminUser.ID).Str("accountID", adminAccount.ID).Msg("initialize: initialized default admin user")

		// Create SYS Account
		account, err := adminServer.st.NewAccount(user.AccountConfig{
			Name:        systemAccountName,
			Description: "used for NATS.io accounting service",
			Owner:       adminServer.ServerOptions.GetMetadata("defaultAdminEmail").(string),
			OperatorID:  operator.ID,
			NoJetStream: true,
		})
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error inititializing SYS account")
		}
		err = adminServer.st.PutInitialized()
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error setting initialization")
		}
		adminServer.Logger.InfoE().Str("accountID", account.ID).Msg("initialize: initialized SYS account")

		// Put Initialized
		err = adminServer.st.PutInitialized()
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error setting initialization")
		}
		adminServer.Logger.Info("initialize: put initialized")

		// Put Initializer Data
		err = adminServer.st.PutInitializerData(InitializerData{
			OperatorID:     adminServer.OperatorID(),
			AdminAccountID: adminServer.AdminAccountID(),
		})
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error setting initialization")
		}
		adminServer.Logger.Info("initialize: put initialized")
		initialized, err := adminServer.st.GetInitialized()
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("initialize: error getting initialized")
		}
		adminServer.Logger.InfoE().Any("initialized", initialized).Msg("initialize: put initialized result")

	}
	// Before the accounts get their limits: the system account has none.
	adminServer.settleSystemAccount()
	// Accounts stored before the admin issued JetStream limits get them
	// now; the controller fetches the new JWTs, or hears of them through
	// PushAccountClaims when it is already running.
	adminServer.migrateAccountsJetStream()
	// No record keeps a signed JWT: stored tokens of earlier versions go.
	adminServer.clearStoredTokens()
	return adminServer, nil
}

func (adminServer *AdminServer) Start() {
	adminServer.AddHandlers()
	adminServer.SetReady()
	adminServer.Serve()
}

func (adminServer *AdminServer) SetReady() {
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	adminServer.ready = true
}

func (adminServer *AdminServer) AddHandlers() {

	/////////////////////////////////////////////////////////////////////////////////////////
	// Endpoints will have different authentication and authorization requirements.  We will
	// use middleware to populate the request context with grants.
	/////////////////////////////////////////////////////////////////////////////////////////

	/////////////////////////////////////////////////////////////////////////////////////////
	// Middleware
	/////////////////////////////////////////////////////////////////////////////////////////
	id := NewID(IDConfig{
		Store:     adminServer.st,
		Logger:    adminServer.Logger,
		BasicAuth: true,
	})
	adminServer.Router.Use(id.Middleware)
	adminServer.auth = NewAuth(AuthConfig{
		Store:           adminServer.st,
		Logger:          adminServer.Logger,
		BasicAuth:       true,
		KeyName:         AdminServiceKind,
		TrustedAccounts: []string{adminServer.AdminAccountID()},
	})
	// Trust all existing accounts so tenant users can access admin API
	if allAccounts, err := adminServer.st.GetAccounts(); err == nil {
		for _, acc := range *allAccounts {
			adminServer.auth.AddTrustedAccount(acc.ID)
		}
	}

	/////////////////////////////////////////////////////////////////////////////////////////
	// Default
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.ServeOpenAPI(openapiSpec)
	adminServer.addUIHandlers()

	/////////////////////////////////////////////////////////////////////////////////////////
	// Noop used for authentication validation and session extension
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/noop", adminServer.auth.BasicOrBearer(adminServer.Noop)).Methods("GET")

	adminAccountID := adminServer.AdminAccountID()

	/////////////////////////////////////////////////////////////////////////////////////////
	// Operator Management (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/admin", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetOperators)).Methods("GET")
	//adminServer.s.Router.HandleFunc("/api/v1/admin", adminServer.auth.BasicOrBearer(adminServer.NewAdmin)).Methods("POST")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Account Management (super admin only, except /accounts/me)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/accounts/me", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetMyAccount)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/accounts/stats", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetAccountStats)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/accounts", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetAccounts)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/accounts", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.NewAccount)).Methods("POST")

	adminServer.Router.HandleFunc("/api/v1/accounts/name/{accountName}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetAccountByName)).Methods("GET")

	adminServer.Router.HandleFunc("/api/v1/accounts/{accountID}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteAccount)).Methods("DELETE")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Roles
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/roles", adminServer.auth.Bearer(adminServer.GetRoles)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// User Management (admin role required)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/users", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetUsers)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/users", adminServer.auth.RequireAdmin(adminAccountID, adminServer.NewUser)).Methods("POST")
	// The caller's own record as it is now (registered before {userID}).
	adminServer.Router.HandleFunc("/api/v1/users/me", adminServer.auth.Bearer(adminServer.GetMe)).Methods("GET")
	// The caller's own sign-in and profile (its credentials file, sessions,
	// photo, password, theme and preferences) are open to a viewer whatever
	// the method, and take a sign-in's token alone, never an API key:
	// BearerSession. Everything else a viewer may only read.
	// The caller's own credentials file (registered before {userID}).
	adminServer.Router.HandleFunc("/api/v1/users/me/credentials", adminServer.auth.BearerSession(adminServer.MyCredentials)).Methods("POST")
	// Revoking sessions (tag Auth): the caller's own before {userID}.
	adminServer.Router.HandleFunc("/api/v1/users/me/revoke-sessions", adminServer.auth.BearerSession(adminServer.RevokeMySessions)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/users/{userID}/revoke-sessions", adminServer.auth.RequireAdmin(adminAccountID, adminServer.RevokeUserSessions)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/users/{userID}", adminServer.auth.RequireAdmin(adminAccountID, adminServer.DeleteUser)).Methods("DELETE")

	adminServer.Router.HandleFunc("/api/v1/users/{userID}", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetUser)).Methods("GET")

	adminServer.Router.HandleFunc("/api/v1/users/{userID}/token", adminServer.beforePassword(adminServer.auth.BasicOrBearer(adminServer.CreateToken))).Methods("POST")

	// Profile photo upload - users can upload their own photo
	adminServer.Router.HandleFunc("/api/v1/users/me/photo", adminServer.auth.BearerSession(adminServer.UploadProfilePhoto)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/users/me/photo", adminServer.auth.BearerSession(adminServer.DeleteProfilePhoto)).Methods("DELETE")

	// Password change - users can change their own password
	adminServer.Router.HandleFunc("/api/v1/users/me/password", adminServer.auth.BearerSession(adminServer.ChangeUserPassword)).Methods("PUT")

	// Theme preference - users can set their UI theme
	adminServer.Router.HandleFunc("/api/v1/users/me/theme", adminServer.auth.BearerSession(adminServer.UpdateThemePreference)).Methods("PUT")

	// User preferences - generic key-value store
	adminServer.Router.HandleFunc("/api/v1/users/me/preferences", adminServer.auth.Bearer(adminServer.GetPreferences)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/users/me/preferences/{key}", adminServer.auth.BearerSession(adminServer.SetPreference)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/users/me/preferences/{key}", adminServer.auth.BearerSession(adminServer.DeletePreference)).Methods("DELETE")

	// Account unlock - account admin or super admin
	adminServer.Router.HandleFunc("/api/v1/accounts/{accountID}/users/{userID}/unlock", adminServer.auth.RequireAdmin(adminAccountID, adminServer.UnlockUser)).Methods("POST")

	// Activities - account admin or super admin
	adminServer.Router.HandleFunc("/api/v1/activities", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetActivities)).Methods("GET")

	adminServer.Router.HandleFunc("/api/v1/login", adminServer.beforePassword(adminServer.auth.Basic(adminServer.Login))).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/logout", adminServer.auth.BasicOrBearer(adminServer.Logout)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Service Management (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	// Account administrators list their own account's services (the grant
	// picker of the secrets page); super admins the ADMIN account's, or
	// those of the account ?account_id= names.
	adminServer.Router.HandleFunc("/api/v1/services", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetServices)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/services", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.NewService)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/services/{id}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteService)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/services/{id}/credentials", adminServer.auth.RequireAdmin(adminAccountID, adminServer.ServiceCredentialsFile)).Methods("POST")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Agent pairing, sign-in and renewal (pairing.go). Pair and sign-in
	// carry no bearer; renew takes one or a signed proof.
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/agents/pair", adminServer.PairAgent).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/agents/signin", adminServer.SignInAgent).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/agents/renew", adminServer.RenewAgent).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/agents/me/secrets", adminServer.auth.Bearer(adminServer.GetMySecrets)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/agents/me/config", adminServer.auth.Bearer(adminServer.GetMyConfig)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/agents/me/status", adminServer.auth.Bearer(adminServer.PostMyStatus)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/pairing-tokens", adminServer.auth.Bearer(adminServer.GetPairingTokens)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/pairing-tokens", adminServer.auth.Bearer(adminServer.CreatePairingToken)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/pairing-tokens/{id}", adminServer.auth.Bearer(adminServer.DeletePairingToken)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/managed-agents", adminServer.auth.Bearer(adminServer.GetManagedAgents)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// The processes beside this one (docs/INSTALLATION.md). A capability is
	// what the host gave a service identity (SetServiceProcesses), and
	// RequireCapability lets nobody else through, a super administrator
	// included. Pair, sign-in and renew carry no bearer.
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/services/processes", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetServiceProcesses)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/services/pairing-tokens", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetServicePairingTokens)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/services/pairing-tokens", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.CreateServicePairingToken)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/services/pairing-tokens/{id}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteServicePairingToken)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/services/pair", adminServer.PairService).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/services/signin", adminServer.SignInService).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/services/renew", adminServer.RenewService).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/services/me/status", adminServer.auth.Bearer(adminServer.PostMyServiceStatus)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/identities/resolve", adminServer.auth.RequireCapability(CapabilityIdentitiesResolve, adminServer.ResolveIdentities)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/managed-agents/removals", adminServer.auth.RequireCapability(CapabilityAgentsManage, adminServer.GetManagedAgentRemovals)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/managed-agents/{account}/{name}", adminServer.auth.RequireCapability(CapabilityAgentsManage, adminServer.PutManagedAgent)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/managed-agents/{account}/{name}", adminServer.auth.RequireCapability(CapabilityAgentsManage, adminServer.RemoveManagedAgent)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/ai/upstream-keys/{name}", adminServer.auth.RequireCapability(CapabilityGatewayKeys, adminServer.GetUpstreamKey)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/upstream-keys/{name}", adminServer.auth.RequireCapability(CapabilityGatewayKeys, adminServer.PutUpstreamKey)).Methods("PUT")
	// Any agent's or service's own record; the handler refuses a user.
	adminServer.Router.HandleFunc("/api/v1/ai/usage/records", adminServer.auth.Bearer(adminServer.PostAIUsageRecord)).Methods("POST")
	// The caller's own second factor, a sign-in's token alone.
	// They take a token made for one service too: a service asks them with
	// the bearer of the person whose request it has.
	adminServer.Router.HandleFunc("/api/v1/users/me/step-up", client.AlsoFor(adminServer.audiences.all, adminServer.auth.BearerSession(adminServer.GetMyStepUp))).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/users/me/step-up", client.AlsoFor(adminServer.audiences.all, adminServer.auth.BearerSession(adminServer.OpenMyStepUp))).Methods("POST")
	// The caller's own token for one service (bindtoken.go).
	adminServer.Router.HandleFunc(client.ServiceTokenPath, adminServer.auth.BearerSession(adminServer.CreateServiceToken)).Methods("POST")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Nodes (nodes.go, docs/NODES.md): super administrators; pair carries
	// no bearer. Every route answers 503 until the host calls EnableNodes.
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/nodes/pair", adminServer.PairNode).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/nodes/pairing-tokens", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetNodePairingTokens)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/nodes/pairing-tokens", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.CreateNodePairingToken)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/nodes/pairing-tokens/{id}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteNodePairingToken)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/nodes", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetNodes)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/nodes/{name}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetNode)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/nodes/{name}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteNode)).Methods("DELETE")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Secrets (secrets_vault.go): account administrators manage, granted
	// identities read values. The handlers decide who may do what.
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/secrets", adminServer.auth.Bearer(adminServer.GetSecrets)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/secrets/{name}", adminServer.auth.Bearer(adminServer.GetSecret)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/secrets/{name}", adminServer.auth.Bearer(adminServer.PutSecret)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/secrets/{name}", adminServer.auth.Bearer(adminServer.DeleteSecret)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/secrets/{name}/value", adminServer.auth.Bearer(adminServer.GetSecretValue)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/secrets/{name}/audit", adminServer.auth.Bearer(adminServer.GetSecretAudit)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/secrets/{name}/grants/{identity}", adminServer.auth.Bearer(adminServer.PutSecretGrant)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/secrets/{name}/grants/{identity}", adminServer.auth.Bearer(adminServer.DeleteSecretGrant)).Methods("DELETE")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Agent Management (super admin only; account administrators list
	// their own account's agents, super admins any account's)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/agents", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetAgents)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/agents", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.NewAgent)).Methods("POST")

	adminServer.Router.HandleFunc("/api/v1/agents/{id}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteAgent)).Methods("DELETE")

	adminServer.Router.HandleFunc("/api/v1/agents/configuration", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.NewAgentConfiguration)).Methods("POST")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Identity names (super admin only): who a stored identity is, for the
	// console's pages (identity_names.go)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/identity-names", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetIdentityNames)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Account JWT (unchanged - internal)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/jwt/v1/accounts/", adminServer.Ping).Methods("GET")
	adminServer.Router.HandleFunc("/jwt/v1/accounts/{accountID}", adminServer.ValidateAccountJWT).Methods("GET")
	adminServer.Router.HandleFunc("/jwt/v1/accounts/", adminServer.auth.Bearer(adminServer.PutAccount)).Methods("POST")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Service Endpoints (super admin only)
	// Notes:
	//   -Service endpoints are unique by URL.
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/serviceendpoints", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetServiceEndpoints)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/serviceendpoints/kind/{kind}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetServiceEndpointsByKind)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/serviceendpoints", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.NewServiceEndpoint)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/serviceendpoints/{endpointURL}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteServiceEndpoint)).Methods("DELETE")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Service Credentials (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/servicecredentials/{accountName}/{serviceName}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetServiceCredentials)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// PKI Management (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/pki/status", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetPKIStatus)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/pki/certificates", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetPKICertificates)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/pki/settings", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetPKISettings)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Proxy Management (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/proxy", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetProxyConfig)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/proxy", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.UpdateProxyConfig)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/proxy", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.UpdateProxyConfig)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/proxy/status", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetProxyStatus)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// API Token Management (unchanged - self-service)
	/////////////////////////////////////////////////////////////////////////////////////////
	// User-scoped API tokens: owner only. The list also includes the
	// account-scoped tokens the caller can use.
	adminServer.Router.HandleFunc("/api/v1/apitokens", adminServer.auth.Bearer(adminServer.GetAPITokens)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/apitokens", adminServer.auth.Bearer(adminServer.CreateAPIToken)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/apitokens/{name}", adminServer.auth.Bearer(adminServer.GetAPIToken)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/apitokens/{name}", adminServer.auth.Bearer(adminServer.UpdateAPIToken)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/apitokens/{name}", adminServer.auth.Bearer(adminServer.DeleteAPIToken)).Methods("DELETE")
	// Account-scoped API tokens: any user in the account may read and use
	// them, administrators manage them.
	adminServer.Router.HandleFunc("/api/v1/accounts/me/apitokens", adminServer.auth.Bearer(adminServer.GetAccountAPITokens)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/accounts/me/apitokens", adminServer.auth.RequireAdmin(adminAccountID, adminServer.CreateAccountAPIToken)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/accounts/me/apitokens/{name}", adminServer.auth.Bearer(adminServer.GetAccountAPIToken)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/accounts/me/apitokens/{name}", adminServer.auth.RequireAdmin(adminAccountID, adminServer.UpdateAccountAPIToken)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/accounts/me/apitokens/{name}", adminServer.auth.RequireAdmin(adminAccountID, adminServer.DeleteAccountAPIToken)).Methods("DELETE")

	/////////////////////////////////////////////////////////////////////////////////////////
	// OIDC (per-tenant federated login)
	// Public, slug-routed browser flow:
	adminServer.Router.HandleFunc("/api/v1/oidc/{slug}/authorize", adminServer.OIDCAuthorizePost).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/oidc/{slug}/authorize", adminServer.OIDCAuthorize).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/oidc/{slug}/callback", adminServer.OIDCCallback).Methods("GET")
	// Public secret-free config for a tenant's login UI:
	adminServer.Router.HandleFunc("/api/v1/oidc/config", adminServer.GetOIDCPublicConfig).Methods("GET")
	adminServer.Router.HandleFunc(server.VersionPath, adminServer.GetVersion).Methods("GET")
	// Admin CRUD (account-scoped; super admin may target another account):
	adminServer.Router.HandleFunc("/api/v1/oidc/connection", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetOIDCConnection)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/oidc/connection", adminServer.auth.RequireAdmin(adminAccountID, adminServer.PutOIDCConnection)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/oidc/connection", adminServer.auth.RequireAdmin(adminAccountID, adminServer.DeleteOIDCConnection)).Methods("DELETE")

	// OAuth (DEPRECATED Google shims - delegate to the unified OIDC flow)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/oauth/config", adminServer.GetOAuthConfig).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/oauth/google/authorize", adminServer.OAuthGoogleAuthorizePost).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/oauth/google/authorize", adminServer.OAuthGoogleAuthorize).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/oauth/google/callback", adminServer.OAuthGoogleCallback).Methods("POST")
	// It answers a sign-in's token, so an API key is refused.
	adminServer.Router.HandleFunc("/api/v1/oauth/accounts", adminServer.auth.Bearer(adminServer.auth.BearerSession(adminServer.OAuthCreateAccount))).Methods("POST")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Invitations (admin role required for management, public for lookup/accept)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/invitations", adminServer.auth.RequireAdmin(adminAccountID, adminServer.CreateInvitation)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/invitations", adminServer.auth.RequireAdmin(adminAccountID, adminServer.GetInvitations)).Methods("GET")
	// The token in the body; fixed paths before the templated ones.
	adminServer.Router.HandleFunc("/api/v1/invitations/lookup", adminServer.LookupInvitation).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/invitations/redeem", adminServer.RedeemInvitation).Methods("POST")
	// Retired: the token in the path; 410.
	adminServer.Router.HandleFunc("/api/v1/invitations/{invitation}", adminServer.GetInvitationByToken).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/invitations/{invitation}/accept", adminServer.AcceptInvitation).Methods("POST")
	// {invitation} is the invitation's id. The template is named before
	// the wrapper, so an answer it gives (401, 403) logs no token either.
	revokeInvitation := adminServer.auth.RequireAdmin(adminAccountID, adminServer.RevokeInvitation)
	adminServer.Router.HandleFunc("/api/v1/invitations/{invitation}", func(w http.ResponseWriter, r *http.Request) {
		logger.LogPath(r, invitationPathLog)
		revokeInvitation(w, r)
	}).Methods("DELETE")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Log Management (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/logs", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetLogs)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/logs/count", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetLogsCount)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/logs/summary", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetLogsSummary)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Store Metrics (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/metrics/stores", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetStoreMetrics)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/metrics/stores/history", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetStoreMetricsHistory)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/metrics/stores/history/count", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetStoreMetricsHistoryCount)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// AI usage (super admin only). Exact paths: the assistant's own routes
	// (sessions, status, documents, credentials) also live under /api/v1/ai.
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/ai/usage/instances", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetAIUsageInstances)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/usage/runs", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetAIUsageRuns)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/usage/summary", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetAIUsageSummary)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/usage/sessions", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetAIUsageSessions)).Methods("GET")

	// Model gateway (super admin only, proxies the model_gateway endpoint;
	// gateway_handlers.go).
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/upstreams", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetGatewayUpstreams)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/aliases", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetGatewayAliases)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/console", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetGatewayConsole)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/upstreams/{name}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.PutGatewayUpstream)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/upstreams/{name}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteGatewayUpstream)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/aliases/{name}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.PutGatewayAlias)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/aliases/{name}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteGatewayAlias)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/grants", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetGatewayGrants)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/grants/{identity}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.PutGatewayGrant)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/grants/{identity}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteGatewayGrant)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/keys", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetGatewayKeys)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/keys", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.PostGatewayKey)).Methods("POST")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/keys/{id}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteGatewayKey)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/spend", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetGatewaySpend)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/budgets", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetGatewayBudgets)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/budgets/default", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.PutGatewayDefaultBudget)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/budgets/default", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteGatewayDefaultBudget)).Methods("DELETE")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/budgets/identities/{identity}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.PutGatewayIdentityBudget)).Methods("PUT")
	adminServer.Router.HandleFunc("/api/v1/ai/gateway/budgets/identities/{identity}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.DeleteGatewayIdentityBudget)).Methods("DELETE")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Service Status (super admin only, proxies NATS monitoring)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/services/status", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetServicesStatus)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/services/varz", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetServerVarz)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Job queue (super admin only, proxies the queue_service endpoint)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/queue", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetQueueJobs)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/queue/{id}", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetQueueJob)).Methods("GET")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Log Level Configuration (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/config/loglevel", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetLogLevel)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/config/loglevel", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.SetLogLevel)).Methods("PUT")

	/////////////////////////////////////////////////////////////////////////////////////////
	// Log Max Entries Configuration (super admin only)
	/////////////////////////////////////////////////////////////////////////////////////////
	adminServer.Router.HandleFunc("/api/v1/config/logmaxentries", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.GetLogMaxEntries)).Methods("GET")
	adminServer.Router.HandleFunc("/api/v1/config/logmaxentries", adminServer.auth.RequireSuperAdmin(adminAccountID, adminServer.SetLogMaxEntries)).Methods("PUT")

	adminServer.addTwoFactorHandlers()
	adminServer.addAPIKeyHandlers()
}

func (adminServer *AdminServer) SetOperatorID(operatorID string) {
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	adminServer.operatorID = operatorID
}
func (adminServer *AdminServer) OperatorID() string {
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	return adminServer.operatorID
}

func (adminServer *AdminServer) SetAdminAccountID(accountID string) {
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	adminServer.adminAccountID = accountID
}
func (adminServer *AdminServer) AdminAccountID() string {
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	return adminServer.adminAccountID
}

// maxRequestBodySize bounds request bodies for admin JSON endpoints.
const maxRequestBodySize = 10 * 1024 * 1024 // 10MB

// forbidden is the JSON body returned for 403 responses.
const forbidden = `{"result":"error", "message": "forbidden"}`

// superAdministrator is the one rule for who is a super administrator: a
// user of the ADMIN account with the administrator role. The other users of
// that account have the rights their roles give them in it and no more, as
// in any account. client.Auth.IsSuperAdmin is the same rule for a request.
func (adminServer *AdminServer) superAdministrator(accountID string, u *user.User) bool {
	admin := adminServer.AdminAccountID()
	return u != nil && u.Email != "" && admin != "" && accountID == admin && user.HasRole(u.Roles, user.RoleAdministrator)
}

// warnWithoutSuperAdministrator logs an error when no user of the ADMIN
// account has the administrator role: nobody can manage the installation
// then. It changes nothing, since who should have the role is a person's
// decision.
func (adminServer *AdminServer) warnWithoutSuperAdministrator() {
	users, err := adminServer.st.GetUsers(adminServer.AdminAccountID())
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("initialize: the admin account's users could not be read")
		return
	}
	for i := range *users {
		if adminServer.superAdministrator(adminServer.AdminAccountID(), &(*users)[i]) {
			return
		}
	}
	adminServer.Logger.ErrorE().Int("users", len(*users)).Msg("initialize: no user of the admin account has the administrator role, so nobody is a super administrator")
}

// isSuperAdmin reports whether the authenticated caller is a super
// administrator (superAdministrator).
func (adminServer *AdminServer) isSuperAdmin(r *http.Request) bool {
	return adminServer.callerOf(r).Super
}

// resolveTargetAccountID returns the account ID a handler should operate on.
// Non-super-admins are always scoped to their own account and any account ID
// supplied by the client is ignored, which prevents cross-tenant reads and
// writes (including creating administrators in the ADMIN account). Super admins
// may target another account via requestedAccountID; an empty value falls back
// to the caller's own account.
func (adminServer *AdminServer) resolveTargetAccountID(r *http.Request, requestedAccountID string) string {
	callerAccountID := AccountIDFromContext(r.Context())
	if requestedAccountID != "" && adminServer.isSuperAdmin(r) {
		return requestedAccountID
	}
	return callerAccountID
}

// targetUserAccount is the account of the user a route names by id
// ({accountID}:{email}): the caller's own, and for a super administrator the
// one ?account_id= names or, without it, the account part of the id.
func (adminServer *AdminServer) targetUserAccount(r *http.Request, userID string) string {
	if requested := r.URL.Query().Get("account_id"); requested != "" {
		return adminServer.resolveTargetAccountID(r, requested)
	}
	account, _, _ := strings.Cut(userID, ":")
	if account == userID {
		account = ""
	}
	return adminServer.resolveTargetAccountID(r, account)
}

// SetConfigPersister sets the function used to persist runtime config changes to the config file.
func (adminServer *AdminServer) SetConfigPersister(fn func(key string, value interface{})) {
	adminServer.configPersist = fn
}

// persistConfig persists a config key/value if a persister is set.
func (adminServer *AdminServer) persistConfig(key string, value interface{}) {
	if adminServer.configPersist != nil {
		adminServer.configPersist(key, value)
	}
}

// InitLogStore initializes the log store with the given location and max entries.
func (adminServer *AdminServer) InitLogStore(location string, maxEntries int) error {
	ls, err := NewLogStore(location, maxEntries, adminServer.Logger)
	if err != nil {
		return err
	}
	ls.senders = adminServer.st
	adminServer.logStore = ls
	adminServer.logStopChan = make(chan struct{})
	ls.StartGC(adminServer.logStopChan)
	adminServer.Logger.InfoE().Str("location", location).Int("maxEntries", maxEntries).Msg("log store initialized")
	return nil
}

// SetMonitoringPort sets the NATS monitoring port for the admin server to proxy.
func (adminServer *AdminServer) SetMonitoringPort(port int) {
	adminServer.Logger.InfoE().Int("port", port).Msg("setting monitoring port")
	adminServer.mu.Lock()
	defer adminServer.mu.Unlock()
	adminServer.monitoringPort = port
}

// LogStore returns the log store for external use (e.g., NATS subscription handler).
func (adminServer *AdminServer) LogStore() *LogStore {
	return adminServer.logStore
}

// InitMetricsStore initializes the metrics store with the given location and max entries.
func (adminServer *AdminServer) InitMetricsStore(location string, maxEntries int) error {
	ms, err := NewMetricsStore(location, maxEntries, adminServer.Logger)
	if err != nil {
		return err
	}
	adminServer.metricsStore = ms
	adminServer.metricsStopChan = make(chan struct{})
	ms.StartGC(adminServer.metricsStopChan)
	adminServer.Logger.InfoE().Str("location", location).Int("maxEntries", maxEntries).Msg("metrics store initialized")
	return nil
}

// MetricsStore returns the metrics store for external use (e.g., NATS subscription handler).
func (adminServer *AdminServer) MetricsStore() *MetricsStore {
	return adminServer.metricsStore
}

// InitAIUsageStore opens the AI usage store at location, where the
// collectors keep every instance's records and heartbeats, and starts its
// daily pruning. A zero retention means DefaultAIUsageRetention.
func (adminServer *AdminServer) InitAIUsageStore(location string, retention time.Duration) error {
	us, err := NewAIUsageStore(location, retention, adminServer.Logger)
	if err != nil {
		return err
	}
	us.holders, us.senders = adminServer.st, adminServer.st
	adminServer.aiUsageStore = us
	adminServer.aiUsageStopChan = make(chan struct{})
	us.StartGC(adminServer.aiUsageStopChan)
	adminServer.Logger.InfoE().Str("location", location).Str("retention", us.retention.String()).Msg("ai usage store initialized")
	return nil
}

// AIUsageStore returns the AI usage store, or nil when it was not
// initialized. It satisfies usage.Local for the admin's own assistant.
func (adminServer *AdminServer) AIUsageStore() *AIUsageStore {
	return adminServer.aiUsageStore
}

// GetBaseStore returns the underlying store.Store for metrics collection.
func (adminServer *AdminServer) GetBaseStore() *store.Store {
	return adminServer.st.Store
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Operators
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
func (adminServer *AdminServer) GetOperators(w http.ResponseWriter, r *http.Request) {
	operators, err := adminServer.st.GetOperators()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("getOperators: error getting operators")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	out := make([]OperatorView, 0, len(*operators))
	for _, o := range *operators {
		out = append(out, operatorView(o))
	}
	writeJSONBody(w, http.StatusOK, out)
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Account
// - must be in the ADMIN account to access this endpoint.
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
func (adminServer *AdminServer) NewAccount(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	if accountID == adminServer.AdminAccountID() {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize))
		if err != nil {
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			adminServer.Logger.ErrorE().Err(err).Msg("new account: error reading body")
		} else {
			accountConfig := user.AccountConfig{}
			err := json.Unmarshal(body, &accountConfig)
			if err != nil {
				http.Error(w, server.InternalServerError, http.StatusInternalServerError)
				adminServer.Logger.ErrorE().Err(err).Msg("new account: error unmarshaling adminConfig from body")
				return
			}
			accountConfig.OperatorID = adminServer.OperatorID()
			adminServer.Logger.InfoE().Any("accountConfig", accountConfig).Msg("new account: creating new account")
			a, err := adminServer.newPersonsAccount(accountConfig)
			if errors.Is(err, ErrAccountNameReserved) {
				adminServer.Logger.WarnE().Str("account", logger.RedactKeys(accountConfig.Name)).Msg("new account: refused, the name is reserved")
				writeErrorJSON(w, http.StatusConflict, errAccountNameReserved)
				return
			}
			if err != nil {
				http.Error(w, server.InternalServerError, http.StatusInternalServerError)
				adminServer.Logger.ErrorE().Err(err).Msg("new account: error creating new account")
				return
			}
			adminServer.Logger.InfoE().Str("accountID", a.ID).Msg("new account created")
			adminServer.accountCreated(a)
			ip, ipv4 := getClientIPs(r)
			activity := user.Activity{}
			activity.ID = a.ID
			activity.Active = true
			activity.LastIP = ip
			activity.LastIPv4 = ipv4
			activity.LoginCount = 0
			err = adminServer.st.UpdateActivity(a.ID, activity)
			if err != nil {
				adminServer.Logger.InfoE().Err(err).Msg("new account: error updating user activity")
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(accountView(a))

		}
	} else {
		adminServer.Logger.Error("new account: must be in ADMIN account to create a new account")
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
	}

}

// GetAccounts lists every account, by name. See writeList for paging.
func (adminServer *AdminServer) GetAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := adminServer.st.GetAccounts()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("getAccounts: error getting accounts")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	views := make([]AccountView, 0, len(*accounts))
	for _, a := range *accounts {
		views = append(views, accountView(a))
	}
	writeList(w, r, views, func(a, b AccountView) bool { return nameOrder(a.Name, a.ID, b.Name, b.ID) })
}
func (adminServer *AdminServer) GetAccountByName(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	accountName := vars["accountName"]
	w.Header().Set("Content-Type", "application/json")
	account, err := adminServer.st.GetAccountByName(accountName)
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("getAccountByName: error")
		return
	}
	if account.ID == "" {
		writeErrorJSON(w, http.StatusNotFound, "account not found")
		return
	}

	json.NewEncoder(w).Encode(accountView(account))

}
func (adminServer *AdminServer) DeleteAccount(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	accountID := vars["accountID"]
	if owned := adminServer.platformAccount(accountID); owned != "" {
		adminServer.Logger.WarnE().Str("accountID", accountID).Str("account", owned).Msg("account not deleted: the platform depends on it")
		writeErrorJSON(w, http.StatusConflict, "the "+owned+" account cannot be deleted: the platform depends on it")
		return
	}
	// Only an account on record is deleted: its data is everything under
	// its ID, so an ID that names no account deletes nothing.
	exists, err := adminServer.st.AccountExists(accountID)
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("error reading account")
		return
	}
	if !exists {
		writeErrorJSON(w, http.StatusNotFound, "account not found")
		return
	}
	// Capture the name before deletion so the notification can carry it.
	var accountName string
	if a, err := adminServer.st.GetAccountByID(accountID); err == nil {
		accountName = a.Name
	}
	// Its data and indexes go first, then the trust in its tokens, then
	// every JWT it signed is revoked on NATS, and only then its record,
	// which the revocation is signed into.
	if err := adminServer.st.DeleteAccountData(accountID); err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("error deleting account data")
		return
	}
	adminServer.auth.RemoveTrustedAccount(accountID)
	// What the assistant keeps of it. A failure leaves the account on record,
	// so that the deletion can be asked for again.
	if err := adminServer.removeAIAccount(r.Context(), accountID); err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("error deleting what the assistant keeps of the account; delete it again")
		return
	}
	adminServer.accountHooks.deleted(accountID)
	adminServer.agentReports.dropAccount(accountID)
	adminServer.revokeDeletedAccount(accountID)
	// The account's API keys are unscoped records: its data's deletion
	// does not take them. One left behind authenticates nothing.
	if _, err := adminServer.st.DeleteAPIKeysOf(accountID, ""); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("accountID", accountID).Msg("api keys: removing a deleted account's keys failed")
	}
	err = adminServer.st.DeleteAccount(accountID)
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("error deleting account")
		return
	}
	adminServer.Logger.InfoE().Str("accountID", accountID).Msg("account deleted")
	if g := adminServer.AssistantGateway(); g != nil {
		g.RemoveAccount(accountID)
	}
	if adminServer.collectors != nil {
		adminServer.collectors.RemoveAccount(accountID)
	}
	adminServer.publishTenantNotification(SubjectTenantDeleted, &TenantDeletedNotification{
		AccountID:   accountID,
		AccountName: accountName,
		Timestamp:   time.Now().Unix(),
	})

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}

// platformAccount names the account when it is one the platform itself
// depends on (the system account, the admin account, the hub's nodes
// account, those the host keeps for its services), and is "" for every other. DeleteAccount refuses these: without
// the first two nothing connects or signs in, and without the third every
// node's link fails and each must pair again.
func (adminServer *AdminServer) platformAccount(accountID string) string {
	if accountID == "" {
		return ""
	}
	if accountID == adminServer.AdminAccountID() {
		return "admin"
	}
	if sys, err := adminServer.GetSysAccountID(); err == nil && accountID == sys {
		return "system"
	}
	if accountID == adminServer.st.nodesAccountID() {
		return "nodes"
	}
	if adminServer.st.isHostAccount(accountID) {
		return "host's own"
	}
	return ""
}

// GetMyAccount returns the authenticated user's own account
func (adminServer *AdminServer) GetMyAccount(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	if accountID == "" {
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}
	account, err := adminServer.st.GetAccountByID(accountID)
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Str("accountID", accountID).Err(err).Msg("getMyAccount: error getting account")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(accountView(account))
}

// AccountView is a user.Account as the routes answer it: everything but
// the account's seed, which the store keeps and no route answers.
type AccountView struct {
	ID          string             `json:"id"`
	CreatedAt   time.Time          `json:"created_at"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Owner       string             `json:"owner"`
	PublicKey   string             `json:"public_key"`
	Token       string             `json:"token"`
	Claims      *jwt.AccountClaims `json:"claims"`
}

func accountView(a user.Account) AccountView {
	return AccountView{
		ID:          a.ID,
		CreatedAt:   a.CreatedAt,
		Name:        a.Name,
		Description: a.Description,
		Owner:       a.Owner,
		PublicKey:   a.PublicKey,
		Token:       a.Token,
		Claims:      a.Claims,
	}
}

// OperatorView is a user.Operator as the routes answer it: no seed and no
// token.
type OperatorView struct {
	ID        string              `json:"id"`
	CreatedAt time.Time           `json:"created_at"`
	Name      string              `json:"name"`
	PublicKey string              `json:"public_key"`
	Claims    *jwt.OperatorClaims `json:"claims"`
}

func operatorView(o user.Operator) OperatorView {
	return OperatorView{ID: o.ID, CreatedAt: o.CreatedAt, Name: o.Name, PublicKey: o.PublicKey, Claims: o.Claims}
}

// IdentityView is a user.UserBase as the routes answer it: no seed and no
// stored token. Only the credentials routes, pairing and sign-in answer
// those.
type IdentityView struct {
	ID          string                `json:"id"`
	CreatedAt   time.Time             `json:"created_at"`
	Roles       []string              `json:"roles"`
	PublicKey   string                `json:"publicKey"`
	Claims      *jwt.UserClaims       `json:"claims"`
	AccountID   string                `json:"account_id"`
	Permissions *user.NATSPermissions `json:"permissions,omitempty"`
}

func identityView(b user.UserBase) IdentityView {
	return IdentityView{
		ID:          b.ID,
		CreatedAt:   b.CreatedAt,
		Roles:       b.Roles,
		PublicKey:   b.PublicKey,
		Claims:      b.Claims,
		AccountID:   b.AccountID,
		Permissions: b.Permissions,
	}
}

// UserView is a user.User without its seed and stored token.
type UserView struct {
	IdentityView
	Email string `json:"email"`
	// Groups are user.User.Groups: answered, and set by no route.
	Groups          []string          `json:"groups,omitempty"`
	FirstName       string            `json:"firstname"`
	LastName        string            `json:"lastname"`
	OAuthProvider   string            `json:"oauth_provider,omitempty"`
	OAuthSubject    string            `json:"oauth_subject,omitempty"`
	Picture         string            `json:"picture,omitempty"`
	ProfilePhoto    string            `json:"profile_photo,omitempty"`
	ThemePreference string            `json:"theme_preference,omitempty"`
	Preferences     map[string]string `json:"preferences,omitempty"`
}

func userView(u *user.User) *UserView {
	if u == nil {
		return nil
	}
	return &UserView{
		IdentityView:    identityView(u.UserBase),
		Email:           u.Email,
		Groups:          u.Groups,
		FirstName:       u.FirstName,
		LastName:        u.LastName,
		OAuthProvider:   u.OAuthProvider,
		OAuthSubject:    u.OAuthSubject,
		Picture:         u.Picture,
		ProfilePhoto:    u.ProfilePhoto,
		ThemePreference: u.ThemePreference,
		Preferences:     u.Preferences,
	}
}

// ServiceView is a user.Service without its seed and stored token.
type ServiceView struct {
	IdentityView
	Name string `json:"name"`
	// Process is the service process the host named it in, Capabilities what
	// it may do there (docs/INSTALLATION.md): in GET /api/v1/services alone,
	// both absent when empty.
	Process      string   `json:"process,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

func serviceView(s *user.Service) ServiceView {
	return ServiceView{IdentityView: identityView(s.UserBase), Name: s.Name}
}

// AgentView is a user.Agent without its seed and stored token.
type AgentView struct {
	IdentityView
	HostID         string          `json:"host_id"`
	Hostname       string          `json:"hostname"`
	Name           string          `json:"name,omitempty"`
	Kind           string          `json:"kind,omitempty"`
	ManagedBy      string          `json:"managed_by,omitempty"`
	ManagedSecrets []string        `json:"managed_secrets,omitempty"`
	ManagedConfig  json.RawMessage `json:"managed_config,omitempty"`
	PairedAt       time.Time       `json:"paired_at,omitzero"`
	LastSeen       time.Time       `json:"last_seen,omitzero"`
}

func agentView(a *user.Agent) AgentView {
	return AgentView{
		IdentityView:   identityView(a.UserBase),
		HostID:         a.HostID,
		Hostname:       a.Hostname,
		Name:           a.Name,
		Kind:           a.Kind,
		ManagedBy:      a.ManagedBy,
		ManagedSecrets: a.ManagedSecrets,
		ManagedConfig:  a.ManagedConfig,
		PairedAt:       a.PairedAt,
		LastSeen:       a.LastSeen,
	}
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// nats-account-server endpoints
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
func (adminServer *AdminServer) ValidateAccountJWT(w http.ResponseWriter, r *http.Request) {
	accountPublicKey := AccountPublicKeyFromContext(r.Context())
	// Our account ID and publicKey are synonymous
	account, err := adminServer.st.GetAccountByID(accountPublicKey)
	if err != nil {
		adminServer.Logger.ErrorE().Str("publicKey", accountPublicKey).Err(err).Msg("validateAccountJWT: no account for publicKey")
		http.Error(w, `{"result":"error", "message": "account not found"}`, http.StatusNotFound)
		return
	}
	w.Header().Add("Content-Type", "application/jwt")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write([]byte(account.Token))
	if err != nil {
		adminServer.Logger.ErrorE().Str("publicKey", accountPublicKey).Err(err).Msg("error writing JWT")
	}
}

func (adminServer *AdminServer) Ping(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Content-Type", "application/jwt")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write([]byte(""))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("error writing ping respnse")
	}
}

////////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// User
////////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// role: admin
// Super admins can pass ?account_id=XXX to fetch users for a specific account
// GetUsers lists an account's users, by email. See writeList for paging.
func (adminServer *AdminServer) GetUsers(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())

	// Super admins can query users for any account
	if adminServer.isSuperAdmin(r) {
		if queryAccountID := r.URL.Query().Get("account_id"); queryAccountID != "" {
			accountID = queryAccountID
		}
	}

	users, err := adminServer.st.GetUsers(accountID)
	if err != nil {
		adminServer.Logger.ErrorE().Str("accountID", accountID).Err(err).Msg("getUsers: error getting users")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	writeViews(w, r, *users, func(a, b user.User) bool { return nameOrder(a.Email, a.ID, b.Email, b.ID) },
		func(u *user.User) UserView { return *userView(u) })
}

// NewUser godoc
// GET /api/v1/roles
// Returns the list of valid role names.
func (adminServer *AdminServer) GetRoles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(user.AllRoles())
}

// @Summary Create a new user
// @Description Create a new user
// @Accept  json
// @Produce  json
// @Success 200 {object} user.User
// @Header 200 {string} Token "qwerty"
// @Router /accounts/ [post]

func (adminServer *AdminServer) NewUser(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize))
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("new user: error reading body")
		return
	} else {
		userConfig := user.UserConfig{}
		err := json.Unmarshal(body, &userConfig)
		if err != nil {
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			adminServer.Logger.ErrorE().Err(err).Msg("new user: error unmarshaling userConfig from body")
		} else {
			// Scope the new user to the caller's account. Only super admins may
			// create users in another account by supplying account_id; for every
			// other caller a client-supplied account_id is ignored, so a tenant
			// admin cannot create users (or administrators) in the ADMIN account
			// or in another tenant.
			userConfig.AccountID = adminServer.resolveTargetAccountID(r, userConfig.AccountID)
			// Validate roles
			for _, role := range userConfig.Roles {
				if !user.IsValidRole(role) {
					http.Error(w, fmt.Sprintf("invalid role: %s", role), http.StatusBadRequest)
					return
				}
			}
			u, err := adminServer.st.NewUser(&userConfig)
			if errors.Is(err, ErrHostAccount) {
				writeErrorJSON(w, http.StatusBadRequest, "this account takes no user")
				return
			}
			if err != nil {
				http.Error(w, server.InternalServerError, http.StatusInternalServerError)
				adminServer.Logger.ErrorE().Err(err).Msg("new user: error creating new user")
				return
			}
			adminServer.Logger.InfoE().Str("email", u.Email).Str("userID", u.ID).Msg("new user: created new user")
			ip, ipv4 := getClientIPs(r)
			activity := user.Activity{}
			activity.ID = u.ID
			activity.Active = true
			activity.LastIP = ip
			activity.LastIPv4 = ipv4
			activity.LoginCount = 0
			err = adminServer.st.PutActivity(userConfig.AccountID, activity)
			if err != nil {
				adminServer.Logger.InfoE().Err(err).Msg("new user: error creating user activity")
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(userView(u))
		}
	}

}

// Handle user registration. Uses a one time token that is passed as a query parameter
// This is not correct - just a placeholder
func (adminServer *AdminServer) Register(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())
	if ValidBasicAuthFromContext(r.Context()) {
		uu, err := adminServer.st.GetUserByID(accountID, userID)
		if err != nil {
			adminServer.Logger.ErrorE().Str("userID", userID).Err(err).Msg("register: error getting user from database")
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			return
		}
		adminServer.Logger.InfoE().Str("email", uu.Email).Str("userID", uu.ID).Msg("login: successfully logged in")
		ip, ipv4 := getClientIPs(r)
		activity := user.Activity{}
		activity.ID = uu.ID
		activity.Active = true
		activity.LastIP = ip
		activity.LastIPv4 = ipv4
		activity.LoggedIn = true
		activity.LoginCount = 1
		err = adminServer.st.UpdateActivity(accountID, activity)
		if err != nil {
			adminServer.Logger.InfoE().Str("userID", userID).Err(err).Msg("register: error updating activity")
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(userView(uu))
	} else {
		adminServer.Logger.WarnE().Str("userID", userID).Msg("register: basic auth not valid")
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}

}

// Handle user logins. Username/Password are sent via HTTP Basic Authentiation. We return the user token.
// todo: create tokens for each service account this use may be a member of. for now we could just have each
//
//	service trust the ADMIN account.
func (adminServer *AdminServer) Login(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())
	if ValidBasicAuthFromContext(r.Context()) {
		if accountID != "" {
			signIn := passwordSignInOf(r)
			if signIn == nil {
				adminServer.Logger.ErrorE().Str("userID", userID).Msg("login: error getting user from database")
				http.Error(w, server.InternalServerError, http.StatusInternalServerError)
				return
			}
			uu := signIn.user
			resp, err := adminServer.issueSession(uu, r, false, "")
			if adminServer.refuseSignInOver(w, uu, err) {
				return
			}
			if err != nil {
				adminServer.Logger.ErrorE().Str("userID", userID).Err(err).Msg("login: error issuing session")
				http.Error(w, server.InternalServerError, http.StatusInternalServerError)
				return
			}
			adminServer.Logger.InfoE().
				Str("email", uu.Email).
				Str("userID", uu.ID).
				Str("clientIP", getClientIP(r).String()).
				Msg("login: success")
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(resp)
		} else {
			adminServer.Logger.ErrorE().Str("userID", userID).Msg("login: accountID not found for user")
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		}
	} else {
		// Log which email was attempted (never the password) so failed logins
		// are diagnosable. A bad credential is an expected operational event,
		// so it is logged at Warn, not Error. A request with no Authorization
		// header at all is a reachability probe (run-agent.sh, health checks),
		// not a failed login, so it only logs at Debug.
		attemptedEmail, _, _ := r.BasicAuth()
		event := adminServer.Logger.WarnE()
		if r.Header.Get("Authorization") == "" {
			event = adminServer.Logger.DebugE()
		}
		event.
			Str("email", logger.RedactKeys(attemptedEmail)).
			Str("clientIP", getClientIP(r).String()).
			Msg("login: invalid credentials")
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}

}

// Handle user logouts - User must be authenticated.
func (adminServer *AdminServer) Logout(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())
	if ValidBasicAuthFromContext(r.Context()) {
		uu, err := adminServer.st.GetUserByID(accountID, userID)
		if err != nil {
			adminServer.Logger.ErrorE().Str("userID", uu.ID).Err(err).Msg("logout: error getting user from database")
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			return
		}
		adminServer.Logger.InfoE().Str("email", uu.Email).Str("userID", uu.ID).Msg("logout: successfully logged out")
		ip, ipv4 := getClientIPs(r)
		activity := user.Activity{}
		activity.ID = uu.ID
		activity.Active = true
		activity.LastIP = ip
		activity.LastIPv4 = ipv4
		activity.LoggedIn = false
		activity.LoginCount = 0
		err = adminServer.st.UpdateActivity(accountID, activity)
		if err != nil {
			adminServer.Logger.InfoE().Str("userID", uu.ID).Err(err).Msg("logout: error updating user activity")
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(userView(uu))
		return
	} else {
		adminServer.Logger.WarnE().Str("userID", userID).Msg("logout: username/password not valid")
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}
}

func (adminServer *AdminServer) CreateToken(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id := vars["userID"]
	accountID := AccountIDFromContext(r.Context())
	if ValidBasicAuthFromContext(r.Context()) {
		// A token only for the user the password was checked for: the ID
		// middleware takes a Basic request's user from the pair's e-mail
		// alone, so the path, and the user header when one is sent, must
		// name that same user.
		header := r.Header.Get("X-Blackbox-UserID")
		if id != UserIDFromContext(r.Context()) || (header != "" && header != id) {
			adminServer.Logger.InfoE().Str("userID", UserIDFromContext(r.Context())).Msg("createtoken: refused for another user")
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
		signIn := passwordSignInOf(r)
		if signIn == nil {
			adminServer.Logger.ErrorE().Str("userID", id).Msg("createtoken: error getting user from database")
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			return
		}
		uu, minted, err := adminServer.signSession(signIn.user, signIn)
		if adminServer.refuseSignInOver(w, signIn.user, err) {
			return
		}
		if err != nil {
			adminServer.Logger.ErrorE().Str("userID", id).Err(err).Msg("createtoken: error creating token")
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			return
		}
		token := user.Token{Type: jwt.UserClaim, Subject: uu.PublicKey, Token: minted}
		ip, ipv4 := getClientIPs(r)
		activity := user.Activity{}
		activity.ID = uu.ID
		activity.Active = true
		activity.LastIP = ip
		activity.LastIPv4 = ipv4
		activity.LoggedIn = true
		err = adminServer.st.UpdateActivity(accountID, activity)
		if err != nil {
			adminServer.Logger.InfoE().Err(err).Msg("new user: error updating user activity")
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(token)
		return
	} else {
		adminServer.Logger.WarnE().Str("userID", UserIDFromContext(r.Context())).Msg("createtoken: user UUID not valid")
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}
}

// DeleteUser deletes a user of the caller's account, or for a super
// administrator of the account targetUserAccount names. A user that is not
// there answers 404, and nothing is deleted.
func (adminServer *AdminServer) DeleteUser(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id := vars["userID"]
	accountID := adminServer.targetUserAccount(r, id)
	deleted, err := adminServer.st.GetUserByID(accountID, id)
	if notOnRecord(err) {
		writeErrorJSON(w, http.StatusNotFound, "user not found")
		return
	}
	err = adminServer.st.DeleteUser(accountID, id)
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("error deleting user")
		return
	}
	if deleted != nil && deleted.ID == id {
		adminServer.identityDeleted(accountID, IdentityKindUser, deleted.PublicKey)
	}
	// The id names whoever is made next with the address.
	adminServer.stepUp.shut(accountID, id)
	adminServer.Logger.InfoE().Str("userID", id).Msg("user deleted")

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}

// MeResponse is the answer of GET /api/v1/users/me: the caller's own
// record and whether it is a super administrator, both as they are now.
type MeResponse struct {
	User         *UserView `json:"user"`
	IsSuperAdmin bool      `json:"is_super_admin"`
}

// GetMe serves GET /api/v1/users/me: the caller's own user record, read
// now, so a console learns a change of its roles without a new sign-in.
// A user on record only. With an API key the record is the key's holder's
// and is_super_admin is false: a key never administers.
func (adminServer *AdminServer) GetMe(w http.ResponseWriter, r *http.Request) {
	c := adminServer.callerOf(r)
	if c.Kind != IdentityKindUser {
		writeErrorJSON(w, http.StatusForbidden, "a user is required")
		return
	}
	u, err := adminServer.st.GetUserByPublicKey(c.Account, c.PublicKey)
	if err != nil || u == nil || u.PublicKey != c.PublicKey || u.Email == "" {
		writeErrorJSON(w, http.StatusNotFound, "user not found")
		return
	}
	writeJSONBody(w, http.StatusOK, MeResponse{User: userView(u), IsSuperAdmin: c.Super})
}

// GetUser returns a single user with their activity data
// Super admins can pass ?account_id=XXX or the account ID is extracted from the userID
func (adminServer *AdminServer) GetUser(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	userID := vars["userID"]
	accountID := adminServer.targetUserAccount(r, userID)

	u, err := adminServer.st.GetUserByID(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Str("userID", userID).Err(err).Msg("getUser: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	activity, err := adminServer.st.GetActivity(accountID, userID)
	if err != nil {
		adminServer.Logger.InfoE().Str("userID", userID).Err(err).Msg("getUser: no activity found")
		// Activity not found is not an error - user may not have logged in yet
	}

	type UserDetailResponse struct {
		User     *UserView      `json:"user"`
		Activity *user.Activity `json:"activity,omitempty"`
		// TOTPEnrolled tells an administrator whether there is a
		// two-factor enrolment to reset (docs/TELEGRAM.md section 3).
		TOTPEnrolled bool `json:"totp_enrolled"`
	}

	response := UserDetailResponse{
		User: userView(u),
	}
	response.TOTPEnrolled, _ = adminServer.TOTPEnrolled(accountID, userID)
	if activity.ID != "" {
		response.Activity = &activity
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

////////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Profile Photo
////////////////////////////////////////////////////////////////////////////////////////////////////////////////////

const maxPhotoSize = 5 * 1024 * 1024 // 5MB max upload
const thumbnailSize = 128            // Max width/height for thumbnail

// UploadProfilePhoto handles profile photo upload, resizes to thumbnail, and stores as base64
func (adminServer *AdminServer) UploadProfilePhoto(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())

	// Limit request body size
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoSize)

	// Parse multipart form
	err := r.ParseMultipartForm(maxPhotoSize)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("uploadProfilePhoto: error parsing form")
		http.Error(w, "file too large or invalid form", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("photo")
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("uploadProfilePhoto: error getting file")
		http.Error(w, "no photo file provided", http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Check content type
	contentType := header.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "image/") {
		http.Error(w, "file must be an image", http.StatusBadRequest)
		return
	}

	// Decode image
	var img image.Image
	var decodeErr error

	if strings.Contains(contentType, "png") {
		img, decodeErr = png.Decode(file)
	} else if strings.Contains(contentType, "jpeg") || strings.Contains(contentType, "jpg") {
		img, decodeErr = jpeg.Decode(file)
	} else {
		// Try generic decode
		file.Seek(0, 0)
		img, _, decodeErr = image.Decode(file)
	}

	if decodeErr != nil {
		adminServer.Logger.ErrorE().Err(decodeErr).Msg("uploadProfilePhoto: error decoding image")
		http.Error(w, "could not decode image", http.StatusBadRequest)
		return
	}

	// Resize to thumbnail
	thumbnail := resizeImage(img, thumbnailSize, thumbnailSize)

	// Encode as JPEG to base64
	var buf bytes.Buffer
	err = jpeg.Encode(&buf, thumbnail, &jpeg.Options{Quality: 85})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("uploadProfilePhoto: error encoding thumbnail")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	base64Photo := base64.StdEncoding.EncodeToString(buf.Bytes())

	// Get user by public key (userID from context is the NATS public key, not the store ID)
	u, err := adminServer.st.GetUserByPublicKey(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("uploadProfilePhoto: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	u, err = adminServer.st.UpdateUser(accountID, u.ID, func(cur *user.User) error {
		cur.ProfilePhoto = "data:image/jpeg;base64," + base64Photo
		return nil
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("uploadProfilePhoto: error saving user")
		if errors.Is(err, ErrUserNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("userID", userID).Msg("uploadProfilePhoto: updated photo")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"profile_photo": u.ProfilePhoto,
	})
}

// DeleteProfilePhoto removes the user's profile photo
func (adminServer *AdminServer) DeleteProfilePhoto(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())

	// Get user by public key (userID from context is the NATS public key, not the store ID)
	u, err := adminServer.st.GetUserByPublicKey(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("deleteProfilePhoto: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	_, err = adminServer.st.UpdateUser(accountID, u.ID, func(cur *user.User) error {
		cur.ProfilePhoto = ""
		return nil
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("deleteProfilePhoto: error saving user")
		if errors.Is(err, ErrUserNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("userID", userID).Msg("deleteProfilePhoto: removed photo")
	w.WriteHeader(http.StatusNoContent)
}

// ChangeUserPassword allows an authenticated user to change their own password
func (adminServer *AdminServer) ChangeUserPassword(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("changeUserPassword: error reading body")
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}

	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.CurrentPassword == "" || req.NewPassword == "" {
		http.Error(w, `{"error":"current_password and new_password are required"}`, http.StatusBadRequest)
		return
	}

	if len(req.NewPassword) < 8 {
		http.Error(w, `{"error":"new password must be at least 8 characters"}`, http.StatusBadRequest)
		return
	}

	// Look up user by public key (userID from context is the NATS public key)
	u, err := adminServer.st.GetUserByPublicKey(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("changeUserPassword: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	// The current password is checked as a sign-in checks it: the user's
	// lock answers first, and a wrong one counts toward it.
	valid, err := adminServer.auth.CheckPassword(accountID, u.ID, req.CurrentPassword)
	var locked *LockedError
	if errors.As(err, &locked) {
		adminServer.Logger.InfoE().Str("userID", u.ID).Msg("changeUserPassword: account locked")
		w.Header().Set("Retry-After", locked.RetryAfter())
		http.Error(w, `{"error":"account locked"}`, http.StatusForbidden)
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("changeUserPassword: error validating password")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	if !valid {
		http.Error(w, `{"error":"current password is incorrect"}`, http.StatusUnauthorized)
		return
	}

	// Hash new password and store
	up := &user.UserPassword{
		ID:           u.ID,
		HashCost:     user.PasswordHashCost,
		PasswordHash: user.PasswordHashAndSalt(req.NewPassword, user.PasswordHashCost),
	}
	if err := adminServer.st.PutUserPassword(accountID, up); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("changeUserPassword: error saving password")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	// A new password ends every session, the caller's included.
	if _, err := adminServer.revokeUserSessions(accountID, u); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("userID", u.ID).Msg("changeUserPassword: ending the sessions failed")
	}
	adminServer.Logger.InfoE().Str("userID", userID).Msg("changeUserPassword: password changed")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// UpdateThemePreference sets the user's UI theme preference (system, dark, or light).
func (adminServer *AdminServer) UpdateThemePreference(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())

	body, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("updateThemePreference: error reading body")
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}

	var req struct {
		ThemePreference string `json:"theme_preference"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	switch req.ThemePreference {
	case "system", "dark", "light":
		// valid
	default:
		http.Error(w, `{"error":"theme_preference must be system, dark, or light"}`, http.StatusBadRequest)
		return
	}

	u, err := adminServer.st.GetUserByPublicKey(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("updateThemePreference: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	u, err = adminServer.st.UpdateUser(accountID, u.ID, func(cur *user.User) error {
		cur.ThemePreference = req.ThemePreference
		return nil
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("updateThemePreference: error saving user")
		if errors.Is(err, ErrUserNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("theme", req.ThemePreference).Str("userID", userID).Msg("updateThemePreference: theme set")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"theme_preference": u.ThemePreference,
	})
}

// GetPreferences returns all preferences for the authenticated user.
func (adminServer *AdminServer) GetPreferences(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())

	u, err := adminServer.st.GetUserByPublicKey(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("getPreferences: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	prefs := u.Preferences
	if prefs == nil {
		prefs = map[string]string{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(prefs)
}

// SetPreference sets a single preference key for the authenticated user.
func (adminServer *AdminServer) SetPreference(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())

	key := mux.Vars(r)["key"]
	if len(key) > 64 {
		http.Error(w, "key must be 64 characters or less", http.StatusBadRequest)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 2048))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("setPreference: error reading body")
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}

	var req struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if len(req.Value) > 1024 {
		http.Error(w, "value must be 1024 characters or less", http.StatusBadRequest)
		return
	}

	u, err := adminServer.st.GetUserByPublicKey(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("setPreference: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	u, err = adminServer.st.UpdateUser(accountID, u.ID, func(cur *user.User) error {
		if cur.Preferences == nil {
			cur.Preferences = map[string]string{}
		}
		cur.Preferences[key] = req.Value
		return nil
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("setPreference: error saving user")
		if errors.Is(err, ErrUserNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(u.Preferences)
}

// DeletePreference removes a single preference key for the authenticated user.
func (adminServer *AdminServer) DeletePreference(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())

	key := mux.Vars(r)["key"]

	u, err := adminServer.st.GetUserByPublicKey(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("deletePreference: error getting user")
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	u, err = adminServer.st.UpdateUser(accountID, u.ID, func(cur *user.User) error {
		if cur.Preferences != nil {
			delete(cur.Preferences, key)
		}
		return nil
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("deletePreference: error saving user")
		if errors.Is(err, ErrUserNotFound) {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	prefs := u.Preferences
	if prefs == nil {
		prefs = map[string]string{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(prefs)
}

// GetActivities returns all activities for the authenticated user's account.
// Account admin or super admin required.
func (adminServer *AdminServer) GetActivities(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())

	// Super admins can query activities for any account
	if adminServer.isSuperAdmin(r) {
		if queryAccountID := r.URL.Query().Get("account_id"); queryAccountID != "" {
			accountID = queryAccountID
		}
	}

	activities, err := adminServer.st.GetActivities(accountID)
	if err != nil {
		adminServer.Logger.ErrorE().Str("accountID", accountID).Err(err).Msg("getActivities: error getting activities")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	// Most recent activity first, so a page of the list is the recent
	// sign-ins. See writeList for paging.
	writeList(w, r, *activities, func(a, b user.Activity) bool {
		if !a.LastActivity.Equal(b.LastActivity) {
			return a.LastActivity.After(b.LastActivity)
		}
		return a.ID < b.ID
	})
}

// UnlockUser resets a locked user account. Requires account admin or super admin.
func (adminServer *AdminServer) UnlockUser(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	accountID := vars["accountID"]
	userID := vars["userID"]

	// Only super admins may unlock users in another account; a tenant admin is
	// restricted to their own account so they cannot reset lockouts (and aid
	// brute force) against other tenants.
	if !adminServer.isSuperAdmin(r) && accountID != AccountIDFromContext(r.Context()) {
		http.Error(w, forbidden, http.StatusForbidden)
		return
	}

	if _, err := adminServer.st.GetUserByID(accountID, userID); err != nil {
		http.Error(w, `{"error":"user not found"}`, http.StatusNotFound)
		return
	}
	// A user without an activity record (the first administrator, an
	// invited user) gets one.
	activity, err := adminServer.st.GetActivity(accountID, userID)
	if err != nil {
		activity = user.Activity{ID: userID}
	}

	activity.Locked = false
	activity.LockedAt = time.Time{}
	activity.FailedLoginCount = 0
	activity.FirstFailedLogin = time.Time{}
	err = adminServer.st.PutActivity(accountID, activity)
	if err != nil {
		adminServer.Logger.ErrorE().Str("userID", userID).Err(err).Msg("unlockUser: error saving activity")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("userID", userID).Msg("unlockUser: account unlocked")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(activity)
}

// resizeImage resizes an image to fit within maxWidth x maxHeight while preserving aspect ratio
func resizeImage(img image.Image, maxWidth, maxHeight int) image.Image {
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()

	// Calculate new dimensions preserving aspect ratio
	ratio := float64(width) / float64(height)
	newWidth := maxWidth
	newHeight := maxHeight

	if ratio > 1 {
		// Landscape: width is larger
		newHeight = int(float64(maxWidth) / ratio)
	} else {
		// Portrait or square: height is larger or equal
		newWidth = int(float64(maxHeight) * ratio)
	}

	// Create thumbnail
	thumbnail := image.NewRGBA(image.Rect(0, 0, newWidth, newHeight))
	draw.CatmullRom.Scale(thumbnail, thumbnail.Bounds(), img, bounds, draw.Over, nil)

	return thumbnail
}

////////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Account Stats
////////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// AccountStats contains user and activity counts for an account
type AccountStats struct {
	AccountID   string `json:"account_id"`
	UserCount   int    `json:"user_count"`
	ActiveCount int    `json:"active_count"`
}

// GetAccountStats returns user counts and active user counts for all accounts
func (adminServer *AdminServer) GetAccountStats(w http.ResponseWriter, r *http.Request) {
	accounts, err := adminServer.st.GetAccounts()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("getAccountStats: error getting accounts")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	stats := make(map[string]AccountStats)

	for _, account := range *accounts {
		users, err := adminServer.st.GetUsers(account.ID)
		userCount := 0
		if err == nil && users != nil {
			userCount = len(*users)
		}

		activities, err := adminServer.st.GetActivities(account.ID)
		activeCount := 0
		if err == nil && activities != nil {
			for _, activity := range *activities {
				if activity.LoggedIn {
					activeCount++
				}
			}
		}

		stats[account.ID] = AccountStats{
			AccountID:   account.ID,
			UserCount:   userCount,
			ActiveCount: activeCount,
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stats)
}

////////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Service
////////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// GetServices lists the service identities of the caller's account, or for
// a super administrator of the account ?account_id= names, by name. See
// writeList for paging.
func (adminServer *AdminServer) GetServices(w http.ResponseWriter, r *http.Request) {
	accountID := adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))
	services, err := adminServer.st.GetServices(accountID)
	if err != nil {
		adminServer.Logger.ErrorE().Str("accountID", accountID).Err(err).Msg("getServices: error getting services")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	view := func(s *user.Service) ServiceView {
		v := serviceView(s)
		if p, ok := adminServer.st.processIdentity(accountID, s.PublicKey); ok {
			v.Process, v.Capabilities = p.Process, p.Capabilities
		}
		return v
	}
	writeViews(w, r, *services, func(a, b user.Service) bool { return nameOrder(a.Name, a.ID, b.Name, b.ID) }, view)
}

// NewService makes a service identity in the account the body names, else in
// the one ?account_id= names, else in the caller's.
func (adminServer *AdminServer) NewService(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize))
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("new user: error reading body")
		return
	} else {
		userConfig := user.UserConfig{}
		err := json.Unmarshal(body, &userConfig)
		if err != nil {
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			adminServer.Logger.ErrorE().Err(err).Msg("new user: error unmarshaling userConfig from body")
		} else {
			if err := validateRoles(userConfig.Roles); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if userConfig.Permissions != nil && userConfig.Permissions.IsEmpty() {
				userConfig.Permissions = nil
			}
			if userConfig.AccountID == "" {
				userConfig.AccountID = adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))
			}
			u, err := adminServer.st.NewService(&userConfig)
			if err != nil {
				http.Error(w, server.InternalServerError, http.StatusInternalServerError)
				adminServer.Logger.ErrorE().Err(err).Msg("new user: error creating new service")
				return
			}
			adminServer.Logger.InfoE().Str("serviceID", u.ID).Str("name", u.Name).Msg("new user: created new service")
			ip, ipv4 := getClientIPs(r)
			activity := user.Activity{}
			activity.ID = u.ID
			activity.Active = true
			activity.LastIP = ip
			activity.LastIPv4 = ipv4
			activity.LoginCount = 0
			err = adminServer.st.UpdateActivity(userConfig.AccountID, activity)
			if err != nil {
				adminServer.Logger.InfoE().Err(err).Msg("new user: error updating service activity")
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(serviceView(u))
		}
	}

}

func (adminServer *AdminServer) Noop(w http.ResponseWriter, r *http.Request) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())
	// After Bearer the context user ID is the token subject (a NATS public
	// key), after Basic it is the store ID; look the identity up accordingly.
	var uu *user.User
	var err error
	if ValidTokenFromContext(r.Context()) {
		uu, err = adminServer.st.GetUserByPublicKey(accountID, userID)
		if err == nil && uu.PublicKey == "" {
			err = errors.New("no identity has the token's public key")
		}
	} else {
		uu, err = adminServer.st.GetUserByID(accountID, userID)
	}
	if err != nil {
		adminServer.Logger.ErrorE().Str("userID", userID).Err(err).Msg("noop: error getting user from database")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	ip, ipv4 := getClientIPs(r)
	activity := user.Activity{}
	activity.ID = uu.ID
	activity.Active = true
	activity.LastIP = ip
	activity.LastIPv4 = ipv4
	activity.LoggedIn = true
	err = adminServer.st.UpdateActivity(accountID, activity)
	if err != nil {
		adminServer.Logger.InfoE().Str("userID", userID).Err(err).Msg("noop: error updating activity")
	}

	if ValidBasicAuthFromContext(r.Context()) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"message": "valid basic user auth"})
		return
	} else if ValidTokenFromContext(r.Context()) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"message": "valid token auth"})
		return
	} else {
		adminServer.Logger.WarnE().Str("email", uu.Email).Str("userID", userID).Msg("noop: email/password not valid")
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}
}

// /api/v1/jwt/accounts/{public_nkey}
func (adminServer *AdminServer) GetAccount(w http.ResponseWriter, r *http.Request) {
	pubkey := mux.Vars(r)["pubkey"]
	w.Header().Set("Content-Type", "application/jwt")
	account, err := adminServer.st.GetAccountByID(pubkey)
	if err != nil {
		adminServer.Logger.ErrorE().Any("pubkey", pubkey).Err(err).Msg("jwt: error getting by pubkey")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(account.Token))
}

func (adminServer *AdminServer) PutAccount(w http.ResponseWriter, r *http.Request) {
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Service Endpoints
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// GET /api/v1/serviceendpoint
// GetServiceEndpoints answers the endpoint map keyed by kind, or, when
// the request pages, a ListPage of endpoints ordered by kind.
func (adminServer *AdminServer) GetServiceEndpoints(w http.ResponseWriter, r *http.Request) {
	serviceEndpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("error getting serviceEndpoints")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	if pagingRequested(r) {
		endpoints := make([]ServiceEndpoint, 0, len(serviceEndpoints))
		for _, endpoint := range serviceEndpoints {
			endpoints = append(endpoints, endpoint)
		}
		writeList(w, r, endpoints, func(a, b ServiceEndpoint) bool { return nameOrder(a.Kind, a.URL, b.Kind, b.URL) })
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(serviceEndpoints)
}

// GET /api/v1/servicendpoints/{kind}
func (adminServer *AdminServer) GetServiceEndpointsByKind(w http.ResponseWriter, r *http.Request) {
	kind := mux.Vars(r)["kind"]
	var wg sync.WaitGroup
	w.Header().Set("Content-Type", "application/json")
	adminServer.st.GetServiceEndpointsByKindStream(w, &wg, kind)
	wg.Wait()

}

// POST /api/v1/serviceendpoint
func (adminServer *AdminServer) NewServiceEndpoint(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("new serviceEndpoint: error reading body")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	} else {
		var serviceEndpoint ServiceEndpoint
		err := json.Unmarshal(body, &serviceEndpoint)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("new serviceEndpiont: error unmarshaling serviceEndpoint from body")
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			return
		}
		err = adminServer.st.PutServiceEndpoint(serviceEndpoint)
		if err != nil {
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			adminServer.Logger.ErrorE().Err(err).Msg("new serviceEndpoint: error storing serviceEndpoint")
			return
		}
		adminServer.Logger.InfoE().Str("kind", serviceEndpoint.Kind).Str("url", serviceEndpoint.URL).Msg("new serviceEndpoint created")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(serviceEndpoint)

	}

}

// DeleteServiceEndpoint serves DELETE /api/v1/serviceendpoints/{endpointURL}:
// deletes the endpoint of that kind (there is one per kind), or the one with
// that URL. The router takes no slash in the value, encoded or not, so an
// https:// URL has to be named by its kind. 404 when there is none.
func (adminServer *AdminServer) DeleteServiceEndpoint(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["endpointURL"]
	endpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("error reading serviceEndpoints")
		return
	}
	serviceEndpoint, found := endpoints[name]
	if !found {
		for _, e := range endpoints {
			if e.URL == name {
				serviceEndpoint, found = e, true
				break
			}
		}
	}
	if !found {
		writeErrorJSON(w, http.StatusNotFound, "service endpoint not found")
		return
	}
	err = adminServer.st.DeleteServiceEndpoint(serviceEndpoint)
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Str("url", serviceEndpoint.URL).Err(err).Msg("error deleting serviceEndpoint")
		return
	}
	adminServer.Logger.InfoE().Str("kind", serviceEndpoint.Kind).Str("url", serviceEndpoint.URL).Msg("serviceEndpoint deleted")
	w.WriteHeader(http.StatusNoContent)

}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Service Credentials
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// GetServiceCredentials serves GET
// /api/v1/servicecredentials/{accountName}/{serviceName}: what
// ServiceCredentials answers in process, but for an account on record
// alone. A name that is none's answers 404 and makes nothing.
func (adminServer *AdminServer) GetServiceCredentials(w http.ResponseWriter, r *http.Request) {
	accountName := mux.Vars(r)["accountName"]
	serviceName := mux.Vars(r)["serviceName"]
	serviceCredentials, err := adminServer.existingAccountCredentials(accountName, serviceName)
	if errors.Is(err, errNoSuchAccount) {
		writeErrorJSON(w, http.StatusNotFound, "account not found")
		return
	}
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("getServiceCredentials: error")
		return
	}
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(serviceCredentials)
}

// existingAccountCredentials is ServiceCredentials for an account that
// exists: errNoSuchAccount, and nothing written, for any other name.
func (adminServer *AdminServer) existingAccountCredentials(accountName, serviceName string) (*user.Credentials, error) {
	// Serialized with ServiceCredentials, so two first calls cannot make
	// two identities of the same name.
	adminServer.serviceCredentialsMu.Lock()
	defer adminServer.serviceCredentialsMu.Unlock()
	account, err := adminServer.st.GetAccountByName(accountName)
	if err != nil {
		return nil, err
	}
	if account.ID == "" {
		return nil, errNoSuchAccount
	}
	credentials, err := adminServer.serviceCredentialsForAccount(account.ID, serviceName)
	if err != nil {
		return nil, err
	}
	// Every account is trusted, as ServiceCredentials answers.
	if accounts, err := adminServer.st.GetAccounts(); err == nil {
		for _, a := range *accounts {
			credentials.AddTrustedAccount(a.ID)
		}
	}
	credentials.AddTrustedAccount(account.ID)
	return credentials, nil
}

////////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Agent
////////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// GetAgents lists the agents of the caller's account, or for a super
// administrator of the account ?account_id= names, by name (else hostname),
// each with its last_seen. See writeList for paging.
func (adminServer *AdminServer) GetAgents(w http.ResponseWriter, r *http.Request) {
	accountID := adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))
	agents, err := adminServer.st.GetAgents(accountID)
	if err != nil {
		adminServer.Logger.ErrorE().Str("accountID", accountID).Err(err).Msg("getAgents: error getting agents")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	for i := range *agents {
		a := &(*agents)[i]
		a.LastSeen = adminServer.st.agentLastSeen(accountID, a.PublicKey)
	}
	writeViews(w, r, *agents, func(a, b user.Agent) bool { return nameOrder(a.DisplayName(), a.HostID, b.DisplayName(), b.HostID) }, agentView)
}

// NewAgent registers an agent in the account the body names, else in the
// one ?account_id= names, else in the caller's.
func (adminServer *AdminServer) NewAgent(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize))
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("new user: error reading body")
		return
	} else {
		userConfig := user.UserConfig{}
		err := json.Unmarshal(body, &userConfig)
		if err != nil {
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			adminServer.Logger.ErrorE().Err(err).Msg("new user: error unmarshaling userConfig from body")
		} else {
			if err := validateRoles(userConfig.Roles); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if userConfig.Permissions != nil && userConfig.Permissions.IsEmpty() {
				userConfig.Permissions = nil
			}
			if userConfig.AccountID == "" {
				userConfig.AccountID = adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))
			}
			u, err := adminServer.st.NewAgent(&userConfig)
			switch {
			case errors.Is(err, ErrHostAccount):
				writeErrorJSON(w, http.StatusBadRequest, "this account takes no agent")
				return
			case errors.Is(err, ErrAgentNameInvalid):
				writeErrorJSON(w, http.StatusBadRequest, "name must be a DNS label")
				return
			case errors.Is(err, ErrAgentNameTaken):
				writeErrorJSON(w, http.StatusConflict, "another agent of the account has the name")
				return
			case err != nil:
				http.Error(w, server.InternalServerError, http.StatusInternalServerError)
				adminServer.Logger.ErrorE().Err(err).Msg("new user: error creating new agent")
				return
			}
			adminServer.Logger.InfoE().Str("agentID", u.ID).Str("hostID", u.HostID).Msg("new user: created new agent")
			ip, ipv4 := getClientIPs(r)
			activity := user.Activity{}
			activity.ID = u.ID
			activity.Active = true
			activity.LastIP = ip
			activity.LastIPv4 = ipv4
			activity.LoginCount = 0
			err = adminServer.st.UpdateActivity(userConfig.AccountID, activity)
			if err != nil {
				adminServer.Logger.InfoE().Err(err).Msg("new user: error updating agent activity")
			}
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(agentView(u))
		}
	}

}

// DeleteService deletes a service identity of the caller's account, or for
// a super administrator of the account ?account_id= names (the route is
// theirs alone). A service that is not there answers 404.
func (adminServer *AdminServer) DeleteService(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id := vars["id"]
	accountID := adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))
	deleted, err := adminServer.st.GetServiceByID(accountID, id)
	if notOnRecord(err) {
		writeErrorJSON(w, http.StatusNotFound, "service not found")
		return
	}
	if err := adminServer.st.DeleteService(accountID, id); err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("error deleting service")
		return
	}
	if deleted != nil && deleted.ID == id {
		adminServer.identityDeleted(accountID, IdentityKindService, deleted.PublicKey)
	}
	adminServer.Logger.InfoE().Str("serviceID", id).Msg("service deleted")
	w.WriteHeader(http.StatusNoContent)
}

// DeleteAgent deletes the agent with the host id, its secret grants and
// its pairing tokens, in the caller's account or for a super administrator
// in the one ?account_id= names. A managed agent answers 409, and an agent
// that is not there 404.
func (adminServer *AdminServer) DeleteAgent(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id := vars["id"]
	accountID := adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))
	adminServer.st.agentNames.Lock()
	defer adminServer.st.agentNames.Unlock()
	var err error
	if agent, gerr := adminServer.st.GetAgentByHostID(accountID, id); gerr == nil {
		if refuseManagedAgent(w, agent) {
			return
		}
		err = adminServer.deleteAgentData(accountID, agent)
	} else if notOnRecord(gerr) {
		writeErrorJSON(w, http.StatusNotFound, "agent not found")
		return
	} else {
		err = adminServer.st.DeleteAgent(accountID, id)
	}
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		adminServer.Logger.ErrorE().Err(err).Msg("error deleting agent")
		return
	}
	adminServer.Logger.InfoE().Str("agentID", id).Msg("agent deleted")

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNoContent)
}
func (adminServer *AdminServer) NewAgentConfiguration(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("new serviceEndpoint: error reading body")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	} else {
		var aco user.AgentConfigurationOptions
		if err := json.Unmarshal(body, &aco); err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			adminServer.Logger.ErrorE().Err(err).Msg("NewAgentConfiguration: error unmarshaling body")
			return
		}
		if aco.AccountID != "" && aco.HostID != "" {
			if agent, err := adminServer.st.GetAgentByHostID(aco.AccountID, aco.HostID); err == nil && refuseManagedAgent(w, agent) {
				return
			}
		}
		agentConfiguration, err := adminServer.AgentConfiguration(&aco)
		if err != nil {
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			adminServer.Logger.ErrorE().Err(err).Msg("NewAgentConfiguration: error")
			return
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(agentConfiguration)
	}
	return
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Utilities
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// getClientIP returns the client address of a request: clientip.FromRequest,
// which believes X-Forwarded-For only from the trusted proxies.
func getClientIP(r *http.Request) net.IP {
	return clientip.FromRequest(r)
}

// getClientIPs returns both the raw IP and the IPv4 string for a request.
// If the client IP is IPv4 or IPv4-mapped IPv6, ipv4 will be the IPv4 string.
// For pure IPv6 addresses, ipv4 will be empty.
func getClientIPs(r *http.Request) (net.IP, string) {
	ip := getClientIP(r)
	if v4 := ip.To4(); v4 != nil {
		return ip, v4.String()
	}
	return ip, ""
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Proxy
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// GET /api/v1/proxy
func (adminServer *AdminServer) GetProxyConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	config, err := adminServer.st.GetProxyConfig()
	if err != nil {
		// Return empty config if not found
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(ProxyConfig{})
		return
	}
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(config)
}

// POST/PUT /api/v1/proxy
func (adminServer *AdminServer) UpdateProxyConfig(w http.ResponseWriter, r *http.Request) {
	const maxBodySize = 1024 * 1024 // 1MB limit
	limitedReader := io.LimitReader(r.Body, maxBodySize)
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("update proxy config: error reading body")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	var config ProxyConfig
	if err := json.Unmarshal(body, &config); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("update proxy config: error unmarshaling")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if err := adminServer.st.PutProxyConfig(config); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("update proxy config: error storing")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Bool("enabled", config.Enabled).Str("listenAddr", config.ListenAddr).Int("routes", len(config.Routes)).Msg("proxy config updated")

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(config)
}

// GET /api/v1/proxy/status
func (adminServer *AdminServer) GetProxyStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	config, err := adminServer.st.GetProxyConfig()
	if err != nil {
		// Return disabled status if no config
		status := ProxyStatus{
			Running:    false,
			ListenAddr: "",
			RouteCount: 0,
			Backends:   make(map[string]*BackendHealth),
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(status)
		return
	}

	// Build status from config
	status := ProxyStatus{
		Running:    config.Enabled,
		ListenAddr: config.ListenAddr,
		RouteCount: len(config.Routes),
		Backends:   make(map[string]*BackendHealth),
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(status)
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// API Tokens
//
// Every response is an APITokenView, which has no secret field. The stored
// secret is written once and only ever read by backend code through the
// store; no API path returns it at any privilege level.
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// apiTokenMaxBodySize bounds a create or update body.
const apiTokenMaxBodySize = 10 * 1024

// apiTokenCaller returns the account and user from the request context, or
// writes 401 and returns ok=false when the user is missing.
func (adminServer *AdminServer) apiTokenCaller(w http.ResponseWriter, r *http.Request, op string) (accountID, userID string, ok bool) {
	accountID = AccountIDFromContext(r.Context())
	userID = UserIDFromContext(r.Context())
	if userID == "" {
		adminServer.Logger.Error(op + ": user ID not found in context")
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return "", "", false
	}
	return accountID, userID, true
}

// decodeAPITokenBody reads a bounded JSON body into an APIToken.
func (adminServer *AdminServer) decodeAPITokenBody(w http.ResponseWriter, r *http.Request, op string) (*APIToken, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, apiTokenMaxBodySize))
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg(op + ": error reading body")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return nil, false
	}
	var token APIToken
	if err := json.Unmarshal(body, &token); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg(op + ": error unmarshaling token")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return nil, false
	}
	return &token, true
}

// writeAPITokenError maps store validation errors to 400 and everything
// else to 500.
func (adminServer *AdminServer) writeAPITokenError(w http.ResponseWriter, err error, op string) {
	switch {
	case errors.Is(err, ErrInvalidAPITokenName):
		http.Error(w, "invalid token name", http.StatusBadRequest)
	case errors.Is(err, ErrInvalidAPITokenType):
		http.Error(w, "invalid token type", http.StatusBadRequest)
	case errors.Is(err, ErrInvalidAPITokenScope):
		http.Error(w, "invalid token scope", http.StatusBadRequest)
	case errors.Is(err, ErrReservedAPITokenUser):
		http.Error(w, forbidden, http.StatusForbidden)
	default:
		adminServer.Logger.ErrorE().Err(err).Msg(op + ": store error")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
	}
}

func writeAPITokenView(w http.ResponseWriter, status int, token *APIToken) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(token.View())
}

// writeAPITokenViews answers the tokens as views, by name then scope. See
// writeList for paging.
func writeAPITokenViews(w http.ResponseWriter, r *http.Request, tokens []APIToken) {
	writeList(w, r, APITokenViews(tokens), func(a, b APITokenView) bool {
		if a.Name != b.Name {
			return nameOrder(a.Name, "", b.Name, "")
		}
		return a.Scope < b.Scope
	})
}

// applyAPITokenUpdate copies the updatable fields of update onto existing.
// An absent or masked secret leaves the stored secret alone.
func applyAPITokenUpdate(existing, update *APIToken) {
	if update.ID != "" {
		existing.ID = update.ID
	}
	if update.Token != "" && update.Token != APITokenMaskedSecret {
		existing.Token = update.Token
	}
	if update.Type != "" {
		existing.Type = update.Type
	}
	if !update.Metadata.IsZero() {
		existing.Metadata = update.Metadata
	}
	existing.UpdatedAt = time.Now()
}

// destinationChanges names the fields that say where a credential's secret
// is sent and differ between the stored record and the updated one: id,
// metadata.resource_type, metadata.endpoint, metadata.tags.ai_provider and
// every metadata.tags.oidc_* key added, removed or changed, in that order.
// Names only, never values.
func destinationChanges(existing, updated *APIToken) []string {
	var fields []string
	if existing.ID != updated.ID {
		fields = append(fields, "id")
	}
	if existing.Metadata.ResourceType != updated.Metadata.ResourceType {
		fields = append(fields, "metadata.resource_type")
	}
	if existing.Metadata.Endpoint != updated.Metadata.Endpoint {
		fields = append(fields, "metadata.endpoint")
	}
	if existing.Metadata.Tags["ai_provider"] != updated.Metadata.Tags["ai_provider"] {
		fields = append(fields, "metadata.tags.ai_provider")
	}
	var oidc []string
	for k := range existing.Metadata.Tags {
		if strings.HasPrefix(k, "oidc_") {
			oidc = append(oidc, k)
		}
	}
	for k := range updated.Metadata.Tags {
		if _, ok := existing.Metadata.Tags[k]; !ok && strings.HasPrefix(k, "oidc_") {
			oidc = append(oidc, k)
		}
	}
	slices.Sort(oidc)
	for _, k := range oidc {
		a, inA := existing.Metadata.Tags[k]
		b, inB := updated.Metadata.Tags[k]
		if inA != inB || a != b {
			fields = append(fields, "metadata.tags."+k)
		}
	}
	return fields
}

// createAPIToken validates and stores a new token in the given scope and
// writes the 201 response. Name conflicts within the scope are rejected.
func (adminServer *AdminServer) createAPIToken(w http.ResponseWriter, r *http.Request, scope APITokenScope, op string) {
	accountID, userID, ok := adminServer.apiTokenCaller(w, r, op)
	if !ok {
		return
	}
	req, ok := adminServer.decodeAPITokenBody(w, r, op)
	if !ok {
		return
	}
	if req.Type == "" {
		http.Error(w, "type is required", http.StatusBadRequest)
		return
	}
	req.Scope = scope
	token := NewAPIToken(*req, userID)
	if err := token.Validate(); err != nil {
		adminServer.writeAPITokenError(w, err, op)
		return
	}
	var existing *APIToken
	var err error
	if scope == APITokenScopeAccount {
		existing, err = adminServer.st.GetAccountAPIToken(accountID, token.Name)
	} else {
		existing, err = adminServer.st.GetAPIToken(accountID, userID, token.Name)
	}
	if err == nil && existing != nil {
		http.Error(w, "token already exists", http.StatusConflict)
		return
	}
	if err := adminServer.st.PutAPIToken(accountID, token); err != nil {
		adminServer.writeAPITokenError(w, err, op)
		return
	}
	adminServer.auditAPIToken(r, op, token)
	writeAPITokenView(w, http.StatusCreated, token)
}

// updateAPIToken applies a partial update to existing and writes 200.
func (adminServer *AdminServer) updateAPIToken(w http.ResponseWriter, r *http.Request, accountID string, existing *APIToken, op string) {
	update, ok := adminServer.decodeAPITokenBody(w, r, op)
	if !ok {
		return
	}
	updated := *existing
	applyAPITokenUpdate(&updated, update)
	if existing.Token != "" && (update.Token == "" || update.Token == APITokenMaskedSecret) {
		if fields := destinationChanges(existing, &updated); len(fields) > 0 {
			adminServer.Logger.InfoE().Str("op", op).Str("name", existing.Name).Strs("fields", fields).Msg("apitoken: a change of destination without the secret refused")
			writeJSONBody(w, http.StatusBadRequest, map[string]any{
				"error":  "the secret is required to change where it is sent",
				"fields": fields,
			})
			return
		}
	}
	*existing = updated
	if err := adminServer.st.PutAPIToken(accountID, existing); err != nil {
		adminServer.writeAPITokenError(w, err, op)
		return
	}
	adminServer.auditAPIToken(r, op, existing)
	writeAPITokenView(w, http.StatusOK, existing)
}

// auditAPIToken logs a create, update, or delete with the acting user. The
// user's email is looked up so the line is attributable without decoding
// the public key; account-scoped tokens are shared, so this trail is what
// ties a change to a person.
func (adminServer *AdminServer) auditAPIToken(r *http.Request, op string, token *APIToken) {
	accountID := AccountIDFromContext(r.Context())
	userID := UserIDFromContext(r.Context())
	email := ""
	if u, err := adminServer.st.GetUserByPublicKey(accountID, userID); err == nil {
		email = u.Email
	}
	adminServer.Logger.InfoE().
		Str("name", token.Name).
		Str("type", string(token.Type)).
		Str("scope", string(token.Scope)).
		Str("resourceType", token.Metadata.ResourceType).
		Str("resourceID", token.Metadata.ResourceID).
		Str("accountID", accountID).
		Str("userID", userID).
		Str("email", email).
		Msg(op)
}

func apiTokenName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := mux.Vars(r)["name"]
	if name == "" {
		http.Error(w, "token name is required", http.StatusBadRequest)
		return "", false
	}
	return name, true
}

// GET /api/v1/apitokens
// Lists the caller's user-scoped tokens plus the account-scoped tokens they
// can use. Each entry carries its scope.
func (adminServer *AdminServer) GetAPITokens(w http.ResponseWriter, r *http.Request) {
	accountID, userID, ok := adminServer.apiTokenCaller(w, r, "getapitokens")
	if !ok {
		return
	}
	tokens, err := adminServer.st.GetAPITokensVisibleTo(accountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Str("userID", userID).Err(err).Msg("getapitokens: error getting tokens")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	writeAPITokenViews(w, r, tokens)
}

// POST /api/v1/apitokens
func (adminServer *AdminServer) CreateAPIToken(w http.ResponseWriter, r *http.Request) {
	adminServer.createAPIToken(w, r, APITokenScopeUser, "createapitoken")
}

// GET /api/v1/apitokens/{name}
func (adminServer *AdminServer) GetAPIToken(w http.ResponseWriter, r *http.Request) {
	accountID, userID, ok := adminServer.apiTokenCaller(w, r, "getapitoken")
	if !ok {
		return
	}
	name, ok := apiTokenName(w, r)
	if !ok {
		return
	}
	token, err := adminServer.st.GetAPIToken(accountID, userID, name)
	if err != nil {
		http.Error(w, "token not found", http.StatusNotFound)
		return
	}
	writeAPITokenView(w, http.StatusOK, token)
}

// PUT /api/v1/apitokens/{name}
func (adminServer *AdminServer) UpdateAPIToken(w http.ResponseWriter, r *http.Request) {
	accountID, userID, ok := adminServer.apiTokenCaller(w, r, "updateapitoken")
	if !ok {
		return
	}
	name, ok := apiTokenName(w, r)
	if !ok {
		return
	}
	existing, err := adminServer.st.GetAPIToken(accountID, userID, name)
	if err != nil {
		http.Error(w, "token not found", http.StatusNotFound)
		return
	}
	adminServer.updateAPIToken(w, r, accountID, existing, "updateapitoken")
}

// DELETE /api/v1/apitokens/{name}
func (adminServer *AdminServer) DeleteAPIToken(w http.ResponseWriter, r *http.Request) {
	accountID, userID, ok := adminServer.apiTokenCaller(w, r, "deleteapitoken")
	if !ok {
		return
	}
	name, ok := apiTokenName(w, r)
	if !ok {
		return
	}
	existing, err := adminServer.st.GetAPIToken(accountID, userID, name)
	if err != nil {
		http.Error(w, "token not found", http.StatusNotFound)
		return
	}
	if err := adminServer.st.DeleteAPIToken(accountID, userID, name); err != nil {
		adminServer.writeAPITokenError(w, err, "deleteapitoken")
		return
	}
	adminServer.auditAPIToken(r, "deleteapitoken", existing)
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/v1/accounts/me/apitokens
func (adminServer *AdminServer) GetAccountAPITokens(w http.ResponseWriter, r *http.Request) {
	accountID, _, ok := adminServer.apiTokenCaller(w, r, "getaccountapitokens")
	if !ok {
		return
	}
	tokens, err := adminServer.st.GetAccountAPITokens(accountID)
	if err != nil {
		adminServer.Logger.ErrorE().Str("accountID", accountID).Err(err).Msg("getaccountapitokens: error getting tokens")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	writeAPITokenViews(w, r, tokens)
}

// POST /api/v1/accounts/me/apitokens (administrator)
func (adminServer *AdminServer) CreateAccountAPIToken(w http.ResponseWriter, r *http.Request) {
	adminServer.createAPIToken(w, r, APITokenScopeAccount, "createaccountapitoken")
}

// GET /api/v1/accounts/me/apitokens/{name}
func (adminServer *AdminServer) GetAccountAPIToken(w http.ResponseWriter, r *http.Request) {
	accountID, _, ok := adminServer.apiTokenCaller(w, r, "getaccountapitoken")
	if !ok {
		return
	}
	name, ok := apiTokenName(w, r)
	if !ok {
		return
	}
	token, err := adminServer.st.GetAccountAPIToken(accountID, name)
	if err != nil {
		http.Error(w, "token not found", http.StatusNotFound)
		return
	}
	writeAPITokenView(w, http.StatusOK, token)
}

// PUT /api/v1/accounts/me/apitokens/{name} (administrator)
func (adminServer *AdminServer) UpdateAccountAPIToken(w http.ResponseWriter, r *http.Request) {
	accountID, _, ok := adminServer.apiTokenCaller(w, r, "updateaccountapitoken")
	if !ok {
		return
	}
	name, ok := apiTokenName(w, r)
	if !ok {
		return
	}
	existing, err := adminServer.st.GetAccountAPIToken(accountID, name)
	if err != nil {
		http.Error(w, "token not found", http.StatusNotFound)
		return
	}
	adminServer.updateAPIToken(w, r, accountID, existing, "updateaccountapitoken")
}

// DELETE /api/v1/accounts/me/apitokens/{name} (administrator)
func (adminServer *AdminServer) DeleteAccountAPIToken(w http.ResponseWriter, r *http.Request) {
	accountID, _, ok := adminServer.apiTokenCaller(w, r, "deleteaccountapitoken")
	if !ok {
		return
	}
	name, ok := apiTokenName(w, r)
	if !ok {
		return
	}
	existing, err := adminServer.st.GetAccountAPIToken(accountID, name)
	if err != nil {
		http.Error(w, "token not found", http.StatusNotFound)
		return
	}
	if err := adminServer.st.DeleteAccountAPIToken(accountID, name); err != nil {
		adminServer.writeAPITokenError(w, err, "deleteaccountapitoken")
		return
	}
	adminServer.auditAPIToken(r, "deleteaccountapitoken", existing)
	w.WriteHeader(http.StatusNoContent)
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// OAuth
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// GET /api/v1/oauth/config
// Returns public OAuth configuration (client_id, redirect_uri - no secrets)
func (adminServer *AdminServer) GetOAuthConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if adminServer.googleOAuth == nil {
		// OAuth not enabled, return empty config
		json.NewEncoder(w).Encode(map[string]interface{}{
			"enabled": false,
		})
		return
	}

	json.NewEncoder(w).Encode(adminServer.googleOAuth.GetPublicConfig())
}

// authorizeBodyLimit bounds the body of the POST authorize routes.
const authorizeBodyLimit = 4 << 10

// authorizeRequest is the body of POST /api/v1/oauth/google/authorize and
// POST /api/v1/oidc/{slug}/authorize: the invitation the sign-in redeems,
// if any, and the same-origin path to come back to. Both are optional.
type authorizeRequest struct {
	InviteToken string `json:"invite_token,omitempty"`
	ReturnTo    string `json:"return_to,omitempty"`
}

// authorizeResponse is their answer: the identity provider's authorize
// URL, which the console navigates to.
type authorizeResponse struct {
	URL string `json:"url"`
}

// readAuthorizeRequest reads the body of a POST authorize route, at most
// authorizeBodyLimit; an empty body is an empty request. It answers 400
// itself when it cannot.
func readAuthorizeRequest(w http.ResponseWriter, r *http.Request) (authorizeRequest, bool) {
	var req authorizeRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, authorizeBodyLimit))
	if err != nil || (len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &req) != nil) {
		writeErrorJSON(w, http.StatusBadRequest, "the request body is not the expected JSON")
		return req, false
	}
	return req, true
}

// authorize answers a POST authorize route for conn: a state bound to the
// invitation and the return path, and the identity provider's URL.
func (adminServer *AdminServer) authorize(w http.ResponseWriter, r *http.Request, conn *user.OIDCConnection, req authorizeRequest) {
	url, _, err := adminServer.oidc.AuthorizationURL(r.Context(), conn, req.InviteToken, req.ReturnTo, r.Header.Get("Origin"))
	if err != nil {
		adminServer.Logger.ErrorE().Str("slug", conn.Slug).Err(err).Msg("oidc authorize")
		writeErrorJSON(w, http.StatusInternalServerError, "the sign-in could not be started")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSONBody(w, http.StatusOK, authorizeResponse{URL: url})
}

// POST /api/v1/oauth/google/authorize
//
// Starts the Google sign-in with the invitation token, if any, in the body
// ({"invite_token", "return_to"}) and answers {"url"}, the URL the console
// navigates to. Google runs through the unified OIDC flow.
func (adminServer *AdminServer) OAuthGoogleAuthorizePost(w http.ResponseWriter, r *http.Request) {
	conn := adminServer.googleConnection()
	if conn == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "OAuth is not enabled")
		return
	}
	req, ok := readAuthorizeRequest(w, r)
	if !ok {
		return
	}
	adminServer.authorize(w, r, conn, req)
}

// GET /api/v1/oauth/google/authorize
//
// Retired in platform v0.41.0: 410, naming POST
// /api/v1/oauth/google/authorize, which takes the invitation in the body.
// It reads nothing: no query parameter, no configuration.
func (adminServer *AdminServer) OAuthGoogleAuthorize(w http.ResponseWriter, r *http.Request) {
	writeErrorJSON(w, http.StatusGone, "moved to POST /api/v1/oauth/google/authorize")
}

// POST /api/v1/oauth/google/callback
//
// DEPRECATED: thin shim over the unified OIDC login. Retained for the current
// Vue admin UI, which POSTs {code, state} and expects a SessionResponse JSON.
// Prefer /api/v1/oidc/{slug}/callback.
func (adminServer *AdminServer) OAuthGoogleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	conn := adminServer.googleConnection()
	if conn == nil {
		http.Error(w, "OAuth is not enabled", http.StatusServiceUnavailable)
		return
	}

	const maxBodySize = 10 * 1024
	limitedReader := io.LimitReader(r.Body, maxBodySize)
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oauth(google) callback: error reading body")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	var callbackRequest struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	if err := json.Unmarshal(body, &callbackRequest); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if callbackRequest.Code == "" || callbackRequest.State == "" {
		http.Error(w, "code and state are required", http.StatusBadRequest)
		return
	}

	response, status, err := adminServer.runOIDCLogin(r, conn, callbackRequest.Code, callbackRequest.State, true)
	if err != nil {
		event := adminServer.Logger.ErrorE()
		if status < http.StatusInternalServerError {
			event = adminServer.Logger.RefusedLevelE(r.Context(), zerolog.ErrorLevel)
		}
		event.Err(err).Msg("oauth(google) callback")
		http.Error(w, err.Error(), status)
		return
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(response)
}

// POST /api/v1/oauth/accounts
// Create a new account for OAuth user (requires Bearer auth from temp token)
func (adminServer *AdminServer) OAuthCreateAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if adminServer.oauthConfig == nil || !adminServer.oauthConfig.AllowSelfServiceAccounts {
		http.Error(w, "self-service account creation is not enabled", http.StatusForbidden)
		return
	}

	const maxBodySize = 10 * 1024
	limitedReader := io.LimitReader(r.Body, maxBodySize)
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oauth create account: error reading body")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	var request struct {
		AccountName  string `json:"account_name"`
		Description  string `json:"description"`
		OAuthSubject string `json:"oauth_subject"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if request.AccountName == "" || request.OAuthSubject == "" {
		http.Error(w, "account_name and oauth_subject are required", http.StatusBadRequest)
		return
	}

	// Get the temp OAuth identity
	identity, tempAccountID, err := adminServer.st.GetOAuthIdentityBySubject(string(user.OAuthProviderGoogle), request.OAuthSubject)
	if err != nil || identity == nil {
		http.Error(w, "OAuth identity not found", http.StatusBadRequest)
		return
	}

	if identity.UserID != "" {
		http.Error(w, "account already created for this OAuth identity", http.StatusConflict)
		return
	}

	// Create the account
	account, err := adminServer.newPersonsAccount(user.AccountConfig{
		Name:        request.AccountName,
		Description: request.Description,
		Owner:       identity.Email,
		OperatorID:  adminServer.OperatorID(),
	})
	if errors.Is(err, ErrAccountNameReserved) {
		http.Error(w, errAccountNameReserved, http.StatusConflict)
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oauth create account: error creating account")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.accountCreated(account)

	// Create the user in this account. The identity record holds no groups
	// (no id token is read here), so the user has none until its next
	// sign-in through the provider.
	u, err := adminServer.st.NewOAuthUser(&user.OAuthUserConfig{
		Email:         identity.Email,
		FirstName:     identity.Name,
		LastName:      "",
		Roles:         []string{user.RoleAdministrator},
		AccountID:     account.ID,
		OAuthProvider: string(identity.Provider),
		OAuthSubject:  identity.Subject,
		Picture:       identity.Picture,
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oauth create account: error creating user")
		// Rollback account creation
		adminServer.st.DeleteAccount(account.ID)
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	// Delete the temp identity and update with the new account's identity
	adminServer.st.DeleteOAuthIdentity(tempAccountID, string(identity.Provider), identity.Subject)
	identity.UserID = u.ID
	adminServer.st.PutOAuthIdentity(account.ID, identity)

	// Create login response
	response, err := adminServer.createOAuthLoginResponse(u, r, false, "")
	if adminServer.refuseSignInOver(w, u, err) {
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oauth create account: error creating response")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("accountID", account.ID).Str("userID", u.ID).Msg("oauth: created account")

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(response)
}

// Helper to create OAuth login response
// SessionResponse is the typed result of a successful authentication. Every
// login path -- local password and federated (OIDC) -- returns this one shape
// so the response contract has a single source of truth.
type SessionResponse struct {
	User             *UserView                  `json:"user"`
	Token            string                     `json:"token"`
	Activity         user.Activity              `json:"activity"`
	ServiceEndpoints map[string]ServiceEndpoint `json:"service_endpoints"`
	IsNewUser        bool                       `json:"is_new_user,omitempty"`
	IsSuperAdmin     bool                       `json:"is_super_admin"`
	InviteToken      string                     `json:"invite_token,omitempty"`
}

// issueSession mints an account-signed user token, records the successful login
// in the user's activity (incrementing the login count -- Activity.Update
// accumulates -- and clearing any failed-login counter), and assembles the
// typed session response. It is the single source of truth for session issuance
// across local and federated login. u is the user as the sign-in read it: one
// whose sessions were ended since gets errSignInOver (signSession), and
// nothing is recorded.
func (adminServer *AdminServer) issueSession(u *user.User, r *http.Request, isNew bool, inviteToken string) (*SessionResponse, error) {
	u, token, err := adminServer.signSession(u, passwordSignInOf(r))
	if err != nil {
		return nil, err
	}
	serviceEndpoints, err := adminServer.st.GetServiceEndpoints()
	if err != nil {
		return nil, err
	}

	ip, ipv4 := getClientIPs(r)
	if err := adminServer.st.UpdateActivity(u.AccountID, user.Activity{
		ID:         u.ID,
		Active:     true,
		LastIP:     ip,
		LastIPv4:   ipv4,
		LoggedIn:   true,
		LoginCount: 1, // Activity.Update adds this to the stored count.
		LastLogin:  time.Now(),
	}); err != nil {
		adminServer.Logger.InfoE().
			Str("userID", u.ID).
			Err(err).
			Msg("issueSession: error updating activity")
	}

	// Read back the accumulated activity and clear any failed-login counter.
	activity, err := adminServer.st.GetActivity(u.AccountID, u.ID)
	if err == nil && activity.FailedLoginCount > 0 {
		activity.FailedLoginCount = 0
		adminServer.st.PutActivity(u.AccountID, activity)
	}

	return &SessionResponse{
		User:             userView(u),
		Token:            token,
		Activity:         activity,
		ServiceEndpoints: serviceEndpoints,
		IsNewUser:        isNew,
		IsSuperAdmin:     adminServer.superAdministrator(u.AccountID, u),
		InviteToken:      inviteToken,
	}, nil
}

// createOAuthLoginResponse is retained as a thin adapter over issueSession for
// the existing OAuth callback handlers. New code should call issueSession.
func (adminServer *AdminServer) createOAuthLoginResponse(u *user.User, r *http.Request, isNew bool, inviteToken string) (*SessionResponse, error) {
	return adminServer.issueSession(u, r, isNew, inviteToken)
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// OIDC (per-tenant federated login)
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// googleConnection builds the preconfigured OIDC connection representing Google
// from the legacy oauthConfig metadata, or nil when Google OAuth is not
// configured. It exists so the deprecated /oauth/google/* shims can run through
// the same unified OIDC flow as generic per-tenant connections. Google sends no
// group claims, so it has no GroupRoleMappings (roles are not IdP-driven for it).
func (adminServer *AdminServer) googleConnection() *user.OIDCConnection {
	if adminServer.oauthConfig == nil || !adminServer.oauthConfig.Enabled {
		return nil
	}
	if adminServer.oauthConfig.GoogleClientID == "" || adminServer.oauthConfig.GoogleClientSecret == "" || adminServer.oauthConfig.RedirectURI == "" {
		return nil
	}
	conn := &user.OIDCConnection{
		AccountID:         adminServer.adminAccountID,
		Slug:              "google",
		Enabled:           true,
		IssuerURL:         user.GoogleIssuerURL,
		ClientID:          adminServer.oauthConfig.GoogleClientID,
		ClientSecret:      adminServer.oauthConfig.GoogleClientSecret,
		RedirectURI:       adminServer.oauthConfig.RedirectURI,
		Scopes:            []string{"openid", "email", "profile"},
		GroupsClaim:       user.DefaultGroupsClaim,
		GroupRoleMappings: map[string]string{},
		AutoProvision:     adminServer.oauthConfig.AllowSelfServiceAccounts,
		DefaultRoles:      []string{user.RoleUser},
	}
	return conn
}

// runOIDCLogin performs the shared post-callback work: exchange + verify the
// code, resolve/provision the user, re-sync roles, accept an invitation if one
// was bound to the state, and issue the session. It returns the typed
// SessionResponse, an HTTP status to use on error, and the error. This is the
// single funnel behind both the generic OIDC callback and the Google shim.
//
// An invitation bound to the state creates its invitee and nothing else
// (redeemInvitation's rule): it must be for the connection's account
// (anyAccount, the Google shim's, whose provider is no tenant's, lifts
// that), the provider must assert the invited e-mail as verified, and an
// e-mail or identity already on record is refused with 409, never linked.
// The invitation provisions its invitee whatever AutoProvision says.
func (adminServer *AdminServer) runOIDCLogin(r *http.Request, conn *user.OIDCConnection, code, state string, anyAccount bool) (*SessionResponse, int, error) {
	claims, stateRecord, err := adminServer.oidc.ExchangeAndVerify(r.Context(), conn, code, state)
	if err != nil {
		switch {
		case errors.Is(err, ErrOIDCStateInvalid), errors.Is(err, ErrOIDCStateExpired),
			errors.Is(err, ErrOIDCNonceMismatch), errors.Is(err, ErrOIDCNoIDToken),
			errors.Is(err, ErrOIDCIDTokenVerify):
			return nil, http.StatusBadRequest, err
		default:
			return nil, http.StatusInternalServerError, err
		}
	}

	var u *user.User
	var isNew bool
	if stateRecord.InviteToken != "" {
		inv, status, err := adminServer.invitationForLogin(conn, claims, stateRecord.InviteToken, anyAccount)
		if err != nil {
			return nil, status, err
		}
		u, err = adminServer.provisionFederatedUser(conn, claims, inv.AccountID, inv.Roles)
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		isNew = true
		inv.Accept(u.ID)
		if err := adminServer.st.UpdateInvitation(inv); err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("oidc login: error updating invitation")
		}
	} else {
		u, isNew, err = adminServer.syncFederatedUser(conn, claims, conn.AccountID, nil)
		if errors.Is(err, errSignInOver) {
			return nil, http.StatusUnauthorized, err
		}
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
	}

	resp, err := adminServer.issueSession(u, r, isNew, stateRecord.InviteToken)
	if errors.Is(err, errSignInOver) {
		return nil, http.StatusUnauthorized, err
	}
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	return resp, http.StatusOK, nil
}

// errInvitationAccount refuses an invitation to another account than the
// connection's.
var errInvitationAccount = errors.New("the invitation is not for this connection's account")

// invitationForLogin reads the invitation of token for a sign-in through
// conn that the provider answered with claims, and checks it: one that can
// be accepted, for conn's account unless anyAccount, whose e-mail the
// provider asserts as verified, with no user or federated identity on
// record for it. It answers the HTTP status of a refusal.
func (adminServer *AdminServer) invitationForLogin(conn *user.OIDCConnection, claims *OIDCClaims, token string, anyAccount bool) (*user.Invitation, int, error) {
	inv, err := adminServer.st.GetInvitationByToken(token)
	if err != nil || inv == nil || !inv.CanBeAccepted() {
		return nil, http.StatusBadRequest, fmt.Errorf("invalid or expired invitation")
	}
	if !anyAccount && inv.AccountID != conn.AccountID {
		return nil, http.StatusBadRequest, errInvitationAccount
	}
	email := strings.TrimSpace(claims.Email)
	if email == "" || !claims.EmailVerified || !strings.EqualFold(email, strings.TrimSpace(inv.Email)) {
		return nil, http.StatusForbidden, fmt.Errorf("the identity provider did not assert the invited e-mail as verified")
	}
	for _, e := range []string{email, strings.TrimSpace(inv.Email), strings.ToLower(email)} {
		if existing, _, err := adminServer.st.GetUserByEmail(e); err == nil && existing != nil && existing.ID != "" {
			return nil, http.StatusConflict, fmt.Errorf("user already exists")
		}
	}
	if identity, _, err := adminServer.st.ResolveFederatedIdentityScoped(inv.AccountID, conn.IssuerURL, claims.Subject); err == nil && identity != nil && identity.UserID != "" {
		return nil, http.StatusConflict, fmt.Errorf("user already exists")
	}
	return inv, http.StatusOK, nil
}

// setFederatedRoles gives the user the roles of its identity provider's
// groups and reports whether that took the administrator role away.
func setFederatedRoles(u *user.User, roles []string) bool {
	was := user.HasRole(u.Roles, user.RoleAdministrator)
	u.SetRoles(roles)
	return was && !user.HasRole(roles, user.RoleAdministrator)
}

// endDemotedSessions ends the earlier sessions of a user the sign-in took
// the administrator role from. The API reads the role from the record at
// each request, but the NATS server goes by the JWT, and an administrator's
// hears the whole account until it expires. The session this sign-in issues
// is a new one and stands.
func (adminServer *AdminServer) endDemotedSessions(accountID string, u *user.User, demoted bool) {
	if !demoted {
		return
	}
	if _, err := adminServer.revokeUserSessions(accountID, u); err != nil {
		adminServer.Logger.ErrorE().Err(err).Str("userID", u.ID).Msg("sign-in: ending the sessions of a demoted administrator failed")
	}
}

// syncFederatedUser resolves (or JIT-provisions) the user for a verified OIDC
// login and makes the IdP authoritative over roles.
//
// Resolution order: (1) an existing federated identity for this issuer+subject
// (with a legacy-Google fallback + lazy migration to the issuer-based key);
// (2) an existing local user matched by verified email; (3) JIT provisioning
// into provisionAccountID when the connection allows AutoProvision.
//
// Role re-sync policy: when the connection has GroupRoleMappings configured, the
// user's roles are re-synced from the IdP groups on EVERY login (authoritative).
// When it has no group mappings (e.g. the Google shim, which receives no group
// claims), existing users keep their locally managed roles and only brand-new
// users are seeded with the resolved roles -- this avoids silently demoting
// users behind an IdP that does not emit groups.
//
// The groups themselves are kept on the user (user.User.Groups) at every
// login, mappings or not: they replace what was there, and a token that names
// none empties them. No other write of a user changes them, and they outlive
// the connection: disabling or deleting it leaves them until the next login.
func (adminServer *AdminServer) syncFederatedUser(conn *user.OIDCConnection, claims *OIDCClaims, provisionAccountID string, provisionRoles []string) (*user.User, bool, error) {
	if provisionAccountID == "" {
		provisionAccountID = conn.AccountID
	}
	providerKey := user.ProviderKeyForIssuer(conn.IssuerURL)
	roles := rolesFromGroups(conn, claims.Groups)
	if len(provisionRoles) == 0 {
		provisionRoles = roles
	}
	idpAuthoritative := len(conn.GroupRoleMappings) > 0
	groups := user.CleanGroups(claims.Groups)

	// (1) Existing federated identity, resolved WITHIN the account this login
	// targets. Scoping the lookup to provisionAccountID (rather than a global
	// issuer:subject index) is what prevents two tenants using the same public
	// issuer from cross-linking on a shared (issuer, subject).
	identity, foundKey, err := adminServer.st.ResolveFederatedIdentityScoped(provisionAccountID, conn.IssuerURL, claims.Subject)
	if err == nil && identity != nil && identity.UserID != "" {
		demoted := false
		u, err := adminServer.st.UpdateUser(provisionAccountID, identity.UserID, func(cur *user.User) error {
			if claims.endedSince(cur) {
				return errSignInOver
			}
			cur.Groups = groups
			if idpAuthoritative {
				demoted = setFederatedRoles(cur, roles)
			}
			return nil
		})
		if err != nil {
			return nil, false, err
		}
		adminServer.endDemotedSessions(provisionAccountID, u, demoted)
		adminServer.linkFederatedIdentity(provisionAccountID, providerKey, foundKey, claims, u.ID)
		return u, false, nil
	}

	// (2) Existing local user by email -- link the federated identity to their
	// existing account. This is a takeover surface, so it is tightly gated:
	//   - The email must belong to the SAME account this login provisions into.
	//     GetUserByEmail resolves via the global email index, so without this
	//     check a tenant that controls its own IdP could assert another tenant's
	//     user's email and be logged into that other tenant's account.
	//   - The IdP must have marked the email verified, so an IdP cannot assert an
	//     unverified address to hijack a pre-existing local account.
	if claims.Email != "" {
		existing, existingAccount, eerr := adminServer.st.GetUserByEmail(claims.Email)
		if eerr == nil && existing != nil && existing.ID != "" {
			if existingAccount != provisionAccountID {
				return nil, false, fmt.Errorf("email %s is registered to a different account", claims.Email)
			}
			if !claims.EmailVerified {
				return nil, false, fmt.Errorf("identity provider has not verified email %s", claims.Email)
			}
			demoted := false
			existing, err := adminServer.st.UpdateUser(existingAccount, existing.ID, func(cur *user.User) error {
				if claims.endedSince(cur) {
					return errSignInOver
				}
				cur.Groups = groups
				if idpAuthoritative {
					demoted = setFederatedRoles(cur, roles)
				}
				cur.OAuthProvider = providerKey
				cur.OAuthSubject = claims.Subject
				return nil
			})
			if err != nil {
				return nil, false, err
			}
			adminServer.endDemotedSessions(existingAccount, existing, demoted)
			adminServer.linkFederatedIdentity(existingAccount, providerKey, "", claims, existing.ID)
			return existing, false, nil
		}
	}

	// (3) JIT provisioning.
	if !conn.AutoProvision {
		return nil, false, fmt.Errorf("auto-provisioning is disabled for this connection")
	}
	u, err := adminServer.provisionFederatedUser(conn, claims, provisionAccountID, provisionRoles)
	if err != nil {
		return nil, false, err
	}
	return u, true, nil
}

// provisionFederatedUser creates the user of a verified OIDC login in
// accountID with roles (the roles of the provider's groups when empty) and
// the groups the token names, and links its federated identity.
func (adminServer *AdminServer) provisionFederatedUser(conn *user.OIDCConnection, claims *OIDCClaims, accountID string, roles []string) (*user.User, error) {
	if claims.Email == "" {
		return nil, fmt.Errorf("id_token has no email; cannot provision user")
	}
	if len(roles) == 0 {
		roles = rolesFromGroups(conn, claims.Groups)
	}
	providerKey := user.ProviderKeyForIssuer(conn.IssuerURL)
	u, err := adminServer.st.NewOAuthUser(&user.OAuthUserConfig{
		Email:         claims.Email,
		FirstName:     claims.Name,
		Roles:         roles,
		AccountID:     accountID,
		OAuthProvider: providerKey,
		OAuthSubject:  claims.Subject,
		Groups:        claims.Groups,
	})
	if err != nil {
		return nil, err
	}
	adminServer.linkFederatedIdentity(accountID, providerKey, "", claims, u.ID)
	return u, nil
}

// linkFederatedIdentity stores/refreshes the federated identity under the
// issuer-based provider key. When the identity was previously found under a
// different (legacy) key, that stale record and its index are removed -- lazily
// migrating legacy Google identities to the unified key on next login.
func (adminServer *AdminServer) linkFederatedIdentity(accountID, providerKey, foundUnderKey string, claims *OIDCClaims, userID string) {
	identity := user.NewFederatedIdentity(providerKey, claims.Subject, claims.Email, claims.Name, claims.Picture, userID, claims.EmailVerified)
	if err := adminServer.st.PutOAuthIdentity(accountID, identity); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oidc login: error storing federated identity")
		return
	}
	if foundUnderKey != "" && foundUnderKey != providerKey {
		adminServer.st.DeleteOAuthIdentity(accountID, foundUnderKey, claims.Subject)
	}
}

// oidcConnectionForRequest resolves the connection targeted by an admin CRUD
// request. Callers are account-scoped; a super admin may target another account
// via the ?account_id query parameter.
func (adminServer *AdminServer) oidcConnectionAccountID(r *http.Request) string {
	return adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))
}

// POST /api/v1/oidc/{slug}/authorize
// Resolves the connection by slug and answers {"url"}, the IdP authorize
// URL the console navigates to; the invitation token, if any, and the
// return path are in the body ({"invite_token", "return_to"}).
func (adminServer *AdminServer) OIDCAuthorizePost(w http.ResponseWriter, r *http.Request) {
	slug := mux.Vars(r)["slug"]
	conn, err := adminServer.st.GetOIDCConnectionBySlug(slug)
	if err != nil || conn == nil || !conn.Enabled {
		writeErrorJSON(w, http.StatusNotFound, "unknown or disabled oidc connection")
		return
	}
	req, ok := readAuthorizeRequest(w, r)
	if !ok {
		return
	}
	if req.InviteToken != "" {
		// No state is stored for an invitation the callback would refuse.
		inv, err := adminServer.st.GetInvitationByToken(req.InviteToken)
		if err != nil || inv == nil || !inv.CanBeAccepted() {
			writeErrorJSON(w, http.StatusBadRequest, "invalid or expired invitation")
			return
		}
		if inv.AccountID != conn.AccountID {
			writeErrorJSON(w, http.StatusBadRequest, errInvitationAccount.Error())
			return
		}
	}
	adminServer.authorize(w, r, conn, req)
}

// GET /api/v1/oidc/{slug}/authorize
//
// Retired in platform v0.41.0: 410, naming POST
// /api/v1/oidc/{slug}/authorize, which takes the invitation in the body.
// It reads nothing: no query parameter, no connection.
func (adminServer *AdminServer) OIDCAuthorize(w http.ResponseWriter, r *http.Request) {
	writeErrorJSON(w, http.StatusGone, "moved to POST /api/v1/oidc/{slug}/authorize")
}

// GET /api/v1/oidc/{slug}/callback
// Completes the flow and redirects the browser to the stored same-origin return
// path with the session encoded in the URL fragment (fragments are not sent to
// servers or written to logs). The redirect target is keyed off the single-use
// state, not off any callback-time client input.
func (adminServer *AdminServer) OIDCCallback(w http.ResponseWriter, r *http.Request) {
	slug := mux.Vars(r)["slug"]
	conn, err := adminServer.st.GetOIDCConnectionBySlug(slug)
	if err != nil || conn == nil || !conn.Enabled {
		http.Error(w, "unknown or disabled oidc connection", http.StatusNotFound)
		return
	}

	code := r.URL.Query().Get("code")
	state := r.URL.Query().Get("state")
	if code == "" || state == "" {
		http.Error(w, "code and state are required", http.StatusBadRequest)
		return
	}

	// Recover the return path from the (single-use) state before it is consumed,
	// so we can redirect errors back to the SPA too.
	returnTo := "/"
	if sr, srErr := adminServer.st.GetOAuthState(state); srErr == nil && sr.RedirectURI != "" {
		returnTo = safeReturnTo(sr.RedirectURI)
	}

	response, _, err := adminServer.runOIDCLogin(r, conn, code, state, false)
	if err != nil {
		adminServer.Logger.ErrorE().Str("slug", slug).Err(err).Msg("oidc callback")
		// The fragment says only that the sign-in failed: the reason, which
		// can carry the provider's answer, goes to the log.
		http.Redirect(w, r, returnTo+"#oidc_error=sign_in_failed", http.StatusFound)
		return
	}

	encoded, err := encodeSessionFragment(response)
	if err != nil {
		adminServer.Logger.ErrorE().Str("slug", slug).Err(err).Msg("oidc callback: encode session")
		http.Redirect(w, r, returnTo+"#oidc_error=session_encode_failed", http.StatusFound)
		return
	}
	http.Redirect(w, r, returnTo+"#session="+encoded, http.StatusFound)
}

// encodeSessionFragment serializes a SessionResponse as base64url(JSON) for
// delivery in a URL fragment.
func encodeSessionFragment(resp *SessionResponse) (string, error) {
	b, err := json.Marshal(resp)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// GET /api/v1/oidc/config
// Public, secret-free login config for the current tenant's UI: whether a
// connection is enabled, its slug, the name of its account and the host of
// its identity provider, which the sign-in page names on its button. Never
// returns ClientSecret.
func (adminServer *AdminServer) GetOIDCPublicConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	slug := r.URL.Query().Get("slug")
	var conn *user.OIDCConnection
	var err error
	if slug != "" {
		conn, err = adminServer.st.GetOIDCConnectionBySlug(slug)
	} else if accountID := r.URL.Query().Get("account_id"); accountID != "" {
		conn, err = adminServer.st.GetOIDCConnectionByAccount(accountID)
	}
	if err != nil || conn == nil || !conn.Enabled {
		json.NewEncoder(w).Encode(map[string]interface{}{"enabled": false})
		return
	}
	cfg := map[string]interface{}{
		"enabled": true,
		"slug":    conn.Slug,
	}
	if account, err := adminServer.st.GetAccountByID(conn.AccountID); err == nil && account.Name != "" {
		cfg["account_name"] = account.Name
	}
	if u, err := url.Parse(conn.IssuerURL); err == nil && u.Host != "" {
		cfg["issuer_host"] = u.Host
	}
	json.NewEncoder(w).Encode(cfg)
}

// GET /api/v1/oidc/connection
// Returns the account's OIDC connection WITHOUT the client secret.
func (adminServer *AdminServer) GetOIDCConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	accountID := adminServer.oidcConnectionAccountID(r)

	conn, err := adminServer.st.GetOIDCConnectionByAccount(accountID)
	if err != nil {
		http.Error(w, `{"result":"error","message":"no oidc connection configured"}`, http.StatusNotFound)
		return
	}
	json.NewEncoder(w).Encode(conn.Public())
}

// PUT /api/v1/oidc/connection
// Creates or replaces the account's OIDC connection.
func (adminServer *AdminServer) PutOIDCConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	accountID := adminServer.oidcConnectionAccountID(r)

	const maxBodySize = 64 * 1024
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodySize))
	if err != nil {
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	var conn user.OIDCConnection
	if err := json.Unmarshal(body, &conn); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	conn.AccountID = accountID

	// Preserve the stored secret when the caller omits it (so a client that
	// received the secret-free GET can PUT edits back without resubmitting it),
	// but only while it goes where it went: a change of issuer, client or
	// redirect needs the secret again, as an API token's change of
	// destination does.
	if conn.ClientSecret == "" {
		if existing, exErr := adminServer.st.GetOIDCConnectionByAccount(accountID); exErr == nil && existing.ClientSecret != "" {
			if fields := oidcDestinationChanges(existing, &conn); len(fields) > 0 {
				adminServer.Logger.InfoE().Str("accountID", accountID).Strs("fields", fields).Msg("oidc connection: a change of destination without the secret refused")
				writeJSONBody(w, http.StatusBadRequest, map[string]any{
					"error":  "the secret is required to change where it is sent",
					"fields": fields,
				})
				return
			}
			conn.ClientSecret = existing.ClientSecret
		}
	}

	conn.ApplyDefaults()
	if err := conn.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := adminServer.st.PutOIDCConnection(accountID, &conn); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oidc connection put")
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	// Drop any cached provider for this issuer so config changes take effect.
	adminServer.oidc.invalidate(conn.IssuerURL)

	json.NewEncoder(w).Encode(conn.Public())
}

// oidcDestinationChanges names the fields of an OIDC connection that say
// where its client secret is sent and differ between the stored connection
// and an update: issuer_url, client_id, redirect_uri and
// additional_redirect_uris, in that order. Of the last only an address the
// stored connection does not have counts: taking one away needs no secret.
func oidcDestinationChanges(existing, updated *user.OIDCConnection) []string {
	var fields []string
	if existing.IssuerURL != updated.IssuerURL {
		fields = append(fields, "issuer_url")
	}
	if existing.ClientID != updated.ClientID {
		fields = append(fields, "client_id")
	}
	if existing.RedirectURI != updated.RedirectURI {
		fields = append(fields, "redirect_uri")
	}
	for _, uri := range updated.AdditionalRedirectURIs {
		if !existing.HasRedirectURI(uri) {
			fields = append(fields, "additional_redirect_uris")
			break
		}
	}
	return fields
}

// DELETE /api/v1/oidc/connection
// Removes the account's OIDC connection and its slug index. The users who
// signed in through it stay as they are, their roles and groups included.
func (adminServer *AdminServer) DeleteOIDCConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	accountID := adminServer.oidcConnectionAccountID(r)

	if _, err := adminServer.st.GetOIDCConnectionByAccount(accountID); notOnRecord(err) {
		writeErrorJSON(w, http.StatusNotFound, "no OIDC connection")
		return
	}
	if err := adminServer.st.DeleteOIDCConnection(accountID); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("oidc connection delete")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
}

// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////
// Invitations
// //////////////////////////////////////////////////////////////////////////////////////////////////////////////////

// POST /api/v1/invitations
// Create a new invitation (requires admin role)
func (adminServer *AdminServer) CreateInvitation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	userID := UserIDFromContext(r.Context())
	accountID := AccountIDFromContext(r.Context())

	if userID == "" || accountID == "" {
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}

	const maxBodySize = 10 * 1024
	limitedReader := io.LimitReader(r.Body, maxBodySize)
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("create invitation: error reading body")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	var config user.InvitationConfig
	if err := json.Unmarshal(body, &config); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if config.Email == "" {
		http.Error(w, "email is required", http.StatusBadRequest)
		return
	}

	if config.TTLHours <= 0 {
		config.TTLHours = adminServer.invitationDefaultTTLHours
	}

	if len(config.Roles) == 0 {
		config.Roles = []string{user.RoleUser}
	}

	// Validate roles
	for _, role := range config.Roles {
		if !user.IsValidRole(role) {
			http.Error(w, fmt.Sprintf("invalid role: %s", role), http.StatusBadRequest)
			return
		}
	}

	// Scope the invitation to the caller's account. Only super admins may
	// invite into another account by supplying account_id; for every other
	// caller a client-supplied account_id is ignored, preventing a tenant
	// admin from minting an administrator invitation into another tenant.
	targetAccountID := adminServer.resolveTargetAccountID(r, config.AccountID)
	if targetAccountID != accountID {
		exists, err := adminServer.st.AccountExists(targetAccountID)
		if err != nil {
			adminServer.Logger.ErrorE().Err(err).Msg("create invitation: error reading account")
			http.Error(w, server.InternalServerError, http.StatusInternalServerError)
			return
		}
		if !exists {
			writeErrorJSON(w, http.StatusNotFound, "account not found")
			return
		}
	}
	if adminServer.st.isHostAccount(targetAccountID) {
		writeErrorJSON(w, http.StatusBadRequest, "this account takes no user")
		return
	}

	inv, err := user.NewInvitation(&config, targetAccountID, userID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("create invitation: error creating invitation")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	if err := adminServer.st.PutInvitation(inv); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("create invitation: error storing invitation")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("invitationID", inv.ID).Str("email", inv.Email).Str("accountID", accountID).Msg("invitation created")

	// Look up inviter email best-effort; not fatal if it's unavailable.
	inviterEmail := ""
	if u, err := adminServer.st.GetUserByPublicKey(accountID, userID); err == nil && u != nil {
		inviterEmail = u.Email
	}

	// Send the invitation email asynchronously so an SMTP hiccup doesn't
	// fail the API call. The invitation is already persisted; the inviter
	// can fall back to copying the link from the UI.
	go func(inv *user.Invitation, inviterEmail string) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := adminServer.emailSender.SendInvitation(ctx, inv, inviterEmail); err != nil {
			adminServer.Logger.ErrorE().Str("invitationID", inv.ID).Str("email", inv.Email).Err(err).Msg("send invitation email failed")
		}
	}(inv, inviterEmail)

	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(inv)
}

// GET /api/v1/invitations
// List invitations for the current account (or a target account via ?account_id=)
func (adminServer *AdminServer) GetInvitations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	accountID := AccountIDFromContext(r.Context())
	if accountID == "" {
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}

	// Only super admins may query invitations for another account; for every
	// other caller a client-supplied account_id is ignored so invitation
	// tokens for other tenants are never disclosed.
	targetAccountID := adminServer.resolveTargetAccountID(r, r.URL.Query().Get("account_id"))

	invitations, err := adminServer.st.GetInvitationsByAccount(targetAccountID)
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("get invitations: error")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	// Mark expired invitations
	for _, inv := range invitations {
		if inv.IsPending() && inv.IsExpired() {
			inv.Status = user.InvitationExpired
		}
	}

	// Newest first. See writeList for paging.
	writeList(w, r, invitations, func(a, b *user.Invitation) bool {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return a.ID < b.ID
	})
}

// Invitation tokens stay out of paths: POST /api/v1/invitations/lookup and
// /redeem take the token in the body. The routes that held it in the path,
// GET /api/v1/invitations/{invitation} and POST .../{invitation}/accept,
// answer 410 since v0.40.0 and name their template in the access line
// instead of the path (logger.LogPath).

const (
	invitationLookupLimit = 1 << 10
	invitationRedeemLimit = 10 << 10
	invitationPathLog     = "/api/v1/invitations/{invitation}"
	invitationAcceptLog   = "/api/v1/invitations/{invitation}/accept"
)

// publicInvitation is what anyone holding an invitation's token may read
// of it: no token.
func (adminServer *AdminServer) publicInvitation(inv *user.Invitation) map[string]any {
	if inv.IsPending() && inv.IsExpired() {
		inv.Status = user.InvitationExpired
	}
	accountName := ""
	if account, err := adminServer.st.GetAccountByID(inv.AccountID); err == nil {
		accountName = account.Name
	}
	inviterName := ""
	if inviter, err := adminServer.st.GetUserByID(inv.AccountID, inv.InvitedBy); err == nil {
		inviterName = fmt.Sprintf("%s %s", inviter.FirstName, inviter.LastName)
	}
	return map[string]any{
		"id":              inv.ID,
		"account_id":      inv.AccountID,
		"account_name":    accountName,
		"invited_by_name": inviterName,
		"email":           inv.Email,
		"roles":           inv.Roles,
		"status":          inv.Status,
		"expires_at":      inv.ExpiresAt,
	}
}

// lookupInvitation answers an invitation's public view by its token.
func (adminServer *AdminServer) lookupInvitation(w http.ResponseWriter, token string) {
	w.Header().Set("Content-Type", "application/json")
	if token == "" {
		http.Error(w, "token is required", http.StatusBadRequest)
		return
	}
	inv, err := adminServer.st.GetInvitationByToken(token)
	if err != nil {
		http.Error(w, "invitation not found", http.StatusNotFound)
		return
	}
	json.NewEncoder(w).Encode(adminServer.publicInvitation(inv))
}

// LookupInvitation serves POST /api/v1/invitations/lookup (public):
// {"token"} in the body.
func (adminServer *AdminServer) LookupInvitation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, invitationLookupLimit))
	if err != nil || json.Unmarshal(body, &req) != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	adminServer.lookupInvitation(w, req.Token)
}

// GetInvitationByToken serves the retired GET
// /api/v1/invitations/{invitation}: 410, naming the lookup that replaced it.
// It reads nothing and names its template in the access line.
func (adminServer *AdminServer) GetInvitationByToken(w http.ResponseWriter, r *http.Request) {
	logger.LogPath(r, invitationPathLog)
	writeErrorJSON(w, http.StatusGone, "moved to POST /api/v1/invitations/lookup")
}

// invitationRedemption is the body of a redemption. The token is read
// only from the body of POST /api/v1/invitations/redeem.
type invitationRedemption struct {
	Token     string `json:"token"`
	Email     string `json:"email"`
	Password  string `json:"password"`
	FirstName string `json:"firstname"`
	LastName  string `json:"lastname"`
}

// RedeemInvitation serves POST /api/v1/invitations/redeem (public): the
// token and the new user's details in the body, at most 10 KiB.
func (adminServer *AdminServer) RedeemInvitation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var req invitationRedemption
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, invitationRedeemLimit))
	if err != nil || json.Unmarshal(body, &req) != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Token == "" {
		http.Error(w, "token is required", http.StatusBadRequest)
		return
	}
	adminServer.redeemInvitation(w, r, req)
}

// AcceptInvitation serves the retired POST
// /api/v1/invitations/{invitation}/accept: 410, naming the redemption that
// replaced it. It reads neither the token nor the body and names its
// template in the access line.
func (adminServer *AdminServer) AcceptInvitation(w http.ResponseWriter, r *http.Request) {
	logger.LogPath(r, invitationAcceptLog)
	writeErrorJSON(w, http.StatusGone, "moved to POST /api/v1/invitations/redeem")
}

// redeemInvitation creates the invited user, marks the invitation accepted
// and answers the new session.
func (adminServer *AdminServer) redeemInvitation(w http.ResponseWriter, r *http.Request, req invitationRedemption) {
	inv, err := adminServer.st.GetInvitationByToken(req.Token)
	if err != nil {
		http.Error(w, "invitation not found", http.StatusNotFound)
		return
	}

	if !inv.CanBeAccepted() {
		status := "expired"
		if inv.Status != user.InvitationPending {
			status = string(inv.Status)
		}
		http.Error(w, fmt.Sprintf("invitation cannot be accepted: %s", status), http.StatusBadRequest)
		return
	}

	if req.Email == "" {
		req.Email = inv.Email
	}

	if req.Password == "" {
		http.Error(w, "password is required", http.StatusBadRequest)
		return
	}

	// Check if user already exists in this account
	userID := fmt.Sprintf("%v:%v", inv.AccountID, req.Email)
	existingUser, _ := adminServer.st.GetUserByID(inv.AccountID, userID)
	if existingUser != nil && existingUser.ID != "" {
		http.Error(w, "user already exists in this account", http.StatusConflict)
		return
	}

	u, err := adminServer.st.NewUser(&user.UserConfig{
		Email:     req.Email,
		FirstName: req.FirstName,
		LastName:  req.LastName,
		Password:  req.Password,
		Roles:     inv.Roles,
		AccountID: inv.AccountID,
	})
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("accept invitation: error creating user")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	inv.Accept(u.ID)
	if err := adminServer.st.UpdateInvitation(inv); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("accept invitation: error updating invitation")
	}

	response, err := adminServer.issueSession(u, r, false, "")
	if adminServer.refuseSignInOver(w, u, err) {
		return
	}
	if err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("accept invitation: error creating response")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("invitationID", inv.ID).Str("userID", u.ID).Msg("invitation accepted")

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(response)
}

// RevokeInvitation serves DELETE /api/v1/invitations/{invitation}: revokes
// the invitation of the caller's account (for a super administrator the one
// ?account_id= names, as the list) whose id is {invitation}. A value that is
// no such id answers 404; it is never tried as a token.
func (adminServer *AdminServer) RevokeInvitation(w http.ResponseWriter, r *http.Request) {
	requested := r.URL.Query().Get("account_id")
	logger.LogPath(r, invitationPathLog)
	w.Header().Set("Content-Type", "application/json")

	if AccountIDFromContext(r.Context()) == "" {
		http.Error(w, server.Unauthorized, http.StatusUnauthorized)
		return
	}
	accountID := adminServer.resolveTargetAccountID(r, requested)
	inv, err := adminServer.st.GetInvitationByID(accountID, mux.Vars(r)["invitation"])
	if err != nil {
		http.Error(w, "invitation not found", http.StatusNotFound)
		return
	}

	inv.Revoke()
	if err := adminServer.st.UpdateInvitation(inv); err != nil {
		adminServer.Logger.ErrorE().Err(err).Msg("revoke invitation: error updating invitation")
		http.Error(w, server.InternalServerError, http.StatusInternalServerError)
		return
	}

	adminServer.Logger.InfoE().Str("invitationID", inv.ID).Msg("invitation revoked")

	w.WriteHeader(http.StatusNoContent)
}
