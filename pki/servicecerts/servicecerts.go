// Package servicecerts is the certificates of a process that hosts
// platform services, and how its NATS clients get one from the admin
// server's own certificate authority.
//
//   - The pair in [security] (cert_file, key_file) is what every server of
//     the process presents: the HTTPS servers, and the embedded NATS server.
//   - The NATS server asks every client for a certificate besides its JWT.
//     A NATS client of the process presents the [security] pair too, unless
//     security.issue_client_certificate is on: then it presents a
//     certificate issued for this start from the admin server's
//     intermediate certificate authority (admin_server.intermediate_ca_file,
//     intermediate_cert_file and intermediate_key_file). A pair that may
//     only be used by a server needs that: a certificate from a public
//     authority such as Let's Encrypt, or an OpenShift service-serving
//     certificate.
//   - Both sides verify against one file of certificate authorities,
//     CAFile: security.ca_file as it is, or a bundle written into the data
//     directory from security.ca_files (or security.ca_file) and, with
//     issue_client_certificate, the intermediate authority, which therefore
//     needs no listing.
//   - With controller.external_hosts the NATS server presents a second
//     certificate to clients that ask for one of those names (agents
//     outside, through a passthrough route), issued at each start from the
//     same intermediate.
//
// An issued pair is only ever in memory: each start issues its own, and no
// file holds its key. The authority itself is made once with
// WriteAuthority.
package servicecerts

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/viper"

	"github.com/bboxsys/platform/pki"
)

// BundleName is the bundle of certificate authorities written into the
// data directory.
const BundleName = "ca-bundle.pem"

// Config is what Prepare reads. FromViper fills it from the keys every
// product's configuration uses.
type Config struct {
	// Application is app.name: the common name of an issued client
	// certificate and the organization of what the intermediate signs.
	Application string
	// Hostname is app.hostname: a DNS name of an issued client certificate,
	// beside localhost.
	Hostname string
	// DataDir is app.root_path, where the bundle is written.
	DataDir string

	// CertFile and KeyFile are the pair in [security].
	CertFile string
	KeyFile  string
	// CAFile is security.ca_file; CAFiles is security.ca_files, which
	// replaces it when set.
	CAFile  string
	CAFiles []string

	// IssueClientCertificate is security.issue_client_certificate.
	IssueClientCertificate bool
	// The admin server's intermediate certificate authority.
	IntermediateCAFile   string
	IntermediateCertFile string
	IntermediateKeyFile  string

	// ExternalHosts is controller.external_hosts.
	ExternalHosts []string

	// Controller says that this process runs the NATS server, and
	// ClientCertificates that it asks its clients for a certificate (not
	// controller.no_client_certificates). An issued client certificate is
	// then verified against what that server will trust, and the external
	// certificate is issued.
	Controller         bool
	ClientCertificates bool
}

// FromViper reads the configuration keys of a product: app.name,
// app.hostname, app.root_path, [security], admin_server.intermediate_* and
// controller.external_hosts. controller says whether this process runs the
// NATS server.
func FromViper(v *viper.Viper, controller bool) Config {
	return Config{
		Application:            v.GetString("app.name"),
		Hostname:               v.GetString("app.hostname"),
		DataDir:                v.GetString("app.root_path"),
		CertFile:               v.GetString("security.cert_file"),
		KeyFile:                v.GetString("security.key_file"),
		CAFile:                 v.GetString("security.ca_file"),
		CAFiles:                v.GetStringSlice("security.ca_files"),
		IssueClientCertificate: v.GetBool("security.issue_client_certificate"),
		IntermediateCAFile:     v.GetString("admin_server.intermediate_ca_file"),
		IntermediateCertFile:   v.GetString("admin_server.intermediate_cert_file"),
		IntermediateKeyFile:    v.GetString("admin_server.intermediate_key_file"),
		ExternalHosts:          v.GetStringSlice("controller.external_hosts"),
		Controller:             controller,
		ClientCertificates:     controller && !v.GetBool("controller.no_client_certificates"),
	}
}

// Pair is a certificate with its chain, and its key, in PEM.
type Pair struct {
	Cert     []byte
	Key      []byte
	NotAfter time.Time
}

// Certificates is what one start of a process prepared.
type Certificates struct {
	cfg Config
	// Issued is the certificate the NATS clients of this start present, and
	// nil when they present the pair in [security].
	Issued *Pair
	// External is the certificate the NATS server of this start presents to
	// clients that name one of controller.external_hosts, and nil without
	// them. Give it to controller.ControllerConfig.ExternalCertPEM and
	// ExternalKeyPEM.
	External *Pair
}

// ErrNotTrusted is an issued certificate that the NATS server of this
// process would refuse. Its message names keys only.
var ErrNotTrusted = errors.New("security.issue_client_certificate: the NATS server would refuse the certificate: security.ca_file or security.ca_files does not lead to admin_server.intermediate_ca_file")

// ErrExternalHosts is a configuration that cannot issue the external
// certificate. Its message names keys only.
var ErrExternalHosts = errors.New("controller.external_hosts: no certificate can be issued from admin_server.intermediate_ca_file, intermediate_cert_file and intermediate_key_file")

const intermediateKeys = "admin_server.intermediate_ca_file, intermediate_cert_file and intermediate_key_file"

// bundled reports whether CAFile is the bundle in the data directory.
func (c Config) bundled() bool {
	return len(c.CAFiles) > 0 || c.IssueClientCertificate
}

// CAFilePath is the file of certificate authorities this process trusts:
// security.ca_file, or the bundle. Every reader goes through it, so none is
// left on a key the configuration does not set.
func (c Config) CAFilePath() string {
	if c.bundled() {
		return filepath.Join(c.DataDir, BundleName)
	}
	return c.CAFile
}

// caKey is the key the certificate authorities come from, for a message.
func (c Config) caKey() string {
	if len(c.CAFiles) > 0 {
		return "security.ca_files"
	}
	return "security.ca_file"
}

// Trusted reads the certificate authorities the configuration names, as
// CAFilePath holds them. It reads the sources, so it answers before the
// bundle is written. With issue_client_certificate the intermediate
// authority follows them, each certificate once.
func (c Config) Trusted() ([]byte, error) {
	var sources []struct{ key, file string }
	if len(c.CAFiles) > 0 {
		for i, file := range c.CAFiles {
			sources = append(sources, struct{ key, file string }{fmt.Sprintf("security.ca_files[%d]", i), file})
		}
	} else {
		sources = append(sources, struct{ key, file string }{"security.ca_file", c.CAFile})
	}
	if c.IssueClientCertificate {
		sources = append(sources,
			struct{ key, file string }{"admin_server.intermediate_ca_file", c.IntermediateCAFile},
			struct{ key, file string }{"admin_server.intermediate_cert_file", c.IntermediateCertFile})
	}
	if !c.bundled() {
		b, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, errors.New("security.ca_file: the file cannot be read")
		}
		return b, nil
	}
	var bundle []byte
	seen := map[string]bool{}
	for _, s := range sources {
		b, err := os.ReadFile(s.file)
		if err != nil {
			return nil, fmt.Errorf("%s: the file cannot be read", s.key)
		}
		// Certificates only, each once: a file listed twice, or the
		// authority both listed and added, makes the bundle no longer.
		for block, rest := pem.Decode(b); block != nil; block, rest = pem.Decode(rest) {
			if block.Type != "CERTIFICATE" || seen[string(block.Bytes)] {
				continue
			}
			seen[string(block.Bytes)] = true
			bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes})...)
		}
	}
	if len(bundle) == 0 {
		return nil, fmt.Errorf("%s: no certificate in the files", c.caKey())
	}
	return bundle, nil
}

// writeBundle writes the bundle CAFilePath names; without one it does
// nothing. The bundle is written beside its place and renamed into it, so
// a start that is cut short leaves the earlier bundle and never a shorter
// one that still parses, and it is left alone when its content would not
// change.
func (c Config) writeBundle() error {
	if !c.bundled() {
		return nil
	}
	bundle, err := c.Trusted()
	if err != nil {
		return err
	}
	path := c.CAFilePath()
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, bundle) {
		return nil
	}
	failed := func(err error) error {
		return fmt.Errorf("%s cannot be written in app.root_path: %w", BundleName, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), BundleName+".*")
	if err != nil {
		return failed(err)
	}
	defer os.Remove(tmp.Name()) // nothing to remove once it is renamed
	// Certificates only: the mode a CA file has anywhere.
	err = tmp.Chmod(0o644)
	if err == nil {
		_, err = tmp.Write(bundle)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return failed(err)
	}
	return nil
}

func (c Config) intermediate() (*pki.Intermediate, error) {
	return pki.NewIntermediate(c.IntermediateCAFile, c.IntermediateCertFile, c.IntermediateKeyFile, c.Application)
}

// issueClient issues a client-only certificate (client
// authentication alone, no certificate signing) from the intermediate
// certificate authority: Application is its common name, Hostname and
// localhost its DNS names. The intermediate and the authority above it
// follow the certificate, so a server that trusts only the root can verify
// it. roots, when given, is the PEM bundle the NATS server of this process
// verifies clients against.
//
// The certificate is verified here as the NATS server will verify it. A
// client the server refuses does not fail: it tries again while its
// service times out, which says nothing of the cause.
func (c Config) issueClient(roots []byte) (*Pair, error) {
	intermediate, err := c.intermediate()
	if err != nil {
		return nil, fmt.Errorf("security.issue_client_certificate: the certificate authority in %s cannot be loaded: %w", intermediateKeys, err)
	}
	names := []string{"localhost"}
	if c.Hostname != "" && c.Hostname != "localhost" {
		names = []string{c.Hostname, "localhost"}
	}
	cert, key, err := intermediate.NewClientCertificate(c.Application, names)
	if err != nil {
		return nil, fmt.Errorf("security.issue_client_certificate: issuing the certificate: %w", err)
	}
	leaf, err := pki.ParseCertificatePEM(cert)
	if err != nil {
		return nil, fmt.Errorf("security.issue_client_certificate: issuing the certificate: %w", err)
	}
	chain := []byte(cert)
	for _, above := range []*x509.Certificate{intermediate.Certificate, intermediate.CA} {
		chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: above.Raw})...)
	}

	// A key that is not the intermediate's, an authority that did not sign
	// it, or one that has expired or may not sign for clients.
	asClient := x509.VerifyOptions{
		Roots:         x509.NewCertPool(),
		Intermediates: x509.NewCertPool(),
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	asClient.Roots.AddCert(intermediate.CA)
	asClient.Intermediates.AddCert(intermediate.Certificate)
	if _, err := leaf.Verify(asClient); err != nil {
		return nil, fmt.Errorf("security.issue_client_certificate: a certificate issued from %s does not verify as a client's: %w", intermediateKeys, err)
	}
	if roots != nil {
		asClient.Roots = x509.NewCertPool()
		asClient.Roots.AppendCertsFromPEM(roots)
		if _, err := leaf.Verify(asClient); err != nil {
			return nil, ErrNotTrusted
		}
	}
	return &Pair{Cert: chain, Key: key, NotAfter: leaf.NotAfter}, nil
}

// issueExternal issues the NATS server's certificate for ExternalHosts
// from the intermediate certificate authority: the first host is its
// common name, every host a DNS name. The chain carries the intermediate,
// so an agent that trusts the authority above it verifies the server.
func (c Config) issueExternal() (*Pair, error) {
	hosts := c.ExternalHosts
	if len(hosts) == 0 {
		return nil, nil
	}
	intermediate, err := c.intermediate()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExternalHosts, err)
	}
	cert, key, err := intermediate.NewCertificate(hosts[0], hosts, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExternalHosts, err)
	}
	leaf, err := pki.ParseCertificatePEM(cert)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExternalHosts, err)
	}
	asServer := x509.VerifyOptions{
		Roots:         x509.NewCertPool(),
		Intermediates: x509.NewCertPool(),
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSName:       hosts[0],
	}
	asServer.Roots.AddCert(intermediate.CA)
	asServer.Intermediates.AddCert(intermediate.Certificate)
	if _, err := leaf.Verify(asServer); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrExternalHosts, err)
	}
	chain := []byte(cert)
	chain = append(chain, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: intermediate.Certificate.Raw})...)
	return &Pair{Cert: chain, Key: key, NotAfter: leaf.NotAfter}, nil
}

// Prepare does what one start of the services needs done before any of
// them reads a certificate: the bundle is written and, when asked for, the
// NATS clients' certificate and the external certificate are issued. Call
// it again at each start; what an earlier call issued is not kept.
func Prepare(c Config) (*Certificates, error) {
	out := &Certificates{cfg: c}
	if err := c.writeBundle(); err != nil {
		return nil, err
	}
	if c.Controller {
		pair, err := c.issueExternal()
		if err != nil {
			return nil, err
		}
		out.External = pair
	}
	if !c.IssueClientCertificate {
		return out, nil
	}
	// A controller elsewhere verifies against a file this process cannot
	// see, and one that asks for no certificate verifies none.
	var roots []byte
	if c.Controller && c.ClientCertificates {
		b, err := c.Trusted()
		if err != nil {
			return nil, err
		}
		roots = b
	}
	pair, err := c.issueClient(roots)
	if err != nil {
		return nil, err
	}
	out.Issued = pair
	return out, nil
}

// Check does what Prepare would and keeps nothing: it reads the
// certificate authorities, and issues and verifies the certificates a
// start would issue. It writes no file. It is for a command that validates
// a configuration.
func (c Config) Check() error {
	var roots []byte
	if c.bundled() || (c.IssueClientCertificate && c.Controller && c.ClientCertificates) {
		b, err := c.Trusted()
		if err != nil {
			return err
		}
		if c.Controller && c.ClientCertificates {
			roots = b
		}
	}
	if c.Controller {
		if _, err := c.issueExternal(); err != nil {
			return err
		}
	}
	if c.IssueClientCertificate {
		if _, err := c.issueClient(roots); err != nil {
			return err
		}
	}
	return nil
}

// Existing is the certificates of a process that prepares none: nothing is
// written and nothing issued. Its Client reads the pair in [security] and
// the file CAFilePath names, which another process's Prepare wrote when it
// is the bundle.
func Existing(c Config) *Certificates {
	return &Certificates{cfg: c}
}

// CAFile is the file of certificate authorities to give every server and
// the controller (ControllerConfig.CAFile).
func (p *Certificates) CAFile() string { return p.cfg.CAFilePath() }

// Client is what a NATS client of this process connects with: the key and
// certificate it presents and the certificate authorities it trusts. The
// pair is the one issued for this start, or the pair in [security] read
// now. It is never what an HTTPS server serves: those read the files.
func (p *Certificates) Client() (key, cert, ca []byte, err error) {
	if p.Issued != nil {
		key, cert = p.Issued.Key, p.Issued.Cert
	} else {
		if key, err = os.ReadFile(p.cfg.KeyFile); err != nil {
			return nil, nil, nil, errors.New("security.key_file: the file cannot be read")
		}
		if cert, err = os.ReadFile(p.cfg.CertFile); err != nil {
			return nil, nil, nil, errors.New("security.cert_file: the file cannot be read")
		}
	}
	if ca, err = os.ReadFile(p.CAFile()); err != nil {
		return nil, nil, nil, fmt.Errorf("%s: the file cannot be read", p.cfg.caKey())
	}
	return key, cert, ca, nil
}
