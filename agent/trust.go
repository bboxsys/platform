package agent

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"time"
)

// httpTimeout bounds one call to the admin server.
const httpTimeout = 30 * time.Second

// extraCA reads --ca-file, or answers nil without one.
func (a *app) extraCA() ([]byte, error) {
	if a.caFile == "" {
		return nil, nil
	}
	data, err := os.ReadFile(a.caFile)
	if err != nil {
		return nil, fmt.Errorf("error reading --ca-file: %w", err)
	}
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("no certificate in --ca-file %s", a.caFile)
	}
	return data, nil
}

// caBundle is the certificate authorities the agent trusts besides the
// system roots: the configuration's bundle and --ca-file.
func (a *app) caBundle(configCA []byte) ([]byte, error) {
	extra, err := a.extraCA()
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.Write(configCA)
	if len(configCA) > 0 && !bytes.HasSuffix(configCA, []byte("\n")) {
		b.WriteByte('\n')
	}
	b.Write(extra)
	return b.Bytes(), nil
}

// rootPool is the system roots with caBundle added. Verification is never
// turned off.
func (a *app) rootPool(configCA []byte) (*x509.CertPool, error) {
	bundle, err := a.caBundle(configCA)
	if err != nil {
		return nil, err
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(bundle)
	return pool, nil
}

// httpClient is an HTTPS client that trusts rootPool and names serverName
// when it is not the URL's host.
func (a *app) httpClient(configCA []byte, serverName string) (*http.Client, error) {
	pool, err := a.rootPool(configCA)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12}
	return &http.Client{Transport: transport, Timeout: httpTimeout}, nil
}
