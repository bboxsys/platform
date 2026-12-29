package admin

import (
	"errors"
	"fmt"
	"slices"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/user"
	"github.com/dgraph-io/badger/v4"
)

// The capabilities of service identities (docs/INSTALLATION.md): what the
// host named, in memory alone. setProcessIdentities is the one way in, and
// SetServiceProcesses its one caller: no route reaches it, no record and no
// token holds a capability, and nothing here writes to the store.

var _ client.CapabilityLookup = (*Store)(nil)

// processIdentity is one service identity of a process the host named.
type processIdentity struct {
	// Process and Kind are the ServiceProcess's.
	Process, Kind string
	AccountID     string
	// Service is the service user's name, PublicKey its key when the set
	// was made: an identity deleted and made again under the name is
	// another one, with no capability until the host names it again.
	Service, PublicKey string
	Capabilities       []string
	Permissions        *user.NATSPermissions
}

// clone is a copy that shares nothing with p.
func (p processIdentity) clone() processIdentity {
	p.Capabilities = slices.Clone(p.Capabilities)
	p.Permissions = clonePermissions(p.Permissions)
	return p
}

type identityKey struct{ accountID, publicKey string }

// processSet is the set, by account and public key. It never changes once
// it is stored: the next one replaces it whole.
type processSet struct {
	byKey map[identityKey]processIdentity
}

// setProcessIdentities replaces the set. Every entry must be a service on
// record in its account under its name, with well-formed capabilities, and
// in one process alone. An error names the process and what is wrong; the
// set before stands.
func (s *Store) setProcessIdentities(list []processIdentity) error {
	set := &processSet{byKey: make(map[identityKey]processIdentity, len(list))}
	for _, p := range list {
		if p.AccountID == "" || p.PublicKey == "" || p.Service == "" {
			return fmt.Errorf("service process %q: an identity needs its account, name and public key", p.Process)
		}
		for _, c := range p.Capabilities {
			if !client.ValidCapability(c) {
				return fmt.Errorf("service process %q: service %q: %q names no capability", p.Process, p.Service, c)
			}
		}
		svc, err := s.serviceByPublicKey(p.AccountID, p.PublicKey)
		if err != nil {
			return fmt.Errorf("service process %q: service %q could not be read", p.Process, p.Service)
		}
		if svc == nil || svc.Name != p.Service {
			return fmt.Errorf("service process %q: %q is no service of the account", p.Process, p.Service)
		}
		key := identityKey{p.AccountID, p.PublicKey}
		if other, ok := set.byKey[key]; ok {
			return fmt.Errorf("service process %q: service %q is in process %q already", p.Process, p.Service, other.Process)
		}
		p = p.clone()
		slices.Sort(p.Capabilities)
		p.Capabilities = slices.Compact(p.Capabilities)
		set.byKey[key] = p
	}
	s.processes.Store(set)
	return nil
}

// processIdentity finds what the host named for a service identity. ok is
// false for an identity in no process. It says nothing of whether the
// identity is still on record: who answers a request asks the bearer check
// for that, or serviceByPublicKey.
func (s *Store) processIdentity(accountID, publicKey string) (processIdentity, bool) {
	set := s.processes.Load()
	if set == nil {
		return processIdentity{}, false
	}
	p, ok := set.byKey[identityKey{accountID, publicKey}]
	return p.clone(), ok
}

// processIdentities lists the set, in no order.
func (s *Store) processIdentities() []processIdentity {
	set := s.processes.Load()
	if set == nil {
		return nil
	}
	out := make([]processIdentity, 0, len(set.byKey))
	for _, p := range set.byKey {
		out = append(out, p.clone())
	}
	return out
}

// capabilityHeld reports whether an identity of the set holds the capability.
// Before the host has named a set at this start it is true once it named any
// at an earlier one: who holds what is not known yet, and may be somebody.
func (s *Store) capabilityHeld(capability string) bool {
	set := s.processes.Load()
	if set == nil {
		return s.namedAny != nil && s.namedAny()
	}
	for _, p := range set.byKey {
		if slices.Contains(p.Capabilities, capability) {
			return true
		}
	}
	return false
}

// serviceByPublicKey finds a service on record by its key, nil when no
// service of the account has it.
func (s *Store) serviceByPublicKey(accountID, publicKey string) (*user.Service, error) {
	if accountID == "" || publicKey == "" {
		return nil, nil
	}
	var svc user.Service
	err := s.findScopedSealed(accountID, "service", fieldIs("publicKey", publicKey), &svc)
	if err != nil && !errors.Is(err, badger.ErrKeyNotFound) {
		return nil, err
	}
	if err != nil || svc.PublicKey != publicKey {
		return nil, nil
	}
	return &svc, nil
}

// HasCapability reports whether a service identity holds a capability: the
// host named it for that key in that account, and the key is a service's on
// record now. An agent, a user and an identity not on record never hold one.
// An error wraps client.ErrIdentitiesUnavailable. It is also the answer for
// an identity the host named at an earlier start, until it has named a set
// at this one: what it holds is not known yet, and a refusal would tell a
// process that it has lost its place. Every other identity holds nothing,
// whether or not a set is ever named.
func (s *Store) HasCapability(accountID, publicKey, capability string) (bool, error) {
	set := s.processes.Load()
	if set == nil {
		if publicKey != "" && s.namedBefore != nil && s.namedBefore(publicKey) {
			return false, fmt.Errorf("%w: the service processes are not named yet", client.ErrIdentitiesUnavailable)
		}
		return false, nil
	}
	p, ok := set.byKey[identityKey{accountID, publicKey}]
	if !ok || !slices.Contains(p.Capabilities, capability) {
		return false, nil
	}
	svc, err := s.serviceByPublicKey(accountID, publicKey)
	if err != nil {
		return false, fmt.Errorf("%w: the service could not be read", client.ErrIdentitiesUnavailable)
	}
	return svc != nil && svc.Name == p.Service, nil
}
