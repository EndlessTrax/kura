// Package fsutil provides macOS-native APFS copy-on-write, streaming fallback,
// extended attribute hygiene, atomic replacement, and safe symlink primitives.
package fsutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/EndlessTrax/kura/internal/macos"
)

const (
	maxTempPrefixBytes = 180
	maxTempAttempts    = 5
)

// CopyMethod identifies how a file backup operation wrote its destination file.
type CopyMethod string

const (
	// CopyMethodClonefile indicates a zero-copy APFS copy-on-write clone via clonefile(2).
	CopyMethodClonefile CopyMethod = "clonefile"
	// CopyMethodStream indicates a streaming read/write copy fallback preserving metadata.
	CopyMethodStream CopyMethod = "stream"
	// CopyMethodSymlink indicates an atomic symbolic link recreation.
	CopyMethodSymlink CopyMethod = "symlink"
)

// Copier performs single atomic file and symlink backup operations.
type Copier interface {
	CopyFile(ctx context.Context, src, dst string) (CopyMethod, error)
	CopySymlink(ctx context.Context, src, dst string) error
}

func tempSiblingPath(dst string) (string, error) {
	var randBytes [8]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return "", fmt.Errorf("generate temporary filename suffix: %w", err)
	}

	dir := filepath.Dir(dst)
	base := filepath.Base(dst)
	if len(base) > maxTempPrefixBytes {
		base = base[:maxTempPrefixBytes]
	}

	name := fmt.Sprintf(".%s.kura-tmp-%s", base, hex.EncodeToString(randBytes[:]))
	return filepath.Join(dir, name), nil
}

func annotateCopyErr(src, dst string, err error) error {
	if err == nil {
		return nil
	}
	annotated := macos.AnnotateTCCError(src, err)
	var tccErr *macos.TCCError
	if errors.As(annotated, &tccErr) {
		return annotated
	}
	return macos.AnnotateTCCError(dst, err)
}
