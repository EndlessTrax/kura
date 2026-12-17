package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/EndlessTrax/kura/internal/macos"
	"github.com/bmatcuk/doublestar/v4"
	"go.yaml.in/yaml/v3"
)

// LoadOptions customizes configuration loading and path resolution.
type LoadOptions struct {
	ConfigPath string
	HomeDir    string
}

type resolvedInputSource struct {
	rawPath          string
	sourcePath       string
	sourceKey        string
	explicitDest     string
	excludes         []string
	deleteExtraneous *bool
	fromDefaults     bool
}

type resolvedDefaults struct {
	destination        string
	mirrorPaths        bool
	symlinks           SymlinkMode
	useDefaultExcludes bool
	deleteExtraneous   bool
	excludes           []string
	sources            []resolvedInputSource
}

type destOwner struct {
	profile   string
	sourceKey string
	source    string
	dest      string
}

// Load opens path, strictly parses the YAML configuration, resolves all paths
// and inheritance rules, and validates excludes and destination collisions.
func Load(path string) (*ResolvedConfig, error) {
	if strings.TrimSpace(path) == "" {
		return nil, &Error{Path: path, Err: fmt.Errorf("config path cannot be empty")}
	}

	f, err := os.Open(path) //nolint:gosec // G304: config path is explicitly provided by caller
	if err != nil {
		return nil, &Error{Path: path, Err: macos.AnnotateTCCError(path, err)}
	}

	cfg, loadErr := LoadFromReader(f, LoadOptions{ConfigPath: path})
	if closeErr := f.Close(); closeErr != nil && loadErr == nil {
		return nil, &Error{Path: path, Err: fmt.Errorf("close config file: %w", closeErr)}
	}
	return cfg, loadErr
}

// LoadFromReader parses, resolves, and validates a YAML v1 configuration from r.
func LoadFromReader(r io.Reader, opts LoadOptions) (*ResolvedConfig, error) {
	wrapErr := func(err error) error {
		return &Error{Path: opts.ConfigPath, Err: err}
	}

	if r == nil {
		return nil, wrapErr(fmt.Errorf("config reader cannot be nil"))
	}

	home, err := resolveHome(opts.HomeDir)
	if err != nil {
		return nil, wrapErr(err)
	}

	raw, err := decodeStrictYAML(r)
	if err != nil {
		return nil, wrapErr(err)
	}

	if err := validateVersion(raw.Version); err != nil {
		return nil, wrapErr(err)
	}

	defs, err := resolveDefaults(&raw.Defaults, home)
	if err != nil {
		return nil, wrapErr(err)
	}

	if len(raw.Profiles) == 0 {
		return nil, wrapErr(fmt.Errorf("at least one profile must be defined"))
	}

	profileNames := make([]string, 0, len(raw.Profiles))
	for name := range raw.Profiles {
		profileNames = append(profileNames, name)
	}
	slices.Sort(profileNames)

	resolvedProfiles := make(map[string]*ResolvedProfile, len(profileNames))
	globalDests := make(map[string]destOwner)

	for _, name := range profileNames {
		if strings.TrimSpace(name) == "" {
			return nil, wrapErr(fmt.Errorf("profile name cannot be empty"))
		}

		profCfg := raw.Profiles[name]
		resolvedProf, err := resolveProfile(name, &profCfg, defs, home, globalDests)
		if err != nil {
			return nil, wrapErr(err)
		}
		resolvedProfiles[name] = resolvedProf
	}

	globalDefaultWorkdir := defs.destination
	if globalDefaultWorkdir == "" {
		globalDefaultWorkdir = home
	}
	globalHooks, err := resolveHooks("hooks.post_backup", raw.Hooks.PostBackup, globalDefaultWorkdir, home)
	if err != nil {
		return nil, wrapErr(err)
	}

	return &ResolvedConfig{
		Version:            raw.Version,
		ConfigPath:         opts.ConfigPath,
		HomeDir:            home,
		DefaultDestination: defs.destination,
		Profiles:           resolvedProfiles,
		PostBackupHooks:    globalHooks,
	}, nil
}

func resolveHome(override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		return filepath.Clean(override), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Clean(home), nil
}

func decodeStrictYAML(r io.Reader) (*RawConfig, error) {
	var raw RawConfig
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)

	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("config file is empty")
		}
		return nil, fmt.Errorf("parse YAML: %w", err)
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("multiple YAML documents are not supported")
		}
		return nil, fmt.Errorf("trailing YAML content: %w", err)
	}

	return &raw, nil
}

func validateVersion(version int) error {
	if version == 0 {
		return fmt.Errorf("missing required field \"version\" (expected %d)", CurrentVersion)
	}
	if version != CurrentVersion {
		return fmt.Errorf("unsupported config version %d (expected %d)", version, CurrentVersion)
	}
	return nil
}

func resolveDefaults(d *DefaultsConfig, home string) (*resolvedDefaults, error) {
	symlinks := d.Symlinks
	if symlinks == "" {
		symlinks = SymlinkPreserve
	} else if !symlinks.IsValid() {
		return nil, fmt.Errorf("defaults.symlinks: invalid mode %q (expected %q or %q)", symlinks, SymlinkPreserve, SymlinkFollow)
	}

	if err := validateGlobs("defaults.exclude", d.Exclude); err != nil {
		return nil, err
	}

	var dest string
	if d.Destination != "" {
		expanded, err := macos.ExpandPath(d.Destination, home)
		if err != nil {
			return nil, fmt.Errorf("defaults.destination: %w", err)
		}
		dest = expanded
	}

	sources, err := resolveSourceEntries("defaults", d.Sources, home, true)
	if err != nil {
		return nil, err
	}

	return &resolvedDefaults{
		destination:        dest,
		mirrorPaths:        boolOrDefault(d.MirrorPaths, true),
		symlinks:           symlinks,
		useDefaultExcludes: boolOrDefault(d.UseDefaultExcludes, true),
		deleteExtraneous:   strictBoolOrDefault(d.DeleteExtraneous, false),
		excludes:           slices.Clone(d.Exclude),
		sources:            sources,
	}, nil
}

func resolveProfile(
	name string,
	p *ProfileConfig,
	defs *resolvedDefaults,
	home string,
	globalDests map[string]destOwner,
) (*ResolvedProfile, error) {
	inheritDefaults := boolOrDefault(p.InheritDefaults, true)
	mirrorPaths := boolOrDefault(p.MirrorPaths, defs.mirrorPaths)
	useDefaultExcludes := boolOrDefault(p.UseDefaultExcludes, defs.useDefaultExcludes)
	deleteExtraneous := strictBoolOrDefault(p.DeleteExtraneous, defs.deleteExtraneous)

	symlinks := p.Symlinks
	if symlinks == "" {
		symlinks = defs.symlinks
	} else if !symlinks.IsValid() {
		return nil, fmt.Errorf("profiles.%s.symlinks: invalid mode %q (expected %q or %q)", name, symlinks, SymlinkPreserve, SymlinkFollow)
	}

	destRoot := defs.destination
	if p.Destination != "" {
		expanded, err := macos.ExpandPath(p.Destination, home)
		if err != nil {
			return nil, fmt.Errorf("profiles.%s.destination: %w", name, err)
		}
		destRoot = expanded
	}
	if destRoot == "" {
		return nil, fmt.Errorf("profiles.%s: destination is required (set either profile or defaults.destination)", name)
	}

	if err := validateGlobs(fmt.Sprintf("profiles.%s.exclude", name), p.Exclude); err != nil {
		return nil, err
	}

	var excludeGroups [][]string
	if useDefaultExcludes {
		excludeGroups = append(excludeGroups, DefaultMacOSExcludes())
	}
	excludeGroups = append(excludeGroups, defs.excludes, p.Exclude)
	profileExcludes := mergeExcludes(excludeGroups...)

	profSources, err := resolveSourceEntries(fmt.Sprintf("profiles.%s", name), p.Sources, home, false)
	if err != nil {
		return nil, err
	}

	mergedInputs := mergeProfileSources(inheritDefaults, defs.sources, profSources)
	if len(mergedInputs) == 0 {
		return nil, fmt.Errorf("profiles.%s: no sources configured", name)
	}

	resolvedSources := make([]ResolvedSource, 0, len(mergedInputs))
	profileDests := make(map[string]ResolvedSource, len(mergedInputs))

	for _, src := range mergedInputs {
		destPath, err := resolveDestPath(home, destRoot, src.sourcePath, src.explicitDest, mirrorPaths)
		if err != nil {
			return nil, fmt.Errorf("profiles.%s: source %q: %w", name, src.rawPath, err)
		}

		resolved := ResolvedSource{
			RawPath:          src.rawPath,
			SourcePath:       src.sourcePath,
			DestPath:         destPath,
			ExplicitDest:     src.explicitDest,
			Excludes:         mergeExcludes(profileExcludes, src.excludes),
			DeleteExtraneous: boolOrDefault(src.deleteExtraneous, deleteExtraneous),
			FromDefaults:     src.fromDefaults,
		}

		dKey := destKey(destPath)
		if prev, exists := profileDests[dKey]; exists {
			return nil, fmt.Errorf(
				"profiles.%s: destination collision at %q between %q and %q",
				name, destPath, prev.RawPath, src.rawPath,
			)
		}
		profileDests[dKey] = resolved

		if prev, exists := globalDests[dKey]; exists && prev.sourceKey != src.sourceKey {
			return nil, fmt.Errorf(
				"destination collision at %q between profiles.%s (%q) and profiles.%s (%q)",
				destPath, prev.profile, prev.source, name, src.rawPath,
			)
		}
		globalDests[dKey] = destOwner{
			profile:   name,
			sourceKey: src.sourceKey,
			source:    src.rawPath,
			dest:      destPath,
		}

		resolvedSources = append(resolvedSources, resolved)
	}

	profileHooks, err := resolveHooks(
		fmt.Sprintf("profiles.%s.hooks.post_backup", name),
		p.Hooks.PostBackup,
		destRoot,
		home,
	)
	if err != nil {
		return nil, err
	}

	return &ResolvedProfile{
		Name:               name,
		Destination:        destRoot,
		MirrorPaths:        mirrorPaths,
		Symlinks:           symlinks,
		UseDefaultExcludes: useDefaultExcludes,
		InheritDefaults:    inheritDefaults,
		DeleteExtraneous:   deleteExtraneous,
		Excludes:           profileExcludes,
		Sources:            resolvedSources,
		PostBackupHooks:    profileHooks,
	}, nil
}

func mergeProfileSources(inheritDefaults bool, defaultSources, profileSources []resolvedInputSource) []resolvedInputSource {
	if !inheritDefaults {
		return slices.Clone(profileSources)
	}

	merged := make([]resolvedInputSource, 0, len(defaultSources)+len(profileSources))
	idxBySourceKey := make(map[string]int, len(defaultSources))

	for _, ds := range defaultSources {
		idxBySourceKey[ds.sourceKey] = len(merged)
		merged = append(merged, ds)
	}

	for _, ps := range profileSources {
		if idx, exists := idxBySourceKey[ps.sourceKey]; exists {
			// Profile entries override matching inherited defaults.sources in place.
			merged[idx] = ps
			continue
		}
		idxBySourceKey[ps.sourceKey] = len(merged)
		merged = append(merged, ps)
	}

	return merged
}

func resolveSourceEntries(scope string, entries SourceList, home string, fromDefaults bool) ([]resolvedInputSource, error) {
	out := make([]resolvedInputSource, 0, len(entries))
	seen := make(map[string]string, len(entries))

	for idx, entry := range entries {
		if strings.TrimSpace(entry.Path) == "" {
			return nil, fmt.Errorf("%s.sources[%d]: path cannot be empty", scope, idx)
		}

		srcPath, err := macos.ExpandPath(entry.Path, home)
		if err != nil {
			return nil, fmt.Errorf("%s.sources[%d]: %w", scope, idx, err)
		}

		var explicitDest string
		if entry.Dest != "" {
			explicitDest, err = validateRelativeDest(entry.Dest)
			if err != nil {
				return nil, fmt.Errorf("%s.sources[%d].dest: %w", scope, idx, err)
			}
		}

		if err := validateGlobs(fmt.Sprintf("%s.sources[%d].exclude", scope, idx), entry.Exclude); err != nil {
			return nil, err
		}

		sKey := sourceKey(srcPath)
		if prevRaw, dup := seen[sKey]; dup {
			return nil, fmt.Errorf("%s.sources[%d]: duplicate source path %q (conflicts with %q)", scope, idx, entry.Path, prevRaw)
		}
		seen[sKey] = entry.Path

		var deleteExtraneous *bool
		if entry.DeleteExtraneous != nil {
			v := bool(*entry.DeleteExtraneous)
			deleteExtraneous = &v
		}

		out = append(out, resolvedInputSource{
			rawPath:          entry.Path,
			sourcePath:       srcPath,
			sourceKey:        sKey,
			explicitDest:     explicitDest,
			excludes:         slices.Clone(entry.Exclude),
			deleteExtraneous: deleteExtraneous,
			fromDefaults:     fromDefaults,
		})
	}

	return out, nil
}

func resolveHooks(fieldPrefix string, entries HookList, defaultWorkdir, home string) ([]ResolvedHook, error) {
	if len(entries) == 0 {
		return nil, nil
	}

	out := make([]ResolvedHook, 0, len(entries))
	for idx, entry := range entries {
		if strings.TrimSpace(entry.Command) == "" {
			return nil, fmt.Errorf("%s[%d]: command cannot be empty", fieldPrefix, idx)
		}

		workdir := defaultWorkdir
		if entry.Workdir != "" {
			expanded, err := macos.ExpandPath(entry.Workdir, home)
			if err != nil {
				return nil, fmt.Errorf("%s[%d].workdir: %w", fieldPrefix, idx, err)
			}
			workdir = expanded
		}

		timeout := DefaultHookTimeout
		if entry.Timeout != "" {
			d, err := time.ParseDuration(entry.Timeout)
			if err != nil {
				return nil, fmt.Errorf("%s[%d].timeout: invalid duration %q: %w", fieldPrefix, idx, entry.Timeout, err)
			}
			if d <= 0 {
				return nil, fmt.Errorf("%s[%d].timeout: must be positive, got %s", fieldPrefix, idx, entry.Timeout)
			}
			timeout = d
		}

		onError := HookOnErrorFail
		if entry.OnError != "" {
			if !entry.OnError.IsValid() {
				return nil, fmt.Errorf("%s[%d].on_error: invalid mode %q (expected %q or %q)", fieldPrefix, idx, entry.OnError, HookOnErrorFail, HookOnErrorWarn)
			}
			onError = entry.OnError
		}

		out = append(out, ResolvedHook{
			Command: entry.Command,
			Workdir: workdir,
			Timeout: timeout,
			OnError: onError,
		})
	}

	return out, nil
}

func validateRelativeDest(dest string) (string, error) {
	if strings.TrimSpace(dest) == "" {
		return "", fmt.Errorf("dest cannot be empty or whitespace")
	}
	if filepath.IsAbs(dest) || strings.HasPrefix(dest, "/") {
		return "", fmt.Errorf("dest %q must be a relative path", dest)
	}

	cleaned := filepath.Clean(filepath.FromSlash(dest))
	if cleaned == "." {
		return "", fmt.Errorf("dest %q cannot refer to destination root '.'", dest)
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("dest %q escapes destination directory", dest)
	}

	return cleaned, nil
}

func resolveDestPath(home, destRoot, srcPath, explicitDest string, mirrorPaths bool) (string, error) {
	if explicitDest != "" {
		return filepath.Join(destRoot, explicitDest), nil
	}

	if mirrorPaths {
		if rel, ok := relToHome(home, srcPath); ok {
			if rel == "." {
				return destRoot, nil
			}
			return filepath.Join(destRoot, rel), nil
		}
		trimmed := strings.TrimPrefix(filepath.Clean(srcPath), string(filepath.Separator))
		if trimmed == "" {
			return filepath.Join(destRoot, "_root"), nil
		}
		return filepath.Join(destRoot, "_root", trimmed), nil
	}

	base := filepath.Base(srcPath)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "", fmt.Errorf("cannot determine flat destination basename for %q", srcPath)
	}
	return filepath.Join(destRoot, base), nil
}

func relToHome(home, srcPath string) (string, bool) {
	if rel, ok := segmentRelative(home, srcPath); ok {
		return rel, true
	}

	// Handle symlinked home aliases (for example /tmp -> /private/tmp) without
	// dereferencing a symlink at the source leaf itself.
	canonHome := canonicalizeFallback(home)
	canonParent := canonicalizeFallback(filepath.Dir(srcPath))
	canonLeafPath := filepath.Join(canonParent, filepath.Base(srcPath))
	return segmentRelative(canonHome, canonLeafPath)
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

func splitSegments(cleanAbs string) []string {
	trimmed := strings.Trim(filepath.Clean(cleanAbs), string(filepath.Separator))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, string(filepath.Separator))
}

func validateGlobs(scope string, patterns []string) error {
	for idx, pat := range patterns {
		if strings.TrimSpace(pat) == "" {
			return fmt.Errorf("%s[%d]: exclude pattern cannot be empty", scope, idx)
		}
		if !doublestar.ValidatePattern(pat) {
			return fmt.Errorf("%s[%d]: invalid glob pattern %q", scope, idx, pat)
		}
	}
	return nil
}

func mergeExcludes(groups ...[]string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, group := range groups {
		for _, pat := range group {
			if _, exists := seen[pat]; exists {
				continue
			}
			seen[pat] = struct{}{}
			out = append(out, pat)
		}
	}
	return out
}

func boolOrDefault(val *bool, fallback bool) bool {
	if val != nil {
		return *val
	}
	return fallback
}

func strictBoolOrDefault(val *StrictBool, fallback bool) bool {
	if val != nil {
		return bool(*val)
	}
	return fallback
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
