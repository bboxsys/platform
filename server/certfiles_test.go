package server

import (
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bboxsys/platform/internal/testports"
	"github.com/bboxsys/platform/letsencrypt"
	"github.com/bboxsys/platform/pki"
)

const testReloadInterval = 10 * time.Millisecond

// namedPair returns a self-signed certificate and its key as PEM. The
// common name tells one pair from another in a handshake.
func namedPair(t *testing.T, name string) (certPEM, keyPEM []byte) {
	t.Helper()
	certificate, key, err := pki.NewCertificateAndPrivateKeyPEM(&pki.CertificateOptions{
		CommonName:   name,
		Org:          "unit_testing",
		SANS:         []string{"localhost"},
		IPSANS:       []string{"127.0.0.1"},
		IsSelfSigned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return certificate, key
}

func writePairFiles(t *testing.T, certFile, keyFile string, certPEM, keyPEM []byte) {
	t.Helper()
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
}

// reloaderRunning reports whether a certificate reload goroutine exists.
func reloaderRunning() bool {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return strings.Contains(string(buf[:n]), "pki.(*FilePair).run")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// noReloader fails when a certificate reload goroutine exists. A goroutine
// that has been stopped may take a moment to leave the stack dump, so the
// check waits for it.
func noReloader(t *testing.T, when string) {
	t.Helper()
	eventually(t, "no reload goroutine "+when, func() bool { return !reloaderRunning() })
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// serve runs Serve on a loopback port of its own and returns the address and a
// channel that closes when Serve returns. The server is closed with the
// test.
func serve(t *testing.T, s *Server) (addr string, served chan struct{}) {
	t.Helper()
	addr = fmt.Sprintf("127.0.0.1:%d", testports.Reserve(t))
	s.Srv.Addr = addr
	served = make(chan struct{})
	go func() {
		defer close(served)
		s.Serve()
	}()
	t.Cleanup(func() {
		s.Srv.Close()
		<-served
	})
	eventually(t, "the server to listen", func() bool {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})
	return addr, served
}

// TestTheServersPortIsReserved: no connection is given the port serve
// chooses before the server binds it.
func TestTheServersPortIsReserved(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certPEM, keyPEM := namedPair(t, "port")
	writePairFiles(t, certFile, keyFile, certPEM, keyPEM)
	s, err := NewServer(fileOptions(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := serve(t, s)
	_, port, _ := net.SplitHostPort(addr)
	if n, err := strconv.Atoi(port); err != nil || !testports.Reserved(n) {
		t.Fatalf("a connection can take the port of %s before the server does", addr)
	}
}

// handshakeName is the common name of the certificate a new handshake gets.
func handshakeName(t *testing.T, addr string) string {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0].Subject.CommonName
}

func fileOptions(certFile, keyFile string) *ServerOptions {
	return &ServerOptions{
		Application:               "unit_testing",
		Component:                 "cert_files",
		CertificateFile:           certFile,
		PrivateKeyFile:            keyFile,
		CertificateReloadInterval: testReloadInterval,
	}
}

func TestServeCertificateFiles(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := namedPair(t, "pair-a")
	writePairFiles(t, certFile, keyFile, certA, keyA)

	s, err := NewServer(fileOptions(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	if s.CertificateFiles == nil {
		t.Fatal("CertificateFiles is nil")
	}
	noReloader(t, "before Serve")
	addr, served := serve(t, s)
	if got := handshakeName(t, addr); got != "pair-a" {
		t.Fatalf("handshake got %q, want pair-a", got)
	}

	// Both files replaced: new handshakes get the new certificate.
	certB, keyB := namedPair(t, "pair-b")
	writePairFiles(t, certFile, keyFile, certB, keyB)
	eventually(t, "pair-b", func() bool { return handshakeName(t, addr) == "pair-b" })

	// A certificate without its key, then garbage: the old pair stays.
	certC, keyC := namedPair(t, "pair-c")
	if err := os.WriteFile(certFile, certC, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * testReloadInterval)
	if got := handshakeName(t, addr); got != "pair-b" {
		t.Fatalf("handshake got %q on a mismatched pair, want pair-b", got)
	}
	writePairFiles(t, certFile, keyFile, []byte("garbage"), []byte("garbage"))
	time.Sleep(10 * testReloadInterval)
	if got := handshakeName(t, addr); got != "pair-b" {
		t.Fatalf("handshake got %q on garbage, want pair-b", got)
	}

	// Fixed: the server recovers on its own.
	writePairFiles(t, certFile, keyFile, certC, keyC)
	eventually(t, "pair-c", func() bool { return handshakeName(t, addr) == "pair-c" })

	// Closing the server ends the reload.
	if !reloaderRunning() {
		t.Fatal("no reload goroutine while serving")
	}
	if err := s.Srv.Close(); err != nil {
		t.Fatal(err)
	}
	<-served
	noReloader(t, "after the server closed")
	writePairFiles(t, certFile, keyFile, certA, keyA)
	time.Sleep(10 * testReloadInterval)
	if got := s.CertificateFiles.Certificate().Leaf.Subject.CommonName; got != "pair-c" {
		t.Fatalf("the closed server loaded %q", got)
	}
}

// A Kubernetes Secret volume: the named files are links through ..data,
// which is replaced with a rename when the Secret changes.
func TestServeCertificateFilesSymlinkSwap(t *testing.T) {
	dir := t.TempDir()
	version := func(name string, certPEM, keyPEM []byte) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		writePairFiles(t, filepath.Join(dir, name, "tls.crt"), filepath.Join(dir, name, "tls.key"), certPEM, keyPEM)
		tmp := filepath.Join(dir, "..data_tmp")
		if err := os.Symlink(name, tmp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "..data")); err != nil {
			t.Fatal(err)
		}
	}
	certA, keyA := namedPair(t, "pair-a")
	version("..2026_12_06_a", certA, keyA)
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.Symlink(filepath.Join("..data", "tls.crt"), certFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", "tls.key"), keyFile); err != nil {
		t.Fatal(err)
	}

	s, err := NewServer(fileOptions(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := serve(t, s)
	if got := handshakeName(t, addr); got != "pair-a" {
		t.Fatalf("handshake got %q, want pair-a", got)
	}

	certB, keyB := namedPair(t, "pair-b")
	version("..2026_12_06_b", certB, keyB)
	eventually(t, "pair-b", func() bool { return handshakeName(t, addr) == "pair-b" })
}

func TestNewServerCertificateFilesBadPair(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := namedPair(t, "pair-a")
	_, keyB := namedPair(t, "pair-b")

	if _, err := NewServer(fileOptions(certFile, keyFile)); err == nil {
		t.Fatal("missing files: want an error")
	}
	writePairFiles(t, certFile, keyFile, certA, keyB)
	if _, err := NewServer(fileOptions(certFile, keyFile)); err == nil {
		t.Fatal("a key of another certificate: want an error")
	}
	writePairFiles(t, certFile, keyFile, certA, []byte("garbage"))
	if _, err := NewServer(fileOptions(certFile, keyFile)); err == nil {
		t.Fatal("a garbage key: want an error")
	}
	writePairFiles(t, certFile, keyFile, certA, keyA)
	if _, err := NewServer(fileOptions(certFile, "")); err == nil {
		t.Fatal("a certificate file without a key file: want an error")
	}
	if _, err := NewServer(fileOptions("", keyFile)); err == nil {
		t.Fatal("a key file without a certificate file: want an error")
	}
	// Static PEM bytes do not stand in for a file that is not named.
	half := fileOptions(certFile, "")
	half.Certificate, half.PrivateKey = certA, keyA
	if _, err := NewServer(half); err == nil {
		t.Fatal("one file and static bytes: want an error")
	}
	if _, err := NewServer(fileOptions(certFile, keyFile)); err != nil {
		t.Fatalf("a good pair: %v", err)
	}
	noReloader(t, "for servers that never served")
}

// The files win over static PEM bytes given beside them.
func TestCertificateFilesOverStaticBytes(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := namedPair(t, "from-files")
	writePairFiles(t, certFile, keyFile, certA, keyA)
	certB, keyB := namedPair(t, "from-bytes")

	options := fileOptions(certFile, keyFile)
	options.Certificate, options.PrivateKey = certB, keyB
	s, err := NewServer(options)
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := serve(t, s)
	if got := handshakeName(t, addr); got != "from-files" {
		t.Fatalf("handshake got %q, want from-files", got)
	}
}

// Stop ends the reload even while the listener stays open.
func TestStopEndsCertificateReload(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := namedPair(t, "pair-a")
	writePairFiles(t, certFile, keyFile, certA, keyA)

	s, err := NewServer(fileOptions(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := serve(t, s)
	eventually(t, "the reload goroutine", reloaderRunning)
	s.Stop()
	noReloader(t, "after Stop")
	if got := handshakeName(t, addr); got != "pair-a" {
		t.Fatalf("handshake got %q after Stop, want pair-a", got)
	}
}

// Options without the file fields behave as before: a static certificate
// from the PEM bytes, built once, and no reload.
func TestStaticCertificateUnchanged(t *testing.T) {
	certPEM, keyPEM := namedPair(t, "static")
	s, err := NewServer(&ServerOptions{
		Application: "unit_testing",
		Component:   "static_cert",
		Certificate: certPEM,
		PrivateKey:  keyPEM,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.CertificateFiles != nil {
		t.Fatal("CertificateFiles is set without the file options")
	}
	if len(s.Srv.TLSConfig.Certificates) != 1 || s.Srv.TLSConfig.GetCertificate != nil {
		t.Fatalf("static TLS config changed: %d certificates, GetCertificate set %v",
			len(s.Srv.TLSConfig.Certificates), s.Srv.TLSConfig.GetCertificate != nil)
	}
	addr, _ := serve(t, s)
	if got := handshakeName(t, addr); got != "static" {
		t.Fatalf("handshake got %q, want static", got)
	}
	noReloader(t, "for a static certificate")

	// No certificate at all is still an error from the constructor.
	if _, err := NewServer(&ServerOptions{Application: "unit_testing", Component: "no_cert"}); err == nil {
		t.Fatal("no certificate: want an error")
	}
}

// Let's Encrypt still takes precedence: the files are not even read.
func TestLetsEncryptOverCertificateFiles(t *testing.T) {
	options := fileOptions(filepath.Join(t.TempDir(), "absent.crt"), filepath.Join(t.TempDir(), "absent.key"))
	options.LetsEncryptManager = &letsencrypt.Manager{}
	s, err := NewServer(options)
	if err != nil {
		t.Fatal(err)
	}
	if s.CertificateFiles != nil {
		t.Fatal("CertificateFiles is set under Let's Encrypt")
	}
	if s.LetsEncryptMgr != options.LetsEncryptManager {
		t.Fatal("the Let's Encrypt manager is not in use")
	}
}
