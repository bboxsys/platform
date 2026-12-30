package admin

import (
	"errors"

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
// message to this process. A service or a user always signs.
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
		agent, err := s.senders.hasIdentity(accountID, sender, IdentityKindAgent)
		return agent && err == nil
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
	return true
}
