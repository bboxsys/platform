package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/bboxsys/platform/host"
	"github.com/nats-io/jwt/v2"
	"github.com/spf13/cobra"
)

// StatusFileName is the file in the configuration directory where a
// running agent says how it is connected. It holds no secret.
const StatusFileName = "status.json"

// status is what `status` prints.
type status struct {
	Name         string    `json:"name,omitempty"`
	Kind         string    `json:"kind,omitempty"`
	AccountID    string    `json:"account_id"`
	PublicKey    string    `json:"public_key,omitempty"`
	JWTExpiresAt time.Time `json:"jwt_expires_at,omitzero"`
	Transport    string    `json:"transport,omitempty"`
	URL          string    `json:"url,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
	PID          int       `json:"pid,omitempty"`
	// Ready is set the first time after start that the agent held a JWT
	// and had written the bearer file (when set) and every granted secret;
	// it stays set until the agent stops.
	Ready bool `json:"ready,omitempty"`
	// Product is the product's own status (Env.Report), a JSON object.
	Product json.RawMessage `json:"product,omitempty"`
}

func statusOf(cfg *host.AgentConfig) status {
	st := status{Name: cfg.Name, Kind: cfg.Kind, AccountID: cfg.AccountID, JWTExpiresAt: cfg.JWTExpiresAt}
	if claims, err := jwt.DecodeUserClaims(cfg.JWT); err == nil {
		st.PublicKey = claims.Subject
		if claims.Expires > 0 {
			st.JWTExpiresAt = time.Unix(claims.Expires, 0).UTC()
		}
		if st.Name == "" {
			st.Name = claims.Name
		}
	}
	return st
}

func (a *app) statusFile() string { return filepath.Join(a.configDir, StatusFileName) }

// writeStatus records how the running agent is connected and whether it
// is ready. It is best effort: a read-only configuration directory only
// loses `status`.
func (a *app) writeStatus(s *session, l *link) {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	if !a.ready && a.synced && s.token() != "" && s.bearerReady() {
		a.ready = true
		a.l.Info("ready: the JWT, the bearer file and every granted secret are written")
	}
	st := statusOf(s.current())
	if l != nil {
		st.Transport, st.URL = l.kind, l.url
	}
	st.UpdatedAt = time.Now().UTC()
	st.PID = os.Getpid()
	st.Ready = a.ready
	st.Product = a.product
	data, _ := json.MarshalIndent(st, "", "  ")
	if err := writeFileAtomic(a.statusFile(), data); err != nil {
		a.l.DebugE().Err(err).Msg("status not written")
	}
}

// reportProduct records the product's status and writes the status file
// with it.
func (a *app) reportProduct(s *session, l *link, data json.RawMessage) {
	a.statusMu.Lock()
	a.product = data
	a.statusMu.Unlock()
	a.writeStatus(s, l)
}

// secretsSynced records that a sync wrote every granted secret, and the
// status with it.
func (a *app) secretsSynced(s *session, l *link) {
	a.statusMu.Lock()
	first := !a.synced
	a.synced = true
	a.statusMu.Unlock()
	if first {
		a.writeStatus(s, l)
	}
}

func (a *app) removeStatus() {
	_ = os.Remove(a.statusFile())
}

// errNotReady is the answer of status --check while no running agent is
// ready; it is not printed.
var errNotReady = errors.New("not ready")

// checkReady reports whether the status file is a running agent's and says
// it is ready.
func (a *app) checkReady() bool {
	data, err := os.ReadFile(a.statusFile())
	if err != nil {
		return false
	}
	var st status
	if json.Unmarshal(data, &st) != nil {
		return false
	}
	return st.Ready && st.PID > 0 && processAlive(st.PID)
}

func (a *app) newStatusCmd() *cobra.Command {
	var asJSON, check bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "show the agent's identity and how it is connected",
		Long: `prints the agent's name, account, public key and JWT expiry, and the
transport the running agent is connected over (from its status file),
and the product's own status when the product reports one.

With --check it prints nothing and exits 0 when a running agent says it is
ready (it holds a JWT and has written its bearer file and every granted
secret), 1 otherwise: a startup probe.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if check {
				if a.checkReady() {
					return nil
				}
				cmd.SilenceErrors = true
				cmd.SilenceUsage = true
				return errNotReady
			}
			st, err := a.readStatus()
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(st)
			}
			printStatus(cmd.OutOrStdout(), st)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the status as JSON")
	cmd.Flags().BoolVar(&check, "check", false, "print nothing; exit 0 when a running agent is ready, 1 otherwise")
	return cmd
}

// readStatus is the running agent's status file, or the paired
// configuration when no agent runs.
func (a *app) readStatus() (status, error) {
	var st status
	data, err := os.ReadFile(a.statusFile())
	if err == nil && json.Unmarshal(data, &st) == nil {
		return st, nil
	}
	cfg, cerr := host.AgentConfigFromFile(a.configFile)
	if cerr != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, fmt.Errorf("no running agent and no configuration at %s", a.configFile)
		}
		return st, cerr
	}
	return statusOf(cfg), nil
}

func printStatus(out io.Writer, st status) {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	row := func(k, v string) {
		if v == "" {
			v = "-"
		}
		fmt.Fprintf(w, "%s\t%s\n", k, v)
	}
	transport := "not running"
	if st.Transport != "" {
		transport = st.Transport + " " + st.URL
	} else if !st.UpdatedAt.IsZero() {
		transport = "none"
	}
	row("name", st.Name)
	row("kind", st.Kind)
	row("account", st.AccountID)
	row("public key", st.PublicKey)
	expiry := ""
	if !st.JWTExpiresAt.IsZero() {
		expiry = st.JWTExpiresAt.UTC().Format(time.RFC3339)
		if time.Now().After(st.JWTExpiresAt) {
			expiry += " (expired)"
		}
	}
	row("jwt expires", expiry)
	row("transport", transport)
	if !st.UpdatedAt.IsZero() {
		ready := "no"
		if st.Ready {
			ready = "yes"
		}
		row("ready", ready)
	}
	w.Flush()
	if len(st.Product) > 0 {
		var b bytes.Buffer
		if json.Indent(&b, st.Product, "  ", "  ") == nil {
			fmt.Fprintf(out, "\nproduct\n  %s\n", b.String())
		}
	}
}
