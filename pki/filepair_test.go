package pki

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testPair returns a self-signed certificate and its key as PEM. The
// common name tells one pair from another.
func testPair(t *testing.T, name string) (certPEM, keyPEM []byte) {
	t.Helper()
	certificate, key, err := NewCertificateAndPrivateKeyPEM(&CertificateOptions{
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

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func servedName(p *FilePair) string {
	return p.Certificate().Leaf.Subject.CommonName
}

// waitFor polls until ok, for at most five seconds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// reports collects what a FilePair tells its callbacks.
type reports struct {
	mu      sync.Mutex
	reloads []string
	errors  []string
}

func (r *reports) options(certFile, keyFile string) FilePairOptions {
	return FilePairOptions{
		CertFile: certFile,
		KeyFile:  keyFile,
		Interval: 10 * time.Millisecond,
		OnReload: func(certificate *tls.Certificate) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.reloads = append(r.reloads, certificate.Leaf.Subject.CommonName)
		},
		OnError: func(err error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.errors = append(r.errors, err.Error())
		},
	}
}

func (r *reports) counts() (reloads, errors int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reloads), len(r.errors)
}

func TestFilePairLoadsAndReloads(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := testPair(t, "pair-a")
	writeFile(t, certFile, certA)
	writeFile(t, keyFile, keyA)

	var r reports
	p, err := NewFilePair(r.options(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := servedName(p); got != "pair-a" {
		t.Fatalf("served %q, want pair-a", got)
	}
	served, err := p.GetCertificate(nil)
	if err != nil || served != p.Certificate() {
		t.Fatalf("GetCertificate = %v, %v", served, err)
	}
	client, err := p.GetClientCertificate(nil)
	if err != nil || client != p.Certificate() {
		t.Fatalf("GetClientCertificate = %v, %v", client, err)
	}

	// Unchanged files are not a reload.
	if changed, err := p.Reload(); changed || err != nil {
		t.Fatalf("Reload on unchanged files = %v, %v", changed, err)
	}

	certB, keyB := testPair(t, "pair-b")
	writeFile(t, certFile, certB)
	writeFile(t, keyFile, keyB)
	if changed, err := p.Reload(); !changed || err != nil {
		t.Fatalf("Reload on a new pair = %v, %v", changed, err)
	}
	if got := servedName(p); got != "pair-b" {
		t.Fatalf("served %q, want pair-b", got)
	}
	if reloads, errors := r.counts(); reloads != 1 || errors != 0 {
		t.Fatalf("reloads %d, errors %d; want 1 and 0", reloads, errors)
	}
}

func TestFilePairKeepsThePairOnABadOne(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := testPair(t, "pair-a")
	certB, keyB := testPair(t, "pair-b")
	writeFile(t, certFile, certA)
	writeFile(t, keyFile, keyA)

	var r reports
	p, err := NewFilePair(r.options(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}

	// Half of an update: the new certificate with the old key.
	writeFile(t, certFile, certB)
	for i := 0; i < 3; i++ {
		if changed, err := p.Reload(); changed || err == nil {
			t.Fatalf("Reload on a mismatched pair = %v, %v", changed, err)
		}
	}
	if got := servedName(p); got != "pair-a" {
		t.Fatalf("served %q after a mismatch, want pair-a", got)
	}
	if _, errors := r.counts(); errors != 1 {
		t.Fatalf("a failure that lasts was reported %d times, want 1", errors)
	}

	// A different failure is reported once more.
	writeFile(t, keyFile, []byte("not a key"))
	for i := 0; i < 3; i++ {
		if changed, err := p.Reload(); changed || err == nil {
			t.Fatalf("Reload on a garbage key = %v, %v", changed, err)
		}
	}
	if err := os.Remove(certFile); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if changed, err := p.Reload(); changed || err == nil {
			t.Fatalf("Reload on a missing certificate = %v, %v", changed, err)
		}
	}
	if got := servedName(p); got != "pair-a" {
		t.Fatalf("served %q after garbage, want pair-a", got)
	}
	if _, errors := r.counts(); errors != 3 {
		t.Fatalf("three failures were reported %d times, want 3", errors)
	}
	r.mu.Lock()
	for _, message := range r.errors {
		if strings.Contains(message, "PRIVATE KEY-----") || strings.Contains(message, "not a key") {
			t.Fatalf("an error carries file content: %q", message)
		}
	}
	r.mu.Unlock()

	// Fixed: the new pair is served.
	writeFile(t, certFile, certB)
	writeFile(t, keyFile, keyB)
	if changed, err := p.Reload(); !changed || err != nil {
		t.Fatalf("Reload on the fixed pair = %v, %v", changed, err)
	}
	if got := servedName(p); got != "pair-b" {
		t.Fatalf("served %q after the fix, want pair-b", got)
	}

	// The same failure after a good pair is a new failure.
	writeFile(t, keyFile, keyA)
	if changed, err := p.Reload(); changed || err == nil {
		t.Fatalf("Reload on a mismatched pair = %v, %v", changed, err)
	}
	if _, errors := r.counts(); errors != 4 {
		t.Fatalf("errors %d, want 4", errors)
	}

	// Back to the served pair: nothing to load, and the failure is over.
	writeFile(t, keyFile, keyB)
	if changed, err := p.Reload(); changed || err != nil {
		t.Fatalf("Reload on the served pair = %v, %v", changed, err)
	}
	writeFile(t, keyFile, keyA)
	if _, err := p.Reload(); err == nil {
		t.Fatal("Reload on a mismatched pair succeeded")
	}
	if reloads, errors := r.counts(); reloads != 1 || errors != 5 {
		t.Fatalf("reloads %d, errors %d; want 1 and 5", reloads, errors)
	}
}

// secretVolume lays files out as a Kubernetes Secret volume does: the
// named files are symbolic links through ..data, which is itself a link
// to a directory of the real files and is replaced with a rename.
type secretVolume struct {
	t   *testing.T
	dir string
	n   int
}

func newSecretVolume(t *testing.T, certPEM, keyPEM []byte) *secretVolume {
	t.Helper()
	v := &secretVolume{t: t, dir: t.TempDir()}
	v.swap(certPEM, keyPEM)
	for _, name := range []string{"tls.crt", "tls.key"} {
		if err := os.Symlink(filepath.Join("..data", name), filepath.Join(v.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func (v *secretVolume) certFile() string { return filepath.Join(v.dir, "tls.crt") }
func (v *secretVolume) keyFile() string  { return filepath.Join(v.dir, "tls.key") }

// swap writes a new directory of files and points ..data at it atomically.
func (v *secretVolume) swap(certPEM, keyPEM []byte) {
	v.t.Helper()
	v.n++
	name := "..version_" + string(rune('0'+v.n))
	if err := os.Mkdir(filepath.Join(v.dir, name), 0o700); err != nil {
		v.t.Fatal(err)
	}
	writeFile(v.t, filepath.Join(v.dir, name, "tls.crt"), certPEM)
	writeFile(v.t, filepath.Join(v.dir, name, "tls.key"), keyPEM)
	tmp := filepath.Join(v.dir, "..data_tmp")
	if err := os.Symlink(name, tmp); err != nil {
		v.t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(v.dir, "..data")); err != nil {
		v.t.Fatal(err)
	}
}

func TestFilePairFollowsASymlinkSwap(t *testing.T) {
	certA, keyA := testPair(t, "pair-a")
	volume := newSecretVolume(t, certA, keyA)

	var r reports
	p, err := NewFilePair(r.options(volume.certFile(), volume.keyFile()))
	if err != nil {
		t.Fatal(err)
	}
	p.Start()
	defer p.Stop()
	if got := servedName(p); got != "pair-a" {
		t.Fatalf("served %q, want pair-a", got)
	}

	certB, keyB := testPair(t, "pair-b")
	volume.swap(certB, keyB)
	waitFor(t, "the swapped pair", func() bool { return servedName(p) == "pair-b" })
	if reloads, errors := r.counts(); reloads != 1 || errors != 0 {
		t.Fatalf("reloads %d, errors %d; want 1 and 0", reloads, errors)
	}
}

func TestNewFilePairFailsOnABadPair(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := testPair(t, "pair-a")
	_, keyB := testPair(t, "pair-b")

	if _, err := NewFilePair(FilePairOptions{CertFile: certFile}); err == nil {
		t.Fatal("no key file: want an error")
	}
	if _, err := NewFilePair(FilePairOptions{KeyFile: keyFile}); err == nil {
		t.Fatal("no certificate file: want an error")
	}
	if _, err := NewFilePair(FilePairOptions{CertFile: certFile, KeyFile: keyFile}); err == nil {
		t.Fatal("missing files: want an error")
	}
	writeFile(t, certFile, certA)
	writeFile(t, keyFile, keyB)
	if _, err := NewFilePair(FilePairOptions{CertFile: certFile, KeyFile: keyFile}); err == nil {
		t.Fatal("a key of another certificate: want an error")
	}
	writeFile(t, keyFile, []byte("not a key"))
	if _, err := NewFilePair(FilePairOptions{CertFile: certFile, KeyFile: keyFile}); err == nil {
		t.Fatal("a garbage key: want an error")
	}
	writeFile(t, keyFile, keyA)
	p, err := NewFilePair(FilePairOptions{CertFile: certFile, KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	if p.interval != DefaultFilePairInterval {
		t.Fatalf("interval %v, want the default %v", p.interval, DefaultFilePairInterval)
	}
}

func TestFilePairStop(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	certA, keyA := testPair(t, "pair-a")
	certB, keyB := testPair(t, "pair-b")
	writeFile(t, certFile, certA)
	writeFile(t, keyFile, keyA)

	var r reports
	p, err := NewFilePair(r.options(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	p.Start()
	p.Start()
	writeFile(t, certFile, certB)
	writeFile(t, keyFile, keyB)
	waitFor(t, "the new pair", func() bool { return servedName(p) == "pair-b" })

	p.Stop()
	select {
	case <-p.done:
	default:
		t.Fatal("the reload goroutine is still running after Stop")
	}
	p.Stop()
	p.Start() // nothing after Stop

	writeFile(t, certFile, certA)
	writeFile(t, keyFile, keyA)
	time.Sleep(100 * time.Millisecond)
	if got := servedName(p); got != "pair-b" {
		t.Fatalf("served %q after Stop, want pair-b", got)
	}

	// Stop before Start returns at once and leaves nothing to start.
	q, err := NewFilePair(r.options(certFile, keyFile))
	if err != nil {
		t.Fatal(err)
	}
	q.Stop()
	q.Start()
	q.life.Lock()
	started := q.started
	q.life.Unlock()
	if started {
		t.Fatal("Start after Stop began a goroutine")
	}
}
