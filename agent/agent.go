// Package agent is the headless host agent: a CLI that joins a host or a
// pod to a central admin server and then runs there, applying the
// configuration the server handed back, keeping its credentials current
// and the secrets it is granted on disk.
//
// A product builds its own agent binary by wrapping the command with its
// branding and its directories:
//
//	func main() {
//		if err := agent.Execute(agent.Options{
//			Name:       "acme-agent",
//			ConfigDir:  "/etc/acme-agent",
//			SecretsDir: "/run/acme-agent/secrets",
//		}); err != nil {
//			os.Exit(1)
//		}
//	}
//
// The commands (docs/AGENT_PAIRING_AND_SECRETS.md):
//
//   - `pair TOKEN` redeems a one-time pairing token from the console and
//     writes the agent configuration (mode 0600).
//   - `run` reads that configuration, connects over its transports (nats,
//     then websocket, then https; three failed attempts move to the next
//     and the first is tried again every five minutes), renews the JWT at
//     three quarters of its lifetime and writes it back, and keeps the
//     granted secrets as files under the secrets directory. With
//     `--signin kubernetes --admin-url URL` it signs in with the pod's
//     ServiceAccount token instead and keeps the configuration in memory.
//     With `--bearer-file PATH` it also keeps its current JWT in PATH for
//     programs beside it, and with `--bearer-file NAME=PATH` a token that
//     is good at the service NAME alone. It keeps a copy of the product
//     section, from which a product with Options.RunOffline runs while the
//     control plane is out of reach.
//   - `secret get NAME [KEY]`, `secret list` and `status` read what the
//     running agent keeps; `status --check` exits 0 only once a running
//     agent is ready (a startup probe).
//   - `register` is the older way in: a super administrator's bearer token
//     instead of a pairing token.
//   - `api` calls a service's HTTP API over NATS with the agent's own
//     credentials (`agent api GET /api/v1/users`), and `services` lists the
//     services answering in the agent's account; see natsapi.
//   - `mcp` is an MCP server on standard input and output for a program
//     that acts as the agent: it passes each message to a service's MCP
//     endpoint, and the program is given no token.
//
// A product's own work runs inside `run` through Options.Run, which gets an
// Env with the product section the admin holds for the agent and the
// connection to reach services over (docs/AGENT_PAIRING_AND_SECRETS.md,
// "Products on the agent").
//
// Every connection verifies the server against the system roots plus the
// configuration's CA bundle and --ca-file. Nothing logs a token, a seed, a
// key or a secret value.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bboxsys/platform/agent/secrets"
	"github.com/bboxsys/platform/config"
	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/logger"
	"github.com/bboxsys/platform/messenger"
	"github.com/spf13/cobra"
)

// DefaultName is the binary name used when Options.Name is empty.
const DefaultName = "bboxsys-agent"

// Options brands the agent command for a product.
type Options struct {
	// Name is the binary name shown in help text and used as the logger's
	// application name. Defaults to DefaultName.
	Name string
	// Short and Long override the root command's help text. Both default to
	// generic descriptions that mention Name.
	Short string
	Long  string
	// ConfigDir is the directory of the agent configuration and its status
	// file. Empty is the platform's: ~/.config/blackbox, or /etc/blackbox
	// with --as-service. --config-dir and --config override it.
	ConfigDir string
	// SecretsDir is where run writes the granted secrets, one directory
	// each. Empty is {config dir}/secrets. --secrets-dir overrides it.
	SecretsDir string
	// Run is the product's own work, run by `run` on the agent's
	// connection (docs/AGENT_PAIRING_AND_SECRETS.md, "Products on the
	// agent"). It is called in its own goroutine once a connection is up
	// and the product section was read; ctx is cancelled (and Run waited
	// for) before the connection is torn down, before a restart for a
	// changed configuration file or identity, and when the section's
	// version changes, after which Run is called again with the new
	// section, or with Live the change is delivered on Env.Sections. An
	// error return is logged and Run called again after 30 s
	// while the connection lasts; nil is "nothing to do" until one of
	// those events. Without a transport Run is not called. Nil runs
	// nothing.
	Run func(ctx context.Context, env *Env) error
	// Live says that Run takes a changed section while it goes on, from
	// Env.Sections, and is not cancelled for one.
	Live bool
	// RunOffline says that Run may be called without the hub: after 30 s
	// without a read of the section, at start or after a connection was
	// lost, with the section's copy and Env.Offline set, when there is one
	// younger than SectionMaxAge. Env.NATS is nil then and Env.Client
	// answers ErrOffline. That call is cancelled when the section is read,
	// and when the admin refuses the agent's identity. Without RunOffline
	// Run is called on a connection alone; the copy is kept either way.
	RunOffline bool
	// Version is the binary's own version, as its build stamped it: the
	// agent reports it to the admin. Empty is unknown.
	Version string
	// SectionMaxAge is how old the copy of the product section may be for
	// Run to be called with it (RunOffline). Zero is
	// DefaultSectionMaxAge; --section-max-age overrides it.
	SectionMaxAge time.Duration
	// Audiences are the names the product's services have in a token made
	// for them alone, by the names they have on NATS: what `api --service`
	// asks the admin server for. A service that is not here is asked for by
	// its name on NATS; one with an empty name takes no such token and is
	// sent the agent's own.
	Audiences map[string]string
}

func (o Options) withDefaults() Options {
	if o.Name == "" {
		o.Name = DefaultName
	}
	if o.Short == "" {
		o.Short = o.Name + " joins this host to the admin server, keeps its credentials current and its granted secrets on disk"
	}
	if o.Long == "" {
		o.Long = o.Name + ` is the headless Black Box Systems host agent. It registers a
workload with the central admin service, stores the credentials and
configuration it receives, and keeps the host's network services in step
with that configuration while it runs.`
	}
	if o.SectionMaxAge == 0 {
		o.SectionMaxAge = DefaultSectionMaxAge
	}
	return o
}

// app holds the state shared by the root command and its subcommands. One
// app is created per NewCommand call so two commands never share flags.
type app struct {
	opts       Options
	c          *config.Config
	l          *logger.Logger
	configFile string
	asService  bool
	// connect opens the NATS connection for the api and services commands.
	connect connectFunc

	// configDir and secretsDir are resolved by initConfig from the flags,
	// the options and the platform defaults.
	configDirFlag  string
	configDir      string
	secretsDirFlag string
	secretsDir     string
	caFile         string
	// sectionFile is where the copy of the product section is kept
	// (--section-file, else the configuration directory); noSectionCopy
	// keeps none; sectionMaxAge is how old it may be to be run from.
	sectionFileFlag string
	sectionFile     string
	noSectionCopy   bool
	sectionMaxAge   time.Duration
	// agentFlag is --agent: act on that agent of the members folder
	// instead of the configuration directory's own (members.go).
	agentFlag string
	// member is the name of the agent this app runs as one of the
	// members of a run; "" for the configuration directory's own.
	member string

	// Transport selection and renewal; tests shorten them.
	attempts    int
	attemptWait time.Duration
	retryFirst  time.Duration
	pollEvery   time.Duration
	renewRetry  time.Duration
	// runRetry is how long after Run failed it is called again;
	// configPoll how often the product section is read over HTTPS.
	runRetry   time.Duration
	configPoll time.Duration
	// offlineAfter is how long without a read of the section the product
	// waits to run from the copy; statusEvery, statusGap and statusProbe
	// pace the reports to the admin.
	offlineAfter time.Duration
	statusEvery  time.Duration
	statusGap    time.Duration
	statusProbe  time.Duration
	// pingInterval and reconnectWait tune how a NATS connection is
	// watched (zero reconnectWait is the messenger's default).
	pingInterval  time.Duration
	reconnectWait time.Duration
	// bearerEvery is how often a service's bearer file is looked at.
	bearerEvery time.Duration
	dialNATS    func(*messenger.ClientOptions) (*messenger.Client, error)
	// pairing are the bounds of the steps of pair (pair_steps.go).
	pairing pairWaits

	// statusMu orders the writes of the status file and guards what is
	// below: synced once a sync wrote every granted secret,
	// ready once that, a JWT and the bearer files were there together.
	statusMu sync.Mutex
	synced   bool
	ready    bool
	// product is the product's last report (Env.Report).
	product json.RawMessage
	// applied is what the running product applied, nil while none runs;
	// sectionReadAt is when the section was last read from the hub.
	applied       *sectionRun
	sectionReadAt time.Time
	// reporter sends the reports of the current link, nil without one;
	// reportDown is set while they fail, copyWarned once the copy could not
	// be kept.
	reporter   *reporter
	reportDown bool
	copyWarned bool

	// copyMu orders the writes and removals of the section's copy;
	// copyRefused is set once the admin refused the agent's identity, until
	// a copy is written again.
	copyMu      sync.Mutex
	copyRefused bool
}

// NewCommand returns the root cobra command with the `pair`, `register`,
// `run`, `secret`, `status`, `api`, `services` and `mcp` subcommands attached. Callers that embed the agent in a larger CLI add the
// returned command to their own root.
func NewCommand(opts Options) *cobra.Command {
	root, _ := newCommand(opts)
	return root
}

// newCommand builds the root command and returns the app behind it, so
// tests can swap the NATS connector before running a command.
func newCommand(opts Options) (*cobra.Command, *app) {
	a := &app{
		opts:         opts.withDefaults(),
		attempts:     DefaultAttempts,
		attemptWait:  2 * time.Second,
		retryFirst:   DefaultRetryFirst,
		pollEvery:    secrets.PollInterval,
		renewRetry:   renewRetry,
		runRetry:     DefaultRunRetry,
		configPoll:   DefaultConfigPoll,
		pingInterval: DefaultPingInterval,
		offlineAfter: DefaultOfflineAfter,
		statusEvery:  DefaultStatusEvery,
		statusGap:    defaultStatusGap,
		statusProbe:  DefaultStatusProbe,
		bearerEvery:  bearerEvery,
		dialNATS:     messenger.Dial,
	}
	a.connect = a.connectNATS
	a.pairing = pairWaits{
		hostname: pairHostnameWait, hostID: pairHostIDWait, trust: pairTrustWait, request: pairRequestWait,
		sayAfter:    pairSayAfter,
		getHostname: func() (string, error) { return lookupHostname() },
		getHostID:   host.GetHostID,
		client:      func() (*http.Client, error) { return a.httpClient(nil, "") },
	}
	a.l = logger.NewLogger(a.opts.Name, "rootCmd")

	root := &cobra.Command{
		Use:               a.opts.Name,
		Short:             a.opts.Short,
		Long:              a.opts.Long,
		SilenceUsage:      true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return a.initConfig() },
	}
	root.PersistentFlags().StringVar(&a.configFile, "config", "", "config file with full path")
	root.PersistentFlags().BoolVar(&a.asService, "as-service", false, "run as a service (use the system-wide config directory)")
	root.PersistentFlags().StringVar(&a.configDirFlag, "config-dir", "", "directory of the agent configuration and status (default: the product's, else the platform's)")
	root.PersistentFlags().StringVar(&a.caFile, "ca-file", "", "PEM file of certificate authorities to trust besides the system roots and the configuration's")
	root.PersistentFlags().StringVar(&a.agentFlag, "agent", "", "act on this agent of the configuration directory's "+MembersDirName+" folder instead of its own")

	root.AddCommand(a.newPairCmd(), a.newRegisterCmd(), a.newRunCmd(), a.newSecretCmd(), a.newStatusCmd(), a.newAPICmd(), a.newServicesCmd(), a.newMCPCmd())
	return root, a
}

// Execute builds the command and runs it against os.Args.
func Execute(opts Options) error {
	return NewCommand(opts).Execute()
}

// initConfig resolves the configuration directory, the configuration file
// and the secrets directory, then loads whatever configuration is already
// there. A missing file is not an error: pair and register write it.
//
// The configuration directory is --config-dir, else the directory of
// --config, else Options.ConfigDir, else the platform's default for the
// kind. The file is --config, else {config dir}/{Name}.json when the product
// sets Options.ConfigDir (a directory of its own), else
// {config dir}/blackbox-agent.json, as before. The
// secrets directory is --secrets-dir, else Options.SecretsDir, else
// {config dir}/secrets.
func (a *app) initConfig() error {
	kind := "user"
	if a.asService {
		kind = "service"
	}
	a.c = config.New(kind)
	switch {
	case a.configDirFlag != "":
		a.configDir = a.configDirFlag
	case a.configFile != "":
		a.configDir = filepath.Dir(a.configFile)
	case a.opts.ConfigDir != "":
		a.configDir = a.opts.ConfigDir
	default:
		a.configDir = a.c.DefaultConfigDir()
	}
	if a.agentFlag != "" {
		if a.configFile != "" {
			return errors.New("--agent and --config cannot be used together")
		}
		if !ValidMemberName(a.agentFlag) {
			return errors.New("--agent is a DNS label")
		}
		a.configDir = MemberDir(a.configDir, a.agentFlag)
		a.member = a.agentFlag
	}
	if a.configFile == "" {
		a.configFile = filepath.Join(a.configDir, a.configFileName())
	}
	switch {
	case a.secretsDirFlag != "":
		a.secretsDir = a.secretsDirFlag
	case a.member != "":
		// A member's secrets are its own, whatever the product's default.
		a.secretsDir = filepath.Join(a.configDir, "secrets")
	case a.opts.SecretsDir != "":
		a.secretsDir = a.opts.SecretsDir
	default:
		a.secretsDir = filepath.Join(a.configDir, "secrets")
	}
	a.sectionFile = a.sectionFileFlag
	if a.sectionFile == "" {
		a.sectionFile = filepath.Join(a.configDir, SectionFileName)
	}
	// The agent config is JSON (the admin server's answer written
	// verbatim), whatever the extension.
	a.c.V.SetConfigFile(a.configFile)
	a.c.V.SetConfigType("json")
	a.c.Filename = a.configFile
	if _, err := os.Stat(a.configFile); err == nil {
		if err := a.c.FromFile(); err != nil {
			a.l.DebugE().Err(err).Str("configFile", a.configFile).Msg("agent configuration not loaded")
		}
	}
	a.l.DebugE().Str("configFile", a.configFile).Str("secretsDir", a.secretsDir).Msg("using config file")
	return nil
}

// configFileName is the name of the agent configuration file in a
// configuration directory: {Name}.json when the product names its own
// directory, else the platform's.
func (a *app) configFileName() string {
	if a.opts.ConfigDir != "" {
		return a.opts.Name + ".json"
	}
	return config.DefaultAgentConfigFilename
}

func dirOf(path string) string { return filepath.Dir(cleanPath(path)) }

func cleanPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}
