package admin

import (
	"cmp"
	"errors"
	"slices"
	"time"

	"github.com/bboxsys/platform/ai/usage"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/user"
	"github.com/dgraph-io/badger/v4"
	"github.com/nats-io/nats.go"
)

// identityLookup is what the log and the usage collector ask of the admin's
// Store: whether a public key is an identity's of the account, and of which
// kind.
type identityLookup interface {
	hasIdentity(accountID, publicKey string, kinds ...string) (bool, error)
}

// hasIdentity reports whether an identity of one of the kinds
// (IdentityKindService, IdentityKindAgent, IdentityKindUser), looked for in
// their order, has the public key in the account.
func (s *Store) hasIdentity(accountID, publicKey string, kinds ...string) (bool, error) {
	if accountID == "" || publicKey == "" {
		return false, nil
	}
	for _, kind := range kinds {
		var id user.UserBase
		err := s.findScopedSealed(accountID, kind, fieldIs("publicKey", publicKey), &id)
		if err != nil && !errors.Is(err, badger.ErrKeyNotFound) {
			return false, err
		}
		if err == nil && id.PublicKey == publicKey {
			return true, nil
		}
	}
	return false, nil
}

// collectMsg stores one message of NATS that arrived in the account. The key
// that ends its subject must be its sender's (senderProved): a message under
// another's key is dropped with the reason sender, before it costs that
// identity anything of its rate. handleAIUsageMessage does the rest.
func (s *AIUsageStore) collectMsg(accountID string, msg *nats.Msg) error {
	if len(msg.Data) <= maxCollectedUsageBytes {
		kind := collectKindUsage
		_, sender, ok := parseCollectSubject(msg.Subject, usage.SubjectPrefix+".usage")
		if !ok {
			kind = collectKindHeartbeat
			_, sender, ok = parseCollectSubject(msg.Subject, usage.SubjectPrefix+".heartbeat")
		}
		if ok && !s.senderProved(accountID, sender, msg) {
			return s.gate.drop(accountID, sender, kind, dropSender)
		}
	}
	return s.handleAIUsageMessage(accountID, msg.Subject, msg.Data)
}

// senderProved reports whether the message is taken as the sender's whose key
// its subject names. NATS binds that key to the sender only where the JWT has
// a publish allow list, and does not say whether it had one. So the message
// is signed with the sender's own key (messenger.SenderMsg), and the key is
// one of an identity on record in the account.
//
// An agent of a version that does not sign is taken without, since its JWT
// binds it and agents are raised after the hub, until the agent has signed a
// message to this process, and never when the host asks every agent for a
// signature (RequireAgentSignatures). A service or a user always signs.
//
// A store without an admin server knows no identities and asks for nothing.
func (s *AIUsageStore) senderProved(accountID, sender string, msg *nats.Msg) bool {
	if s.senders == nil {
		return true
	}
	key := identityKey{accountID, sender}
	if !messenger.SenderSigned(msg) {
		s.signingMu.Lock()
		_, signs := s.signing[key]
		s.signingMu.Unlock()
		if signs {
			return false
		}
		if agent, err := s.senders.hasIdentity(accountID, sender, IdentityKindAgent); !agent || err != nil {
			return false
		}
		counted := !s.agentsSign.Load()
		s.noteUnsigned(key, counted)
		return counted
	}
	if !messenger.VerifySender(msg, sender) {
		return false
	}
	if known, err := s.senders.hasIdentity(accountID, sender, IdentityKindService, IdentityKindUser); known || err != nil {
		return known
	}
	if agent, err := s.senders.hasIdentity(accountID, sender, IdentityKindAgent); !agent || err != nil {
		return false
	}
	s.signingMu.Lock()
	defer s.signingMu.Unlock()
	if s.signing == nil {
		s.signing = map[identityKey]struct{}{}
	}
	s.signing[key] = struct{}{}
	delete(s.unsigned, key)
	return true
}

// RequireAgentSignatures sets whether a usage record or heartbeat over NATS
// under an agent's key is taken only with the agent's signature, the first
// one too. Off, the default, an agent that has not signed a message to this
// process is taken without. A host turns it on, before the collectors start,
// once no agent that reports usage is of a version before v0.70.0:
// UnsignedAgents names those that are. What comes over HTTPS is not signed
// and is taken as before.
func (s *AIUsageStore) RequireAgentSignatures(on bool) { s.agentsSign.Store(on) }

// UnsignedAgent is an agent whose usage comes over NATS without its
// signature.
type UnsignedAgent struct {
	AccountID string `json:"account_id"`
	PublicKey string `json:"public_key"`
	// LastSeen is when the last such message came.
	LastSeen time.Time `json:"last_seen"`
}

// UnsignedAgents lists the agents on record under whose key a usage message
// came over NATS without a signature since this process started, and which
// have signed none, by account and key: the ones whose usage
// RequireAgentSignatures keeps from being counted, listed whether it is on or
// off. An agent that reports sends a heartbeat every minute; one that has
// been away since the start, or reports no usage over NATS, is not in the
// list.
func (s *AIUsageStore) UnsignedAgents() ([]UnsignedAgent, error) {
	s.signingMu.Lock()
	heard := make([]UnsignedAgent, 0, len(s.unsigned))
	for k, at := range s.unsigned {
		heard = append(heard, UnsignedAgent{AccountID: k.accountID, PublicKey: k.publicKey, LastSeen: at})
	}
	s.signingMu.Unlock()
	out := make([]UnsignedAgent, 0, len(heard))
	for _, a := range heard {
		paired, err := s.senders.hasIdentity(a.AccountID, a.PublicKey, IdentityKindAgent)
		if err != nil {
			return nil, err
		}
		if paired {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b UnsignedAgent) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.PublicKey, b.PublicKey))
	})
	return out, nil
}

// noteUnsigned keeps that a message came under the agent's key without its
// signature. The first of an agent is one line of the log.
func (s *AIUsageStore) noteUnsigned(key identityKey, counted bool) {
	s.signingMu.Lock()
	_, known := s.unsigned[key]
	if s.unsigned == nil {
		s.unsigned = map[identityKey]time.Time{}
	}
	s.unsigned[key] = s.now()
	s.signingMu.Unlock()
	if !known && s.log != nil {
		s.log.InfoE().Str("account", key.accountID).Str("sender", key.publicKey).Bool("counted", counted).
			Msg("ai usage: an agent reports without a signature")
	}
}

// heardUnsigned reports whether the key is of UnsignedAgents, on record or
// not.
func (s *AIUsageStore) heardUnsigned(key identityKey) bool {
	s.signingMu.Lock()
	defer s.signingMu.Unlock()
	_, ok := s.unsigned[key]
	return ok
}
