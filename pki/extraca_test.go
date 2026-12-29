package pki

import (
	"encoding/pem"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWithExtraCATrustsTheFileBesideTheSystemRoots(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw})
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}

	plain, err := WithExtraCA(nil, "")
	if err != nil || plain != nil {
		t.Fatalf("no CA file: got %v, %v; want the base unchanged", plain, err)
	}
	if _, err := (&http.Client{}).Get(ts.URL); err == nil {
		t.Fatal("the test server's certificate was trusted without the CA file")
	}

	rt, err := WithExtraCA(nil, caFile)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: rt}).Get(ts.URL)
	if err != nil {
		t.Fatalf("with the CA file: %v", err)
	}
	resp.Body.Close()
	if http.DefaultTransport.(*http.Transport).TLSClientConfig != nil &&
		http.DefaultTransport.(*http.Transport).TLSClientConfig.RootCAs != nil {
		t.Fatal("the default transport was modified")
	}
}

func TestWithExtraCARejectsAFileWithoutCertificates(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WithExtraCA(nil, empty); err == nil {
		t.Fatal("accepted a file without certificates")
	}
	_, err := WithExtraCA(nil, filepath.Join(t.TempDir(), "absent.pem"))
	if err == nil || strings.Contains(err.Error(), "absent") || strings.Contains(err.Error(), "/") {
		t.Fatalf("a missing file: %v; want an error without its path", err)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v does not say what is wrong", err)
	}
}

type notATransport struct{ http.RoundTripper }

func TestWithExtraCANeedsATransportItCanClone(t *testing.T) {
	if _, err := WithExtraCA(notATransport{}, "ca.pem"); err == nil {
		t.Fatal("accepted a round tripper it cannot clone")
	}
	base := &http.Transport{MaxIdleConns: 7}
	if rt, err := WithExtraCA(base, ""); err != nil || rt != http.RoundTripper(base) {
		t.Fatalf("got %v, %v; want the base as it is", rt, err)
	}
}
