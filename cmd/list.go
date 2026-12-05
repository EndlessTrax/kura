package cmd

import "github.com/spf13/cobra"

func newListCmd(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured profiles, resolved destinations, and source counts",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, _, err := state.loadConfig()
			if err != nil {
				return err
			}
			if err := state.reporter().PrintProfileList(cfg); err != nil {
				return &ExitError{Code: ExitRuntime, Err: err}
			}
			return nil
		},
	}
}
