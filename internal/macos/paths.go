// Package macos provides macOS-specific path resolution and TCC permission diagnostics.
package macos

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultConfigPath returns the default kura config path under
// ${XDG_CONFIG_HOME:-$HOME/.config}/kura/config.yaml.
func DefaultConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}

	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		base, err := ExpandPath(xdg, home)
		if err != nil {
			return "", fmt.Errorf("resolve XDG_CONFIG_HOME: %w", err)
		}
		return filepath.Join(base, "kura", "config.yaml"), nil
	}

	return filepath.Join(home, ".config", "kura", "config.yaml"), nil
}

// DefaultLogDir returns the native macOS scheduled run log directory
// (~/Library/Logs/kura).
func DefaultLogDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, "Library", "Logs", "kura"), nil
}

// ExpandPath expands environment variables, leading ~ or ~/ prefixes, and
// anchors relative paths against home (defaulting to os.UserHomeDir if empty).
func ExpandPath(raw, home string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("path cannot be empty")
	}

	expanded := os.ExpandEnv(raw)
	if strings.TrimSpace(expanded) == "" {
		return "", fmt.Errorf("path %q expanded to empty string", raw)
	}

	resolveHome := func() (string, error) {
		if home != "" {
			return home, nil
		}
		resolved, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		return resolved, nil
	}

	switch {
	case expanded == "~":
		h, err := resolveHome()
		if err != nil {
			return "", err
		}
		return filepath.Clean(h), nil

	case strings.HasPrefix(expanded, "~/"):
		h, err := resolveHome()
		if err != nil {
			return "", err
		}
		return filepath.Clean(filepath.Join(h, expanded[2:])), nil

	case strings.HasPrefix(expanded, "~"):
		return "", fmt.Errorf("unsupported tilde expansion %q: only ~ and ~/ are supported", raw)

	case filepath.IsAbs(expanded):
		return filepath.Clean(expanded), nil

	default:
		h, err := resolveHome()
		if err != nil {
			return "", err
		}
		return filepath.Clean(filepath.Join(h, expanded)), nil
	}
}

// Canonicalize converts path to a cleaned absolute path and resolves symlinks on
// its longest existing ancestor, handling macOS aliases such as /var -> /private/var
// and /tmp -> /private/tmp even when the trailing path components do not exist yet.
func Canonicalize(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("path cannot be empty")
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path for %q: %w", path, err)
	}

	cur := abs
	var suffixes []string
	for {
		fi, statErr := os.Lstat(cur)
		if statErr == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr == nil {
				return joinWithReversedSuffixes(resolved, suffixes), nil
			}
			// Preserve dangling symlinks after canonicalizing their parent directory.
			if errors.Is(evalErr, os.ErrNotExist) && fi.Mode()&os.ModeSymlink != 0 {
				parentResolved, pErr := filepath.EvalSymlinks(filepath.Dir(cur))
				if pErr == nil {
					suffixes = append(suffixes, filepath.Base(cur))
					return joinWithReversedSuffixes(parentResolved, suffixes), nil
				}
			}
			return "", fmt.Errorf("canonicalize %q: %w", path, evalErr)
		}

		if !errors.Is(statErr, os.ErrNotExist) {
			return "", fmt.Errorf("canonicalize %q: %w", path, statErr)
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffixes = append(suffixes, filepath.Base(cur))
		cur = parent
	}

	return joinWithReversedSuffixes(cur, suffixes), nil
}

// IsSubpath reports whether child is equal to or contained within parent after
// canonicalizing both paths and comparing path segments case-insensitively
// (matching macOS default APFS behavior).
func IsSubpath(parent, child string) (bool, error) {
	canonParent, err := Canonicalize(parent)
	if err != nil {
		return false, fmt.Errorf("canonicalize parent %q: %w", parent, err)
	}
	canonChild, err := Canonicalize(child)
	if err != nil {
		return false, fmt.Errorf("canonicalize child %q: %w", child, err)
	}
	return isSegmentSubpath(canonParent, canonChild), nil
}

func joinWithReversedSuffixes(base string, suffixes []string) string {
	if len(suffixes) == 0 {
		return filepath.Clean(base)
	}
	parts := make([]string, 0, 1+len(suffixes))
	parts = append(parts, base)
	for i := len(suffixes) - 1; i >= 0; i-- {
		parts = append(parts, suffixes[i])
	}
	return filepath.Clean(filepath.Join(parts...))
}

func splitPathSegments(cleanAbs string) []string {
	trimmed := strings.Trim(filepath.Clean(cleanAbs), string(filepath.Separator))
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, string(filepath.Separator))
}

func isSegmentSubpath(parentAbs, childAbs string) bool {
	parentSegs := splitPathSegments(parentAbs)
	childSegs := splitPathSegments(childAbs)
	if len(childSegs) < len(parentSegs) {
		return false
	}
	for i, seg := range parentSegs {
		if !strings.EqualFold(seg, childSegs[i]) {
			return false
		}
	}
	return true
}
