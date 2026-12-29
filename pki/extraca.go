package pki

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
)

// WithExtraCA returns a transport that trusts the system's roots and the
// certificates in caFile, a PEM file, for the client of a service whose
// certificate a private authority issued. base is cloned, never modified,
// and nil means http.DefaultTransport; the roots replace those base had.
// An empty caFile returns base as it is. The file is read once, here. An
// error names neither the path nor where it came from: the caller adds
// its own setting's name.
func WithExtraCA(base http.RoundTripper, caFile string) (http.RoundTripper, error) {
	if caFile == "" {
		return base, nil
	}
	if base == nil {
		base = http.DefaultTransport
	}
	t, ok := base.(*http.Transport)
	if !ok {
		return nil, errors.New("pki: a CA file needs an *http.Transport")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err // what is wrong, without the path
		}
		return nil, fmt.Errorf("pki: the CA file cannot be read: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("pki: the CA file holds no certificate")
	}
	clone := t.Clone()
	if clone.TLSClientConfig == nil {
		clone.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	clone.TLSClientConfig.RootCAs = pool
	return clone, nil
}
