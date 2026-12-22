package servicecerts

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
)

// publicAuthority stands for an authority whose certificates may only be
// used by a server: a public one such as Let's Encrypt, or OpenShift's
// service CA.
type publicAuthority struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
	pem  []byte
}

func newPublicAuthority(t *testing.T) *publicAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "public CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &publicAuthority{key: key, cert: cert, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// serverPair issues a certificate for server authentication alone.
func (a *publicAuthority) serverPair(t *testing.T, name string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

// process is a configuration as a product behind a public certificate has
// it: the [security] pair from the public authority, and the admin's own
// authority from WriteAuthority.
func process(t *testing.T) (Config, *publicAuthority) {
	t.Helper()
	dir := t.TempDir()
	public := newPublicAuthority(t)
	cert, key := public.serverPair(t, "localhost")
	write := func(name string, b []byte, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, b, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	at, err := WriteAuthority(filepath.Join(dir, "pki"), "test-ca", "test")
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "data")
	if err := os.Mkdir(data, 0o700); err != nil {
		t.Fatal(err)
	}
	return Config{
		Application:          "test",
		Hostname:             "host.example",
		DataDir:              data,
		CertFile:             write("server.cert.pem", cert, 0o644),
		KeyFile:              write("server.key.pem", key, 0o600),
		CAFile:               write("public-ca.pem", public.pem, 0o644),
		IntermediateCAFile:   at.RootCert,
		IntermediateCertFile: at.IntermediateCert,
		IntermediateKeyFile:  at.IntermediateKey,
		Controller:           true,
		ClientCertificates:   true,
	}, public
}

func certificates(t *testing.T, b []byte) []*x509.Certificate {
	t.Helper()
	var out []*x509.Certificate
	for block, rest := pem.Decode(b); block != nil; block, rest = pem.Decode(rest) {
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// handshake runs one mutual TLS handshake the way the NATS server and a
// NATS client of the process do: the server presents the [security] pair
// and asks for a client certificate it verifies against ca; the client
// presents key and cert and verifies the server against ca.
func handshake(t *testing.T, c Config, key, cert, ca []byte) error {
	t.Helper()
	serverPair, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("no certificate in the CA file")
	}
	clientPair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	server := tls.Server(a, &tls.Config{Certificates: []tls.Certificate{serverPair}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool})
	client := tls.Client(b, &tls.Config{Certificates: []tls.Certificate{clientPair}, RootCAs: pool, ServerName: "localhost"})
	done := make(chan error, 1)
	go func() { done <- server.Handshake() }()
	clientErr := client.Handshake()
	if clientErr == nil {
		// TLS 1.3: the server's verdict on the client certificate arrives
		// with the first read.
		b.SetReadDeadline(time.Now().Add(2 * time.Second))
		go client.Read(make([]byte, 1))
	}
	if err := <-done; err != nil {
		return err
	}
	return clientErr
}

func TestWithoutIssuingNothingChanges(t *testing.T) {
	c, _ := process(t)
	p, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Issued != nil || p.External != nil {
		t.Fatal("a pair was issued without being asked for")
	}
	if p.CAFile() != c.CAFile {
		t.Errorf("CAFile is %s, want security.ca_file", p.CAFile())
	}
	if _, err := os.Stat(filepath.Join(c.DataDir, BundleName)); !errors.Is(err, os.ErrNotExist) {
		t.Error("a bundle was written without ca_files or issue_client_certificate")
	}
	key, cert, ca, err := p.Client()
	if err != nil {
		t.Fatal(err)
	}
	wantKey, _ := os.ReadFile(c.KeyFile)
	wantCert, _ := os.ReadFile(c.CertFile)
	wantCA, _ := os.ReadFile(c.CAFile)
	if !bytes.Equal(key, wantKey) || !bytes.Equal(cert, wantCert) || !bytes.Equal(ca, wantCA) {
		t.Error("the client credentials are not the [security] files")
	}
	// The case this package exists for: a pair for server authentication
	// alone is refused as a client's.
	if err := handshake(t, c, key, cert, ca); err == nil {
		t.Error("a server-only certificate was accepted from a client")
	}
}

func TestIssuedClientCertificate(t *testing.T) {
	c, public := process(t)
	c.IssueClientCertificate = true
	p, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.Issued == nil {
		t.Fatal("no pair was issued")
	}
	if want := filepath.Join(c.DataDir, BundleName); p.CAFile() != want {
		t.Errorf("CAFile is %s, want the bundle %s", p.CAFile(), want)
	}
	key, cert, ca, err := p.Client()
	if err != nil {
		t.Fatal(err)
	}

	// The bundle: the public authority, then the admin's root and
	// intermediate, without being listed.
	if got := certificates(t, ca); len(got) != 3 || !got[0].Equal(public.cert) {
		t.Fatalf("the bundle holds %d certificates, want the public authority and the admin's two", len(got))
	}

	// The certificate: for clients alone, never a signer, with its chain.
	chain := certificates(t, cert)
	if len(chain) != 3 {
		t.Fatalf("the issued chain holds %d certificates, want 3", len(chain))
	}
	leaf := chain[0]
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Errorf("extended key usage is %v, want client authentication alone", leaf.ExtKeyUsage)
	}
	if leaf.IsCA || leaf.KeyUsage&x509.KeyUsageCertSign != 0 {
		t.Error("the issued certificate may sign certificates")
	}
	if leaf.Subject.CommonName != "test" || len(leaf.DNSNames) != 2 || leaf.DNSNames[0] != "host.example" {
		t.Errorf("issued for %q %v", leaf.Subject.CommonName, leaf.DNSNames)
	}
	if !p.Issued.NotAfter.Equal(leaf.NotAfter) {
		t.Error("NotAfter is not the certificate's")
	}

	if err := handshake(t, c, key, cert, ca); err != nil {
		t.Errorf("the issued certificate was refused: %v", err)
	}

	// Each start issues its own, and the bundle is left as it is.
	before, _ := os.Stat(p.CAFile())
	again, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(again.Issued.Key, p.Issued.Key) {
		t.Error("a second start was given the first one's key")
	}
	after, _ := os.Stat(p.CAFile())
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("an unchanged bundle was written again")
	}
}

func TestBundleOfCAFiles(t *testing.T) {
	c, public := process(t)
	other := newPublicAuthority(t)
	otherFile := filepath.Join(c.DataDir, "..", "other.pem")
	// A key that strayed into a CA file stays out of the bundle.
	_, strayKey := other.serverPair(t, "x")
	if err := os.WriteFile(otherFile, append(append([]byte{}, other.pem...), strayKey...), 0o644); err != nil {
		t.Fatal(err)
	}
	// Listed twice, and the admin's authority listed as well as added.
	c.CAFiles = []string{c.CAFile, otherFile, c.CAFile, c.IntermediateCAFile}
	c.CAFile = ""
	c.IssueClientCertificate = true
	p, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p.CAFile())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("PRIVATE KEY")) {
		t.Fatal("the bundle holds a key")
	}
	got := certificates(t, b)
	if len(got) != 4 || !got[0].Equal(public.cert) || !got[1].Equal(other.cert) {
		t.Fatalf("the bundle holds %d certificates, want 4 in order, each once", len(got))
	}
	if info, _ := os.Stat(p.CAFile()); info.Mode().Perm() != 0o644 {
		t.Errorf("the bundle's mode is %v", info.Mode().Perm())
	}

	c.CAFiles = append(c.CAFiles, filepath.Join(c.DataDir, "missing.pem"))
	if _, err := Prepare(c); err == nil || err.Error() != "security.ca_files[4]: the file cannot be read" {
		t.Errorf("a missing file: %v", err)
	}
}

func TestIssuingNeedsTheAuthority(t *testing.T) {
	c, _ := process(t)
	c.IssueClientCertificate = true
	c.IntermediateKeyFile = filepath.Join(c.DataDir, "missing.key.pem")
	if _, err := Prepare(c); err == nil {
		t.Fatal("a certificate was issued without the intermediate's key")
	}
}

func TestExternalCertificate(t *testing.T) {
	c, _ := process(t)
	c.ExternalHosts = []string{"nats.example", "nats.other.example"}
	p, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	if p.External == nil {
		t.Fatal("no external certificate")
	}
	chain := certificates(t, p.External.Cert)
	if len(chain) != 2 || chain[0].Subject.CommonName != "nats.example" || len(chain[0].DNSNames) != 2 {
		t.Fatalf("the external chain: %d certificates", len(chain))
	}
	if _, err := tls.X509KeyPair(p.External.Cert, p.External.Key); err != nil {
		t.Errorf("the external pair does not load: %v", err)
	}

	// Only the process that runs the NATS server is given one.
	c.Controller = false
	if p, err := Prepare(c); err != nil || p.External != nil {
		t.Errorf("without a controller: %v, %v", p.External, err)
	}

	c.Controller = true
	c.IntermediateCertFile = ""
	if _, err := Prepare(c); !errors.Is(err, ErrExternalHosts) {
		t.Errorf("without the authority: %v", err)
	}
}

func TestFromViper(t *testing.T) {
	v := viper.New()
	v.Set("app.name", "product")
	v.Set("app.hostname", "product.example")
	v.Set("app.root_path", "/data")
	v.Set("security.cert_file", "c")
	v.Set("security.key_file", "k")
	v.Set("security.ca_files", []string{"a", "b"})
	v.Set("security.issue_client_certificate", true)
	v.Set("admin_server.intermediate_ca_file", "r")
	v.Set("admin_server.intermediate_cert_file", "ic")
	v.Set("admin_server.intermediate_key_file", "ik")
	v.Set("controller.external_hosts", []string{"n"})
	c := FromViper(v, true)
	if c.Application != "product" || c.Hostname != "product.example" || c.DataDir != "/data" || c.CertFile != "c" ||
		c.KeyFile != "k" || len(c.CAFiles) != 2 || !c.IssueClientCertificate || c.IntermediateCAFile != "r" ||
		c.IntermediateCertFile != "ic" || c.IntermediateKeyFile != "ik" || len(c.ExternalHosts) != 1 {
		t.Errorf("%+v", c)
	}
	if !c.Controller || !c.ClientCertificates {
		t.Error("a controller asks for client certificates unless told not to")
	}
	if c.CAFilePath() != filepath.Join("/data", BundleName) {
		t.Errorf("CAFilePath is %s", c.CAFilePath())
	}
	v.Set("controller.no_client_certificates", true)
	if FromViper(v, true).ClientCertificates {
		t.Error("controller.no_client_certificates was not read")
	}
	if c := FromViper(v, false); c.Controller || c.ClientCertificates {
		t.Error("a process without the controller")
	}
}

func TestWriteAuthority(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pki")
	at, err := WriteAuthority(dir, "product-ca", "product")
	if err != nil {
		t.Fatal(err)
	}
	for file, mode := range map[string]os.FileMode{at.RootCert: 0o644, at.RootKey: 0o600, at.IntermediateCert: 0o644, at.IntermediateKey: 0o600} {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s has mode %v, want %v", filepath.Base(file), info.Mode().Perm(), mode)
		}
	}
	rootPEM, _ := os.ReadFile(at.RootCert)
	interPEM, _ := os.ReadFile(at.IntermediateCert)
	root, inter := certificates(t, rootPEM)[0], certificates(t, interPEM)[0]
	if root.Subject.CommonName != "product-ca" || inter.Subject.CommonName != "product-ca-intermediate" || !root.IsCA || !inter.IsCA {
		t.Errorf("root %q, intermediate %q", root.Subject.CommonName, inter.Subject.CommonName)
	}
	if err := inter.CheckSignatureFrom(root); err != nil {
		t.Errorf("the intermediate is not signed by the root: %v", err)
	}

	// Never over an authority that exists.
	before, _ := os.ReadFile(at.RootKey)
	if _, err := WriteAuthority(dir, "product-ca", "product"); err == nil {
		t.Fatal("an existing authority was replaced")
	}
	if after, _ := os.ReadFile(at.RootKey); !bytes.Equal(before, after) {
		t.Fatal("the root's key changed")
	}
	if _, err := WriteAuthority("", "x", "y"); err == nil {
		t.Error("no directory was accepted")
	}
}

func TestEnsureAuthority(t *testing.T) {
	c, _ := process(t)
	named := c
	named.IssueClientCertificate = true
	if created, err := named.EnsureAuthority(); err != nil || created || named.IntermediateCAFile != c.IntermediateCAFile {
		t.Fatalf("a configured authority was replaced: %v %v", created, err)
	}

	c.IntermediateCAFile, c.IntermediateCertFile, c.IntermediateKeyFile = "", "", ""
	if created, err := c.EnsureAuthority(); err != nil || created || c.IntermediateCAFile != "" {
		t.Fatalf("an authority was made for a configuration that issues nothing: %v %v", created, err)
	}

	c.IssueClientCertificate = true
	created, err := c.EnsureAuthority()
	if err != nil || !created {
		t.Fatalf("first use: %v %v", created, err)
	}
	if c.IntermediateKeyFile != filepath.Join(c.DataDir, AuthorityDir, IntermediateKeyFile) {
		t.Errorf("the intermediate's key is %s", c.IntermediateKeyFile)
	}
	first, _ := os.ReadFile(c.IntermediateKeyFile)
	p, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	key, cert, ca, err := p.Client()
	if err != nil {
		t.Fatal(err)
	}
	if err := handshake(t, c, key, cert, ca); err != nil {
		t.Errorf("a certificate of the made authority was refused: %v", err)
	}

	// The next start finds it and makes no other.
	next, _ := process(t)
	next.DataDir = c.DataDir
	next.IntermediateCAFile, next.IntermediateCertFile, next.IntermediateKeyFile = "", "", ""
	next.IssueClientCertificate = true
	if created, err := next.EnsureAuthority(); err != nil || created {
		t.Fatalf("second use: %v %v", created, err)
	}
	if second, _ := os.ReadFile(next.IntermediateKeyFile); !bytes.Equal(first, second) {
		t.Error("the authority changed")
	}
}

func TestCheckWritesNothing(t *testing.T) {
	c, _ := process(t)
	c.IssueClientCertificate = true
	c.ExternalHosts = []string{"nats.example"}
	if err := c.Check(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(c.DataDir); len(entries) != 0 {
		t.Fatalf("Check wrote %d files into the data directory", len(entries))
	}

	// The key of another authority: what a start would refuse, refused.
	other, err := WriteAuthority(filepath.Join(c.DataDir, "..", "other"), "other-ca", "other")
	if err != nil {
		t.Fatal(err)
	}
	wrongKey := c
	wrongKey.IntermediateKeyFile = other.IntermediateKey
	if err := wrongKey.Check(); err == nil {
		t.Error("an intermediate with another authority's key was accepted")
	}
	// An intermediate that the named root did not sign.
	wrongRoot := c
	wrongRoot.IntermediateCAFile = other.RootCert
	if err := wrongRoot.Check(); err == nil {
		t.Error("an intermediate under another root was accepted")
	}
	missing := c
	missing.CAFile = filepath.Join(c.DataDir, "missing.pem")
	if err := missing.Check(); err == nil || err.Error() != "security.ca_file: the file cannot be read" {
		t.Errorf("a missing CA file: %v", err)
	}
}

func TestExisting(t *testing.T) {
	c, _ := process(t)
	p := Existing(c)
	if p.Issued != nil || p.External != nil || p.CAFile() != c.CAFile {
		t.Fatal("Existing prepared something")
	}
	key, cert, ca, err := p.Client()
	if err != nil {
		t.Fatal(err)
	}
	wantKey, _ := os.ReadFile(c.KeyFile)
	if !bytes.Equal(key, wantKey) || len(cert) == 0 || len(ca) == 0 {
		t.Error("the client credentials are not the [security] files")
	}
	if entries, _ := os.ReadDir(c.DataDir); len(entries) != 0 {
		t.Error("Existing wrote into the data directory")
	}
}

func TestIssuedNames(t *testing.T) {
	for hostname, want := range map[string]int{"": 1, "localhost": 1, "host.example": 2} {
		c, _ := process(t)
		c.IssueClientCertificate = true
		c.Hostname = hostname
		p, err := Prepare(c)
		if err != nil {
			t.Fatal(err)
		}
		if got := certificates(t, p.Issued.Cert)[0].DNSNames; len(got) != want {
			t.Errorf("hostname %q: DNS names %v", hostname, got)
		}
	}
}

func TestBundleKeepsTheOldOneWhenItCannotBeWritten(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	c, _ := process(t)
	c.IssueClientCertificate = true
	p, err := Prepare(c)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(p.CAFile())
	// Another authority to trust, and a data directory that takes no file.
	other := newPublicAuthority(t)
	extra := filepath.Join(c.DataDir, "..", "extra.pem")
	if err := os.WriteFile(extra, other.pem, 0o644); err != nil {
		t.Fatal(err)
	}
	c.CAFiles = []string{c.CAFile, extra}
	if err := os.Chmod(c.DataDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(c.DataDir, 0o700)
	if _, err := Prepare(c); err == nil {
		t.Fatal("a bundle was written into a directory that takes no file")
	}
	if after, _ := os.ReadFile(p.CAFile()); !bytes.Equal(before, after) {
		t.Error("the earlier bundle did not survive")
	}
}
