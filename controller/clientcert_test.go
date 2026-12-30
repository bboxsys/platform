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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/messenger"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
)

// testCA signs the certificates of a test. Unlike the self-signed
// certificate of newTestPKI, each one has only the extended key usages it
// was issued with.
type testCA struct {
	key    *ecdsa.PrivateKey
	cert   *x509.Certificate
	pem    []byte
	serial int64
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &testCA{
		key:    key,
		cert:   cert,
		pem:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		serial: 1,
	}
}

// issue returns a certificate for localhost with the given extended key
// usages and no other, and its key.
func (ca *testCA) issue(t *testing.T, usages ...x509.ExtKeyUsage) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca.serial++
	template := x509.Certificate{
		SerialNumber: big.NewInt(ca.serial),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  usages,
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// newServingPKI is a CA and a localhost certificate it signed for server
// authentication only, as an OpenShift service-serving certificate is. A
// pod there has no other certificate: the admin server and the controller
// serve with it, and it is all a client can present.
func newServingPKI(t *testing.T) (testPKI, *testCA) {
	t.Helper()
	ca := newTestCA(t)
	dir := t.TempDir()
	p := testPKI{
		keyFile:  filepath.Join(dir, "key.pem"),
		certFile: filepath.Join(dir, "cert.pem"),
		caFile:   filepath.Join(dir, "ca.pem"),
		ca:       ca.pem,
	}
	p.cert, p.key = ca.issue(t, x509.ExtKeyUsageServerAuth)
	require.NoError(t, os.WriteFile(p.keyFile, p.key, 0600))
	require.NoError(t, os.WriteFile(p.certFile, p.cert, 0600))
	require.NoError(t, os.WriteFile(p.caFile, p.ca, 0600))
	return p, ca
}

// clientTLS is the TLS config of a NATS client that trusts the profile's CA
// and has the given certificate to present, or none when certPEM is nil.
func clientTLS(t *testing.T, p testPKI, certPEM, keyPEM []byte) *tls.Config {
	t.Helper()
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(p.ca))
	config := &tls.Config{RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS12}
	if certPEM != nil {
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		require.NoError(t, err)
		config.Certificates = []tls.Certificate{cert}
	}
	return config
}

// dial connects once, without the retries of a platform client, so a
// refusal comes back as the error.
func dial(cfg ControllerConfig, tlsConfig *tls.Config, options ...nats.Option) (*nats.Conn, error) {
	options = append([]nats.Option{nats.Secure(tlsConfig), nats.Timeout(10 * time.Second)}, options...)
	return nats.Connect(controllerURL(cfg), options...)
}

// tlsHandshake does what a NATS client does up to the end of the TLS
// handshake: it reads the server's INFO line in the clear and upgrades the
// connection. It reports whether the server asked for a client certificate
// and whether the handshake succeeded. The handshake is TLS 1.2, where it
// does not return before the server has judged the client's certificate; in
// TLS 1.3 a refusal only shows on the first read after it.
func tlsHandshake(t *testing.T, cfg ControllerConfig, tlsConfig *tls.Config) (asked bool, err error) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.Port), 10*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	var info []byte
	for b := make([]byte, 1); !strings.HasSuffix(string(info), "\r\n"); info = append(info, b[0]) {
		_, err := conn.Read(b)
		require.NoError(t, err)
	}
	require.True(t, strings.HasPrefix(string(info), "INFO "), "the server speaks first: %q", info)

	config := tlsConfig.Clone()
	config.MaxVersion = tls.VersionTLS12
	certificates := config.Certificates
	config.Certificates = nil
	// Called only when the server sends a certificate request.
	config.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
		asked = true
		if len(certificates) == 0 {
			return &tls.Certificate{}, nil
		}
		return &certificates[0], nil
	}
	err = tls.Client(conn, config).Handshake()
	return asked, err
}

// serverErrors keeps what the NATS server logs as an error, which is where
// it says why it refused a TLS handshake.
type serverErrors struct {
	mu    sync.Mutex
	lines []string
}

func (l *serverErrors) Errorf(format string, v ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, v...))
}
func (l *serverErrors) Fatalf(format string, v ...any) { l.Errorf(format, v...) }
func (l *serverErrors) Noticef(string, ...any)         {}
func (l *serverErrors) Warnf(string, ...any)           {}
func (l *serverErrors) Debugf(string, ...any)          {}
func (l *serverErrors) Tracef(string, ...any)          {}

// has reports whether one line holds every part.
func (l *serverErrors) has(parts ...string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
line:
	for _, line := range l.lines {
		for _, part := range parts {
			if !strings.Contains(line, part) {
				continue line
			}
		}
		return true
	}
	return false
}

// startTestController starts a controller with cfg, and sets the ports of
// cfg the server was left to choose.
func startTestController(t *testing.T, cfg *ControllerConfig) (*Controller, *serverErrors) {
	t.Helper()
	ctrl := NewController(*cfg)
	logged := &serverErrors{}
	ctrl.natsdserver.SetLogger(logged, false, false)
	ctrl.Start()
	t.Cleanup(func() { ctrl.Close() })
	setBoundPorts(ctrl, cfg)
	return ctrl, logged
}

// requireDelivery publishes on pub and expects the message on sub.
func requireDelivery(t *testing.T, publish func(subject string, data []byte) error, sub *nats.Conn) {
	t.Helper()
	subscription, err := sub.SubscribeSync("greeting")
	require.NoError(t, err)
	defer subscription.Unsubscribe()
	require.NoError(t, sub.Flush())
	require.NoError(t, publish("greeting", []byte("hello")))
	msg, err := subscription.NextMsg(10 * time.Second)
	require.NoError(t, err)
	require.Equal(t, "hello", string(msg.Data))
}

// foreignUser is a user JWT signed by an account the operator never issued,
// and the user's seed.
func foreignUser(t *testing.T) (token, seed string) {
	t.Helper()
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	userKey, err := nkeys.CreateUser()
	require.NoError(t, err)
	publicKey, err := userKey.PublicKey()
	require.NoError(t, err)
	token, err = jwt.NewUserClaims(publicKey).Encode(account)
	require.NoError(t, err)
	rawSeed, err := userKey.Seed()
	require.NoError(t, err)
	return token, string(rawSeed)
}

// TestNoClientCertificates runs the controller as on OpenShift: every
// certificate is for server authentication only and the server asks clients
// for none. A client is let in by its user JWT, and by nothing else.
func TestNoClientCertificates(t *testing.T) {
	p, _ := newServingPKI(t)
	adminPort := reservedPort(t)
	adminServer := startTestAdmin(t, p, t.TempDir()+"/admin.db", adminPort)
	t.Cleanup(adminServer.Close)
	creds, err := adminServer.ServiceCredentials("tenant", "worker")
	require.NoError(t, err)

	cfg := testControllerConfig(t, adminServer, p, adminPort)
	cfg.NoClientCertificates = true
	// Starting at all fetched the system account from the admin server, so
	// the resolver verified a certificate only the configured CA vouches for.
	ctrl, _ := startTestController(t, &cfg)
	require.Equal(t, tls.NoClientCert, ctrl.Options.TLSConfig.ClientAuth)
	require.NotNil(t, ctrl.Options.AccountResolverTLSConfig.RootCAs)

	serving := clientTLS(t, p, p.cert, p.key)
	user := nats.UserJWTAndSeed(creds.JWT, creds.Seed)
	// The collectors outlive their subtest; the log store must too.
	logStore := t.TempDir() + "/logs.db"

	t.Run("the server asks for no certificate", func(t *testing.T) {
		asked, err := tlsHandshake(t, cfg, serving)
		require.NoError(t, err)
		require.False(t, asked)
	})

	t.Run("a serving certificate and a user JWT", func(t *testing.T) {
		nc, err := dial(cfg, serving, user)
		require.NoError(t, err)
		defer nc.Close()
		// The platform's client, which always carries a certificate.
		mc, err := messenger.NewClient(&messenger.ClientOptions{
			Application:   "unit_testing",
			Component:     "publisher",
			ControllerURL: controllerURL(cfg),
			PrivateKey:    p.key,
			Certificate:   p.cert,
			CA:            p.ca,
			JWT:           creds.JWT,
			Seed:          creds.Seed,
		})
		require.NoError(t, err)
		defer mc.Close()
		requireDelivery(t, mc.PublishRaw, nc)
		requireDelivery(t, nc.Publish, mc.Client.Conn)
	})

	t.Run("no certificate and a user JWT", func(t *testing.T) {
		nc, err := dial(cfg, clientTLS(t, p, nil, nil), user)
		require.NoError(t, err)
		defer nc.Close()
		requireDelivery(t, nc.Publish, nc)
	})

	t.Run("the admin collectors", func(t *testing.T) {
		require.NoError(t, adminServer.InitLogStore(logStore, 1000))
		collectors, err := adminServer.StartCollectors(admin.CollectorOptions{
			Application:   "unit_testing",
			ControllerURL: controllerURL(cfg),
			PrivateKey:    p.key,
			Certificate:   p.cert,
			CA:            p.ca,
		})
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			nc := collectors.Conn(creds.AccountID)
			return nc != nil && nc.IsConnected()
		}, 10*time.Second, 20*time.Millisecond, "the collector of the tenant account did not connect")
	})

	t.Run("no user JWT", func(t *testing.T) {
		_, err := dial(cfg, serving)
		require.ErrorIs(t, err, nats.ErrAuthorization)
	})

	t.Run("a user JWT of an unknown account", func(t *testing.T) {
		token, seed := foreignUser(t)
		_, err := dial(cfg, serving, nats.UserJWTAndSeed(token, seed))
		require.ErrorIs(t, err, nats.ErrAuthorization)
	})

	t.Run("a user JWT without its key", func(t *testing.T) {
		_, seed := foreignUser(t)
		_, err := dial(cfg, serving, nats.UserJWTAndSeed(creds.JWT, seed))
		require.ErrorIs(t, err, nats.ErrAuthorization)
	})
}

// TestClientCertificatesRequiredByDefault pins what the controller does
// without NoClientCertificates: a client must present a certificate the CA
// signed for client authentication. A serving certificate is refused in the
// TLS handshake, before the user JWT is looked at, which is why no client
// could connect on OpenShift.
func TestClientCertificatesRequiredByDefault(t *testing.T) {
	p, ca := newServingPKI(t)
	adminPort := reservedPort(t)
	adminServer := startTestAdmin(t, p, t.TempDir()+"/admin.db", adminPort)
	t.Cleanup(adminServer.Close)
	creds, err := adminServer.ServiceCredentials("tenant", "worker")
	require.NoError(t, err)

	cfg := testControllerConfig(t, adminServer, p, adminPort)
	ctrl, logged := startTestController(t, &cfg)
	require.Equal(t, tls.RequireAndVerifyClientCert, ctrl.Options.TLSConfig.ClientAuth)
	require.NotNil(t, ctrl.Options.AccountResolverTLSConfig.RootCAs)

	serving := clientTLS(t, p, p.cert, p.key)
	user := nats.UserJWTAndSeed(creds.JWT, creds.Seed)

	t.Run("a serving certificate is refused in the handshake", func(t *testing.T) {
		asked, err := tlsHandshake(t, cfg, serving)
		require.Error(t, err)
		require.True(t, asked)
		require.Eventually(t, func() bool {
			return logged.has("TLS handshake error", "incompatible key usage")
		}, 10*time.Second, 20*time.Millisecond, "the server did not refuse the certificate for its key usage")

		_, err = dial(cfg, serving, user)
		require.Error(t, err)
		require.NotErrorIs(t, err, nats.ErrAuthorization, "the refusal comes before authentication")
	})

	t.Run("no certificate is refused in the handshake", func(t *testing.T) {
		asked, err := tlsHandshake(t, cfg, clientTLS(t, p, nil, nil))
		require.Error(t, err)
		require.True(t, asked)
		_, err = dial(cfg, clientTLS(t, p, nil, nil), user)
		require.Error(t, err)
		require.NotErrorIs(t, err, nats.ErrAuthorization)
	})

	t.Run("a client certificate and a user JWT", func(t *testing.T) {
		certPEM, keyPEM := ca.issue(t, x509.ExtKeyUsageClientAuth)
		client := clientTLS(t, p, certPEM, keyPEM)
		asked, err := tlsHandshake(t, cfg, client)
		require.NoError(t, err)
		require.True(t, asked)
		nc, err := dial(cfg, client, user)
		require.NoError(t, err)
		defer nc.Close()
		requireDelivery(t, nc.Publish, nc)
	})

	t.Run("a client certificate and no user JWT", func(t *testing.T) {
		certPEM, keyPEM := ca.issue(t, x509.ExtKeyUsageClientAuth)
		_, err := dial(cfg, clientTLS(t, p, certPEM, keyPEM))
		require.ErrorIs(t, err, nats.ErrAuthorization)
	})
}
