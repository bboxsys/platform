package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/bboxsys/platform/agent/secrets"
	"github.com/spf13/cobra"
)

func (a *app) newSecretCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "read the secrets this agent is granted",
	}
	get := &cobra.Command{
		Use:   "get NAME [KEY]",
		Short: "print one value of a secret",
		Long: `prints one value of a secret, as is, from the files the running agent
keeps under --secrets-dir; KEY may be left out when the secret has one
value. Without the files the value is read once from the admin server with
the paired configuration, and not written.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := ""
			if len(args) == 2 {
				key = args[1]
			}
			return a.secretGet(cmd.Context(), cmd.OutOrStdout(), args[0], key)
		},
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "list the secrets and their versions",
		Long: `lists the secrets under --secrets-dir and the versions their files hold;
without any, the secrets the admin server says the agent is granted.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.secretList(cmd.Context(), cmd.OutOrStdout())
		},
	}
	a.addSecretsDirFlag(get)
	a.addSecretsDirFlag(list)
	cmd.AddCommand(get, list)
	return cmd
}

func (a *app) addSecretsDirFlag(cmd *cobra.Command) {
	cmd.Flags().StringVar(&a.secretsDirFlag, "secrets-dir", "", "directory of the secret files (default: the product's, else {config-dir}/secrets)")
}

// remote opens a link with the paired configuration, trying each
// transport once, for a command that runs beside the agent.
func (a *app) remote(ctx context.Context) (*secrets.Client, func(), error) {
	s := &session{a: a}
	if err := s.load(ctx); err != nil {
		return nil, nil, err
	}
	l, err := a.connectAny(ctx, s, 1)
	if err != nil {
		return nil, nil, err
	}
	return &secrets.Client{API: l, Dir: a.secretsDir, Logger: a.l}, l.close, nil
}

func (a *app) secretGet(ctx context.Context, out io.Writer, name, key string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s, err := secrets.Read(a.secretsDir, name)
	if errors.Is(err, secrets.ErrNotFound) {
		sc, done, rerr := a.remote(ctx)
		if rerr != nil {
			return fmt.Errorf("secret %s has no files and the admin server cannot be reached: %w", name, rerr)
		}
		defer done()
		s, err = sc.Fetch(ctx, name, 0)
	}
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			return fmt.Errorf("secret %s not found", name)
		}
		return err
	}
	value, err := s.Value(key)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, value)
	return err
}

func (a *app) secretList(ctx context.Context, out io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	refs, err := secrets.Local(a.secretsDir)
	if err != nil {
		return err
	}
	if len(refs) == 0 {
		sc, done, rerr := a.remote(ctx)
		if rerr != nil {
			return fmt.Errorf("no secret files and the admin server cannot be reached: %w", rerr)
		}
		defer done()
		if refs, err = sc.List(ctx); err != nil {
			return err
		}
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, r := range refs {
		fmt.Fprintf(w, "%s\t%d\n", r.Name, r.Version)
	}
	return w.Flush()
}
