package admin

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin/client"
	"github.com/bboxsys/platform/messenger"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestANATSServerGetsNoRenewalSigned: a NATS server chooses what its client
// signs at a connect, and the same key signs the renewal of a service
// process and of an agent. One that sends a renewal's proof as its nonce gets
// no signature, by which it would hold the credentials of whoever connects
// to it.
func TestANATSServerGetsNoRenewalSigned(t *testing.T) {
	f := newProcessFixture(t)
	gate := f.pair(t, "gate").Services[0]
	certificates := httptest.NewTLSServer(http.NotFoundHandler())
	defer certificates.Close()
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certificates.TLS.Certificates})
	require.NoError(t, err)
	defer l.Close()
	nonces := make(chan string)
	signed := make(chan string, 1)
	go func() {
		for nonce := range nonces {
			c, err := l.Accept()
			if err != nil {
				return
			}
			fmt.Fprintf(c, "INFO {\"server_id\":\"x\",\"version\":\"2.10.0\",\"proto\":1,\"max_payload\":1048576,\"tls_required\":true,\"auth_required\":true,\"nonce\":%q}\r\n", nonce)
			line, _ := bufio.NewReader(c).ReadString('\n')
			_ = c.Close()
			var connect struct {
				Sig string `json:"sig"`
			}
			_ = json.Unmarshal([]byte(strings.TrimPrefix(strings.TrimSpace(line), "CONNECT ")), &connect)
			signed <- connect.Sig
		}
	}()
	defer close(nonces)
	connect := func(nonce string) string {
		t.Helper()
		nonces <- nonce
		_, err := messenger.Dial(&messenger.ClientOptions{
			ControllerURL: "tls://" + l.Addr().String(), JWT: gate.JWT, Seed: gate.Seed, HandshakeFirst: true,
			CA: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificates.Certificate().Raw}),
		})
		require.Error(t, err)
		select {
		case sig := <-signed:
			return sig
		case <-time.After(nats.DefaultTimeout + 5*time.Second):
			t.Fatal("the client did not leave")
			return ""
		}
	}
	require.NotEmpty(t, connect("dGVzdC1ub25jZS0"), "a nonce is signed")
	at := time.Now().UTC().Format(time.RFC3339Nano)
	signature := connect(string(client.RenewProofMessage(gate.PublicKey, at)))
	assert.Empty(t, signature)
	r := f.do(t, "", gate.AccountID, "POST", serviceRenewPath, client.ServiceRenewRequest{RenewProof: client.RenewProof{PublicKey: gate.PublicKey, At: at, Signature: signature}})
	assert.Equal(t, http.StatusUnauthorized, r.status, "what the server was sent renews nothing")
}
