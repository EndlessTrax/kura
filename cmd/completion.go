package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
)

func newCompletionCmd(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:       "completion [zsh|bash|fish]",
		Short:     "Generate shell completion script",
		ValidArgs: []string{"zsh", "bash", "fish"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := state.opts.Stdout
			var err error
			switch args[0] {
			case "zsh":
				err = cmd.Root().GenZshCompletion(out)
			case "bash":
				err = cmd.Root().GenBashCompletionV2(out, true)
			case "fish":
				err = cmd.Root().GenFishCompletion(out, true)
			default:
				return &ExitError{
					Code: ExitUsage,
					Err:  fmt.Errorf("unsupported shell %q (expected zsh, bash, or fish)", args[0]),
				}
			}
			if err != nil {
				return &ExitError{
					Code: ExitRuntime,
					Err:  fmt.Errorf("generate %s completion: %w", args[0], err),
				}
			}
			return nil
		},
	}
}
