// Package backup plans and executes declarative macOS dotfile backups.
package backup

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/EndlessTrax/kura/internal/config"
	"github.com/EndlessTrax/kura/internal/fsutil"
	"github.com/EndlessTrax/kura/internal/macos"
	"github.com/bmatcuk/doublestar/v4"
)

// EntryKind classifies the filesystem object targeted by a planned Operation.
type EntryKind string

const (
	// KindFile represents a regular file to be copied.
	KindFile EntryKind = "file"
	// KindDir represents a directory to be created at the backup destination.
	KindDir EntryKind = "dir"
	// KindSymlink represents a symbolic link to be recreated verbatim.
	KindSymlink EntryKind = "symlink"
)

// SkipReason explains why an encountered entry was excluded from operations.
type SkipReason string

const (
	// SkipExcluded indicates the entry matched a configured exclude glob pattern.
	SkipExcluded SkipReason = "excluded"
	// SkipSpecialFile indicates a non-regular entry (FIFO, socket, device) was skipped.
	SkipSpecialFile SkipReason = "special_file"
	// SkipSymlinkCycle indicates symlink traversal detected an active directory cycle.
	SkipSymlinkCycle SkipReason = "symlink_cycle"
)

// UsageError represents an invalid profile selection, self-containment hazard,
// or destination path collision (mapped to CLI exit code 2).
type UsageError struct {
	Err error
}

// Error returns the underlying usage/planning error message.
func (e *UsageError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the wrapped error.
func (e *UsageError) Unwrap() error {
	return e.Err
}

// Operation represents one concrete filesystem action produced by the Planner.
type Operation struct {
	Profile     string
	SourcePath  string
	DestPath    string
	Kind        EntryKind
	Mode        fs.FileMode
	SymlinkMode config.SymlinkMode
}

// SkippedEntry records an item omitted during planning along with its reason.
type SkippedEntry struct {
	Profile    string
	SourcePath string
	DestPath   string
	Reason     SkipReason
	Detail     string
}

// PlanIssue records a runtime problem encountered while inspecting sources
// (such as a missing path, TCC/permission failure, or broken follow-mode symlink).
type PlanIssue struct {
	Profile    string
	SourcePath string
	DestPath   string
	Err        error
}

// Plan holds the deterministic set of operations, skips, and runtime issues
// discovered for a backup run.
type Plan struct {
	Profiles   []string
	Operations []Operation
	Skipped    []SkippedEntry
	Issues     []PlanIssue
}

// Planner expands resolved configuration profiles into concrete backup Operations,
// enforcing self-containment guards, exclude globs, symlink policies, and collision checks.
type Planner struct{}

// NewPlanner creates a new Planner.
func NewPlanner() *Planner {
	return &Planner{}
}

type walkContext struct {
	plan      *Plan
	homeDir   string
	profile   *config.ResolvedProfile
	source    config.ResolvedSource
	seenDests map[string]Operation
}

// Plan resolves targeted profiles from cfg into a deterministic Plan without
// modifying the filesystem.
func (p *Planner) Plan(ctx context.Context, cfg *config.ResolvedConfig, profiles []string) (*Plan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, &UsageError{Err: fmt.Errorf("configuration cannot be nil")}
	}

	targetProfiles, err := resolveTargetProfiles(cfg, profiles)
	if err != nil {
		return nil, err
	}

	plan := &Plan{
		Profiles: targetProfiles,
	}
	seenDests := make(map[string]Operation)

	for _, name := range targetProfiles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		prof := cfg.Profiles[name]
		for _, src := range prof.Sources {
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			if err := checkSelfContainment(prof.Name, src.SourcePath, prof.Destination, src.DestPath); err != nil {
				return nil, err
			}

			wctx := &walkContext{
				plan:      plan,
				homeDir:   cfg.HomeDir,
				profile:   prof,
				source:    src,
				seenDests: seenDests,
			}
			detector := fsutil.NewCycleDetector()
			if err := walkEntry(ctx, wctx, src.SourcePath, src.DestPath, "", detector); err != nil {
				return nil, err
			}
		}
	}

	return plan, nil
}

func resolveTargetProfiles(cfg *config.ResolvedConfig, requested []string) ([]string, error) {
	if len(requested) == 0 {
		all := cfg.ProfileNames()
		if len(all) == 0 {
			return nil, &UsageError{Err: fmt.Errorf("no profiles configured")}
		}
		return all, nil
	}

	seen := make(map[string]struct{}, len(requested))
	targets := make([]string, 0, len(requested))
	available := cfg.ProfileNames()

	for _, name := range requested {
		if _, ok := cfg.Profiles[name]; !ok {
			return nil, &UsageError{
				Err: fmt.Errorf("unknown profile %q (available: %s)", name, strings.Join(available, ", ")),
			}
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		targets = append(targets, name)
	}

	slices.Sort(targets)
	return targets, nil
}

func checkSelfContainment(profileName, srcPath, profDest, srcDest string) error {
	for _, dst := range []string{profDest, srcDest} {
		if dst == "" {
			continue
		}
		contained, err := macos.IsSubpath(srcPath, dst)
		if err == nil && contained {
			return &UsageError{
				Err: fmt.Errorf(
					"profile %q: backup destination %q is inside source %q (self-contained backup would recurse)",
					profileName, dst, srcPath,
				),
			}
		}
	}
	return nil
}

func walkEntry(
	ctx context.Context,
	wctx *walkContext,
	srcPath, dstPath, relPath string,
	detector *fsutil.CycleDetector,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	info, err := os.Lstat(srcPath)
	if err != nil {
		wctx.recordIssue(srcPath, dstPath, macos.AnnotateTCCError(srcPath, err))
		return nil
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return walkSymlink(ctx, wctx, srcPath, dstPath, relPath, info, detector)
	}

	if info.IsDir() {
		if pat, excluded := matchesExclude(wctx.source.Excludes, relPath, srcPath, wctx.homeDir, true); excluded {
			wctx.recordSkip(srcPath, dstPath, SkipExcluded, pat)
			return nil
		}
		return walkDirectory(ctx, wctx, srcPath, srcPath, dstPath, relPath, info, detector)
	}

	if info.Mode().IsRegular() {
		if pat, excluded := matchesExclude(wctx.source.Excludes, relPath, srcPath, wctx.homeDir, false); excluded {
			wctx.recordSkip(srcPath, dstPath, SkipExcluded, pat)
			return nil
		}
		return wctx.addOperation(Operation{
			Profile:     wctx.profile.Name,
			SourcePath:  srcPath,
			DestPath:    dstPath,
			Kind:        KindFile,
			Mode:        info.Mode().Perm(),
			SymlinkMode: wctx.profile.Symlinks,
		})
	}

	wctx.recordSkip(srcPath, dstPath, SkipSpecialFile, info.Mode().String())
	return nil
}

func walkSymlink(
	ctx context.Context,
	wctx *walkContext,
	srcPath, dstPath, relPath string,
	linkInfo os.FileInfo,
	detector *fsutil.CycleDetector,
) error {
	if wctx.profile.Symlinks == config.SymlinkPreserve {
		if pat, excluded := matchesExclude(wctx.source.Excludes, relPath, srcPath, wctx.homeDir, false); excluded {
			wctx.recordSkip(srcPath, dstPath, SkipExcluded, pat)
			return nil
		}
		return wctx.addOperation(Operation{
			Profile:     wctx.profile.Name,
			SourcePath:  srcPath,
			DestPath:    dstPath,
			Kind:        KindSymlink,
			Mode:        linkInfo.Mode().Perm(),
			SymlinkMode: wctx.profile.Symlinks,
		})
	}

	// SymlinkFollow dereferences the target and tracks directory cycles.
	targetInfo, err := os.Stat(srcPath)
	if err != nil {
		wctx.recordIssue(srcPath, dstPath, macos.AnnotateTCCError(srcPath, fmt.Errorf("follow symlink %q: %w", srcPath, err)))
		return nil
	}

	resolvedTarget, err := filepath.EvalSymlinks(srcPath)
	if err != nil {
		wctx.recordIssue(srcPath, dstPath, macos.AnnotateTCCError(srcPath, fmt.Errorf("resolve symlink %q: %w", srcPath, err)))
		return nil
	}

	if targetInfo.IsDir() {
		if err := checkSelfContainment(wctx.profile.Name, resolvedTarget, wctx.profile.Destination, wctx.source.DestPath); err != nil {
			return err
		}
		if pat, excluded := matchesExclude(wctx.source.Excludes, relPath, srcPath, wctx.homeDir, true); excluded {
			wctx.recordSkip(srcPath, dstPath, SkipExcluded, pat)
			return nil
		}
		return walkDirectory(ctx, wctx, srcPath, resolvedTarget, dstPath, relPath, targetInfo, detector)
	}

	if targetInfo.Mode().IsRegular() {
		if pat, excluded := matchesExclude(wctx.source.Excludes, relPath, srcPath, wctx.homeDir, false); excluded {
			wctx.recordSkip(srcPath, dstPath, SkipExcluded, pat)
			return nil
		}
		return wctx.addOperation(Operation{
			Profile:     wctx.profile.Name,
			SourcePath:  resolvedTarget,
			DestPath:    dstPath,
			Kind:        KindFile,
			Mode:        targetInfo.Mode().Perm(),
			SymlinkMode: wctx.profile.Symlinks,
		})
	}

	wctx.recordSkip(srcPath, dstPath, SkipSpecialFile, targetInfo.Mode().String())
	return nil
}

func walkDirectory(
	ctx context.Context,
	wctx *walkContext,
	dirPath, opSourcePath, dstPath, relPath string,
	dirInfo os.FileInfo,
	detector *fsutil.CycleDetector,
) error {
	if wctx.profile.Symlinks == config.SymlinkFollow {
		id, entered, err := detector.EnterInfo(dirInfo)
		if err != nil {
			wctx.recordIssue(dirPath, dstPath, err)
			return nil
		}
		if !entered {
			wctx.recordSkip(dirPath, dstPath, SkipSymlinkCycle, "symlink directory cycle")
			return nil
		}
		defer detector.Leave(id)
	}

	if err := wctx.addOperation(Operation{
		Profile:     wctx.profile.Name,
		SourcePath:  opSourcePath,
		DestPath:    dstPath,
		Kind:        KindDir,
		Mode:        dirInfo.Mode().Perm(),
		SymlinkMode: wctx.profile.Symlinks,
	}); err != nil {
		return err
	}

	entries, err := os.ReadDir(dirPath)
	if err != nil {
		wctx.recordIssue(dirPath, dstPath, macos.AnnotateTCCError(dirPath, fmt.Errorf("read directory %q: %w", dirPath, err)))
		return nil
	}

	for _, entry := range entries {
		name := entry.Name()
		childSrc := filepath.Join(dirPath, name)
		childDst := filepath.Join(dstPath, name)
		childRel := name
		if relPath != "" {
			childRel = filepath.Join(relPath, name)
		}
		if err := walkEntry(ctx, wctx, childSrc, childDst, childRel, detector); err != nil {
			return err
		}
	}

	return nil
}

func (w *walkContext) addOperation(op Operation) error {
	dKey := destKey(op.DestPath)
	if prev, exists := w.seenDests[dKey]; exists {
		if prev.Kind == KindDir && op.Kind == KindDir {
			return nil
		}
		if prev.Kind == op.Kind && sourceKey(prev.SourcePath) == sourceKey(op.SourcePath) {
			return nil
		}
		return &UsageError{
			Err: fmt.Errorf(
				"destination collision at %q between %q (profile %q) and %q (profile %q)",
				op.DestPath, prev.SourcePath, prev.Profile, op.SourcePath, op.Profile,
			),
		}
	}

	w.seenDests[dKey] = op
	w.plan.Operations = append(w.plan.Operations, op)
	return nil
}

func (w *walkContext) recordSkip(srcPath, dstPath string, reason SkipReason, detail string) {
	w.plan.Skipped = append(w.plan.Skipped, SkippedEntry{
		Profile:    w.profile.Name,
		SourcePath: srcPath,
		DestPath:   dstPath,
		Reason:     reason,
		Detail:     detail,
	})
}

func (w *walkContext) recordIssue(srcPath, dstPath string, err error) {
	w.plan.Issues = append(w.plan.Issues, PlanIssue{
		Profile:    w.profile.Name,
		SourcePath: srcPath,
		DestPath:   dstPath,
		Err:        err,
	})
}

func matchesExclude(excludes []string, relPath, srcPath, homeDir string, isDir bool) (string, bool) {
	if len(excludes) == 0 {
		return "", false
	}

	candidates := excludeCandidates(relPath, srcPath, homeDir)
	for _, pat := range excludes {
		if matchPatternAgainstCandidates(pat, candidates) {
			return pat, true
		}
		if isDir {
			if trimmed, ok := strings.CutSuffix(pat, "/**"); ok && trimmed != "" {
				if matchPatternAgainstCandidates(trimmed, candidates) {
					return pat, true
				}
			}
			if trimmed, ok := strings.CutSuffix(pat, "/"); ok && trimmed != "" {
				if matchPatternAgainstCandidates(trimmed, candidates) {
					return pat, true
				}
			}
		}
	}
	return "", false
}

func excludeCandidates(relPath, srcPath, homeDir string) []string {
	candidates := make([]string, 0, 3)
	if relPath != "" {
		candidates = append(candidates, filepath.ToSlash(relPath))
	}
	if homeRel, ok := homeRelativeSlash(homeDir, srcPath); ok && homeRel != "." {
		candidates = append(candidates, homeRel)
	}
	candidates = append(candidates, filepath.ToSlash(filepath.Clean(srcPath)))
	return candidates
}

func matchPatternAgainstCandidates(pattern string, candidates []string) bool {
	for _, cand := range candidates {
		matched, err := doublestar.Match(pattern, cand)
		if err == nil && matched {
			return true
		}
	}
	return false
}

func homeRelativeSlash(homeDir, targetPath string) (string, bool) {
	if homeDir == "" {
		return "", false
	}
	homeSegs := splitSegments(homeDir)
	targetSegs := splitSegments(targetPath)
	if len(targetSegs) < len(homeSegs) {
		return "", false
	}
	for i, seg := range homeSegs {
		if !strings.EqualFold(seg, targetSegs[i]) {
			return "", false
		}
	}
	if len(targetSegs) == len(homeSegs) {
		return ".", true
	}
	return strings.Join(targetSegs[len(homeSegs):], "/"), true
}

func splitSegments(cleanAbs string) []string {
	trimmed := strings.Trim(filepath.Clean(cleanAbs), string(filepath.Separator))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, string(filepath.Separator))
}

func sourceKey(absPath string) string {
	cleaned := filepath.Clean(absPath)
	if cleaned == string(filepath.Separator) {
		return cleaned
	}
	parent := canonicalizeFallback(filepath.Dir(cleaned))
	return strings.ToLower(filepath.Join(parent, filepath.Base(cleaned)))
}

func destKey(absPath string) string {
	return strings.ToLower(canonicalizeFallback(absPath))
}

func canonicalizeFallback(path string) string {
	if canon, err := macos.Canonicalize(path); err == nil {
		return canon
	}
	return filepath.Clean(path)
}
