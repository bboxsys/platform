package host

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/supervisor"
	"github.com/bboxsys/platform/user"
)

const (
	// LogService is the service name the agent publishes its log events
	// under (sys.log.agent); the Logs page filters on it.
	LogService = "agent"
	// LogPublishMaxPerSec caps how many log events per second each of the
	// agent's loggers publishes to NATS.
	LogPublishMaxPerSec = 100
)

var (
	agentLogger *logger.Logger
)

func init() {
	agentLogger = logger.NewLogger("blackbox-agent", "agent")
}

// AgentConfig represents the configuration for the host agent.
// This includes credentials for connecting to the controller and
// optional PF (physical function) configurations for SR-IOV networking.
type AgentConfig struct {
	AccountID string `json:"account_id"`
	HostID    string `json:"host_id"`

	// NATS credentials
	JWT  string `json:"jwt"`
	Seed string `json:"seed"`

	// TLS credentials
	Certificate pki.Certificate `json:"certificate"`
	PrivateKey  pki.PrivateKey  `json:"private_key"`
	CA          pki.Certificate `json:"ca"`

	// Controller connection
	ControllerURL string `json:"controller_url"`

	// PF configurations for SR-IOV
	PfConfigs []PfConfig `json:"pf_configs"`

	// Pairing and sign-in (docs/AGENT_PAIRING_AND_SECRETS.md).
	Name         string           `json:"name,omitempty"`
	Kind         string           `json:"kind,omitempty"`
	AdminURL     string           `json:"admin_url,omitempty"`
	Transports   []user.Transport `json:"transports,omitempty"`
	JWTExpiresAt time.Time        `json:"jwt_expires_at,omitzero"`
	Secrets      []string         `json:"secrets,omitempty"`
}

// Agent represents the host agent runtime that manages
// network configurations and communicates with the controller.
type Agent struct {
	Config         *AgentConfig
	ConfigLocation string
	Supervisor     *supervisor.Supervisor
	// Messenger is the NATS connection to the controller. Start opens it
	// when the configuration carries a controller URL; it stays nil
	// otherwise. Callers attach their own loggers to it with
	// Logger.AttachPublisher(agent.Messenger, LogService, LogPublishMaxPerSec).
	Messenger *messenger.Client

	// The renewal of the JWT (renew.go): Start runs it when the
	// configuration carries jwt_expires_at.
	renewMu    sync.Mutex
	stopRenew  func()
	renewDone  chan struct{}
	renewRetry time.Duration
	// proofWithin replaces proofAloneWithin in tests.
	proofWithin time.Duration
}

// AgentConfigFromFile loads an AgentConfig from a JSON file.
func AgentConfigFromFile(filename string) (*AgentConfig, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var config AgentConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	return &config, nil
}

// NewAgent creates a new Agent instance with the given configuration.
func NewAgent(config *AgentConfig) (*Agent, error) {
	if config == nil {
		return nil, fmt.Errorf("agent config cannot be nil")
	}

	agent := &Agent{
		Config:     config,
		Supervisor: supervisor.NewSupervisor(),
	}

	return agent, nil
}

// SetConfigLocation sets the path to the configuration file.
func (a *Agent) SetConfigLocation(location string) {
	a.ConfigLocation = location
}

// ApplyPfConfigs applies the PF configurations for SR-IOV networking.
func (a *Agent) ApplyPfConfigs() {
	if a.Config == nil || len(a.Config.PfConfigs) == 0 {
		agentLogger.Info("no PF configs to apply")
		return
	}

	agentLogger.InfoE().Int("count", len(a.Config.PfConfigs)).Msg("applying PF configs")
	errs := ApplyPfConfigs(&a.Config.PfConfigs)
	if len(errs) > 0 {
		for _, err := range errs {
			agentLogger.ErrorE().Err(err).Msg("error applying PF config")
		}
	}
}

// Start begins the agent's main routines: it connects to the controller
// and starts publishing the agent's log events there. When the
// configuration carries jwt_expires_at, Start also keeps the JWT current:
// at half of its remaining lifetime the agent renews it at the admin
// server (POST /api/v1/agents/renew, with its bearer and a proof of its
// seed), moves the connection to the new one and, after a failure, tries
// again every minute. Read the current JWT with JWT.
func (a *Agent) Start() {
	agentLogger.InfoE().Str("hostID", a.Config.HostID).Msg("starting agent for host")
	a.connectController()
	a.startRenewal()
	a.Supervisor.Ready = true
}

// StartWith starts the agent on a connection its caller opened, as the
// agent command does after choosing a transport. mc may be nil: the agent
// then runs without NATS and its logs stay local. The agent closes mc in
// SignalAndWaitAllClosed. The caller keeps the JWT current: StartWith
// does not renew it.
func (a *Agent) StartWith(mc *messenger.Client) {
	agentLogger.InfoE().Str("hostID", a.Config.HostID).Msg("starting agent for host")
	if mc != nil {
		a.Messenger = mc
		agentLogger.AttachPublisher(mc, LogService, LogPublishMaxPerSec)
		supervisor.Logger().AttachPublisher(mc, LogService, LogPublishMaxPerSec)
	}
	a.Supervisor.Ready = true
}

// StartMember marks the agent started on mc (nil without NATS) as one of
// several agents of a process: it attaches none of the process-wide
// loggers, whose lines belong to the process's own agent.
func (a *Agent) StartMember(mc *messenger.Client) {
	agentLogger.InfoE().Str("hostID", a.Config.HostID).Msg("starting member agent")
	if mc != nil {
		a.Messenger = mc
	}
	a.Supervisor.Ready = true
}

// connectController opens the NATS connection with the credentials the
// admin server issued at registration and attaches a log publisher to the
// agent's loggers, so its events reach the admin server's log store under
// the agent's tenant account.
func (a *Agent) connectController() {
	if a.Config.ControllerURL == "" {
		agentLogger.Warn("no controller_url in agent configuration; logs stay local (re-register to refresh the configuration)")
		return
	}
	mc, err := messenger.NewClient(&messenger.ClientOptions{
		Application:   "blackbox-agent",
		Component:     LogService,
		ControllerURL: a.Config.ControllerURL,
		AccountID:     a.Config.AccountID,
		PrivateKey:    a.Config.PrivateKey,
		Certificate:   a.Config.Certificate,
		CA:            a.Config.CA,
		JWT:           a.Config.JWT,
		Seed:          a.Config.Seed,
		// A JWT that is renewed can expire while the admin cannot be
		// reached: the connection keeps trying, and the renewal that
		// succeeds then reconnects it (renewLoop).
		ReconnectForever: !a.Config.JWTExpiresAt.IsZero() && a.adminURL() != "",
	})
	if err != nil {
		agentLogger.ErrorE().Str("controllerURL", a.Config.ControllerURL).Err(err).Msg("controller: connect failed; logs stay local")
		return
	}
	a.Messenger = mc
	agentLogger.AttachPublisher(mc, LogService, LogPublishMaxPerSec)
	supervisor.Logger().AttachPublisher(mc, LogService, LogPublishMaxPerSec)
	agentLogger.InfoE().Str("controllerURL", a.Config.ControllerURL).Str("accountID", a.Config.AccountID).Msg("controller: connected; publishing agent logs")
}

// SignalAndWaitAllClosed signals all routines to close, waits for them, and
// then closes the controller connection.
func (a *Agent) SignalAndWaitAllClosed() {
	agentLogger.Info("signaling all agent routines to close")
	a.stopRenewal()
	a.Supervisor.SignalAllClose()
	a.Supervisor.WaitAllClose()
	if a.Messenger != nil {
		a.Messenger.Close()
		a.Messenger = nil
	}
}
