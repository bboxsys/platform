package host

import (
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestGetHost(t *testing.T) {
	host, err := GetHost()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("host: %#v\n", host)
}

// A resolver that does not answer holds nobody: the name is given up with an
// error a caller can tell from a name that does not exist.
func TestGetHostnameGivesUpOnAResolverThatDoesNotAnswer(t *testing.T) {
	oldLookup, oldTimeout := lookupFQDN, hostnameTimeout
	t.Cleanup(func() { lookupFQDN, hostnameTimeout = oldLookup, oldTimeout })

	hostnameTimeout = 20 * time.Millisecond
	silent := make(chan struct{})
	t.Cleanup(func() { close(silent) })
	lookupFQDN = func() (string, error) { <-silent; return "late.example.com", nil }
	got := make(chan error, 1)
	go func() {
		name, err := GetHostname()
		if name != "" {
			t.Errorf("name %q without an answer", name)
		}
		got <- err
	}()
	select {
	case err := <-got:
		if !errors.Is(err, ErrHostnameTimeout) {
			t.Errorf("err = %v, want ErrHostnameTimeout", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("GetHostname waits for the resolver")
	}

	// What reads the host itself takes the name it has of itself then.
	own, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if name, err := recordedHostname(); err != nil || name != own {
		t.Errorf("the recorded name is %q (%v), want %q", name, err, own)
	}

	hostnameTimeout = time.Minute
	lookupFQDN = func() (string, error) { return "host.example.com", nil }
	if name, err := GetHostname(); err != nil || name != "host.example.com" {
		t.Errorf("an answer: %q, %v", name, err)
	}
	unknown := errors.New("no such host")
	lookupFQDN = func() (string, error) { return "", unknown }
	if _, err := GetHostname(); !errors.Is(err, unknown) {
		t.Errorf("a lookup that fails: %v", err)
	}
	if _, err := recordedHostname(); !errors.Is(err, unknown) {
		t.Errorf("a lookup that fails is recorded as a name: %v", err)
	}
	lookupFQDN = func() (string, error) { return "", nil }
	if _, err := GetHostname(); err == nil {
		t.Error("an empty name is no error")
	}
}
