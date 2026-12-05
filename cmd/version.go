package cmd

import (
	"runtime"

	"github.com/EndlessTrax/kura/internal/output"
	"github.com/spf13/cobra"
)

func newVersionCmd(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print kura version and build metadata",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			info := output.VersionInfo{
				Version:   state.opts.Version,
				Commit:    state.opts.Commit,
				Date:      state.opts.Date,
				GoVersion: runtime.Version(),
				OS:        runtime.GOOS,
				Arch:      runtime.GOARCH,
			}
			if err := state.reporter().PrintVersion(info); err != nil {
				return &ExitError{Code: ExitRuntime, Err: err}
			}
			return nil
		},
	}
}
