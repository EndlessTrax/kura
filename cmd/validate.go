package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/EndlessTrax/kura/internal/backup"
	"github.com/EndlessTrax/kura/internal/macos"
	"github.com/EndlessTrax/kura/internal/output"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

func newValidateCmd(state *appState) *cobra.Command {
	return &cobra.Command{
		Use:   "validate",
		Short: "Strictly validate config syntax, paths, collisions, and destination reachability",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cfgPath, err := state.loadConfig()
			if err != nil {
				return err
			}

			plan, err := backup.NewPlanner().PlanWithOptions(cmd.Context(), cfg, backup.PlanOptions{
				DeleteMode: backup.DeleteModeDisable,
			})
			if err != nil {
				return err
			}

			names := cfg.ProfileNames()
			var sourceCount int
			checks := make([]output.DestinationCheck, 0, len(names))
			var firstDestErr error

			for _, name := range names {
				prof := cfg.Profiles[name]
				sourceCount += len(prof.Sources)
				chk := checkDestinationReachable(prof.Name, prof.Destination)
				if chk.Err != nil && firstDestErr == nil {
					firstDestErr = chk.Err
				}
				checks = append(checks, chk)
			}

			warnings := make([]string, 0, len(plan.Issues))
			for _, issue := range plan.Issues {
				warnings = append(warnings, fmt.Sprintf("profile %s source %q: %v", issue.Profile, issue.SourcePath, issue.Err))
			}

			report := output.ValidationReport{
				ConfigPath:   cfgPath,
				Valid:        firstDestErr == nil,
				ProfileCount: len(names),
				SourceCount:  sourceCount,
				Destinations: checks,
				Warnings:     warnings,
			}

			if err := state.reporter().PrintValidation(report); err != nil {
				return &ExitError{Code: ExitRuntime, Err: err}
			}

			if firstDestErr != nil {
				return &ExitError{
					Code:    ExitRuntime,
					Err:     firstDestErr,
					Printed: true,
				}
			}

			return nil
		},
	}
}

func checkDestinationReachable(profileName, dest string) output.DestinationCheck {
	cleanDest := filepath.Clean(dest)

	if strings.HasPrefix(cleanDest, "/Volumes/") {
		rest := strings.TrimPrefix(cleanDest, "/Volumes/")
		volName, _, _ := strings.Cut(rest, "/")
		if volName != "" {
			volRoot := filepath.Join("/Volumes", volName)
			fi, err := os.Stat(volRoot)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return output.DestinationCheck{
						Profile:     profileName,
						Destination: dest,
						Reachable:   false,
						Writable:    false,
						Err:         fmt.Errorf("volume %q is not mounted", volRoot),
					}
				}
				return output.DestinationCheck{
					Profile:     profileName,
					Destination: dest,
					Reachable:   false,
					Writable:    false,
					Err:         macos.AnnotateTCCError(volRoot, fmt.Errorf("inspect volume %q: %w", volRoot, err)),
				}
			}
			if !fi.IsDir() {
				return output.DestinationCheck{
					Profile:     profileName,
					Destination: dest,
					Reachable:   false,
					Writable:    false,
					Err:         fmt.Errorf("volume path %q is not a directory", volRoot),
				}
			}
		}
	}

	cur := cleanDest
	for {
		fi, err := os.Stat(cur)
		if err == nil {
			if !fi.IsDir() {
				return output.DestinationCheck{
					Profile:     profileName,
					Destination: dest,
					Reachable:   false,
					Writable:    false,
					Err:         fmt.Errorf("destination ancestor %q is not a directory", cur),
				}
			}
			if accErr := unix.Access(cur, unix.W_OK|unix.X_OK); accErr != nil {
				return output.DestinationCheck{
					Profile:     profileName,
					Destination: dest,
					Reachable:   true,
					Writable:    false,
					Err:         macos.AnnotateTCCError(cur, fmt.Errorf("destination %q (via %q) is not writable: %w", dest, cur, accErr)),
				}
			}
			return output.DestinationCheck{
				Profile:     profileName,
				Destination: dest,
				Reachable:   true,
				Writable:    true,
			}
		}
		if !errors.Is(err, os.ErrNotExist) {
			return output.DestinationCheck{
				Profile:     profileName,
				Destination: dest,
				Reachable:   false,
				Writable:    false,
				Err:         macos.AnnotateTCCError(cur, fmt.Errorf("inspect destination %q: %w", cur, err)),
			}
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}

	return output.DestinationCheck{
		Profile:     profileName,
		Destination: dest,
		Reachable:   false,
		Writable:    false,
		Err:         fmt.Errorf("destination %q has no existing parent directory", dest),
	}
}
