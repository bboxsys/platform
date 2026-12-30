package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/bboxsys/platform/messenger"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

// externalName is the name a passthrough route would carry.
const externalName = "nats.external.example.com"

// issueFor returns a server certificate for names, signed by ca.
func (ca *testCA) issueFor(t *testing.T, names ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca.serial++
	template := x509.Certificate{
		SerialNumber: big.NewInt(ca.serial),
		Subject:      pkix.Name{CommonName: names[0]},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// peerCertificate starts TLS on a fresh connection to port as a
// handshake-first client does, naming serverName, and answers the leaf the
// server presented.
func peerCertificate(t *testing.T, port int, serverName string) *x509.Certificate {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp",
		fmt.Sprintf("127.0.0.1:%d", port),
		&tls.Config{ServerName: serverName, InsecureSkipVerify: true}) // the test inspects the leaf itself
	require.NoError(t, err)
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0]
}

// TestNATSFromOutside runs the controller with HandshakeFirst, an external
// pair and a WebSocket port, as for agents that reach it through a route.
func TestNATSFromOutside(t *testing.T) {
	p := newTestPKI(t)
	adminPort := reservedPort(t)
	adminServer := startTestAdmin(t, p, t.TempDir()+"/admin.db", adminPort)
	t.Cleanup(adminServer.Close)
	creds, err := adminServer.ServiceCredentials("tenant", "agent")
	require.NoError(t, err)

	externalCA := newTestCA(t)
	extCert, extKey := externalCA.issueFor(t, externalName)

	cfg := testControllerConfig(t, adminServer, p, adminPort)
	cfg.HandshakeFirst = true
	cfg.ExternalCertPEM = extCert
	cfg.ExternalKeyPEM = extKey
	cfg.WebsocketPort = anyPort
	ctrl, _ := startTestController(t, &cfg)
	require.True(t, ctrl.Options.TLSHandshakeFirst)
	require.Equal(t, DefaultHandshakeFirstFallback, ctrl.Options.TLSHandshakeFirstFallback)
	require.Len(t, ctrl.Options.TLSConfig.Certificates, 2)
	require.Len(t, ctrl.Options.AccountResolverTLSConfig.Certificates, 1, "the resolver presents the service pair alone")

	user := nats.UserJWTAndSeed(creds.JWT, creds.Seed)
	serviceClient := clientTLS(t, p, p.cert, p.key)

	t.Run("an internal client without handshake first", func(t *testing.T) {
		mc, err := messenger.NewClient(&messenger.ClientOptions{
			Application:   "unit_testing",
			Component:     "internal",
			ControllerURL: controllerURL(cfg),
			PrivateKey:    p.key,
			Certificate:   p.cert,
			CA:            p.ca,
			JWT:           creds.JWT,
			Seed:          creds.Seed,
		})
		require.NoError(t, err)
		defer mc.Close()
		requireDelivery(t, mc.PublishRaw, mc.Client.Conn)
	})

	t.Run("the service pair is the default", func(t *testing.T) {
		for _, name := range []string{"localhost", "", "other.example.com"} {
			leaf := peerCertificate(t, cfg.Port, name)
			require.Equal(t, "localhost", leaf.Subject.CommonName, "SNI %q", name)
		}
	})

	t.Run("the external name gets the external pair", func(t *testing.T) {
		leaf := peerCertificate(t, cfg.Port, externalName)
		require.Equal(t, []string{externalName}, leaf.DNSNames)
	})

	t.Run("a handshake-first client through the external name", func(t *testing.T) {
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(externalCA.pem)
		client := serviceClient.Clone()
		client.RootCAs = roots
		client.ServerName = externalName
		nc, err := dial(cfg, client, user, nats.TLSHandshakeFirst())
		require.NoError(t, err)
		defer nc.Close()
		requireDelivery(t, nc.Publish, nc)

		// The platform's client with the same choices.
		mc, err := messenger.Dial(&messenger.ClientOptions{
			Application:    "unit_testing",
			Component:      "external",
			ControllerURL:  controllerURL(cfg),
			PrivateKey:     p.key,
			Certificate:    p.cert,
			CA:             externalCA.pem,
			JWT:            creds.JWT,
			Seed:           creds.Seed,
			HandshakeFirst: true,
			ServerName:     externalName,
		})
		require.NoError(t, err)
		defer mc.Close()
		requireDelivery(t, mc.PublishRaw, nc)
	})

	t.Run("a websocket client with a user JWT and no certificate", func(t *testing.T) {
		url := fmt.Sprintf("wss://localhost:%d", cfg.WebsocketPort)
		nc, err := nats.Connect(url, nats.Secure(clientTLS(t, p, nil, nil)), user, nats.Timeout(10*time.Second))
		require.NoError(t, err)
		defer nc.Close()
		requireDelivery(t, nc.Publish, nc)

		mc, err := messenger.Dial(&messenger.ClientOptions{
			Application:   "unit_testing",
			Component:     "websocket",
			ControllerURL: url,
			CA:            p.ca,
			JWT:           creds.JWT,
			Seed:          creds.Seed,
		})
		require.NoError(t, err)
		defer mc.Close()
		requireDelivery(t, mc.PublishRaw, nc)
	})

	t.Run("a websocket client without a user JWT", func(t *testing.T) {
		url := fmt.Sprintf("wss://localhost:%d", cfg.WebsocketPort)
		_, err := nats.Connect(url, nats.Secure(clientTLS(t, p, nil, nil)), nats.Timeout(10*time.Second))
		require.Error(t, err)
	})
}
