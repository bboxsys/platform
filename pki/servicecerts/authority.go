package servicecerts

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/bboxsys/platform/pki"
)

// The files WriteAuthority writes into its directory.
const (
	RootCertFile         = "ca.cert.pem"
	RootKeyFile          = "ca.key.pem"
	IntermediateCertFile = "intermediate.cert.pem"
	IntermediateKeyFile  = "intermediate.key.pem"
)

// Authority is where WriteAuthority wrote a certificate authority.
type Authority struct {
	// RootCert is admin_server.intermediate_ca_file.
	RootCert string
	// RootKey signs the next intermediate and nothing else. No process
	// reads it: it can be taken offline.
	RootKey string
	// IntermediateCert and IntermediateKey are what the admin server signs
	// with: admin_server.intermediate_cert_file and intermediate_key_file.
	IntermediateCert string
	IntermediateKey  string
}

// WriteAuthority writes a root certificate authority named name and an
// intermediate signed by it (name with "-intermediate") into dir, which is
// created when missing, for admin_server.intermediate_ca_file,
// intermediate_cert_file and intermediate_key_file. The admin server signs
// with the intermediate: the certificate of every agent that registers
// and, with security.issue_client_certificate, the one the process's own
// NATS clients present.
//
// It writes nothing when one of the four files exists: a root that is
// replaced orphans every certificate issued under the old one. The keys
// have mode 0600 from the moment they are created.
func WriteAuthority(dir, name, org string) (*Authority, error) {
	if dir == "" || name == "" {
		return nil, errors.New("a directory and a name are required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	at := &Authority{
		RootCert:         filepath.Join(dir, RootCertFile),
		RootKey:          filepath.Join(dir, RootKeyFile),
		IntermediateCert: filepath.Join(dir, IntermediateCertFile),
		IntermediateKey:  filepath.Join(dir, IntermediateKeyFile),
	}
	for _, file := range []string{at.RootCert, at.RootKey, at.IntermediateCert, at.IntermediateKey} {
		if _, err := os.Lstat(file); err == nil {
			return nil, fmt.Errorf("%s exists; nothing was written", file)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}

	ca, err := pki.NewCA(name, org)
	if err != nil {
		return nil, fmt.Errorf("generating the root: %w", err)
	}
	rootKey, err := x509.MarshalPKCS8PrivateKey(ca.PrivateKey)
	if err != nil {
		return nil, err
	}
	intermediateName := name + "-intermediate"
	intermediate, key, err := ca.NewIntermediateX509Certificate(intermediateName, []string{intermediateName}, nil)
	if err != nil {
		return nil, fmt.Errorf("generating the intermediate: %w", err)
	}
	intermediateKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	for _, f := range []struct {
		path, block string
		der         []byte
		mode        os.FileMode
	}{
		{at.RootCert, "CERTIFICATE", ca.Certificate.Raw, 0o644},
		{at.RootKey, "PRIVATE KEY", rootKey, 0o600},
		{at.IntermediateCert, "CERTIFICATE", intermediate.Raw, 0o644},
		{at.IntermediateKey, "PRIVATE KEY", intermediateKey, 0o600},
	} {
		if err := writeNewPEM(f.path, f.block, f.der, f.mode); err != nil {
			return nil, err
		}
	}
	return at, nil
}

// writeNewPEM writes one PEM block to a file that must not exist. The file
// has its mode from the moment it is created: a key is never readable by
// anyone else, even for the time a chmod would take.
func writeNewPEM(path, block string, der []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	err = pem.Encode(f, &pem.Block{Type: block, Bytes: der})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// AuthorityDir is the directory, in the data directory, of the authority
// EnsureAuthority makes.
const AuthorityDir = "pki"

// EnsureAuthority gives a configuration that issues certificates
// (IssueClientCertificate or ExternalHosts) but names no intermediate
// authority one of its own: the files of AuthorityDir in the data
// directory, written on first use (WriteAuthority, named Application with
// "-ca"). It reports whether it wrote them. A configuration that names any
// of the three files is left as it is, and so is one that issues nothing.
//
// The root's key then stays beside the intermediate's, in a directory of
// mode 0700. Move it away to keep it offline; nothing reads it.
func (c *Config) EnsureAuthority() (created bool, err error) {
	if !c.IssueClientCertificate && len(c.ExternalHosts) == 0 {
		return false, nil
	}
	if c.IntermediateCAFile != "" || c.IntermediateCertFile != "" || c.IntermediateKeyFile != "" {
		return false, nil
	}
	if c.DataDir == "" {
		return false, errors.New("app.root_path is needed for the certificate authority")
	}
	dir := filepath.Join(c.DataDir, AuthorityDir)
	at := &Authority{
		RootCert:         filepath.Join(dir, RootCertFile),
		IntermediateCert: filepath.Join(dir, IntermediateCertFile),
		IntermediateKey:  filepath.Join(dir, IntermediateKeyFile),
	}
	if _, err := os.Lstat(at.IntermediateKey); errors.Is(err, os.ErrNotExist) {
		name := c.Application
		if name == "" {
			name = "platform"
		}
		if at, err = WriteAuthority(dir, name+"-ca", name); err != nil {
			return false, fmt.Errorf("the certificate authority in app.root_path: %w", err)
		}
		created = true
	} else if err != nil {
		return false, err
	}
	c.IntermediateCAFile, c.IntermediateCertFile, c.IntermediateKeyFile = at.RootCert, at.IntermediateCert, at.IntermediateKey
	return created, nil
}
