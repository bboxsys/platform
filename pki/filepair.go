package pki

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultFilePairInterval is how often a started FilePair reads its files
// again when FilePairOptions.Interval is not set.
const DefaultFilePairInterval = 30 * time.Second

// FilePairOptions names the files a FilePair serves from.
type FilePairOptions struct {
	// CertFile is the PEM certificate file: the leaf first, then any
	// intermediates.
	CertFile string
	// KeyFile is the PEM private key file of the leaf.
	KeyFile string
	// Interval is the time between two reads of the files once Start has
	// been called. Default DefaultFilePairInterval.
	Interval time.Duration
	// OnReload is called after a changed pair has replaced the served one.
	// It is not called for the pair NewFilePair loads.
	OnReload func(certificate *tls.Certificate)
	// OnError is called once when the files stop holding a usable pair,
	// and again only when the error changes or after a pair has loaded in
	// between. The error names the file and the kind of failure, never key
	// material. The pair served before stays served.
	OnError func(err error)
}

// FilePair is a TLS certificate read from a certificate file and a key file
// that follows the files when they change. It compares what the files hold,
// not their inodes or times, so it follows a Kubernetes Secret volume, where
// the files are symbolic links into a directory that is swapped as a whole.
//
// A pair replaces the served one only when both files parse and the key
// belongs to the certificate; until then the earlier pair stays served.
// GetCertificate and GetClientCertificate plug into a tls.Config, so one
// FilePair can serve an HTTP server, a NATS server and a client at once.
//
// The callbacks run on the goroutine that reloads; they must not call Stop.
type FilePair struct {
	o        FilePairOptions
	interval time.Duration

	current atomic.Pointer[tls.Certificate]

	// mu serializes reloads and guards what follows.
	mu      sync.Mutex
	certPEM []byte // the files as they were when current was loaded
	keyPEM  []byte
	failure string // the failure already reported; empty when the files are good

	// life guards the reload goroutine.
	life    sync.Mutex
	started bool
	stopped bool
	stop    chan struct{}
	done    chan struct{}
}

// NewFilePair loads the pair. It fails when a file is not named, cannot be
// read or parsed, or when the key does not belong to the certificate. The
// files are not read again until Start or Reload is called.
func NewFilePair(options FilePairOptions) (*FilePair, error) {
	if options.CertFile == "" || options.KeyFile == "" {
		return nil, errors.New("pki: a certificate file and a key file are both required")
	}
	interval := options.Interval
	if interval <= 0 {
		interval = DefaultFilePairInterval
	}
	p := &FilePair{
		o:        options,
		interval: interval,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	certPEM, keyPEM, err := p.read()
	if err != nil {
		return nil, err
	}
	certificate, err := parsePair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	p.certPEM, p.keyPEM = certPEM, keyPEM
	p.current.Store(certificate)
	return p, nil
}

// Certificate returns the pair being served. Its Leaf is set. The value is
// shared: do not change it.
func (p *FilePair) Certificate() *tls.Certificate {
	return p.current.Load()
}

// GetCertificate is a tls.Config.GetCertificate: every handshake gets the
// pair being served at that moment.
func (p *FilePair) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return p.current.Load(), nil
}

// GetClientCertificate is a tls.Config.GetClientCertificate, for a client
// that presents the pair.
func (p *FilePair) GetClientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	return p.current.Load(), nil
}

// Reload reads the files now. It reports whether a changed pair replaced
// the served one. On an error the served pair is unchanged.
func (p *FilePair) Reload() (bool, error) {
	p.mu.Lock()
	certPEM, keyPEM, err := p.read()
	if err == nil && bytes.Equal(certPEM, p.certPEM) && bytes.Equal(keyPEM, p.keyPEM) {
		// The files hold the served pair, perhaps again after a failure.
		p.failure = ""
		p.mu.Unlock()
		return false, nil
	}
	var certificate *tls.Certificate
	if err == nil {
		certificate, err = parsePair(certPEM, keyPEM)
	}
	if err != nil {
		report := p.failure != err.Error()
		p.failure = err.Error()
		p.mu.Unlock()
		if report && p.o.OnError != nil {
			p.o.OnError(err)
		}
		return false, err
	}
	p.certPEM, p.keyPEM = certPEM, keyPEM
	p.failure = ""
	p.current.Store(certificate)
	p.mu.Unlock()
	if p.o.OnReload != nil {
		p.o.OnReload(certificate)
	}
	return true, nil
}

// Start begins reading the files every Interval on a goroutine of its own.
// A second call does nothing, and neither does a call after Stop.
func (p *FilePair) Start() {
	p.life.Lock()
	defer p.life.Unlock()
	if p.started || p.stopped {
		return
	}
	p.started = true
	go p.run()
}

// Stop ends the goroutine Start began and waits for it to return. The pair
// stays served as it is. Stop may be called more than once, and before
// Start.
func (p *FilePair) Stop() {
	p.life.Lock()
	if !p.stopped {
		p.stopped = true
		close(p.stop)
	}
	started := p.started
	p.life.Unlock()
	if started {
		<-p.done
	}
}

func (p *FilePair) run() {
	defer close(p.done)
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			// The outcome goes to OnReload and OnError.
			_, _ = p.Reload()
		}
	}
}

// read returns what the two files hold. The certificate is read before and
// after the key: when it changed in between, the files were being replaced
// and are read again, so a swap in the middle of a read is not taken for a
// pair that does not match.
func (p *FilePair) read() (certPEM, keyPEM []byte, err error) {
	for attempt := 0; attempt < 3; attempt++ {
		certPEM, err = os.ReadFile(p.o.CertFile)
		if err != nil {
			return nil, nil, fmt.Errorf("pki: reading the certificate file: %w", err)
		}
		keyPEM, err = os.ReadFile(p.o.KeyFile)
		if err != nil {
			return nil, nil, fmt.Errorf("pki: reading the key file: %w", err)
		}
		again, err := os.ReadFile(p.o.CertFile)
		if err != nil {
			return nil, nil, fmt.Errorf("pki: reading the certificate file: %w", err)
		}
		if bytes.Equal(certPEM, again) {
			break
		}
	}
	return certPEM, keyPEM, nil
}

// parsePair builds the certificate. tls.X509KeyPair refuses a key that does
// not belong to the leaf; its errors say what failed and carry no bytes of
// either file.
func parsePair(certPEM, keyPEM []byte) (*tls.Certificate, error) {
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("pki: certificate and key files: %w", err)
	}
	if certificate.Leaf == nil {
		leaf, err := x509.ParseCertificate(certificate.Certificate[0])
		if err != nil {
			return nil, fmt.Errorf("pki: certificate file: %w", err)
		}
		certificate.Leaf = leaf
	}
	return &certificate, nil
}
