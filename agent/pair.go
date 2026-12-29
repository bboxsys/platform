package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/bboxsys/platform/host"
	"github.com/bboxsys/platform/natsapi"
	"github.com/spf13/cobra"
)

// PairingTokenPrefix starts every pairing token.
const PairingTokenPrefix = "bbp1."

// pairingToken is the decoded body of a pairing token.
type pairingToken struct {
	URL       string `json:"u"`
	AccountID string `json:"a"`
	Secret    string `json:"s"`
}

// parsePairingToken reads where to pair and in which account. Its errors
// never quote the token.
func parsePairingToken(token string) (pairingToken, error) {
	var p pairingToken
	body, ok := strings.CutPrefix(strings.TrimSpace(token), PairingTokenPrefix)
	if !ok {
		return p, errors.New("not a pairing token: it starts with " + PairingTokenPrefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(body, "="))
	if err != nil {
		return p, errors.New("pairing token is not valid base64url")
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, errors.New("pairing token does not hold its JSON")
	}
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return p, errors.New("pairing token names no https URL")
	}
	if p.AccountID == "" || p.Secret == "" {
		return p, errors.New("pairing token lacks its account or secret")
	}
	return p, nil
}

func (a *app) newPairCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pair TOKEN",
		Short: "pair this host with the admin service using a pairing token",
		Long: `pairs this host with the admin service using a one-time pairing token
from the console, and writes the agent configuration (mode 0600) where run
reads it. The admin server is trusted through the system roots and
--ca-file. A step that waits says on standard error what it waits for, and
the command ends within 30 s with an error that names the step.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			errOut := cmd.ErrOrStderr()
			say := func(msg string) { fmt.Fprintln(errOut, msg) }
			return a.pair(cmd.Context(), cmd.OutOrStdout(), say, args[0])
		},
	}
}

// pair redeems the token. say is told what a step waits for; neither it nor an
// error is given the token.
func (a *app) pair(ctx context.Context, out io.Writer, say func(string), token string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p, err := parsePairingToken(token)
	if err != nil {
		return err
	}
	w := a.pairing
	hostname, err := bounded(ctx, w.hostname, w.sayAfter, say, fixedStep("asking the resolver for this host's full name"), w.getHostname)
	if isStepTimeout(err) || errors.Is(err, host.ErrHostnameTimeout) {
		// The name is for people to read and for the certificate: the one the
		// host has of itself does, and needs no resolver.
		say(err.Error() + "; using the name the host has of itself")
		hostname, err = os.Hostname()
	}
	if err != nil {
		return fmt.Errorf("error getting hostname: %w", err)
	}
	hostID, err := bounded(ctx, w.hostID, w.sayAfter, say, fixedStep("reading this host's id"), w.getHostID)
	if err != nil {
		return fmt.Errorf("error getting host id: %w", err)
	}
	body, _ := json.Marshal(map[string]string{"token": strings.TrimSpace(token), "hostname": hostname, "host_id": hostID})
	client, err := bounded(ctx, w.trust, w.sayAfter, say, fixedStep("reading the certificate authorities (--ca-file and the system's)"), w.client)
	if err != nil {
		return fmt.Errorf("error preparing the connection: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.URL, "/")+"/api/v1/agents/pair", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(natsapi.HeaderAccountID, p.AccountID)
	a.l.InfoE().Str("accountID", p.AccountID).Str("hostname", hostname).Msg("pairing")
	ans, err := a.sendPairing(req, client, say)
	if err != nil {
		return err
	}
	data := ans.data
	if ans.status != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = http.StatusText(ans.status)
		}
		return &pairRefusedError{status: ans.status, reason: e.Error}
	}
	var cfg host.AgentConfig
	if err := json.Unmarshal(data, &cfg); err != nil || cfg.JWT == "" || cfg.Seed == "" {
		return errors.New("the admin server answered no agent configuration")
	}
	// The token is spent: writing has no bound and does not end with ctx, and
	// says when it waits.
	if _, err := bounded(context.WithoutCancel(ctx), 0, w.sayAfter, say, fixedStep("writing the configuration to "+a.configFile), func() (struct{}, error) {
		// A section kept from before is another pairing's.
		a.removeCopy()
		return struct{}{}, writeFileAtomic(a.configFile, data)
	}); err != nil {
		return fmt.Errorf("error writing the configuration: %w", err)
	}
	a.l.InfoE().Str("path", a.configFile).Str("name", cfg.Name).Msg("paired; agent configuration saved")
	fmt.Fprintf(out, "paired as %s in account %s; configuration in %s\n", orDash(cfg.Name), cfg.AccountID, a.configFile)
	return nil
}

// pairRefusedError is the admin's refusal of a pairing token.
type pairRefusedError struct {
	status int
	reason string
}

func (e *pairRefusedError) Error() string {
	return fmt.Sprintf("pairing refused: %d %s", e.status, e.reason)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
