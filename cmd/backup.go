package cmd

import (
	"fmt"

	"github.com/EndlessTrax/kura/internal/backup"
	"github.com/EndlessTrax/kura/internal/fsutil"
	"github.com/spf13/cobra"
)

func newBackupCmd(state *appState) *cobra.Command {
	var (
		profiles     []string
		dryRun       bool
		failFast     bool
		deleteFlag   bool
		noDeleteFlag bool
		noHooks      bool
	)

	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Run backups for all or selected profiles",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if deleteFlag && noDeleteFlag {
				return &ExitError{
					Code: ExitUsage,
					Err:  fmt.Errorf("--delete and --no-delete cannot be used together"),
				}
			}

			cfg, _, err := state.loadConfig()
			if err != nil {
				return err
			}

			deleteMode := backup.DeleteModeConfig
			if deleteFlag {
				deleteMode = backup.DeleteModeForce
			} else if noDeleteFlag {
				deleteMode = backup.DeleteModeDisable
			}

			plan, err := backup.NewPlanner().PlanWithOptions(cmd.Context(), cfg, backup.PlanOptions{
				Profiles:   profiles,
				DeleteMode: deleteMode,
			})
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
					NoHooks:  noHooks,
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
	flags.BoolVar(&deleteFlag, "delete", false, "Delete extraneous files inside backed-up directories")
	flags.BoolVar(&noDeleteFlag, "no-delete", false, "Disable extraneous file deletion for this run")
	flags.BoolVar(&noHooks, "no-hooks", false, "Skip all configured post-backup hooks for this run")

	return cmd
}
