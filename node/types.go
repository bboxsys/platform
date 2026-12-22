// Package node is a node's side of docs/NODES.md: pairing with a hub, the
// saved configuration, the leaf remote that binds one local account, and
// the status publisher. The hub's side is in admin.
package node

import (
	"time"

	"github.com/bboxsys/platform/pki"
)

// TokenPrefix starts every node pairing token.
const TokenPrefix = "bbn1."

// Subject is the one subject a node publishes on the hub:
// node.{name}.status.
func Subject(name string) string { return "node." + name + ".status" }

// Config is what pairing answers and what a node keeps (mode 0600). It
// holds the node's seed and private key: never logged.
type Config struct {
	Name         string          `json:"name"`
	AccountID    string          `json:"account_id"`
	JWT          string          `json:"jwt"`
	Seed         string          `json:"seed"`
	Certificate  pki.Certificate `json:"certificate"`
	PrivateKey   pki.PrivateKey  `json:"private_key"`
	CA           pki.Certificate `json:"ca"`
	LeafURLs     []string        `json:"leaf_urls"`
	JWTExpiresAt time.Time       `json:"jwt_expires_at"`
}

// Status is what a node publishes on Subject(name). The platform knows
// nothing of a product's totals.
type Status struct {
	Node      string           `json:"node"`
	Version   string           `json:"version"`
	At        time.Time        `json:"at"`
	StartedAt time.Time        `json:"started_at"`
	Interval  string           `json:"interval"`
	Services  []ServiceState   `json:"services"`
	Totals    map[string]int64 `json:"totals"`
	// ConsoleURL is where a person opens the node's own console, when it
	// has an address others reach: https, no more than MaxConsoleURL.
	ConsoleURL string `json:"console_url,omitempty"`
}

// ServiceState is one service of a node and whether it is ready.
type ServiceState struct {
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// MaxStatusBytes bounds a status message; a larger one is dropped.
const MaxStatusBytes = 16 << 10

// MaxConsoleURL bounds Status.ConsoleURL, in bytes.
const MaxConsoleURL = 300

// MaxTotals bounds the number of totals in a status.
const MaxTotals = 32
