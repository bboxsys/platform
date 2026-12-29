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
--ca-file.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.pair(cmd.Context(), cmd.OutOrStdout(), args[0])
		},
	}
}

func (a *app) pair(ctx context.Context, out io.Writer, token string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p, err := parsePairingToken(token)
	if err != nil {
		return err
	}
	hostname, err := host.GetHostname()
	if err != nil {
		return fmt.Errorf("error getting hostname: %w", err)
	}
	hostID, err := host.GetHostID()
	if err != nil {
		return fmt.Errorf("error getting host id: %w", err)
	}
	body, _ := json.Marshal(map[string]string{"token": strings.TrimSpace(token), "hostname": hostname, "host_id": hostID})
	client, err := a.httpClient(nil, "")
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(p.URL, "/")+"/api/v1/agents/pair", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(natsapi.HeaderAccountID, p.AccountID)
	a.l.InfoE().Str("accountID", p.AccountID).Str("hostname", hostname).Msg("pairing")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("error reaching the admin server: %s", errReason(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("error reading the admin server's answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return &pairRefusedError{status: resp.StatusCode, reason: e.Error}
	}
	var cfg host.AgentConfig
	if err := json.Unmarshal(data, &cfg); err != nil || cfg.JWT == "" || cfg.Seed == "" {
		return errors.New("the admin server answered no agent configuration")
	}
	// A section kept from before is another pairing's.
	a.removeCopy()
	if err := writeFileAtomic(a.configFile, data); err != nil {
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
