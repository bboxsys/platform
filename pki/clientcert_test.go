package pki

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"
)

func TestClientCertificateIsNotAServer(t *testing.T) {
	caFile, certFile, keyFile := writeIntermediateChain(t)
	intermediate, err := NewIntermediate(caFile, certFile, keyFile, "testing")
	if err != nil {
		t.Fatal(err)
	}
	certPEM, keyPEM, err := intermediate.NewClientCertificate("agent.example.com", []string{"agent.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ParseCertificatePEM(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatalf("extended key usage = %v, want clientAuth alone", leaf.ExtKeyUsage)
	}
	if leaf.KeyUsage&x509.KeyUsageCertSign != 0 {
		t.Fatal("a client leaf has CertSign")
	}
	if len(leaf.IPAddresses) != 0 {
		t.Fatalf("IP addresses = %v, want none", leaf.IPAddresses)
	}

	roots := x509.NewCertPool()
	roots.AddCert(intermediate.CA)
	inters := x509.NewCertPool()
	inters.AddCert(intermediate.Certificate)
	verify := func(usage x509.ExtKeyUsage) error {
		_, err := leaf.Verify(x509.VerifyOptions{
			DNSName:       "agent.example.com",
			Roots:         roots,
			Intermediates: inters,
			KeyUsages:     []x509.ExtKeyUsage{usage},
		})
		return err
	}
	if err := verify(x509.ExtKeyUsageClientAuth); err != nil {
		t.Fatalf("verify as a client: %v", err)
	}
	if err := verify(x509.ExtKeyUsageServerAuth); err == nil {
		t.Fatal("a client leaf verifies as a server")
	}

	// Served as a TLS server with its chain, the pair is refused by a
	// client that trusts the root alone and by one that trusts the root and
	// the intermediate.
	chainPEM, err := ParseCertificateX509ToPEM(intermediate.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(append(append([]byte{}, certPEM...), chainPEM...), keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	both := x509.NewCertPool()
	both.AddCert(intermediate.CA)
	both.AddCert(intermediate.Certificate)
	for name, pool := range map[string]*x509.CertPool{"root": roots, "root and intermediate": both} {
		t.Run(name, func(t *testing.T) {
			if err := handshake(t, pair, pool, "agent.example.com"); err == nil {
				t.Fatal("a handshake with a client leaf as the server completed")
			}
		})
	}
}

// handshake serves TLS with pair on the loopback and dials it as a client
// that trusts pool and expects name.
func handshake(t *testing.T, pair tls.Certificate, pool *x509.CertPool, name string) error {
	t.Helper()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_ = conn.(*tls.Conn).Handshake()
		conn.Close()
	}()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", ln.Addr().String(), &tls.Config{RootCAs: pool, ServerName: name})
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}

func TestOnlyACertificateAuthoritySigns(t *testing.T) {
	caFile, certFile, keyFile := writeIntermediateChain(t)
	intermediate, err := NewIntermediate(caFile, certFile, keyFile, "testing")
	if err != nil {
		t.Fatal(err)
	}
	if intermediate.CA.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Fatal("the root lacks CertSign")
	}
	if intermediate.Certificate.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Fatal("the intermediate lacks CertSign")
	}

	leaves := map[string]func() (*x509.Certificate, error){
		"intermediate server leaf": func() (*x509.Certificate, error) {
			c, _, err := intermediate.NewCertificate("srv.example.com", []string{"srv.example.com"}, []string{"127.0.0.1"})
			if err != nil {
				return nil, err
			}
			return ParseCertificatePEM(c)
		},
		"intermediate client leaf": func() (*x509.Certificate, error) {
			c, _, err := intermediate.NewClientCertificate("agent.example.com", []string{"agent.example.com"})
			if err != nil {
				return nil, err
			}
			return ParseCertificatePEM(c)
		},
		"intermediate x509 leaf": func() (*x509.Certificate, error) {
			c, _, err := intermediate.NewX509Certificate("srv.example.com", []string{"srv.example.com"}, nil)
			return c, err
		},
		"root leaf": func() (*x509.Certificate, error) {
			ca, err := NewCA("testca", "testing")
			if err != nil {
				return nil, err
			}
			c, _, err := ca.NewX509Certificate("other.example.com", []string{"other.example.com"}, nil)
			return c, err
		},
	}
	for name, issue := range leaves {
		t.Run(name, func(t *testing.T) {
			leaf, err := issue()
			if err != nil {
				t.Fatal(err)
			}
			if leaf.IsCA {
				t.Fatal("a leaf is a CA")
			}
			if leaf.KeyUsage&x509.KeyUsageCertSign != 0 {
				t.Fatal("a leaf has CertSign")
			}
		})
	}

	// A server leaf keeps both usages and still serves.
	c, _, err := intermediate.NewCertificate("srv.example.com", []string{"srv.example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ParseCertificatePEM(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaf.ExtKeyUsage) != 2 {
		t.Fatalf("server leaf extended key usage = %v, want serverAuth and clientAuth", leaf.ExtKeyUsage)
	}
}
