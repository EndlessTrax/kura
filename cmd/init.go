package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/EndlessTrax/kura/internal/macos"
	"github.com/spf13/cobra"
)

func newInitCmd(state *appState) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create a starter kura configuration file",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			target, err := state.resolveConfigPath()
			if err != nil {
				return err
			}

			var existed bool
			if fi, statErr := os.Lstat(target); statErr == nil {
				if fi.IsDir() {
					return &ExitError{
						Code: ExitRuntime,
						Err:  fmt.Errorf("config path %q exists as a directory", target),
					}
				}
				if !force {
					return &ExitError{
						Code: ExitRuntime,
						Err:  fmt.Errorf("config file %q already exists (use --force to overwrite)", target),
					}
				}
				existed = true
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return &ExitError{
					Code: ExitRuntime,
					Err:  macos.AnnotateTCCError(target, fmt.Errorf("check config path %q: %w", target, statErr)),
				}
			}

			if len(state.opts.StarterConfig) == 0 {
				return &ExitError{
					Code: ExitRuntime,
					Err:  fmt.Errorf("starter configuration template is unavailable"),
				}
			}

			if err := writeFileAtomic(target, state.opts.StarterConfig); err != nil {
				return &ExitError{
					Code: ExitRuntime,
					Err:  macos.AnnotateTCCError(target, err),
				}
			}

			if err := state.reporter().PrintInit(target, existed); err != nil {
				return &ExitError{Code: ExitRuntime, Err: err}
			}
			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Overwrite existing config file")
	return cmd
}

func writeFileAtomic(target string, data []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create config directory %q: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".config.yaml.kura-tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary config file: %w", err)
	}
	tmpPath := tmp.Name()

	closed := false
	committed := false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write temporary config file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync temporary config file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		closed = true
		return fmt.Errorf("close temporary config file: %w", err)
	}
	closed = true

	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("commit config file %q: %w", target, err)
	}
	committed = true
	return nil
}
