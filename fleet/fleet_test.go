package fleet

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsd "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/node"
)

func config(t *testing.T, toml string) (Config, error) {
	t.Helper()
	v := viper.New()
	v.SetConfigType("toml")
	require.NoError(t, v.ReadConfig(strings.NewReader("[app]\nroot_path = \"/srv/x\"\n"+toml)))
	return ReadConfig(v)
}

func TestReadConfig(t *testing.T) {
	c, err := config(t, "")
	require.NoError(t, err)
	assert.Empty(t, c.Name)
	m, err := Load(Options{Config: c})
	assert.NoError(t, err)
	assert.Nil(t, m, "no [fleet] section, no member")
	m.Close()

	c, err = config(t, "[fleet]\nname = \"freedom\"\nlimit_fields = true\nfields = [\"status\"]\n")
	require.NoError(t, err)
	assert.Equal(t, "/srv/x/fleet/credentials.json", c.CredentialsFile)
	assert.Equal(t, DefaultInterval, c.Interval)

	for _, bad := range []string{
		"[fleet]\nname = \"Not A Label\"\n",
		"[fleet]\nname = \"a\"\ninterval = \"1s\"\n",
		"[fleet]\nname = \"a\"\nfields = [\"status\"]\n",
	} {
		_, err := config(t, bad)
		assert.Error(t, err, bad)
	}
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")
	o := Options{Config: Config{Name: "a", CredentialsFile: path}}
	_, err := Load(o)
	assert.ErrorIs(t, err, ErrNotPaired)
	require.NoError(t, node.Save(path, &node.Config{Name: "b", JWT: "j", Seed: "s", LeafURLs: []string{"tls://h:1"}}))
	_, err = Load(o)
	assert.ErrorContains(t, err, `of "b"`)
}

// TestMember runs a member and a monitor on one NATS server (the leaf link
// between them is admin's TestNodeLeafLink): the status arrives, and the
// pages of the log hold what the member's configuration lets out.
func TestMember(t *testing.T) {
	srv, err := natsd.NewServer(&natsd.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	go srv.Start()
	require.True(t, srv.ReadyForConnections(5*time.Second))
	t.Cleanup(srv.Shutdown)
	connect := func() *nats.Conn {
		nc, err := nats.Connect(srv.ClientURL())
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	monitor := connect()
	status, err := monitor.SubscribeSync(node.Subject("freedom"))
	require.NoError(t, err)
	require.NoError(t, monitor.Flush())

	logs, err := admin.NewLogStore(t.TempDir(), 100000, logger.NewLogger("test", "logs"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = logs.Close() })
	big := strings.Repeat("x", 8000)
	for i := range 20 {
		e := logentry.NewLogEntryWithFields("svc", "error", "failed", "c", map[string]interface{}{"status": 500, "balance": "12,345.67", "pad": big})
		e.Account, e.Sender, e.Hostname = "ACCT", "USER", "host"
		if i == 0 {
			e.Level = "info"
		}
		require.NoError(t, logs.PutLogEntry(e))
		time.Sleep(time.Millisecond) // ids of one millisecond have no order here
	}
	mc, err := messenger.NewClientFromConn(connect(), "test", "member")
	require.NoError(t, err)
	m := &Member{
		o: Options{Version: "v1.2.3", Config: Config{Name: "freedom", Interval: time.Minute, LimitFields: true, Fields: []string{"status"}},
			Services: func() []node.ServiceState { return []node.ServiceState{{Name: "ui", Ready: true}} }},
		link: &node.Config{Name: "freedom"}, startedAt: time.Now(),
	}
	require.NoError(t, m.run(logs, mc))
	t.Cleanup(m.Close)

	got, err := status.NextMsg(5 * time.Second)
	require.NoError(t, err)
	assert.Contains(t, string(got.Data), `"version":"v1.2.3"`)
	assert.Contains(t, string(got.Data), `{"name":"ui","ready":true}`)
	require.NoError(t, mc.Client.Conn.Flush())

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	seen, cursor := 0, ""
	for calls := 0; ; calls++ {
		require.Less(t, calls, 20)
		p, err := Logs(ctx, monitor, "freedom", LogsRequest{After: cursor, Level: "warn"})
		require.NoError(t, err)
		for _, e := range p.Entries {
			seen++
			assert.Equal(t, map[string]interface{}{"status": 500.0}, e.Fields)
			assert.Empty(t, e.Account+e.Sender+e.Hostname)
			assert.Equal(t, "failed", e.Message)
		}
		if cursor = p.Cursor; !p.More {
			break
		}
	}
	assert.Equal(t, 19, seen, "every error once, not the info line")

	_, err = Logs(ctx, monitor, "freedom", LogsRequest{After: "nonsense"})
	assert.ErrorContains(t, err, "400")
	a, err := node.Call(ctx, monitor, "freedom", "service.restart", map[string]string{})
	require.NoError(t, err)
	assert.Equal(t, 404, a.Status, "a member answers its log and nothing else")

	m.Close()
	short, stop := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer stop()
	_, err = Logs(short, monitor, "freedom", LogsRequest{})
	assert.ErrorIs(t, err, node.ErrNoAnswer)
}
