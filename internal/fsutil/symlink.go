//go:build darwin

package fsutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/EndlessTrax/kura/internal/macos"
)

// CopySymlink reads the symlink target at src and atomically recreates it at dst
// via a sibling temporary symlink and os.Rename.
func CopySymlink(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	srcInfo, err := os.Lstat(src)
	if err != nil {
		return annotateCopyErr(src, dst, fmt.Errorf("stat symlink %q: %w", src, err))
	}
	if srcInfo.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("source %q is not a symlink", src)
	}

	if dstInfo, statErr := os.Lstat(dst); statErr == nil && dstInfo.IsDir() {
		return fmt.Errorf("destination %q already exists as a directory", dst)
	}

	target, err := os.Readlink(src)
	if err != nil {
		return annotateCopyErr(src, dst, fmt.Errorf("read symlink %q: %w", src, err))
	}

	var tmpLink string
	created := false
	for range maxTempAttempts {
		candidate, pathErr := tempSiblingPath(dst)
		if pathErr != nil {
			return pathErr
		}

		symErr := os.Symlink(target, candidate)
		if symErr == nil {
			tmpLink = candidate
			created = true
			break
		}
		if errors.Is(symErr, os.ErrExist) {
			continue
		}
		return annotateCopyErr(src, dst, fmt.Errorf("create temporary symlink %q -> %q: %w", candidate, target, symErr))
	}
	if !created {
		return fmt.Errorf("create temporary symlink near %q: exhausted temporary filename attempts", dst)
	}

	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpLink)
		}
	}()

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := os.Rename(tmpLink, dst); err != nil {
		return annotateCopyErr(src, dst, fmt.Errorf("commit symlink %q -> %q: %w", tmpLink, dst, err))
	}
	committed = true
	return nil
}

// FileID uniquely identifies a filesystem object by device and inode numbers.
type FileID struct {
	Dev int64
	Ino uint64
}

// FileIDFromInfo extracts the device and inode pair from an os.FileInfo.
func FileIDFromInfo(info os.FileInfo) (FileID, error) {
	if info == nil {
		return FileID{}, fmt.Errorf("file info cannot be nil")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FileID{}, fmt.Errorf("expected *syscall.Stat_t, got %T", info.Sys())
	}
	return FileID{
		Dev: int64(st.Dev),
		Ino: st.Ino,
	}, nil
}

// CycleDetector tracks active directory (dev, ino) pairs along a traversal
// stack to prevent infinite recursion when following symlinks.
type CycleDetector struct {
	active map[FileID]struct{}
}

// NewCycleDetector creates an empty CycleDetector.
func NewCycleDetector() *CycleDetector {
	return &CycleDetector{
		active: make(map[FileID]struct{}),
	}
}

// Enter resolves path with os.Stat and records its FileID if it is not already
// active on the current traversal stack. Returns (id, false, nil) on a cycle.
func (d *CycleDetector) Enter(path string) (FileID, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return FileID{}, false, macos.AnnotateTCCError(path, fmt.Errorf("stat %q: %w", path, err))
	}
	return d.EnterInfo(info)
}

// EnterInfo records info's FileID if not already active on the current stack.
// Returns (id, false, nil) if entering this node would create a cycle.
func (d *CycleDetector) EnterInfo(info os.FileInfo) (FileID, bool, error) {
	id, err := FileIDFromInfo(info)
	if err != nil {
		return FileID{}, false, err
	}
	if _, seen := d.active[id]; seen {
		return id, false, nil
	}
	d.active[id] = struct{}{}
	return id, true, nil
}

// Leave removes id from the active traversal stack when backtracking.
func (d *CycleDetector) Leave(id FileID) {
	delete(d.active, id)
}
