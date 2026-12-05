// Package cmd implements the kura CLI subcommands and exit code mapping.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/EndlessTrax/kura/internal/backup"
	"github.com/EndlessTrax/kura/internal/config"
	"github.com/EndlessTrax/kura/internal/macos"
	"github.com/EndlessTrax/kura/internal/output"
	"github.com/spf13/cobra"
)

const (
	// ExitSuccess indicates all targeted operations succeeded with zero errors.
	ExitSuccess = 0
	// ExitRuntime indicates a runtime, I/O, TCC, or destination reachability error.
	ExitRuntime = 1
	// ExitUsage indicates a CLI usage, YAML/schema, unknown profile, or collision error.
	ExitUsage = 2
)

// ExitError attaches a deterministic POSIX exit code to a command error.
type ExitError struct {
	Code    int
	Err     error
	Printed bool
}

// Error returns the underlying error message.
func (e *ExitError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the wrapped error.
func (e *ExitError) Unwrap() error {
	return e.Err
}

// AppOptions supplies build metadata, embedded assets, and output streams to the CLI.
type AppOptions struct {
	Version       string
	Commit        string
	Date          string
	StarterConfig []byte
	Stdout        io.Writer
	Stderr        io.Writer
}

type appState struct {
	opts       AppOptions
	configPath string
	outputOpts output.Options
}

func (s *appState) reporter() *output.Reporter {
	return output.NewReporter(s.opts.Stdout, s.opts.Stderr, s.outputOpts)
}

func (s *appState) resolveConfigPath() (string, error) {
	if strings.TrimSpace(s.configPath) == "" {
		path, err := macos.DefaultConfigPath()
		if err != nil {
			return "", &ExitError{Code: ExitRuntime, Err: err}
		}
		return path, nil
	}
	if s.configPath == "~" || strings.HasPrefix(s.configPath, "~/") {
		path, err := macos.ExpandPath(s.configPath, "")
		if err != nil {
			return "", &ExitError{Code: ExitRuntime, Err: err}
		}
		return path, nil
	}
	return s.configPath, nil
}

func (s *appState) loadConfig() (*config.ResolvedConfig, string, error) {
	cfgPath, err := s.resolveConfigPath()
	if err != nil {
		return nil, "", err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, cfgPath, err
	}
	return cfg, cfgPath, nil
}

// ClassifyError maps known domain and Cobra errors to POSIX exit codes.
func ClassifyError(err error) *ExitError {
	if err == nil {
		return nil
	}

	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return exitErr
	}

	var cfgErr *config.Error
	if errors.As(err, &cfgErr) {
		return &ExitError{Code: ExitUsage, Err: err}
	}

	var usageErr *backup.UsageError
	if errors.As(err, &usageErr) {
		return &ExitError{Code: ExitUsage, Err: err}
	}

	var rtErr *backup.RuntimeError
	if errors.As(err, &rtErr) {
		return &ExitError{Code: ExitRuntime, Err: err}
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &ExitError{Code: ExitRuntime, Err: err}
	}

	return &ExitError{Code: ExitUsage, Err: err}
}

// NewRootCmd constructs the root kura Cobra command tree.
func NewRootCmd(opts AppOptions) *cobra.Command {
	rootCmd, _ := newRootCmdWithState(opts)
	return rootCmd
}

func newRootCmdWithState(opts AppOptions) (*cobra.Command, *appState) {
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.Commit == "" {
		opts.Commit = "none"
	}
	if opts.Date == "" {
		opts.Date = "unknown"
	}

	state := &appState{opts: opts}

	rootCmd := &cobra.Command{
		Use:           "kura",
		Short:         "Declarative macOS-native backup CLI for dotfiles and configs",
		SilenceUsage:  true,
		SilenceErrors: true,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},
	}
	rootCmd.SetOut(opts.Stdout)
	rootCmd.SetErr(opts.Stderr)

	pf := rootCmd.PersistentFlags()
	pf.StringVarP(&state.configPath, "config", "c", "", "Custom config file path")
	pf.BoolVarP(&state.outputOpts.Quiet, "quiet", "q", false, "Warnings and errors only")
	pf.BoolVarP(&state.outputOpts.Verbose, "verbose", "v", false, "Verbose per-file output")
	pf.BoolVar(&state.outputOpts.JSON, "json", false, "Structured JSON output")
	pf.BoolVar(&state.outputOpts.NoColor, "no-color", false, "Disable ANSI colors")

	rootCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &ExitError{Code: ExitUsage, Err: err}
	})

	rootCmd.AddCommand(
		newBackupCmd(state),
		newListCmd(state),
		newValidateCmd(state),
		newInitCmd(state),
		newCompletionCmd(state),
		newVersionCmd(state),
	)

	return rootCmd, state
}

// Execute runs the kura CLI with args under ctx and returns a POSIX exit code.
func Execute(ctx context.Context, args []string, opts AppOptions) int {
	rootCmd, state := newRootCmdWithState(opts) //nolint:contextcheck // ctx is propagated to subcommands via ExecuteContext(ctx)
	rootCmd.SetArgs(args)

	if err := rootCmd.ExecuteContext(ctx); err != nil {
		exitErr := ClassifyError(err)
		if !exitErr.Printed {
			if pErr := state.reporter().PrintError(exitErr.Code, exitErr.Err); pErr != nil {
				_, _ = fmt.Fprintf(state.opts.Stderr, "error: %v\n", exitErr.Err)
			}
		}
		return exitErr.Code
	}

	return ExitSuccess
}
