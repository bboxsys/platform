// Package fleet lets an installation be watched from another one, the
// monitor (docs/FLEET.md). The installation is a node of the monitor
// (docs/NODES.md): it dials out over one leaf link, publishes its status
// each interval, and answers the monitor's calls for pages of its log. The
// log stays in the installation. The monitor keeps a cursor, so a link that
// was down loses nothing the log store still has.
package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/spf13/viper"

	"github.com/bboxsys/platform/admin"
	"github.com/bboxsys/platform/controller"
	"github.com/bboxsys/platform/logentry"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/bboxsys/platform/node"
)

const (
	// LinkAccount is the one local account the link binds. It holds the
	// member's own publisher and nothing else of the installation.
	LinkAccount = admin.FleetAccountName
	linkService = "fleet-member"

	// OpLogs is the call that answers a page of the log.
	OpLogs = "logs.page"

	// DefaultInterval is the time between two statuses.
	DefaultInterval = 30 * time.Second
	minInterval     = 5 * time.Second

	callTimeout = 20 * time.Second
	// maxPageBytes keeps an answer under node.MaxCallBytes with its
	// envelope, and with one entry of logentry.MaxEntryBytes over it.
	maxPageBytes = 40 << 10
	maxPageLimit = 500
)

// ErrNotPaired is Load's error for a member without a credentials file.
var ErrNotPaired = errors.New("fleet: not paired with a monitor")

var namePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,38}[a-z0-9])?$`)

// Config is a member's [fleet] section.
type Config struct {
	// Name is the member's node name on the monitor. Empty: not a member.
	Name string
	// CredentialsFile holds what pairing answered (mode 0600).
	CredentialsFile string
	Interval        time.Duration
	ConsoleURL      string
	// LimitFields sends an entry's id, time, service, component, level and
	// message, and of its other fields only those named in Fields. It is
	// applied here, before an entry leaves the installation.
	LimitFields bool
	Fields      []string
}

// ReadConfig reads the [fleet] section:
//
//	[fleet]
//	name = "freedom"
//	credentials_file = "/var/lib/freedom/fleet/credentials.json"  # the default, under app.root_path
//	interval = "30s"
//	console_url = "https://freedom-admin.example.com"
//	limit_fields = true          # leave out every field ...
//	fields = ["status", "method"]  # ... but these
func ReadConfig(v *viper.Viper) (Config, error) {
	c := Config{
		Name:            v.GetString("fleet.name"),
		CredentialsFile: v.GetString("fleet.credentials_file"),
		ConsoleURL:      v.GetString("fleet.console_url"),
		LimitFields:     v.GetBool("fleet.limit_fields"),
		Fields:          v.GetStringSlice("fleet.fields"),
		Interval:        DefaultInterval,
	}
	if c.Name == "" {
		return c, nil
	}
	if !namePattern.MatchString(c.Name) {
		return c, errors.New("fleet.name must be a DNS label of at most 40 characters")
	}
	if len(c.Fields) > 0 && !c.LimitFields {
		return c, errors.New("fleet.fields has no effect without fleet.limit_fields = true")
	}
	if c.CredentialsFile == "" {
		c.CredentialsFile = filepath.Join(v.GetString("app.root_path"), "fleet", "credentials.json")
	}
	if raw := v.GetString("fleet.interval"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < minInterval {
			return c, fmt.Errorf("fleet.interval must be a duration of at least %s", minInterval)
		}
		c.Interval = d
	}
	return c, nil
}

// Pair spends a pairing token of the monitor and saves the credentials
// where c names them. They count from the next start.
func Pair(ctx context.Context, c Config, token, hostname string) error {
	if c.Name == "" {
		return errors.New("fleet: set fleet.name in the configuration first")
	}
	got, err := node.Pair(ctx, token, hostname, nil)
	if err != nil {
		return err
	}
	if got.Name != c.Name {
		return fmt.Errorf("fleet: the token is for %q and fleet.name is %q; the token is spent, make another", got.Name, c.Name)
	}
	return node.Save(c.CredentialsFile, got)
}

// Options are what the host of a member gives it.
type Options struct {
	Config  Config
	Version string
	// Services answers the services of the process and whether each is
	// ready; Totals (optional) a few numbers for the monitor's page.
	Services func() []node.ServiceState
	Totals   func() map[string]int64
	Logger   *logger.Logger
	// Application, ControllerURL and the TLS material are those of the
	// process's other NATS clients.
	Application                 string
	ControllerURL               string
	PrivateKey, Certificate, CA []byte
}

// Member is the link of one run of the process.
type Member struct {
	o         Options
	link      *node.Config
	startedAt time.Time

	mu      sync.Mutex
	logs    *admin.LogStore
	session *admin.ServiceSession
	client  *messenger.Client
	calls   *nats.Subscription
	cancel  context.CancelFunc
	done    chan struct{}
}

// Load reads the pairing of a configured member. It answers nil and no
// error when Config names none, and ErrNotPaired when it is not paired yet.
func Load(o Options) (*Member, error) {
	if o.Config.Name == "" {
		return nil, nil
	}
	cfg, err := node.Load(o.Config.CredentialsFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotPaired
	}
	if err != nil {
		return nil, err
	}
	if cfg.Name != o.Config.Name {
		return nil, fmt.Errorf("fleet: the credentials are of %q, not of fleet.name %q", cfg.Name, o.Config.Name)
	}
	return &Member{o: o, link: cfg, startedAt: time.Now().UTC()}, nil
}

// Remotes makes the bound account and answers the leaf remote for
// controller.ControllerConfig.LeafRemotes. Call it once the admin server
// is ready and before the controller starts. A nil Member answers none.
func (m *Member) Remotes(as *admin.AdminServer) ([]controller.LeafRemote, error) {
	if m == nil {
		return nil, nil
	}
	session, err := as.NewServiceSession(LinkAccount, linkService)
	if err != nil {
		return nil, err
	}
	remotes := []controller.LeafRemote{node.Remote(m.link, session.Credentials().AccountID)}
	// NewController ends the process for a remote it cannot use, and a
	// damaged pairing must not do that.
	if err := controller.ValidateLeafRemotes(controller.ControllerConfig{LeafRemotes: remotes}); err != nil {
		session.Close()
		return nil, fmt.Errorf("fleet: the pairing cannot be used, pair again: %w", err)
	}
	m.mu.Lock()
	m.session = session
	m.mu.Unlock()
	return remotes, nil
}

// Start answers the monitor's calls and publishes the status, until Close.
// Call it once the controller is ready and the log store is open.
func (m *Member) Start(as *admin.AdminServer) error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	session := m.session
	m.mu.Unlock()
	if session == nil {
		return errors.New("fleet: Remotes was not called")
	}
	creds := session.Credentials()
	mc, err := messenger.NewClient(&messenger.ClientOptions{
		Application:   m.o.Application,
		Component:     linkService,
		ControllerURL: m.o.ControllerURL,
		AccountID:     creds.AccountID,
		PrivateKey:    m.o.PrivateKey,
		Certificate:   m.o.Certificate,
		CA:            m.o.CA,
		JWT:           creds.JWT,
		Seed:          creds.Seed,
	})
	if err != nil {
		return err
	}
	session.Attach(mc)
	return m.run(as.LogStore(), mc)
}

func (m *Member) run(logs *admin.LogStore, mc *messenger.Client) error {
	calls, err := node.Serve(mc.Client.Conn, m.link.Name, callTimeout, m.answer)
	if err != nil {
		mc.Close()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.mu.Lock()
	m.logs, m.client, m.calls, m.cancel, m.done = logs, mc, calls, cancel, done
	m.mu.Unlock()
	pub := &node.Publisher{Conn: mc.Client.Conn, Name: m.link.Name, Interval: m.o.Config.Interval, Collect: m.status}
	go func() {
		defer close(done)
		pub.Run(ctx)
	}()
	if l := m.o.Logger; l != nil {
		l.InfoE().Str("name", m.link.Name).Strs("monitor", m.link.LeafURLs).Bool("limitFields", m.o.Config.LimitFields).
			Time("credentialsExpire", m.link.JWTExpiresAt).Msg("fleet: watched by the monitor")
	}
	return nil
}

// Close ends the link's use of the process. Call it before the admin
// server and the controller close.
func (m *Member) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	session, mc, calls, cancel, done := m.session, m.client, m.calls, m.cancel, m.done
	m.session, m.client, m.calls, m.cancel, m.done, m.logs = nil, nil, nil, nil, nil, nil
	m.mu.Unlock()
	if calls != nil {
		_ = calls.Unsubscribe()
	}
	if cancel != nil {
		cancel()
		<-done
	}
	if session != nil {
		session.Close()
	}
	if mc != nil {
		mc.Close()
	}
}

func (m *Member) status() node.Status {
	st := node.Status{Version: m.o.Version, StartedAt: m.startedAt, ConsoleURL: m.o.Config.ConsoleURL}
	if m.o.Services != nil {
		st.Services = m.o.Services()
	}
	if m.o.Totals != nil {
		st.Totals = m.o.Totals()
	}
	return st
}

// LogsRequest is the body of OpLogs. The fields are admin.LogPageQuery's.
type LogsRequest struct {
	After   string    `json:"after,omitempty"`
	Since   time.Time `json:"since,omitzero"`
	Level   string    `json:"level,omitempty"`
	Service string    `json:"service,omitempty"`
	Search  string    `json:"search,omitempty"`
	Limit   int       `json:"limit,omitempty"`
}

func refuse(status int, msg string) node.Answer {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return node.Answer{Status: status, Body: b}
}

func (m *Member) answer(_ context.Context, op string, body []byte) node.Answer {
	if op != OpLogs {
		return refuse(404, "this member does not answer that call")
	}
	m.mu.Lock()
	logs := m.logs
	m.mu.Unlock()
	if logs == nil {
		return refuse(503, "the log store is not open")
	}
	var q LogsRequest
	if err := json.Unmarshal(body, &q); err != nil {
		return refuse(400, "the request does not parse")
	}
	if q.Limit <= 0 || q.Limit > maxPageLimit {
		q.Limit = maxPageLimit
	}
	page, err := logs.LogEntriesAfter(admin.LogPageQuery{
		After: q.After, Since: q.Since, Level: q.Level, Service: q.Service, Search: q.Search,
		Limit: q.Limit, MaxBytes: maxPageBytes,
	})
	if err != nil {
		return refuse(400, err.Error())
	}
	if m.o.Config.LimitFields {
		for i := range page.Entries {
			page.Entries[i] = m.o.Config.limit(page.Entries[i])
		}
	}
	b, err := json.Marshal(page)
	if err != nil {
		return refuse(500, "the page does not encode")
	}
	return node.Answer{Status: 200, Body: b}
}

// limit is e with what LimitFields leaves of it.
func (c Config) limit(e logentry.LogEntry) logentry.LogEntry {
	out := logentry.LogEntry{
		ID: e.ID, Timestamp: e.Timestamp, Service: e.Service, Level: e.Level,
		Message: e.Message, Component: e.Component, Truncated: e.Truncated,
	}
	for k, v := range e.Fields {
		if slices.Contains(c.Fields, k) {
			if out.Fields == nil {
				out.Fields = map[string]interface{}{}
			}
			out.Fields[k] = v
		}
	}
	return out
}

// Logs asks member name for a page of its log, on a connection of the
// monitor's nodes account.
func Logs(ctx context.Context, nc *nats.Conn, name string, q LogsRequest) (admin.LogPage, error) {
	var page admin.LogPage
	a, err := node.Call(ctx, nc, name, OpLogs, q)
	if err != nil {
		return page, err
	}
	if a.Status != 200 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(a.Body, &e)
		return page, fmt.Errorf("fleet: %s answered %d %s", name, a.Status, e.Error)
	}
	if err := json.Unmarshal(a.Body, &page); err != nil {
		return page, fmt.Errorf("fleet: the page of %s does not decode", name)
	}
	return page, nil
}
