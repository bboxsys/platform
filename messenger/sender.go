package messenger

import (
	"encoding/base64"
	"errors"
	"strings"

	"github.com/bboxsys/platform/logentry"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// SenderSignatureHeader carries the sender's signature of a message whose
// subject ends in the sender's public key (SenderMsg). NATS tells a
// subscriber nothing about who published, so the subject alone is the
// publisher's word.
const SenderSignatureHeader = "X-Sender-Signature"

// signedPrefixes are the prefixes of the subjects PublishRaw signs: the AI
// usage records and heartbeats (package ai/usage) and the log lines (package
// logentry).
var signedPrefixes = [...]string{"sys.ai.", logentry.NATSSubjectPrefix + "."}

var errSenderSeed = errors.New("messenger: no key to sign the message with")

// senderMessage is what is signed: the subject, which names the kind, the
// instance and the key, and the data. No other message the platform signs
// begins so, and the colon keeps it from being a server's nonce (package
// natsnonce).
func senderMessage(subject string, data []byte) []byte {
	return append([]byte("sender-v1:"+subject+"\n"), data...)
}

// SenderMsg is data as a message on subject, signed with the seed of the
// identity whose public key ends the subject. PublishRaw sends usage records,
// heartbeats and log lines so; a publisher that is no Client uses SenderMsg.
func SenderMsg(seed, subject string, data []byte) (*nats.Msg, error) {
	kp, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return nil, errSenderSeed
	}
	defer kp.Wipe()
	sig, err := kp.Sign(senderMessage(subject, data))
	if err != nil {
		return nil, errSenderSeed
	}
	msg := nats.NewMsg(subject)
	msg.Data = data
	msg.Header.Set(SenderSignatureHeader, base64.RawURLEncoding.EncodeToString(sig))
	return msg, nil
}

// SenderSigned reports whether the message carries a signature at all.
func SenderSigned(msg *nats.Msg) bool { return msg.Header.Get(SenderSignatureHeader) != "" }

// VerifySender reports whether the message was signed, as it is, by the
// identity with the public key.
func VerifySender(msg *nats.Msg, publicKey string) bool {
	sig, err := base64.RawURLEncoding.DecodeString(msg.Header.Get(SenderSignatureHeader))
	if err != nil || len(sig) == 0 {
		return false
	}
	kp, err := nkeys.FromPublicKey(publicKey)
	if err != nil {
		return false
	}
	return kp.Verify(senderMessage(msg.Subject, msg.Data), sig) == nil
}

// signs reports whether PublishRaw signs what it publishes on subject.
func (mc *Client) signs(subject string) bool {
	if mc.o == nil || mc.o.Seed == "" {
		return false
	}
	for _, p := range signedPrefixes {
		if strings.HasPrefix(subject, p) {
			return true
		}
	}
	return false
}
