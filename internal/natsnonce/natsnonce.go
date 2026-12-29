// Package natsnonce signs what a NATS server sends to be signed at a
// connect, and nothing else.
//
// The key that proves an identity to a NATS server proves it elsewhere too:
// it signs the renewal of the identity's own credentials
// (client.RenewProofMessage), and a product may sign its requests with it.
// The server chooses the bytes of its nonce, so a client that signed
// whatever it is sent would sign any of those for it.
package natsnonce

import (
	"errors"

	"github.com/nats-io/nkeys"
)

var errNoNonce = errors.New("the server's nonce is not one of NATS: not signed")

// Sign signs a server's nonce. A NATS server sends random bytes in base64;
// anything with another character in it is refused. Every message the
// platform signs with an identity's key has one, a colon.
func Sign(kp nkeys.KeyPair, nonce []byte) ([]byte, error) {
	for _, c := range nonce {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '+', c == '/', c == '=':
		default:
			return nil, errNoNonce
		}
	}
	return kp.Sign(nonce)
}
