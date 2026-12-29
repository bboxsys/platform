package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bboxsys/platform/agent/secrets"
	"github.com/bboxsys/platform/user"
)

// TestMembers runs a paired directory with two members: one paired by
// its configuration file, one by a pairing token left in its folder. Each
// writes its own secrets and status; the token is redeemed and removed;
// a member whose configuration goes is stopped, the others keep running;
// --agent reads a member's status.
func TestMembers(t *testing.T) {
	defer func(p time.Duration) { membersPoll = p }(membersPoll)
	membersPoll = 100 * time.Millisecond

	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
	f.put("db", map[string]string{"password": "first"})

	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	alpha := MemberDir(dir, "alpha")
	beta := MemberDir(dir, "beta")
	for _, d := range []string{alpha, beta, filepath.Join(dir, MembersDirName, "Not_A_Name")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.writeConfig(filepath.Join(alpha, "blackbox-agent.json"))
	token := pairingTokenFor(f, f.httpsURL())
	f.mu.Lock()
	f.pairToken = token
	f.mu.Unlock()
	if err := os.WriteFile(filepath.Join(beta, PairTokenFileName), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	runs := map[string]int{}
	tune := func(a *app) {
		a.opts.Run = func(ctx context.Context, env *Env) error {
			mu.Lock()
			runs[env.ConfigDir]++
			mu.Unlock()
			if env.Member != (env.ConfigDir != dir) {
				t.Errorf("member %v for %s", env.Member, env.ConfigDir)
			}
			<-ctx.Done()
			return nil
		}
	}
	stop := startAgent(t, tune, "--config-dir", dir, "--ca-file", pki.caFile, "run")

	for _, d := range []string{dir, alpha, beta} {
		d := d
		eventually(t, "secrets of "+d, func() bool { return secrets.LocalVersion(filepath.Join(d, "secrets"), "db") == 1 })
		eventually(t, "status of "+d, func() bool { return readStatusFile(t, d).Transport == user.TransportNATS })
	}
	if _, err := os.Stat(filepath.Join(beta, PairTokenFileName)); !os.IsNotExist(err) {
		t.Fatalf("the token file is still there: %v", err)
	}
	var pr PairResult
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(beta, PairResultFileName))), &pr); err != nil || pr.Outcome != "paired" {
		t.Fatalf("pair result %+v %v", pr, err)
	}
	eventually(t, "every product run", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs[dir] > 0 && runs[alpha] > 0 && runs[beta] > 0
	})
	if got := Members(dir); strings.Join(got, ",") != "alpha,beta" {
		t.Fatalf("members %v", got)
	}

	// --agent reads a member's status.
	res := execAgent(t, context.Background(), nil, "--config-dir", dir, "--agent", "beta", "status", "--json")
	if res.err != nil || !strings.Contains(res.out.String(), `"transport": "nats"`) {
		t.Fatalf("status --agent: %v %s", res.err, res.out.String())
	}

	// alpha's configuration goes: it stops and its status with it.
	if err := os.Remove(filepath.Join(alpha, "blackbox-agent.json")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "alpha stopped", func() bool {
		_, err := os.Stat(filepath.Join(alpha, StatusFileName))
		return os.IsNotExist(err)
	})
	if readStatusFile(t, beta).Transport != user.TransportNATS {
		t.Fatal("beta stopped with alpha")
	}
	if res := stop(); res == nil || res.err != nil {
		t.Fatalf("run: %+v", res)
	}
}

// TestMembersRefusedToken: a token the admin refuses is removed and
// recorded; a token file others can read is refused unread.
func TestMembersRefusedToken(t *testing.T) {
	defer func(p time.Duration) { membersPoll = p }(membersPoll)
	membersPoll = 100 * time.Millisecond

	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	dir := t.TempDir()
	gamma := MemberDir(dir, "gamma")
	delta := MemberDir(dir, "delta")
	for _, d := range []string{gamma, delta} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// No paired directory: the members run alone.
	if err := os.WriteFile(filepath.Join(gamma, PairTokenFileName), []byte(pairingTokenFor(f, f.httpsURL())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(delta, PairTokenFileName), []byte(pairingTokenFor(f, f.httpsURL())), 0o644); err != nil {
		t.Fatal(err)
	}
	startAgent(t, nil, "--config-dir", dir, "--ca-file", pki.caFile, "run")
	for _, d := range []string{gamma, delta} {
		d := d
		eventually(t, "token removed in "+d, func() bool {
			_, err := os.Stat(filepath.Join(d, PairTokenFileName))
			return os.IsNotExist(err)
		})
		var pr PairResult
		eventually(t, "result in "+d, func() bool {
			data, err := os.ReadFile(filepath.Join(d, PairResultFileName))
			return err == nil && json.Unmarshal(data, &pr) == nil && pr.Outcome == "refused"
		})
	}
	if calls := f.callsTo("/api/v1/agents/pair"); len(calls) != 1 {
		t.Fatalf("pair calls %d: the readable token was sent", len(calls))
	}
}

// A members folder made after the run started is found: the run's first
// member starts without a restart.
func TestMembersFolderMadeLater(t *testing.T) {
	defer func(p time.Duration) { membersPoll = p }(membersPoll)
	membersPoll = 100 * time.Millisecond

	pki := newTestPKI(t)
	f := newFakeAdmin(t, pki)
	f.startNATS(0, 0)
	f.transports = []user.Transport{{Kind: user.TransportNATS, URL: f.natsURL()}}
	dir := t.TempDir()
	f.writeConfig(filepath.Join(dir, "blackbox-agent.json"))
	startAgent(t, nil, "--config-dir", dir, "--ca-file", pki.caFile, "run")
	eventually(t, "the directory's agent", func() bool { return readStatusFile(t, dir).Transport == user.TransportNATS })

	alpha := MemberDir(dir, "alpha")
	if err := os.MkdirAll(alpha, 0o700); err != nil {
		t.Fatal(err)
	}
	// Whole at once, as pair writes it: a scan that met half a file would
	// start the member again after memberRestart alone.
	conf := filepath.Join(alpha, "blackbox-agent.json")
	f.writeConfig(conf + ".new")
	if err := os.Rename(conf+".new", conf); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the member", func() bool { return readStatusFile(t, alpha).Transport == user.TransportNATS })
}
