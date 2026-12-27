package fleet

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

// NewCommand is a product's `fleet` command, with `fleet pair` and `fleet
// status`. config answers the product's configuration when the command
// runs.
func NewCommand(config func() *viper.Viper) *cobra.Command {
	cmd := &cobra.Command{Use: "fleet", Short: "Join this installation to a monitor"}
	cmd.AddCommand(&cobra.Command{
		Use:   "pair",
		Short: "Spend a pairing token of the monitor, read from standard input",
		Long: `Spend a pairing token of the monitor and save the credentials it answers.

Set fleet.name in the configuration first. The token is read from standard
input, so that it stays out of the shell's history and the process list. Run
the command as the user the service runs as: the file it writes is readable
by its owner alone. Restart the service afterwards.`,
		Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := ReadConfig(config())
			if err != nil {
				return err
			}
			line, err := bufio.NewReader(io.LimitReader(cmd.InOrStdin(), 8<<10)).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			token := strings.TrimSpace(line)
			if token == "" {
				return errors.New("fleet: no token on standard input")
			}
			host, _ := os.Hostname()
			if err := Pair(cmd.Context(), c, token, host); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "paired as %s; restart the service\n", c.Name)
			return nil
		},
	}, &cobra.Command{
		Use: "status", Short: "Show whether this installation is paired", Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := ReadConfig(config())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if c.Name == "" {
				fmt.Fprintln(out, "not a member: the configuration has no fleet.name")
				return nil
			}
			m, err := Load(Options{Config: c})
			if errors.Is(err, ErrNotPaired) {
				fmt.Fprintf(out, "%s is not paired\n", c.Name)
				return nil
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s is paired with %s until %s\n", c.Name, strings.Join(m.link.LeafURLs, ", "), m.link.JWTExpiresAt.Format("2006-01-02"))
			return nil
		},
	})
	return cmd
}
