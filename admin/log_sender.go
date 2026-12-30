package admin

import (
	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/messenger"
	"github.com/nats-io/nats.go"
)

// logForgedLimits bound the checks of signatures that prove nothing: 500 a
// second under one key and 1,000 a second in an account. A check costs about
// as much as the store of a line. Past either, a signed line under the key,
// or in the account, is dropped unread until the bucket has a token again.
var logForgedLimits = collectLimits{senderRate: 500, senderBurst: 500, accountRate: 1000, accountBurst: 1000}

// collectMsg stores one log line of NATS that arrived in the account. A line
// that is not from the identity whose key ends its subject, as far as the
// store can tell (senderRefusal), is dropped before it costs that identity
// anything of its rate. Collect does the rest.
func (ls *LogStore) collectMsg(accountID string, msg *nats.Msg) error {
	if _, sender, ok := parseCollectSubject(msg.Subject, logentry.NATSSubjectPrefix); ok && len(msg.Data) <= maxCollectedLogBytes {
		if reason := ls.senderRefusal(accountID, sender, msg); reason != "" {
			return ls.gate.drop(accountID, sender, collectKindLog, reason)
		}
	}
	return ls.Collect(accountID, msg.Subject, msg.Data)
}

// senderRefusal is why the message is not taken as the sender's whose key
// its subject names, "" when it is. NATS binds that key to the sender only
// where the JWT has a publish allow list, and does not say whether it had
// one, so a logger's client signs its lines (messenger.SenderMsg):
//
//   - a signed line is taken when that key signed it;
//   - a line without a signature is taken until the key's identity has
//     signed one to this process, so that agents and services of a version
//     that does not sign are collected as before.
//
// A line over the rate of a sender that has signed, which Collect would drop,
// is dropped before its signature is checked. The first signature is checked
// whatever the rate, so that unsigned lines under a key cannot keep its
// identity from being known to sign.
func (ls *LogStore) senderRefusal(accountID, sender string, msg *nats.Msg) string {
	key := identityKey{accountID, sender}
	ls.signingMu.Lock()
	_, signs := ls.signing[key]
	ls.signingMu.Unlock()
	if !messenger.SenderSigned(msg) {
		if signs {
			return dropSender
		}
		return ""
	}
	now := ls.now()
	if signs && !ls.gate.open(accountID, sender, now) || !ls.forged.open(accountID, sender, now) {
		return dropRate
	}
	if !messenger.VerifySender(msg, sender) {
		ls.forged.allow(accountID, sender, now)
		return dropSender
	}
	if signs || ls.senders == nil {
		return ""
	}
	// Only an identity on record is remembered, so that what is kept is
	// bounded by them. A key of nobody is taken as it is without a
	// signature, and its look-ups are bounded as failed checks are.
	known, err := ls.senders.hasIdentity(accountID, sender, IdentityKindService, IdentityKindAgent, IdentityKindUser)
	if err != nil {
		return ""
	}
	if !known {
		ls.forged.allow(accountID, sender, now)
		return ""
	}
	ls.signingMu.Lock()
	defer ls.signingMu.Unlock()
	if ls.signing == nil {
		ls.signing = map[identityKey]struct{}{}
	}
	ls.signing[key] = struct{}{}
	return ""
}
