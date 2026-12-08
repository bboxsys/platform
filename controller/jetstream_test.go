package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/server"
	"github.com/bboxsys/platform/user"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
)

// testPKI is a localhost certificate on disk and the CA that signed it.
// newTestPKI makes a self-signed one, used as server certificate, client
// certificate and CA alike, as in a dev profile.
type testPKI struct {
	keyFile, certFile, caFile string
	key, cert, ca             []byte
}

func newTestPKI(t *testing.T) testPKI {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	dir := t.TempDir()
	p := testPKI{
		keyFile:  filepath.Join(dir, "key.pem"),
		certFile: filepath.Join(dir, "cert.pem"),
		key:      pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		cert:     pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}
	p.caFile, p.ca = p.certFile, p.cert
	require.NoError(t, os.WriteFile(p.keyFile, p.key, 0600))
	require.NoError(t, os.WriteFile(p.certFile, p.cert, 0600))
	return p
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startTestAdmin runs an admin server on port with its store at
// storeLocation and waits until it answers HTTPS: the controller resolves
// the system account from it as it starts.
func startTestAdmin(t *testing.T, p testPKI, storeLocation string, port int) *admin.AdminServer {
	t.Helper()
	url := fmt.Sprintf("https://localhost:%d", port)
	adminServer, err := admin.NewAdminServer(&server.ServerOptions{
		Application: "unit_testing",
		Component:   "admin_server",
		PrivateKey:  p.key,
		Certificate: p.cert,
		CA:          p.ca,
		HTTPPort:    port,
		Metadata: map[string]interface{}{
			"storeLocation":        storeLocation,
			"tokenValidMinutes":    60,
			"accountServerURL":     url + "/jwt/v1/accounts/",
			"operatorServiceURL":   url,
			"defaultAdminEmail":    "admin@test.local",
			"defaultAdminPassword": "testing123",
		},
	})
	require.NoError(t, err)
	go adminServer.Start()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(p.ca)
	require.Eventually(t, func() bool {
		conn, err := tls.Dial("tcp", fmt.Sprintf("localhost:%d", port), &tls.Config{RootCAs: pool})
		if err != nil {
			return false
		}
		conn.Close()
		return adminServer.Ready()
	}, 10*time.Second, 20*time.Millisecond, "admin server did not start")
	return adminServer
}

// testControllerConfig is a controller in operator mode with the admin
// server as URL account resolver.
func testControllerConfig(t *testing.T, adminServer *admin.AdminServer, p testPKI, adminPort int) ControllerConfig {
	t.Helper()
	sysAccountID, err := adminServer.GetSysAccountID()
	require.NoError(t, err)
	operatorJWT, err := adminServer.GetOperatorJWT()
	require.NoError(t, err)
	return ControllerConfig{
		Application:     "unit_testing",
		Port:            freePort(t),
		KeyFile:         p.keyFile,
		CertFile:        p.certFile,
		CAFile:          p.caFile,
		OperatorJWT:     operatorJWT,
		SystemAccountID: sysAccountID,
		ResolverURL:     fmt.Sprintf("https://localhost:%d/jwt/v1/accounts/", adminPort),
	}
}

func jetStreamControllerConfig(t *testing.T, adminServer *admin.AdminServer, p testPKI, adminPort int, storeDir string) ControllerConfig {
	t.Helper()
	cfg := testControllerConfig(t, adminServer, p, adminPort)
	cfg.JetStream = true
	cfg.StoreDir = storeDir
	cfg.JetStreamDomain = "test"
	return cfg
}

func controllerURL(cfg ControllerConfig) string {
	return fmt.Sprintf("tls://localhost:%d", cfg.Port)
}

// connect connects with the given user credentials and the profile's
// certificate, as a platform client does.
func connect(t *testing.T, p testPKI, url string, creds *user.Credentials) *nats.Conn {
	t.Helper()
	cert, err := tls.X509KeyPair(p.cert, p.key)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(p.ca)
	nc, err := nats.Connect(url,
		nats.Secure(&tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool, ServerName: "localhost", MinVersion: tls.VersionTLS12}),
		nats.UserJWTAndSeed(creds.JWT, creds.Seed),
	)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	return nc
}

// TestJetStreamWorkQueueSurvivesRestart runs the controller in operator mode
// with the admin server as URL account resolver and JetStream on, and
// checks that a user of a tenant account can create a work-queue stream
// whose message is still there after the controller restarts on the same
// store directory.
func TestJetStreamWorkQueueSurvivesRestart(t *testing.T) {
	p := newTestPKI(t)
	adminPort := freePort(t)
	adminServer := startTestAdmin(t, p, t.TempDir()+"/admin.db", adminPort)
	t.Cleanup(adminServer.Close)
	creds, err := adminServer.ServiceCredentials("tenant", "worker")
	require.NoError(t, err)

	cfg := jetStreamControllerConfig(t, adminServer, p, adminPort, t.TempDir())
	ctrl := NewController(cfg)
	ctrl.Start()
	require.True(t, ctrl.natsdserver.JetStreamEnabled())

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	nc := connect(t, p, controllerURL(cfg), creds)
	js, err := jetstream.NewWithDomain(nc, cfg.JetStreamDomain)
	require.NoError(t, err)
	work, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name:      "WORK",
		Subjects:  []string{"work.>"},
		Retention: jetstream.WorkQueuePolicy,
		Storage:   jetstream.FileStorage,
	})
	require.NoError(t, err)
	ack, err := js.Publish(ctx, "work.embed", []byte("doc-1"), jetstream.WithMsgID("doc-1:hash"))
	require.NoError(t, err)
	require.Equal(t, "WORK", ack.Stream)
	require.Equal(t, cfg.JetStreamDomain, ack.Domain)
	ack, err = js.Publish(ctx, "work.embed", []byte("doc-1"), jetstream.WithMsgID("doc-1:hash"))
	require.NoError(t, err)
	require.True(t, ack.Duplicate, "the message id drops a second publish")
	// The JetStream API stays strict: a request with a field it does not
	// know is refused, and the stream keeps its message.
	_, err = nc.Request("$JS.API.STREAM.PURGE.WORK", []byte(`{"name":"x","type":"t"}`), 5*time.Second)
	require.NoError(t, err)
	kept, err := work.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(1), kept.State.Msgs, "a request with unknown fields purged the stream")
	nc.Close()
	require.NoError(t, ctrl.Close())

	// Same config, same store directory.
	ctrl = NewController(cfg)
	ctrl.Start()
	t.Cleanup(func() { ctrl.Close() })
	nc = connect(t, p, controllerURL(cfg), creds)
	js, err = jetstream.NewWithDomain(nc, cfg.JetStreamDomain)
	require.NoError(t, err)
	stream, err := js.Stream(ctx, "WORK")
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, jetstream.WorkQueuePolicy, info.Config.Retention)
	require.Equal(t, uint64(1), info.State.Msgs, "the message survived the restart")

	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:   "embed",
		AckPolicy: jetstream.AckExplicitPolicy,
	})
	require.NoError(t, err)
	batch, err := cons.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
	require.NoError(t, err)
	var got []string
	for msg := range batch.Messages() {
		got = append(got, string(msg.Data()))
		require.NoError(t, msg.DoubleAck(ctx))
	}
	require.NoError(t, batch.Error())
	require.Equal(t, []string{"doc-1"}, got)
	info, err = stream.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, uint64(0), info.State.Msgs, "an acknowledged message leaves the work queue")
}

// TestJetStreamMigrationReachesRunningController stores a tenant account
// without JetStream limits, as an earlier admin did, and loads it into a
// running controller. An admin restart signs the account again, and its
// collectors push the new JWT to the controller, which then serves
// JetStream to the account without a restart of its own.
func TestJetStreamMigrationReachesRunningController(t *testing.T) {
	p := newTestPKI(t)
	adminPort := freePort(t)
	storeLocation := t.TempDir() + "/admin.db"
	adminServer := startTestAdmin(t, p, storeLocation, adminPort)
	creds, err := adminServer.ServiceCredentials("tenant", "worker")
	require.NoError(t, err)

	// The tenant account as an earlier admin issued it.
	st := adminServer.Store()
	account, err := st.GetAccountByID(creds.AccountID)
	require.NoError(t, err)
	claims, err := jwt.DecodeAccountClaims(account.Token)
	require.NoError(t, err)
	claims.Limits.JetStreamLimits = jwt.JetStreamLimits{}
	kp, err := st.GetOperatorKeyPair(adminServer.OperatorID())
	require.NoError(t, err)
	account.Token, err = claims.Encode(kp)
	require.NoError(t, err)
	account.Claims = claims
	require.NoError(t, st.PutAccount(account))

	cfg := jetStreamControllerConfig(t, adminServer, p, adminPort, t.TempDir())
	ctrl := NewController(cfg)
	ctrl.Start()
	t.Cleanup(func() { ctrl.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	nc := connect(t, p, controllerURL(cfg), creds)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	_, err = js.AccountInfo(ctx)
	require.True(t, errors.Is(err, jetstream.ErrJetStreamNotEnabledForAccount), "without limits the account has no JetStream: %v", err)

	// Restart the admin alone: the controller keeps the account it loaded.
	adminServer.Close()
	adminServer = startTestAdmin(t, p, storeLocation, adminPort)
	t.Cleanup(adminServer.Close)
	stored, err := adminServer.Store().GetAccountByID(creds.AccountID)
	require.NoError(t, err)
	claims, err = jwt.DecodeAccountClaims(stored.Token)
	require.NoError(t, err)
	require.True(t, claims.Limits.IsJSEnabled(), "the admin signed the account again at start")

	require.NoError(t, adminServer.InitLogStore(t.TempDir()+"/logs.db", 1000))
	_, err = adminServer.StartCollectors(admin.CollectorOptions{
		Application:   "unit_testing",
		ControllerURL: controllerURL(cfg),
		PrivateKey:    p.key,
		Certificate:   p.cert,
		CA:            p.ca,
	})
	require.NoError(t, err)

	// The same connection now has JetStream.
	info, err := js.AccountInfo(ctx)
	require.NoError(t, err, "the pushed JWT enabled JetStream on the running controller")
	require.Equal(t, cfg.JetStreamDomain, info.Domain)
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{
		Name:      "WORK",
		Subjects:  []string{"work.>"},
		Retention: jetstream.WorkQueuePolicy,
		Storage:   jetstream.FileStorage,
	})
	require.NoError(t, err)
}
