package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// vault is the admin's side of the contract for one agent.
type vault struct {
	mu      sync.Mutex
	secrets map[string]*Secret // current versions
	granted map[string]bool
	reads   int
}

func newVault() *vault {
	return &vault{secrets: map[string]*Secret{}, granted: map[string]bool{}}
}

func (v *vault) put(name string, values map[string]string) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	version := 1
	if s, ok := v.secrets[name]; ok {
		version = s.Version + 1
	}
	v.secrets[name] = &Secret{Name: name, Version: version, Values: values, CreatedAt: time.Now()}
	v.granted[name] = true
	return version
}

func (v *vault) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/v1/agents/me/secrets" {
		refs := []Ref{}
		for name, s := range v.secrets {
			if v.granted[name] {
				refs = append(refs, Ref{Name: name, Version: s.Version})
			}
		}
		json.NewEncoder(w).Encode(refs)
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, "/api/v1/secrets/")
	name, ok2 := strings.CutSuffix(name, "/value")
	s := v.secrets[name]
	if !ok || !ok2 || s == nil || !v.granted[name] {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"secret not found"}`)
		return
	}
	if q := r.URL.Query().Get("version"); q != "" && q != strconv.Itoa(s.Version) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"secret not found"}`)
		return
	}
	v.reads++
	json.NewEncoder(w).Encode(s)
}

// Do serves the request in process.
func (v *vault) Do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req := httptest.NewRequestWithContext(ctx, method, path, body)
	rec := httptest.NewRecorder()
	v.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestSyncWritesFiles(t *testing.T) {
	v := newVault()
	v.put("db", map[string]string{"username": "app", "password": "s3cret"})
	v.put("token", map[string]string{"value": "abc"})
	dir := filepath.Join(t.TempDir(), "secrets")
	c := &Client{API: v, Dir: dir}
	ctx := context.Background()

	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "db", "password")); got != "s3cret" {
		t.Fatalf("password %q", got)
	}
	if got := readFile(t, filepath.Join(dir, "db", VersionFile)); got != "1\n" {
		t.Fatalf("version %q", got)
	}
	for _, p := range []string{dir, filepath.Join(dir, "db")} {
		if m := mode(t, p); m != 0o700 {
			t.Errorf("%s mode %o", p, m)
		}
	}
	for _, p := range []string{filepath.Join(dir, "db", "password"), filepath.Join(dir, "db", VersionFile)} {
		if m := mode(t, p); m != 0o600 {
			t.Errorf("%s mode %o", p, m)
		}
	}
	if v.reads != 2 {
		t.Fatalf("reads %d", v.reads)
	}

	// Nothing changed: nothing is read again.
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if v.reads != 2 {
		t.Fatalf("reads %d after an idle sync", v.reads)
	}

	// A rotation drops a key; a revoked grant removes the directory.
	v.put("db", map[string]string{"password": "n3w"})
	v.mu.Lock()
	v.granted["token"] = false
	v.mu.Unlock()
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := Read(dir, "db")
	if err != nil {
		t.Fatal(err)
	}
	if s.Version != 2 || len(s.Values) != 1 || s.Values["password"] != "n3w" {
		t.Fatalf("after rotation %+v", s.Version)
	}
	if _, err := os.Stat(filepath.Join(dir, "token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("revoked secret still on disk: %v", err)
	}
	// No temporary file is left behind.
	entries, _ := os.ReadDir(filepath.Join(dir, "db"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("temporary file %s left", e.Name())
		}
	}
	refs, err := Local(dir)
	if err != nil || len(refs) != 1 || refs[0] != (Ref{Name: "db", Version: 2}) {
		t.Fatalf("local %v %v", refs, err)
	}
}

func TestValue(t *testing.T) {
	s := &Secret{Name: "one", Values: map[string]string{"value": "x"}}
	if v, err := s.Value(""); err != nil || v != "x" {
		t.Fatalf("%q %v", v, err)
	}
	s.Values["other"] = "y"
	if _, err := s.Value(""); err == nil || !strings.Contains(err.Error(), "other, value") {
		t.Fatalf("two keys and none named: %v", err)
	}
	if v, err := s.Value("other"); err != nil || v != "y" {
		t.Fatalf("%q %v", v, err)
	}
	if _, err := s.Value("missing"); err == nil {
		t.Fatal("a missing key answered")
	}
}

func TestFetchNotFound(t *testing.T) {
	v := newVault()
	c := &Client{API: v, Dir: t.TempDir()}
	if _, err := c.Fetch(context.Background(), "nothing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err %v", err)
	}
	if _, err := c.Fetch(context.Background(), "../etc", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a bad name went out: %v", err)
	}
	if err := Write(t.TempDir(), &Secret{Name: "ok", Version: 1, Values: map[string]string{"../x": "y"}}); err == nil {
		t.Fatal("a bad key was written")
	}
}

func TestFollowRotations(t *testing.T) {
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server did not start")
	}
	t.Cleanup(srv.Shutdown)
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)

	v := newVault()
	v.put("api", map[string]string{"key": "first"})
	dir := t.TempDir()
	c := &Client{API: v, Dir: dir}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := c.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	sub, err := c.Follow(ctx, nc)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	nc.Flush()

	version := v.put("api", map[string]string{"key": "second"})
	notice, _ := json.Marshal(Ref{Name: "api", Version: version})
	// A notice whose subject names another secret is ignored.
	nc.Publish("secrets.rotated.other", notice)
	nc.Publish("secrets.rotated.api", notice)
	deadline := time.Now().Add(5 * time.Second)
	for LocalVersion(dir, "api") != version {
		if time.Now().After(deadline) {
			t.Fatal("the rotation was not followed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := readFile(t, filepath.Join(dir, "api", "key")); got != "second" {
		t.Fatalf("key %q", got)
	}
}
