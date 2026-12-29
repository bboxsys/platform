package user

import (
	"encoding/json"
	"time"

	"github.com/bboxsys/platform/pki"
	"github.com/nats-io/nkeys"
)

type AgentConfiguration struct {
	AccountID string `json:"account_id"`
	HostID    string `json:"host_id"`

	// NATS
	JWT  string `json:"jwt"`
	Seed string `json:"seed"`

	// TLS
	Certificate pki.Certificate `json:"certificate"`
	PrivateKey  pki.PrivateKey  `json:"private_key"`
	CA          pki.Certificate `json:"ca"`

	ControllerURL string `json:"controller_url"`

	// Pairing and sign-in (docs/AGENT_PAIRING_AND_SECRETS.md).
	Name         string      `json:"name,omitempty"`
	Kind         string      `json:"kind,omitempty"`
	AdminURL     string      `json:"admin_url,omitempty"`
	Transports   []Transport `json:"transports,omitempty"`
	JWTExpiresAt time.Time   `json:"jwt_expires_at,omitzero"`
	Secrets      []string    `json:"secrets,omitempty"`
}

// Transport kinds.
const (
	TransportNATS      = "nats"
	TransportWebsocket = "websocket"
	TransportHTTPS     = "https"
)

// Transport is one way from an agent to the control plane.
type Transport struct {
	Kind           string `json:"kind"`
	URL            string `json:"url"`
	ServerName     string `json:"server_name,omitempty"`
	HandshakeFirst bool   `json:"handshake_first,omitempty"`
}

type AgentConfigurationOptions struct {
	AccountID string `json:"account_id"`
	HostID    string `json:"host_id"`
	Hostname  string `json:"hostname"`
	// Roles grants the agent application roles so its JWT passes the same
	// role gates a user with those roles would (none by default).
	Roles []string `json:"roles,omitempty"`
	// Permissions are the NATS subjects the agent may use beyond its own.
	// Nil is its own subjects and the calls of the API alone, never
	// everything (AgentSessionPermissionsFor).
	Permissions *NATSPermissions `json:"permissions,omitempty"`
}

type Agent struct {
	UserBase
	HostID   string `json:"host_id"`
	Hostname string `json:"hostname"`

	// Name is a DNS label, unique in the agent's account. Agents
	// registered before names existed have none.
	Name string `json:"name,omitempty"`
	// Kind is "kubernetes" or "host"; empty for an agent registered
	// through POST /api/v1/agents or /api/v1/agents/configuration.
	Kind string `json:"kind,omitempty"`
	// ManagedBy names what defines a managed agent (a BrianAgent); empty
	// for one the console or a pairing created.
	ManagedBy string `json:"managed_by,omitempty"`
	// ManagedSecrets are the secrets a managed agent may read.
	ManagedSecrets []string `json:"managed_secrets,omitempty"`
	// ManagedConfig is a managed agent's product section: a JSON object
	// the platform stores and hands back without reading it.
	ManagedConfig json.RawMessage `json:"managed_config,omitempty"`
	// ManagedConfigGeneration goes up by one each time the stored
	// ManagedConfig changes, its removal included: the first section is 1.
	// One stored before the counter existed (v0.65.0) is 0 until it changes.
	ManagedConfigGeneration int64 `json:"managed_config_generation,omitempty"`
	// SignIn is the subject a managed agent of kind kubernetes signs
	// in as (client.ManagedAgent.SignIn), unique among the managed agents.
	// Empty for every other agent, and for one stored without it.
	SignIn string `json:"sign_in,omitempty"`
	// PairedAt is when the agent first received its configuration by
	// pairing or sign-in.
	PairedAt time.Time `json:"paired_at,omitzero"`
	// FirstReportAt is when the agent first reported its status
	// (POST /api/v1/agents/me/status), written once and kept: it tells an
	// agent that sends reports from one too old to, after a start of the
	// admin, which keeps the reports themselves in memory.
	FirstReportAt time.Time `json:"first_report_at,omitzero"`
	// LastSeen is when the agent last paired, signed in, renewed, read its
	// section or a secret, or reported its status. The admin keeps it apart
	// and fills it in its lists.
	LastSeen time.Time `json:"last_seen,omitzero"`
}

// DisplayName is the agent's name, else its hostname, else its host id.
func (agent *Agent) DisplayName() string {
	switch {
	case agent.Name != "":
		return agent.Name
	case agent.Hostname != "":
		return agent.Hostname
	}
	return agent.HostID
}

func NewAgent(agentConfig *UserConfig, signingKeyPair nkeys.KeyPair) (*Agent, error) {
	agent := Agent{
		UserBase: UserBase{
			AccountID:   agentConfig.AccountID,
			Roles:       agentConfig.Roles,
			Permissions: agentConfig.Permissions,
		},
		HostID:   agentConfig.HostID,
		Hostname: agentConfig.Hostname,
	}
	err := agent.New(signingKeyPair)
	if err != nil {
		return &agent, err
	}
	return &agent, nil
}
