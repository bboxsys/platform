package controller

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/bboxsys/platform/internal/natsnonce"
	"github.com/nats-io/jwt/v2"
	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
)

// leafHandshakeFirst is whether the leaf listener expects TLS first:
// LeafHandshakeFirst when set, else HandshakeFirst.
func leafHandshakeFirst(cfg ControllerConfig) bool {
	if cfg.LeafHandshakeFirst != nil {
		return *cfg.LeafHandshakeFirst
	}
	return cfg.HandshakeFirst
}

// ValidateLeafRemotes checks cfg.LeafRemotes as NewController will, so a
// host can refuse a configuration before it closes a running controller.
// Errors name the remote by its index and the field, never a value.
func ValidateLeafRemotes(cfg ControllerConfig) error {
	for i, r := range cfg.LeafRemotes {
		if _, err := remoteLeafOpts(r, cfg.SystemAccountID); err != nil {
			return fmt.Errorf("leaf remote %d: %w", i, err)
		}
	}
	return nil
}

// LeafRemoteOptions is r as nats-server takes it, for a process that runs a
// server of its own for the link alone and no controller. The remote names
// an account of that server.
func LeafRemoteOptions(r LeafRemote) (*natsd.RemoteLeafOpts, error) { return remoteLeafOpts(r, "") }

// remoteLeafOpts turns r into nats-server's remote. The connection is
// signed from memory: the seed never reaches a file or an error.
func remoteLeafOpts(r LeafRemote, systemAccount string) (*natsd.RemoteLeafOpts, error) {
	if !nkeys.IsValidPublicAccountKey(r.LocalAccount) {
		return nil, errors.New("LocalAccount is not an account public key")
	}
	if r.LocalAccount == systemAccount {
		return nil, errors.New("LocalAccount is the system account")
	}
	if len(r.URLs) == 0 {
		return nil, errors.New("URLs is empty")
	}
	o := &natsd.RemoteLeafOpts{
		LocalAccount: r.LocalAccount,
		DenyImports:  append([]string(nil), r.DenyImports...),
		DenyExports:  append([]string(nil), r.DenyExports...),
		// A hub behind a passthrough route advertises addresses a node
		// cannot reach: the node dials its configured URLs alone.
		IgnoreDiscoveredServers: true,
	}
	var websocket bool
	for i, raw := range r.URLs {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("URLs[%d] does not parse", i)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "tls" && scheme != "wss" {
			return nil, fmt.Errorf("URLs[%d] is neither tls:// nor wss://", i)
		}
		// nats-server refuses a remote that mixes the two.
		if i == 0 {
			websocket = scheme == "wss"
		} else if websocket != (scheme == "wss") {
			return nil, errors.New("URLs mix tls:// and wss://")
		}
		o.URLs = append(o.URLs, u)
	}

	if r.JWT == "" || r.Seed == "" {
		return nil, errors.New("JWT and Seed are required")
	}
	kp, err := nkeys.FromSeed([]byte(r.Seed))
	if err != nil {
		return nil, errors.New("Seed is not an nkey seed")
	}
	publicKey, err := kp.PublicKey()
	if err != nil || !nkeys.IsValidPublicUserKey(publicKey) {
		return nil, errors.New("Seed is not a user seed")
	}
	claims, err := jwt.DecodeUserClaims(r.JWT)
	if err != nil {
		return nil, errors.New("JWT is not a user JWT")
	}
	if claims.Subject != publicKey {
		return nil, errors.New("JWT is not for the key of Seed")
	}
	token := r.JWT
	o.SignatureCB = func(nonce []byte) (string, []byte, error) {
		sig, err := natsnonce.Sign(kp, nonce)
		return token, sig, err
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: r.ServerName}
	if len(r.CertPEM) > 0 || len(r.KeyPEM) > 0 {
		pair, err := tls.X509KeyPair(r.CertPEM, r.KeyPEM)
		if err != nil {
			return nil, errors.New("CertPEM and KeyPEM are not a pair")
		}
		tlsConfig.Certificates = []tls.Certificate{pair}
	}
	if len(r.CAPEM) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(r.CAPEM) {
			return nil, errors.New("CAPEM holds no certificate")
		}
		tlsConfig.RootCAs = pool
	}
	o.TLS = true
	o.TLSConfig = tlsConfig
	// TLS first means nothing on WebSocket, where TLS precedes the
	// upgrade request anyway.
	o.TLSHandshakeFirst = r.HandshakeFirst && !websocket
	return o, nil
}
