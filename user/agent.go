package user

import (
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
	// Permissions restricts the NATS subjects the agent may use (nil
	// means unrestricted).
	Permissions *NATSPermissions `json:"permissions,omitempty"`
}

type Agent struct {
	UserBase
	HostID   string `json:"host_id"`
	Hostname string `json:"hostname"`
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
