// Package backup plans and executes declarative macOS dotfile backups.
package backup

import (
	"context"
	"errors"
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
	// SkipCopyFailed indicates extraneous deletion was skipped because a backup
	// error occurred in an overlapping subtree.
	SkipCopyFailed SkipReason = "copy_failed"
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
	Profile           string
	DependentProfiles []string
	SourcePath        string
	DestPath          string
	Kind              EntryKind
	Mode              fs.FileMode
	SymlinkMode       config.SymlinkMode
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
	Profile           string
	DependentProfiles []string
	SourcePath        string
	DestPath          string
	Err               error
}

// DeleteMode controls whether extraneous destination files are pruned.
type DeleteMode int

const (
	// DeleteModeConfig uses each source's resolved delete_extraneous setting (default).
	DeleteModeConfig DeleteMode = iota
	// DeleteModeForce enables extraneous pruning for all targeted directory sources.
	DeleteModeForce
	// DeleteModeDisable disables extraneous pruning regardless of config settings.
	DeleteModeDisable
)

// PlanOptions configures profile selection and extraneous-deletion behavior for Planner.
type PlanOptions struct {
	Profiles   []string
	DeleteMode DeleteMode
}

// DeleteOperation represents one extraneous destination entry scheduled for removal.
type DeleteOperation struct {
	Profile           string
	DependentProfiles []string
	DestRoot          string
	ManagedRoot       string
	DestPath          string
	Kind              EntryKind
	FromConfig        bool
}

// Plan holds the deterministic set of operations, skips, deletions, hooks, and runtime issues
// discovered for a backup run.
type Plan struct {
	ConfigPath               string
	DefaultDestination       string
	Profiles                 []string
	ProfileDestinations      map[string]string
	ProfileHooks             map[string][]config.ResolvedHook
	GlobalHooks              []config.ResolvedHook
	SuppressedDeleteProfiles []string
	Operations               []Operation
	Deletions                []DeleteOperation
	Skipped                  []SkippedEntry
	Issues                   []PlanIssue
}

// Planner expands resolved configuration profiles into concrete backup Operations,
// enforcing self-containment guards, exclude globs, symlink policies, and collision checks.
type Planner struct{}

// NewPlanner creates a new Planner.
func NewPlanner() *Planner {
	return &Planner{}
}

type managedDirRoot struct {
	profile           string
	dependentProfiles []string
	profDest          string
	destPath          string
	fromConfig        bool
}

type walkContext struct {
	plan            *Plan
	homeDir         string
	profile         *config.ResolvedProfile
	source          config.ResolvedSource
	seenDests       map[string]int
	expectedLexical map[string]EntryKind
	deleteEnabled   bool
	managedRoots    *[]managedDirRoot
}

// Plan resolves targeted profiles from cfg into a deterministic Plan without
// modifying the filesystem.
func (p *Planner) Plan(ctx context.Context, cfg *config.ResolvedConfig, profiles []string) (*Plan, error) {
	return p.PlanWithOptions(ctx, cfg, PlanOptions{Profiles: profiles})
}

// PlanWithOptions resolves targeted profiles from cfg into a deterministic Plan
// according to opts without modifying the filesystem.
func (p *Planner) PlanWithOptions(ctx context.Context, cfg *config.ResolvedConfig, opts PlanOptions) (*Plan, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, &UsageError{Err: fmt.Errorf("configuration cannot be nil")}
	}

	targetProfiles, err := resolveTargetProfiles(cfg, opts.Profiles)
	if err != nil {
		return nil, err
	}

	plan := &Plan{
		ConfigPath:          anchorConfigPath(cfg.ConfigPath),
		DefaultDestination:  cfg.DefaultDestination,
		Profiles:            targetProfiles,
		ProfileDestinations: make(map[string]string, len(targetProfiles)),
		ProfileHooks:        make(map[string][]config.ResolvedHook),
		GlobalHooks:         slices.Clone(cfg.PostBackupHooks),
	}
	seenDests := make(map[string]int)
	expectedLexical := make(map[string]EntryKind)
	var managedRoots []managedDirRoot
	var failedSubtrees []string

	for _, name := range targetProfiles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		prof := cfg.Profiles[name]
		plan.ProfileDestinations[name] = prof.Destination
		if len(prof.PostBackupHooks) > 0 {
			plan.ProfileHooks[name] = slices.Clone(prof.PostBackupHooks)
		}
		for _, src := range prof.Sources {
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			if err := checkSelfContainment(prof.Name, src.SourcePath, prof.Destination, src.DestPath); err != nil {
				return nil, err
			}

			issuesBefore := len(plan.Issues)
			wctx := &walkContext{
				plan:            plan,
				homeDir:         cfg.HomeDir,
				profile:         prof,
				source:          src,
				seenDests:       seenDests,
				expectedLexical: expectedLexical,
				deleteEnabled:   effectiveDeleteExtraneous(src.DeleteExtraneous, opts.DeleteMode),
				managedRoots:    &managedRoots,
			}
			detector := fsutil.NewCycleDetector()
			if err := walkEntry(ctx, wctx, src.SourcePath, src.DestPath, "", detector); err != nil {
				return nil, err
			}
			if len(plan.Issues) > issuesBefore {
				failedSubtrees = appendDestVariants(failedSubtrees, prof.Destination, src.DestPath)
				for _, issue := range plan.Issues[issuesBefore:] {
					if issue.DestPath != "" {
						failedSubtrees = appendDestVariants(failedSubtrees, prof.Destination, issue.DestPath)
					}
				}
			}
		}
	}

	if err := planExtraneousDeletions(ctx, cfg, plan, managedRoots, expectedLexical, failedSubtrees); err != nil {
		return nil, err
	}

	return plan, nil
}

func effectiveDeleteExtraneous(fromConfig bool, mode DeleteMode) bool {
	switch mode {
	case DeleteModeForce:
		return true
	case DeleteModeDisable:
		return false
	default:
		return fromConfig
	}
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

	issuesBefore := len(wctx.plan.Issues)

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

	// Fail closed: only schedule extraneous pruning inside strict subdirectories of
	// the profile destination when the entire directory walk completed cleanly.
	if relPath == "" && wctx.deleteEnabled && len(wctx.plan.Issues) == issuesBefore {
		canonProfDest := canonicalizeFallback(wctx.profile.Destination)
		canonDst := lexicalCanonicalPath(wctx.profile.Destination, dstPath)
		if isStrictSubpath(canonProfDest, canonDst) {
			*wctx.managedRoots = append(*wctx.managedRoots, managedDirRoot{
				profile:    wctx.profile.Name,
				profDest:   wctx.profile.Destination,
				destPath:   dstPath,
				fromConfig: wctx.source.DeleteExtraneous,
			})
		}
	}

	return nil
}

func anchorConfigPath(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	rel := path
	for strings.HasPrefix(rel, "./") {
		rel = strings.TrimPrefix(rel, "./")
	}
	if rel == "" || rel == "." {
		return wd
	}
	return strings.TrimRight(wd, string(filepath.Separator)) + string(filepath.Separator) + rel
}

func addDependentProfile(deps *[]string, owner, profile string) {
	if profile == "" || profile == owner || slices.Contains(*deps, profile) {
		return
	}
	*deps = append(*deps, profile)
}

func (w *walkContext) addOperation(op Operation) error {
	pKey := physicalDestKey(op.DestPath)
	lKey := lexicalDestKey(w.profile.Destination, op.DestPath)
	if idx, exists := w.seenDests[pKey]; exists {
		prev := &w.plan.Operations[idx]
		if prev.Kind == KindDir && op.Kind == KindDir {
			addDependentProfile(&prev.DependentProfiles, prev.Profile, op.Profile)
			w.expectedLexical[lKey] = op.Kind
			return nil
		}
		if prev.Kind == op.Kind && sourceKey(prev.SourcePath) == sourceKey(op.SourcePath) {
			addDependentProfile(&prev.DependentProfiles, prev.Profile, op.Profile)
			w.expectedLexical[lKey] = op.Kind
			return nil
		}
		return &UsageError{
			Err: fmt.Errorf(
				"destination collision at %q between %q (profile %q) and %q (profile %q)",
				op.DestPath, prev.SourcePath, prev.Profile, op.SourcePath, op.Profile,
			),
		}
	}

	w.seenDests[pKey] = len(w.plan.Operations)
	w.expectedLexical[lKey] = op.Kind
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

func physicalDestPath(absPath string) string {
	cleaned := filepath.Clean(absPath)
	if cleaned == string(filepath.Separator) {
		return cleaned
	}
	parent := canonicalizeFallback(filepath.Dir(cleaned))
	return filepath.Join(parent, filepath.Base(cleaned))
}

func physicalDestKey(absPath string) string {
	return strings.ToLower(physicalDestPath(absPath))
}

func lexicalCanonicalPath(profDest, absPath string) string {
	if profDest != "" {
		base := canonicalizeFallback(profDest)
		for _, root := range []string{profDest, base} {
			if rel, ok := segmentRelative(root, absPath); ok {
				if rel == "." {
					return base
				}
				return filepath.Join(base, rel)
			}
		}
	}
	return canonicalizeFallback(absPath)
}

func appendDestVariants(dst []string, profDest, destPath string) []string {
	lex := lexicalCanonicalPath(profDest, destPath)
	dst = append(dst, lex)
	if phys := physicalDestPath(destPath); !strings.EqualFold(phys, lex) {
		dst = append(dst, phys)
	}
	return dst
}

func lexicalDestKey(profDest, absPath string) string {
	return strings.ToLower(lexicalCanonicalPath(profDest, absPath))
}

func segmentRelative(baseAbs, targetAbs string) (string, bool) {
	baseSegs := splitSegments(baseAbs)
	targetSegs := splitSegments(targetAbs)
	if len(targetSegs) < len(baseSegs) {
		return "", false
	}
	for i, seg := range baseSegs {
		if !strings.EqualFold(seg, targetSegs[i]) {
			return "", false
		}
	}
	if len(targetSegs) == len(baseSegs) {
		return ".", true
	}
	return filepath.Join(targetSegs[len(baseSegs):]...), true
}

func isCleanSubpath(parentAbs, childAbs string) bool {
	_, ok := segmentRelative(parentAbs, childAbs)
	return ok
}

func isStrictSubpath(parentAbs, childAbs string) bool {
	return isCleanSubpath(parentAbs, childAbs) && !isCleanSubpath(childAbs, parentAbs)
}

func overlapsAnyPath(target string, candidates []string) bool {
	if target == "" {
		return false
	}
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if isCleanSubpath(target, cand) || isCleanSubpath(cand, target) {
			return true
		}
	}
	return false
}

func planExtraneousDeletions(
	ctx context.Context,
	cfg *config.ResolvedConfig,
	plan *Plan,
	roots []managedDirRoot,
	expectedLexical map[string]EntryKind,
	failedSubtrees []string,
) error {
	if len(roots) == 0 {
		return nil
	}

	deduped := deduplicateManagedRoots(roots)
	allDests := collectAllConfiguredDests(cfg)

	for _, root := range deduped {
		if err := ctx.Err(); err != nil {
			return err
		}
		canonRoot := lexicalCanonicalPath(root.profDest, root.destPath)
		if overlapsAnyPath(canonRoot, failedSubtrees) {
			addDependentProfile(&plan.SuppressedDeleteProfiles, "", root.profile)
			for _, dep := range root.dependentProfiles {
				addDependentProfile(&plan.SuppressedDeleteProfiles, "", dep)
			}
			continue
		}
		protected := protectedDescendantsForRoot(canonRoot, allDests)
		if err := scanExtraneousDir(ctx, plan, root, canonRoot, expectedLexical, protected); err != nil {
			return err
		}
	}

	return nil
}

func deduplicateManagedRoots(roots []managedDirRoot) []managedDirRoot {
	unique := make([]managedDirRoot, 0, len(roots))
	idxByKey := make(map[string]int, len(roots))
	for _, root := range roots {
		key := lexicalDestKey(root.profDest, root.destPath)
		if idx, exists := idxByKey[key]; exists {
			unique[idx].fromConfig = unique[idx].fromConfig || root.fromConfig
			addDependentProfile(&unique[idx].dependentProfiles, unique[idx].profile, root.profile)
			continue
		}
		idxByKey[key] = len(unique)
		unique = append(unique, root)
	}
	return unique
}

func collectAllConfiguredDests(cfg *config.ResolvedConfig) []string {
	var all []string
	for _, name := range cfg.ProfileNames() {
		prof := cfg.Profiles[name]
		for _, src := range prof.Sources {
			all = appendDestVariants(all, prof.Destination, src.DestPath)
		}
	}
	return all
}

func protectedDescendantsForRoot(canonRoot string, allDests []string) []string {
	var protected []string
	for _, cand := range allDests {
		// Protect strict descendants owned by any profile (even untargeted ones),
		// without protecting the root directory itself.
		if isStrictSubpath(canonRoot, cand) {
			protected = append(protected, cand)
		}
	}
	return protected
}

func scanExtraneousDir(
	ctx context.Context,
	plan *Plan,
	root managedDirRoot,
	canonRoot string,
	expectedLexical map[string]EntryKind,
	protectedPrefixes []string,
) error {
	relRoot, ok := segmentRelative(root.profDest, root.destPath)
	if !ok || relRoot == "." || relRoot == "" {
		return nil
	}

	destRoot, err := os.OpenRoot(root.profDest)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		plan.Issues = append(plan.Issues, PlanIssue{
			Profile:           root.profile,
			DependentProfiles: slices.Clone(root.dependentProfiles),
			DestPath:          root.destPath,
			Err:               macos.AnnotateTCCError(root.profDest, fmt.Errorf("open backup destination %q: %w", root.profDest, err)),
		})
		return nil
	}
	defer func() {
		_ = destRoot.Close()
	}()

	relSlash := filepath.ToSlash(relRoot)
	safe, checkErr := verifyNoSymlinkComponents(destRoot, root.profDest, relSlash)
	if checkErr != nil {
		if errors.Is(checkErr, os.ErrNotExist) {
			return nil
		}
		plan.Issues = append(plan.Issues, PlanIssue{
			Profile:           root.profile,
			DependentProfiles: slices.Clone(root.dependentProfiles),
			DestPath:          root.destPath,
			Err:               checkErr,
		})
		return nil
	}
	if !safe {
		return nil
	}

	_, err = walkExtraneous(ctx, plan, destRoot, root, relSlash, root.destPath, canonRoot, expectedLexical, protectedPrefixes)
	return err
}

func verifyNoSymlinkComponents(destRoot *os.Root, rootAbs, relSlash string) (bool, error) {
	segs := strings.Split(relSlash, "/")
	cur := ""
	var lastInfo fs.FileInfo

	for i, seg := range segs {
		if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}

		fi, err := destRoot.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, os.ErrNotExist
			}
			full := filepath.Join(rootAbs, filepath.FromSlash(cur))
			return false, macos.AnnotateTCCError(full, fmt.Errorf("stat backup directory %q: %w", full, err))
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			full := filepath.Join(rootAbs, filepath.FromSlash(cur))
			return false, fmt.Errorf("refusing to prune extraneous files through symlinked backup path %q", full)
		}
		if i < len(segs)-1 && !fi.IsDir() {
			return false, nil
		}
		lastInfo = fi
	}

	if lastInfo == nil || !lastInfo.IsDir() {
		return false, nil
	}
	return true, nil
}

func walkExtraneous(
	ctx context.Context,
	plan *Plan,
	destRoot *os.Root,
	root managedDirRoot,
	relDir, dirPath, canonDir string,
	expectedLexical map[string]EntryKind,
	protectedPrefixes []string,
) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	dirInfo, err := destRoot.Lstat(relDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		plan.Issues = append(plan.Issues, PlanIssue{
			Profile:           root.profile,
			DependentProfiles: slices.Clone(root.dependentProfiles),
			DestPath:          dirPath,
			Err:               macos.AnnotateTCCError(dirPath, fmt.Errorf("stat backup directory %q: %w", dirPath, err)),
		})
		return true, nil
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 {
		plan.Issues = append(plan.Issues, PlanIssue{
			Profile:           root.profile,
			DependentProfiles: slices.Clone(root.dependentProfiles),
			DestPath:          dirPath,
			Err:               fmt.Errorf("refusing to prune extraneous files through symlinked backup path %q", dirPath),
		})
		return true, nil
	}
	if !dirInfo.IsDir() {
		return false, nil
	}

	f, err := destRoot.Open(relDir)
	if err != nil {
		plan.Issues = append(plan.Issues, PlanIssue{
			Profile:           root.profile,
			DependentProfiles: slices.Clone(root.dependentProfiles),
			DestPath:          dirPath,
			Err:               macos.AnnotateTCCError(dirPath, fmt.Errorf("read backup directory %q: %w", dirPath, err)),
		})
		return true, nil
	}
	entries, readErr := f.ReadDir(-1)
	_ = f.Close()
	if readErr != nil {
		plan.Issues = append(plan.Issues, PlanIssue{
			Profile:           root.profile,
			DependentProfiles: slices.Clone(root.dependentProfiles),
			DestPath:          dirPath,
			Err:               macos.AnnotateTCCError(dirPath, fmt.Errorf("read backup directory %q: %w", dirPath, readErr)),
		})
		return true, nil
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	dirProtected := false
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}

		name := entry.Name()
		childRel := relDir + "/" + name
		childPath := filepath.Join(dirPath, name)
		canonChild := filepath.Join(canonDir, name)

		if matchesProtectedPrefix(canonChild, protectedPrefixes) {
			dirProtected = true
			continue
		}

		dKey := strings.ToLower(canonChild)
		expectedKind, expected := expectedLexical[dKey]

		isSymlink := entry.Type()&fs.ModeSymlink != 0
		isRealDir := !isSymlink && entry.IsDir()

		if expected {
			if expectedKind == KindDir && isRealDir {
				childProtected, err := walkExtraneous(ctx, plan, destRoot, root, childRel, childPath, canonChild, expectedLexical, protectedPrefixes)
				if err != nil {
					return false, err
				}
				if childProtected {
					dirProtected = true
				}
			}
			continue
		}

		if isRealDir {
			childProtected, err := walkExtraneous(ctx, plan, destRoot, root, childRel, childPath, canonChild, expectedLexical, protectedPrefixes)
			if err != nil {
				return false, err
			}
			if childProtected || isAncestorOfProtectedPrefix(canonChild, protectedPrefixes) {
				dirProtected = true
				continue
			}
			plan.Deletions = append(plan.Deletions, DeleteOperation{
				Profile:           root.profile,
				DependentProfiles: slices.Clone(root.dependentProfiles),
				DestRoot:          root.profDest,
				ManagedRoot:       root.destPath,
				DestPath:          childPath,
				Kind:              KindDir,
				FromConfig:        root.fromConfig,
			})
			continue
		}

		kind := KindFile
		if isSymlink {
			kind = KindSymlink
		}
		plan.Deletions = append(plan.Deletions, DeleteOperation{
			Profile:           root.profile,
			DependentProfiles: slices.Clone(root.dependentProfiles),
			DestRoot:          root.profDest,
			ManagedRoot:       root.destPath,
			DestPath:          childPath,
			Kind:              kind,
			FromConfig:        root.fromConfig,
		})
	}

	return dirProtected, nil
}

func isAncestorOfProtectedPrefix(canonDir string, protectedPrefixes []string) bool {
	for _, prefix := range protectedPrefixes {
		if isStrictSubpath(canonDir, prefix) {
			return true
		}
	}
	return false
}

func matchesProtectedPrefix(canonPath string, protectedPrefixes []string) bool {
	for _, prefix := range protectedPrefixes {
		if isCleanSubpath(prefix, canonPath) {
			return true
		}
	}
	return false
}

func canonicalizeFallback(path string) string {
	if canon, err := macos.Canonicalize(path); err == nil {
		return canon
	}
	return filepath.Clean(path)
}
