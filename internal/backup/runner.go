package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/EndlessTrax/kura/internal/config"
	"github.com/EndlessTrax/kura/internal/fsutil"
	"github.com/EndlessTrax/kura/internal/macos"
)

const (
	defaultDirMode fs.FileMode = 0o750
	chmodModeMask  fs.FileMode = fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky
)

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
	DryRun       bool
	FailFast     bool
	NoHooks      bool
	HookExecutor HookExecutor
}

// OperationResult records the outcome of a single planned Operation.
type OperationResult struct {
	Operation Operation
	Method    fsutil.CopyMethod
	DryRun    bool
	Err       error
}

// DeleteResult records the outcome of a single planned extraneous deletion.
type DeleteResult struct {
	Operation DeleteOperation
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
	Profile        string
	Planned        int
	PlannedDeletes int
	Copied         int
	Cloned         int
	Streamed       int
	Symlinks       int
	Dirs           int
	Deleted        int
	Skipped        int
	Errors         int
}

// Summary holds complete execution metrics, per-profile breakdowns, hooks, skips, and errors.
type Summary struct {
	DryRun        bool
	Aborted       bool
	Profiles      []ProfileSummary
	Results       []OperationResult
	DeleteResults []DeleteResult
	Hooks         []HookResult
	Skipped       []SkippedEntry
	Errors        []OperationError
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

	var failedPhysical []string
	var failedRaw []string
	failedProfiles := make(map[string]bool)
	pruningSkippedProfiles := make(map[string]bool)
	for _, p := range plan.SuppressedDeleteProfiles {
		if p != "" {
			pruningSkippedProfiles[p] = true
		}
	}

	for _, issue := range plan.Issues {
		stats.ensure(issue.Profile).Errors++
		markProfileFailed(failedProfiles, issue.Profile, issue.DependentProfiles)
		summary.Errors = append(summary.Errors, OperationError{
			Profile:    issue.Profile,
			SourcePath: issue.SourcePath,
			DestPath:   issue.DestPath,
			Err:        issue.Err,
		})
		if issue.DestPath != "" {
			failedPhysical = append(failedPhysical, physicalDestPath(issue.DestPath))
			failedRaw = append(failedRaw, filepath.Clean(issue.DestPath))
		}
		if opts.FailFast {
			summary.Aborted = true
			recordAbortedHooks(plan, summary, opts)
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
			recordAbortedHooks(plan, summary, opts)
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
				recordAbortedHooks(plan, summary, opts)
				summary.Profiles = stats.finalize()
				return summary, opErr
			}

			opErr = macos.AnnotateTCCError(op.DestPath, opErr)
			ps.Errors++
			markProfileFailed(failedProfiles, op.Profile, op.DependentProfiles)
			failedPhysical = append(failedPhysical, physicalDestPath(op.DestPath))
			failedRaw = append(failedRaw, filepath.Clean(op.DestPath))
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
				recordAbortedHooks(plan, summary, opts)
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

	for _, del := range plan.Deletions {
		if err := ctx.Err(); err != nil {
			summary.Aborted = true
			recordAbortedHooks(plan, summary, opts)
			summary.Profiles = stats.finalize()
			return summary, err
		}

		ps := stats.ensure(del.Profile)
		ps.Planned++
		ps.PlannedDeletes++

		if opts.DryRun {
			summary.DeleteResults = append(summary.DeleteResults, DeleteResult{
				Operation: del,
				DryRun:    true,
			})
			continue
		}

		if overlapsFailedSubtree(del, failedPhysical, failedRaw) {
			ps.Skipped++
			markProfileFailed(pruningSkippedProfiles, del.Profile, del.DependentProfiles)
			summary.Skipped = append(summary.Skipped, SkippedEntry{
				Profile:  del.Profile,
				DestPath: del.DestPath,
				Reason:   SkipCopyFailed,
				Detail:   "skipped deletion due to failed backup operation in subtree",
			})
			continue
		}

		removed, delErr := removeExtraneous(del)
		if removed {
			ps.Deleted++
		}
		if delErr != nil {
			if errors.Is(delErr, context.Canceled) || errors.Is(delErr, context.DeadlineExceeded) {
				summary.Aborted = true
				recordAbortedHooks(plan, summary, opts)
				summary.Profiles = stats.finalize()
				return summary, delErr
			}

			delErr = macos.AnnotateTCCError(del.DestPath, delErr)
			ps.Errors++
			markProfileFailed(failedProfiles, del.Profile, del.DependentProfiles)
			summary.DeleteResults = append(summary.DeleteResults, DeleteResult{
				Operation: del,
				Err:       delErr,
			})
			summary.Errors = append(summary.Errors, OperationError{
				Profile:  del.Profile,
				DestPath: del.DestPath,
				Err:      delErr,
			})
			if opts.FailFast {
				summary.Aborted = true
				recordAbortedHooks(plan, summary, opts)
				summary.Profiles = stats.finalize()
				return summary, &RuntimeError{
					Count: len(summary.Errors),
					Err:   delErr,
				}
			}
			continue
		}

		if removed {
			summary.DeleteResults = append(summary.DeleteResults, DeleteResult{
				Operation: del,
			})
		}
	}

	if hookErr := r.runHooks(ctx, plan, stats, failedProfiles, pruningSkippedProfiles, summary, opts); hookErr != nil {
		summary.Profiles = stats.finalize()
		return summary, hookErr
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

func markProfileFailed(failed map[string]bool, owner string, dependents []string) {
	if owner != "" {
		failed[owner] = true
	}
	for _, p := range dependents {
		if p != "" {
			failed[p] = true
		}
	}
}

func appendSkippedHooks(summary *Summary, scope HookScope, profile string, hooks []config.ResolvedHook, reason string) {
	for _, h := range hooks {
		summary.Hooks = append(summary.Hooks, skippedHookResult(scope, profile, h, reason))
	}
}

func recordAbortedHooks(plan *Plan, summary *Summary, opts RunOptions) {
	if opts.NoHooks {
		return
	}
	sortedProfiles := slices.Clone(plan.Profiles)
	slices.Sort(sortedProfiles)
	for _, name := range sortedProfiles {
		appendSkippedHooks(summary, HookScopeProfile, name, plan.ProfileHooks[name], "backup run aborted")
	}
	appendSkippedHooks(summary, HookScopeGlobal, "", plan.GlobalHooks, "backup run aborted")
}

func (r *Runner) runHooks(
	ctx context.Context,
	plan *Plan,
	stats *profileAccumulator,
	failedProfiles map[string]bool,
	pruningSkippedProfiles map[string]bool,
	summary *Summary,
	opts RunOptions,
) error {
	if opts.NoHooks {
		return nil
	}

	sortedProfiles := slices.Clone(plan.Profiles)
	slices.Sort(sortedProfiles)

	if opts.DryRun {
		for _, name := range sortedProfiles {
			for _, h := range plan.ProfileHooks[name] {
				summary.Hooks = append(summary.Hooks, HookResult{
					Scope:   HookScopeProfile,
					Profile: name,
					Command: h.Command,
					Workdir: h.Workdir,
					OnError: effectiveHookOnError(h.OnError),
					DryRun:  true,
				})
			}
		}
		for _, h := range plan.GlobalHooks {
			summary.Hooks = append(summary.Hooks, HookResult{
				Scope:   HookScopeGlobal,
				Command: h.Command,
				Workdir: h.Workdir,
				OnError: effectiveHookOnError(h.OnError),
				DryRun:  true,
			})
		}
		return nil
	}

	hookExec := opts.HookExecutor
	if hookExec == nil {
		hookExec = NewShellHookExecutor()
	}

	var abortErr error
	for _, name := range sortedProfiles {
		hooks := plan.ProfileHooks[name]
		if len(hooks) == 0 {
			continue
		}
		if abortErr != nil {
			appendSkippedHooks(summary, HookScopeProfile, name, hooks, "backup run aborted")
			continue
		}

		ps := stats.ensure(name)
		if ps.Errors > 0 || failedProfiles[name] {
			appendSkippedHooks(summary, HookScopeProfile, name, hooks, "profile had backup errors")
			continue
		}
		if pruningSkippedProfiles[name] {
			appendSkippedHooks(summary, HookScopeProfile, name, hooks, "profile pruning skipped due to backup errors")
			continue
		}

		var dest string
		if plan.ProfileDestinations != nil {
			dest = plan.ProfileDestinations[name]
		}
		env := buildHookEnv(plan.ConfigPath, sortedProfiles, name, dest, ps.Copied, ps.Deleted, ps.Errors)
		if err := r.runHookSequence(ctx, hookExec, HookScopeProfile, name, hooks, env, ps, opts.FailFast, summary); err != nil {
			abortErr = err
		}
	}

	if len(plan.GlobalHooks) == 0 {
		return abortErr
	}

	if abortErr != nil || summary.HasErrors() || summary.Aborted {
		reason := "backup run had errors"
		if abortErr != nil || summary.Aborted {
			reason = "backup run aborted"
		}
		appendSkippedHooks(summary, HookScopeGlobal, "", plan.GlobalHooks, reason)
		return abortErr
	}

	var totalCopied, totalDeleted int
	for _, ps := range stats.byKey {
		totalCopied += ps.Copied
		totalDeleted += ps.Deleted
	}
	globalEnv := buildHookEnv(plan.ConfigPath, sortedProfiles, "", plan.DefaultDestination, totalCopied, totalDeleted, len(summary.Errors))
	return r.runHookSequence(ctx, hookExec, HookScopeGlobal, "", plan.GlobalHooks, globalEnv, nil, opts.FailFast, summary)
}

func (r *Runner) runHookSequence(
	ctx context.Context,
	hookExec HookExecutor,
	scope HookScope,
	profile string,
	hooks []config.ResolvedHook,
	env []string,
	ps *ProfileSummary,
	failFast bool,
	summary *Summary,
) error {
	for idx, h := range hooks {
		if err := ctx.Err(); err != nil {
			summary.Aborted = true
			if ps != nil {
				ps.Errors++
			}
			summary.Errors = append(summary.Errors, OperationError{
				Profile:  profile,
				DestPath: h.Workdir,
				Err:      fmt.Errorf("post-backup hook %q: %w", h.Command, err),
			})
			appendSkippedHooks(summary, scope, profile, hooks[idx:], "backup run aborted")
			return err
		}

		onError := effectiveHookOnError(h.OnError)
		reqHook := h
		reqHook.OnError = onError
		req := HookRequest{
			Scope:   scope,
			Profile: profile,
			Hook:    reqHook,
			Env:     env,
		}

		res := normalizeHookResult(hookExec.RunHook(ctx, req), req)
		summary.Hooks = append(summary.Hooks, res)

		if err := ctx.Err(); err != nil {
			summary.Aborted = true
			cancelErr := res.Err
			if cancelErr == nil {
				cancelErr = fmt.Errorf("hook canceled: %w", err)
				summary.Hooks[len(summary.Hooks)-1].Err = cancelErr
			} else if !errors.Is(cancelErr, err) {
				cancelErr = fmt.Errorf("hook canceled (%w): %w", cancelErr, err)
				summary.Hooks[len(summary.Hooks)-1].Err = cancelErr
			}
			if ps != nil {
				ps.Errors++
			}
			summary.Errors = append(summary.Errors, OperationError{
				Profile:  profile,
				DestPath: h.Workdir,
				Err:      fmt.Errorf("post-backup hook %q: %w", h.Command, cancelErr),
			})
			appendSkippedHooks(summary, scope, profile, hooks[idx+1:], "backup run aborted")
			return err
		}

		if res.Err != nil && onError != config.HookOnErrorWarn {
			if ps != nil {
				ps.Errors++
			}
			hookErr := fmt.Errorf("post-backup hook %q: %w", h.Command, res.Err)
			summary.Errors = append(summary.Errors, OperationError{
				Profile:  profile,
				DestPath: h.Workdir,
				Err:      hookErr,
			})
			if failFast {
				summary.Aborted = true
				appendSkippedHooks(summary, scope, profile, hooks[idx+1:], "backup run aborted")
				return &RuntimeError{
					Count: len(summary.Errors),
					Err:   hookErr,
				}
			}
			appendSkippedHooks(summary, scope, profile, hooks[idx+1:], "previous hook failed")
			break
		}
	}
	return nil
}

func effectiveHookOnError(mode config.HookOnError) config.HookOnError {
	if mode == "" {
		return config.HookOnErrorFail
	}
	return mode
}

func skippedHookResult(scope HookScope, profile string, h config.ResolvedHook, reason string) HookResult {
	return HookResult{
		Scope:      scope,
		Profile:    profile,
		Command:    h.Command,
		Workdir:    h.Workdir,
		OnError:    effectiveHookOnError(h.OnError),
		Skipped:    true,
		SkipReason: reason,
	}
}

func normalizeHookResult(res HookResult, req HookRequest) HookResult {
	if res.Scope == "" {
		res.Scope = req.Scope
	}
	if res.Profile == "" {
		res.Profile = req.Profile
	}
	if res.Command == "" {
		res.Command = req.Hook.Command
	}
	if res.Workdir == "" {
		res.Workdir = req.Hook.Workdir
	}
	if res.OnError == "" {
		res.OnError = req.Hook.OnError
	}
	return res
}

func overlapsFailedSubtree(del DeleteOperation, failedPhysical, failedRaw []string) bool {
	if len(failedPhysical) == 0 && len(failedRaw) == 0 {
		return false
	}

	canonSubtree := physicalDestPath(filepath.Dir(del.DestPath))
	if del.ManagedRoot != "" {
		canonSubtree = lexicalCanonicalPath(del.DestRoot, del.ManagedRoot)
	}
	if overlapsAnyPath(canonSubtree, failedPhysical) {
		return true
	}

	for _, raw := range failedRaw {
		if raw == "" {
			continue
		}
		if del.DestRoot != "" {
			lex := lexicalCanonicalPath(del.DestRoot, raw)
			if isCleanSubpath(canonSubtree, lex) || isCleanSubpath(lex, canonSubtree) {
				return true
			}
			continue
		}
		lexSubtree := filepath.Clean(filepath.Dir(del.DestPath))
		if del.ManagedRoot != "" {
			lexSubtree = filepath.Clean(del.ManagedRoot)
		}
		if isCleanSubpath(lexSubtree, raw) || isCleanSubpath(raw, lexSubtree) {
			return true
		}
	}

	return false
}

func removeExtraneous(del DeleteOperation) (bool, error) {
	return removeExtraneousWithChmod(del, func(root *os.Root, rel string, mode fs.FileMode) error {
		return root.Chmod(rel, mode)
	})
}

func removeExtraneousWithChmod(
	del DeleteOperation,
	chmodFn func(root *os.Root, rel string, mode fs.FileMode) error,
) (bool, error) {
	var rootPath, relPath string
	if del.DestRoot != "" {
		rel, ok := segmentRelative(del.DestRoot, del.DestPath)
		if !ok || rel == "." || rel == "" {
			return false, fmt.Errorf("refusing to delete %q outside destination root %q", del.DestPath, del.DestRoot)
		}
		rootPath = del.DestRoot
		relPath = filepath.ToSlash(rel)
	} else {
		if strings.TrimSpace(del.DestPath) == "" {
			return false, fmt.Errorf("delete destination path cannot be empty")
		}
		cleaned := filepath.Clean(del.DestPath)
		base := filepath.Base(cleaned)
		if base == "" || base == "." || base == string(filepath.Separator) {
			return false, fmt.Errorf("invalid delete destination path %q", del.DestPath)
		}
		rootPath = filepath.Dir(cleaned)
		relPath = base
	}

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("open destination root %q: %w", rootPath, err)
	}
	defer func() {
		_ = root.Close()
	}()

	segs := strings.Split(relPath, "/")
	cur := ""
	for i := 0; i < len(segs)-1; i++ {
		if cur == "" {
			cur = segs[i]
		} else {
			cur += "/" + segs[i]
		}
		fi, statErr := root.Lstat(cur)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return false, nil
			}
			ancFull := filepath.Join(rootPath, filepath.FromSlash(cur))
			return false, fmt.Errorf("stat backup ancestor %q: %w", ancFull, statErr)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			ancFull := filepath.Join(rootPath, filepath.FromSlash(cur))
			return false, fmt.Errorf("refusing to delete %q through symlinked backup ancestor %q", del.DestPath, ancFull)
		}
	}

	err = root.Remove(relPath)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EACCES) {
		parentRel := path.Dir(relPath)
		canChmodParent := parentRel != "." || del.DestRoot == ""
		if canChmodParent {
			parentInfo, statErr := root.Lstat(parentRel)
			if statErr == nil && parentInfo.IsDir() && parentInfo.Mode()&os.ModeSymlink == 0 && parentInfo.Mode().Perm()&0o200 == 0 {
				origMode := parentInfo.Mode() & chmodModeMask
				if chErr := chmodFn(root, parentRel, origMode|0o200); chErr == nil {
					retryErr := root.Remove(relPath)
					restoreErr := chmodFn(root, parentRel, origMode)

					parentFull := rootPath
					if parentRel != "." {
						parentFull = filepath.Join(rootPath, filepath.FromSlash(parentRel))
					}

					switch {
					case retryErr == nil:
						if restoreErr != nil {
							return true, fmt.Errorf("restore permissions on %q after deleting %q: %w", parentFull, del.DestPath, restoreErr)
						}
						return true, nil
					case errors.Is(retryErr, os.ErrNotExist):
						if restoreErr != nil {
							return false, fmt.Errorf("restore permissions on %q: %w", parentFull, restoreErr)
						}
						return false, nil
					default:
						delWrapped := fmt.Errorf("delete extraneous %q: %w", del.DestPath, retryErr)
						if restoreErr != nil {
							return false, errors.Join(delWrapped, fmt.Errorf("restore permissions on %q: %w", parentFull, restoreErr))
						}
						return false, delWrapped
					}
				}
			}
		}
	}

	return false, fmt.Errorf("delete extraneous %q: %w", del.DestPath, err)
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
