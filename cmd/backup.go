package cmd

import (
	"github.com/EndlessTrax/kura/internal/backup"
	"github.com/EndlessTrax/kura/internal/fsutil"
	"github.com/spf13/cobra"
)

func newBackupCmd(state *appState) *cobra.Command {
	var (
		profiles []string
		dryRun   bool
		failFast bool
	)

	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Run backups for all or selected profiles",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, _, err := state.loadConfig()
			if err != nil {
				return err
			}

			plan, err := backup.NewPlanner().Plan(cmd.Context(), cfg, profiles)
			if err != nil {
				return err
			}

			summary, runErr := backup.NewRunner().Run(
				cmd.Context(),
				plan,
				fsutil.NewDarwinCopier(),
				backup.RunOptions{
					DryRun:   dryRun,
					FailFast: failFast,
				},
			)

			if summary != nil {
				if pErr := state.reporter().PrintBackupSummary(summary); pErr != nil {
					return &ExitError{Code: ExitRuntime, Err: pErr}
				}
			}

			if runErr != nil {
				return &ExitError{
					Code:    ExitRuntime,
					Err:     runErr,
					Printed: summary != nil,
				}
			}
			return nil
		},
	}

	flags := cmd.Flags()
	flags.StringArrayVarP(&profiles, "profile", "p", nil, "Profile to back up (repeatable)")
	flags.BoolVarP(&dryRun, "dry-run", "n", false, "Plan and report copy/skip/error operations without writing")
	flags.BoolVar(&failFast, "fail-fast", false, "Abort on the first error instead of continuing")

	return cmd
}
