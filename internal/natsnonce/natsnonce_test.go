package natsnonce_test

import (
	"testing"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/internal/natsnonce"
	"github.com/nats-io/nkeys"
)

func TestOnlyANonceIsSigned(t *testing.T) {
	kp, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	key, err := kp.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, nonce := range []string{"dGVzdC1ub25jZS0", "Zm9v_-8", "Zm9v+/8="} {
		sig, err := natsnonce.Sign(kp, []byte(nonce))
		if err != nil || kp.Verify([]byte(nonce), sig) != nil {
			t.Errorf("%q: not signed: %v", nonce, err)
		}
	}
	for _, message := range []string{string(client.RenewProofMessage(key, "2026-01-02T03:04:05Z")), "renew:", "GET /api/v1/x", "a\nb"} {
		if sig, err := natsnonce.Sign(kp, []byte(message)); err == nil || sig != nil {
			t.Errorf("%q was signed", message)
		}
	}
}
