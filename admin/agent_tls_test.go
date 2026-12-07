package admin

import (
	"crypto/tls"
	"crypto/x509"
	"testing"

	"github.com/bboxsys/platform/user"
	"github.com/stretchr/testify/require"
)

// An agent's certificate carries its intermediate, so a NATS server that
// trusts only the root accepts it, and Go's client sends it to a server
// that names only the root as acceptable.
func TestAgentCertificateCarriesItsIntermediate(t *testing.T) {
	as := newVaultFixture(t).as
	var ac user.AgentConfiguration
	require.NoError(t, as.addAgentTLS(&ac, "host.example.com"))

	pair, err := tls.X509KeyPair(ac.Certificate, ac.PrivateKey)
	require.NoError(t, err)
	require.Len(t, pair.Certificate, 2)

	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	require.NoError(t, err)
	intermediates := x509.NewCertPool()
	inter, err := x509.ParseCertificate(pair.Certificate[1])
	require.NoError(t, err)
	intermediates.AddCert(inter)
	roots := x509.NewCertPool()
	roots.AddCert(as.intermediateCA.CA)
	_, err = leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	require.NoError(t, err)

	cri := &tls.CertificateRequestInfo{AcceptableCAs: [][]byte{as.intermediateCA.CA.RawSubject}, Version: tls.VersionTLS13,
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256, tls.ECDSAWithP384AndSHA384, tls.PSSWithSHA256, tls.Ed25519}}
	require.NoError(t, cri.SupportsCertificate(&pair))
}
