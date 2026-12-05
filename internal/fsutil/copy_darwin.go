//go:build darwin

package fsutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const streamBufferSize = 32 * 1024

// DarwinCopier copies files and symlinks on macOS using APFS clonefile(2) when
// available and falling back to atomic metadata-preserving streaming copies.
type DarwinCopier struct {
	forceStream bool
}

// NewDarwinCopier returns a macOS APFS-aware Copier.
func NewDarwinCopier() *DarwinCopier {
	return &DarwinCopier{}
}

// CopySymlink atomically recreates the symlink at src onto dst.
func (c *DarwinCopier) CopySymlink(ctx context.Context, src, dst string) error {
	return CopySymlink(ctx, src, dst)
}

// CopyFile atomically copies the regular file at src to dst, preferring APFS
// clonefile(2) on the same volume and falling back to streaming copy across
// filesystems or when clonefile is unsupported.
func (c *DarwinCopier) CopyFile(ctx context.Context, src, dst string) (CopyMethod, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	srcInfo, err := os.Lstat(src)
	if err != nil {
		return "", annotateCopyErr(src, dst, fmt.Errorf("stat source %q: %w", src, err))
	}
	if !srcInfo.Mode().IsRegular() {
		return "", fmt.Errorf("source %q is not a regular file (mode %s)", src, srcInfo.Mode())
	}

	if dstInfo, statErr := os.Lstat(dst); statErr == nil && dstInfo.IsDir() {
		return "", fmt.Errorf("destination %q already exists as a directory", dst)
	}

	if !c.forceStream {
		cloned, cloneErr := tryClonefile(ctx, src, dst, srcInfo)
		if cloneErr != nil {
			return "", cloneErr
		}
		if cloned {
			return CopyMethodClonefile, nil
		}
	}

	return copyFileStream(ctx, src, dst, srcInfo)
}

func tryClonefile(ctx context.Context, src, dst string, srcInfo os.FileInfo) (bool, error) {
	var tmpDst string
	var cloned bool

	for range maxTempAttempts {
		candidate, err := tempSiblingPath(dst)
		if err != nil {
			return false, err
		}

		err = unix.Clonefile(src, candidate, unix.CLONE_NOFOLLOW)
		if err == nil {
			tmpDst = candidate
			cloned = true
			break
		}
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if isCloneFallbackErr(err) {
			return false, nil
		}
		return false, annotateCopyErr(src, dst, fmt.Errorf("clonefile %q -> %q: %w", src, candidate, err))
	}
	if !cloned {
		return false, fmt.Errorf("clonefile %q -> %q: exhausted temporary filename attempts", src, dst)
	}

	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpDst)
		}
	}()

	if err := ctx.Err(); err != nil {
		return false, err
	}

	if err := stripBlockedXattrs(tmpDst, srcInfo.Mode(), srcInfo.ModTime()); err != nil {
		return false, annotateCopyErr(src, dst, err)
	}

	if err := ctx.Err(); err != nil {
		return false, err
	}

	if err := os.Rename(tmpDst, dst); err != nil {
		return false, annotateCopyErr(src, dst, fmt.Errorf("commit cloned file %q -> %q: %w", tmpDst, dst, err))
	}
	committed = true
	return true, nil
}

func isCloneFallbackErr(err error) bool {
	return errors.Is(err, unix.EXDEV) ||
		errors.Is(err, unix.ENOTSUP) ||
		errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, unix.EINVAL)
}

func copyFileStream(ctx context.Context, src, dst string, srcInfo os.FileInfo) (CopyMethod, error) {
	srcFile, err := os.Open(src) //nolint:gosec // G304: source path is validated by caller
	if err != nil {
		return "", annotateCopyErr(src, dst, fmt.Errorf("open source %q: %w", src, err))
	}
	defer func() {
		_ = srcFile.Close()
	}()

	tmpFile, tmpDst, err := openTempStreamFile(dst)
	if err != nil {
		return "", annotateCopyErr(src, dst, err)
	}

	tmpClosed := false
	committed := false
	defer func() {
		if !tmpClosed {
			_ = tmpFile.Close()
		}
		if !committed {
			_ = os.Remove(tmpDst)
		}
	}()

	if err := copyWithContext(ctx, tmpFile, srcFile); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "", err
		}
		return "", annotateCopyErr(src, dst, fmt.Errorf("stream copy %q -> %q: %w", src, dst, err))
	}

	if err := tmpFile.Sync(); err != nil {
		return "", annotateCopyErr(src, dst, fmt.Errorf("sync temporary file %q: %w", tmpDst, err))
	}
	if err := tmpFile.Close(); err != nil {
		tmpClosed = true
		return "", annotateCopyErr(src, dst, fmt.Errorf("close temporary file %q: %w", tmpDst, err))
	}
	tmpClosed = true

	if err := copyXattrs(src, tmpDst); err != nil {
		return "", annotateCopyErr(src, dst, err)
	}

	if err := os.Chmod(tmpDst, srcInfo.Mode().Perm()); err != nil {
		return "", annotateCopyErr(src, dst, fmt.Errorf("set permissions on %q: %w", tmpDst, err))
	}

	atime := extractAtime(srcInfo)
	if err := os.Chtimes(tmpDst, atime, srcInfo.ModTime()); err != nil {
		return "", annotateCopyErr(src, dst, fmt.Errorf("preserve timestamps on %q: %w", tmpDst, err))
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	if err := os.Rename(tmpDst, dst); err != nil {
		return "", annotateCopyErr(src, dst, fmt.Errorf("commit streamed file %q -> %q: %w", tmpDst, dst, err))
	}
	committed = true
	return CopyMethodStream, nil
}

func openTempStreamFile(dst string) (*os.File, string, error) {
	for range maxTempAttempts {
		tmpDst, err := tempSiblingPath(dst)
		if err != nil {
			return nil, "", err
		}
		// Create restrictive 0600 temp files so secrets never become transiently readable.
		f, err := os.OpenFile(tmpDst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: tmpDst is generated in destination directory
		if err == nil {
			return f, tmpDst, nil
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return nil, "", fmt.Errorf("create temporary file %q: %w", tmpDst, err)
	}
	return nil, "", fmt.Errorf("create temporary file near %q: exhausted temporary filename attempts", dst)
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	buf := make([]byte, streamBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		nr, rErr := src.Read(buf)
		if nr > 0 {
			written := 0
			for written < nr {
				nw, wErr := dst.Write(buf[written:nr])
				if nw > 0 {
					written += nw
				}
				if wErr != nil {
					return wErr
				}
				if nw == 0 {
					return io.ErrShortWrite
				}
			}
		}

		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return nil
			}
			return rErr
		}
	}
}

func extractAtime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Atimespec.Sec, st.Atimespec.Nsec)
	}
	return info.ModTime()
}
