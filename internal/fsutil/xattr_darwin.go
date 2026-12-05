//go:build darwin

package fsutil

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const maxXattrRetries = 5

func isBlockedXattr(name string) bool {
	return name == "com.apple.quarantine" || name == "com.apple.provenance"
}

func isXattrUnsupported(err error) bool {
	return errors.Is(err, unix.ENOTSUP) ||
		errors.Is(err, unix.EOPNOTSUPP) ||
		errors.Is(err, unix.ENOSYS)
}

func listXattrs(path string) ([]string, error) {
	for range maxXattrRetries {
		sz, err := unix.Listxattr(path, nil)
		if err != nil {
			if isXattrUnsupported(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("list xattrs on %q: %w", path, err)
		}
		if sz == 0 {
			return nil, nil
		}

		buf := make([]byte, sz)
		n, err := unix.Listxattr(path, buf)
		if errors.Is(err, unix.ERANGE) {
			continue
		}
		if err != nil {
			if isXattrUnsupported(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("read xattr names on %q: %w", path, err)
		}

		raw := bytes.Split(buf[:n], []byte{0})
		names := make([]string, 0, len(raw))
		for _, item := range raw {
			if len(item) == 0 {
				continue
			}
			names = append(names, string(item))
		}
		return names, nil
	}

	return nil, fmt.Errorf("list xattrs on %q: attribute list size kept changing", path)
}

func getXattr(path, attr string) ([]byte, bool, error) {
	for range maxXattrRetries {
		sz, err := unix.Getxattr(path, attr, nil)
		if errors.Is(err, unix.ENOATTR) || isXattrUnsupported(err) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("get xattr %q size on %q: %w", attr, path, err)
		}
		if sz == 0 {
			return []byte{}, true, nil
		}

		buf := make([]byte, sz)
		n, err := unix.Getxattr(path, attr, buf)
		if errors.Is(err, unix.ERANGE) {
			continue
		}
		if errors.Is(err, unix.ENOATTR) || isXattrUnsupported(err) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("get xattr %q on %q: %w", attr, path, err)
		}
		return buf[:n], true, nil
	}

	return nil, false, fmt.Errorf("get xattr %q on %q: attribute value size kept changing", attr, path)
}

func copyXattrs(src, dst string) error {
	names, err := listXattrs(src)
	if err != nil {
		return err
	}

	for _, name := range names {
		if isBlockedXattr(name) {
			continue
		}
		val, ok, err := getXattr(src, name)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if err := unix.Setxattr(dst, name, val, 0); err != nil {
			if isXattrUnsupported(err) {
				return nil
			}
			return fmt.Errorf("set xattr %q on %q: %w", name, dst, err)
		}
	}

	return nil
}

func stripBlockedXattrs(path string, origMode fs.FileMode, origModTime time.Time) error {
	names, err := listXattrs(path)
	if err != nil {
		return err
	}

	var blocked []string
	for _, name := range names {
		if isBlockedXattr(name) {
			blocked = append(blocked, name)
		}
	}
	if len(blocked) == 0 {
		return nil
	}

	chmodded := false
	for _, attr := range blocked {
		remErr := unix.Removexattr(path, attr)
		if errors.Is(remErr, unix.EACCES) && origMode.Perm()&0o200 == 0 && !chmodded {
			if chErr := os.Chmod(path, origMode.Perm()|0o200); chErr == nil {
				chmodded = true
				remErr = unix.Removexattr(path, attr)
			}
		}
		if remErr == nil || errors.Is(remErr, unix.ENOATTR) || errors.Is(remErr, unix.ENOENT) || isXattrUnsupported(remErr) {
			continue
		}
		// macOS 13+ kernel-protects com.apple.provenance against user-space removal.
		if attr == "com.apple.provenance" && (errors.Is(remErr, unix.EPERM) || errors.Is(remErr, unix.EACCES)) {
			continue
		}
		if chmodded {
			_ = os.Chmod(path, origMode.Perm())
			_ = os.Chtimes(path, origModTime, origModTime)
		}
		return fmt.Errorf("remove xattr %q on %q: %w", attr, path, remErr)
	}

	if chmodded {
		if err := os.Chmod(path, origMode.Perm()); err != nil {
			return fmt.Errorf("restore mode on %q: %w", path, err)
		}
		if err := os.Chtimes(path, origModTime, origModTime); err != nil {
			return fmt.Errorf("restore mtime on %q: %w", path, err)
		}
	}

	return nil
}
