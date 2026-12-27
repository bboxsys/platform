package fleet

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/node"
	"github.com/bboxsys/platform/pki"
	"github.com/bboxsys/platform/server"
)

// TestADamagedPairingIsAnError: credentials the controller cannot use are
// answered as an error. Handed on, they would end the process.
func TestADamagedPairingIsAnError(t *testing.T) {
	cert, key, err := pki.NewCertificateAndPrivateKeyPEM(&pki.CertificateOptions{CommonName: "localhost", Org: "test", SANS: []string{"localhost"}, IsSelfSigned: true})
	require.NoError(t, err)
	as, err := admin.NewAdminServer(&server.ServerOptions{
		Application: "test", Component: "admin_server", PrivateKey: key, Certificate: cert, CA: cert,
		Metadata: map[string]interface{}{"storeLocation": t.TempDir() + "/admin.db", "tokenValidMinutes": 60, "accountServerURL": "https://localhost:1", "operatorServiceURL": "https://localhost:1",
			"defaultAdminEmail": "a@example.com", "defaultAdminPassword": "not-used"},
	})
	require.NoError(t, err)
	t.Cleanup(as.Close)
	m := &Member{link: &node.Config{Name: "a", JWT: "not a jwt", Seed: "not a seed", LeafURLs: []string{"tls://monitor.example.com:443"}}}
	remotes, err := m.Remotes(as)
	assert.ErrorContains(t, err, "pair again")
	assert.Empty(t, remotes)
	assert.NotContains(t, err.Error(), "not a seed")
	assert.Error(t, m.Start(as), "nothing starts after it")
	m.Close()
}
