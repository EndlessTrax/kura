package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/EndlessTrax/kura/internal/fsutil"
	"github.com/EndlessTrax/kura/internal/macos"
)

const defaultDirMode fs.FileMode = 0o750

// RuntimeError indicates one or more runtime failures occurred during planning
// or execution (mapped to CLI exit code 1).
type RuntimeError struct {
	Count int
	Err   error
}

// Error returns a formatted runtime summary error message.
func (e *RuntimeError) Error() string {
	if e.Count <= 1 {
		return e.Err.Error()
	}
	return fmt.Sprintf("%d backup errors occurred (first: %v)", e.Count, e.Err)
}

// Unwrap returns the primary underlying error.
func (e *RuntimeError) Unwrap() error {
	return e.Err
}

// RunOptions configures how Runner executes a backup Plan.
type RunOptions struct {
	DryRun   bool
	FailFast bool
}

// OperationResult records the outcome of a single planned Operation.
type OperationResult struct {
	Operation Operation
	Method    fsutil.CopyMethod
	DryRun    bool
	Err       error
}

// OperationError records a failed operation or planning issue for reporting.
type OperationError struct {
	Profile    string
	SourcePath string
	DestPath   string
	Err        error
}

// ProfileSummary aggregates counts for a single profile in a run.
type ProfileSummary struct {
	Profile  string
	Planned  int
	Copied   int
	Cloned   int
	Streamed int
	Symlinks int
	Dirs     int
	Skipped  int
	Errors   int
}

// Summary holds complete execution metrics, per-profile breakdowns, skips, and errors.
type Summary struct {
	DryRun   bool
	Aborted  bool
	Profiles []ProfileSummary
	Results  []OperationResult
	Skipped  []SkippedEntry
	Errors   []OperationError
}

// HasErrors reports whether any runtime errors or planning issues were recorded.
func (s *Summary) HasErrors() bool {
	return s != nil && len(s.Errors) > 0
}

// Runner sequentially executes a backup Plan using a Copier.
type Runner struct{}

// NewRunner creates a new Runner.
func NewRunner() *Runner {
	return &Runner{}
}

// Run executes plan using copier according to opts. When opts.DryRun is true,
// no filesystem mutations are performed.
func (r *Runner) Run(ctx context.Context, plan *Plan, copier fsutil.Copier, opts RunOptions) (*Summary, error) {
	if plan == nil {
		return nil, fmt.Errorf("backup plan cannot be nil")
	}
	if !opts.DryRun && copier == nil {
		return nil, fmt.Errorf("copier cannot be nil when DryRun is false")
	}

	summary := &Summary{
		DryRun:  opts.DryRun,
		Skipped: slices.Clone(plan.Skipped),
	}

	stats := newProfileAccumulator(plan.Profiles)
	for _, skip := range plan.Skipped {
		stats.ensure(skip.Profile).Skipped++
	}

	for _, issue := range plan.Issues {
		stats.ensure(issue.Profile).Errors++
		summary.Errors = append(summary.Errors, OperationError(issue))
		if opts.FailFast {
			summary.Aborted = true
			summary.Profiles = stats.finalize()
			return summary, &RuntimeError{
				Count: len(summary.Errors),
				Err:   issue.Err,
			}
		}
	}

	for _, op := range plan.Operations {
		if err := ctx.Err(); err != nil {
			summary.Aborted = true
			summary.Profiles = stats.finalize()
			return summary, err
		}

		ps := stats.ensure(op.Profile)
		ps.Planned++

		if opts.DryRun {
			summary.Results = append(summary.Results, OperationResult{
				Operation: op,
				DryRun:    true,
			})
			continue
		}

		method, opErr := executeOperation(ctx, op, copier)
		if opErr != nil {
			if errors.Is(opErr, context.Canceled) || errors.Is(opErr, context.DeadlineExceeded) {
				summary.Aborted = true
				summary.Profiles = stats.finalize()
				return summary, opErr
			}

			opErr = macos.AnnotateTCCError(op.DestPath, opErr)
			ps.Errors++
			summary.Results = append(summary.Results, OperationResult{
				Operation: op,
				Method:    method,
				Err:       opErr,
			})
			summary.Errors = append(summary.Errors, OperationError{
				Profile:    op.Profile,
				SourcePath: op.SourcePath,
				DestPath:   op.DestPath,
				Err:        opErr,
			})
			if opts.FailFast {
				summary.Aborted = true
				summary.Profiles = stats.finalize()
				return summary, &RuntimeError{
					Count: len(summary.Errors),
					Err:   opErr,
				}
			}
			continue
		}

		recordSuccess(ps, op.Kind, method)
		summary.Results = append(summary.Results, OperationResult{
			Operation: op,
			Method:    method,
		})
	}

	summary.Profiles = stats.finalize()
	if summary.HasErrors() {
		return summary, &RuntimeError{
			Count: len(summary.Errors),
			Err:   summary.Errors[0].Err,
		}
	}

	return summary, nil
}

func executeOperation(ctx context.Context, op Operation, copier fsutil.Copier) (fsutil.CopyMethod, error) {
	switch op.Kind {
	case KindDir:
		perm := op.Mode.Perm()
		if perm == 0 {
			perm = defaultDirMode
		}
		effective := perm | 0o700
		if err := os.MkdirAll(op.DestPath, effective); err != nil {
			return "", fmt.Errorf("create directory %q: %w", op.DestPath, err)
		}
		// Ensure strict permissions (e.g. 0700 for ~/.ssh) apply even if the parent existed.
		if perm&0o077 == 0 {
			if err := os.Chmod(op.DestPath, effective); err != nil {
				return "", fmt.Errorf("set directory mode on %q: %w", op.DestPath, err)
			}
		}
		return "", nil

	case KindFile:
		if err := os.MkdirAll(filepath.Dir(op.DestPath), defaultDirMode); err != nil {
			return "", fmt.Errorf("create parent directory for %q: %w", op.DestPath, err)
		}
		return copier.CopyFile(ctx, op.SourcePath, op.DestPath)

	case KindSymlink:
		if err := os.MkdirAll(filepath.Dir(op.DestPath), defaultDirMode); err != nil {
			return "", fmt.Errorf("create parent directory for %q: %w", op.DestPath, err)
		}
		if err := copier.CopySymlink(ctx, op.SourcePath, op.DestPath); err != nil {
			return "", err
		}
		return fsutil.CopyMethodSymlink, nil

	default:
		return "", fmt.Errorf("unsupported operation kind %q", op.Kind)
	}
}

func recordSuccess(ps *ProfileSummary, kind EntryKind, method fsutil.CopyMethod) {
	switch kind {
	case KindDir:
		ps.Dirs++
	case KindSymlink:
		ps.Symlinks++
	case KindFile:
		ps.Copied++
		switch method {
		case fsutil.CopyMethodClonefile:
			ps.Cloned++
		case fsutil.CopyMethodStream:
			ps.Streamed++
		}
	}
}

type profileAccumulator struct {
	order []string
	extra []string
	byKey map[string]*ProfileSummary
}

func newProfileAccumulator(profiles []string) *profileAccumulator {
	acc := &profileAccumulator{
		order: make([]string, 0, len(profiles)),
		byKey: make(map[string]*ProfileSummary, len(profiles)),
	}
	for _, name := range profiles {
		if _, exists := acc.byKey[name]; exists {
			continue
		}
		acc.order = append(acc.order, name)
		acc.byKey[name] = &ProfileSummary{Profile: name}
	}
	return acc
}

func (a *profileAccumulator) ensure(name string) *ProfileSummary {
	if ps, exists := a.byKey[name]; exists {
		return ps
	}
	ps := &ProfileSummary{Profile: name}
	a.byKey[name] = ps
	a.extra = append(a.extra, name)
	return ps
}

func (a *profileAccumulator) finalize() []ProfileSummary {
	slices.Sort(a.extra)
	total := len(a.order) + len(a.extra)
	out := make([]ProfileSummary, 0, total)
	for _, name := range a.order {
		out = append(out, *a.byKey[name])
	}
	for _, name := range a.extra {
		out = append(out, *a.byKey[name])
	}
	return out
}
