package macos

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

var homeTCCPrefixes = []string{
	"Desktop",
	"Documents",
	"Downloads",
	"Library/Safari",
	"Library/Mobile Documents",
	"Library/Calendars",
	"Library/Contacts",
	"Library/Mail",
	"Library/Messages",
}

var systemTCCPrefixes = []string{
	"/Volumes",
}

// TCCError wraps a permission error on a macOS TCC-protected location with
// actionable guidance for granting Full Disk Access.
type TCCError struct {
	Path   string
	Prefix string
	Err    error
}

// Error returns a formatted permission error with macOS Full Disk Access guidance.
func (e *TCCError) Error() string {
	return fmt.Sprintf(
		"permission denied accessing %q (macOS TCC-protected prefix %q): %v; "+
			"grant Full Disk Access in System Settings -> Privacy & Security -> Full Disk Access "+
			"(interactive runs inherit your terminal app's grant; launchd runs require granting the kura binary itself)",
		e.Path, e.Prefix, e.Err,
	)
}

// Unwrap returns the underlying permission error.
func (e *TCCError) Unwrap() error {
	return e.Err
}

// AnnotateTCCError checks whether err is a permission failure (EPERM/EACCES)
// under a known macOS TCC-protected prefix and wraps it in a *TCCError with
// Full Disk Access guidance. Non-permission errors, unprotected paths, and
// already-annotated errors are returned unchanged.
func AnnotateTCCError(path string, err error) error {
	if err == nil {
		return nil
	}
	if !isPermissionError(err) {
		return err
	}

	var existing *TCCError
	if errors.As(err, &existing) {
		return err
	}

	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		home = ""
	}

	if prefix, ok := matchTCCPrefix(path, home); ok {
		return &TCCError{
			Path:   path,
			Prefix: prefix,
			Err:    err,
		}
	}

	return err
}

// IsTCCProtected reports whether path falls under a known macOS TCC-protected
// directory prefix.
func IsTCCProtected(path string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	_, ok := matchTCCPrefix(path, home)
	return ok
}

func isPermissionError(err error) bool {
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES)
}

func matchTCCPrefix(path, home string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}

	expanded, err := ExpandPath(path, home)
	if err != nil {
		return "", false
	}
	target := bestEffortCanonicalize(expanded)

	if home != "" {
		canonHome := bestEffortCanonicalize(home)
		for _, rel := range homeTCCPrefixes {
			prefix := filepath.Join(canonHome, filepath.FromSlash(rel))
			if isSegmentSubpath(prefix, target) {
				return prefix, true
			}
		}
	}

	for _, sysPrefix := range systemTCCPrefixes {
		prefix := bestEffortCanonicalize(sysPrefix)
		if isSegmentSubpath(prefix, target) {
			return prefix, true
		}
	}

	return "", false
}

func bestEffortCanonicalize(path string) string {
	if canon, err := Canonicalize(path); err == nil {
		return canon
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}

	cur := abs
	var suffixes []string
	for {
		if resolved, evalErr := filepath.EvalSymlinks(cur); evalErr == nil {
			return joinWithReversedSuffixes(resolved, suffixes)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffixes = append(suffixes, filepath.Base(cur))
		cur = parent
	}

	return abs
}
