//go:build darwin

package fsutil

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var _ Copier = (*DarwinCopier)(nil)

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".kura-tmp-") {
			t.Fatalf("leftover temporary file %q found in %q", entry.Name(), dir)
		}
	}
}

func assertXattrValue(t *testing.T, path, attr string, want []byte) {
	t.Helper()
	got, ok, err := getXattr(path, attr)
	if err != nil {
		t.Fatalf("getXattr(%q, %q): %v", path, attr, err)
	}
	if !ok {
		t.Fatalf("expected xattr %q to exist on %q", attr, path)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("xattr %q on %q = %q, want %q", attr, path, got, want)
	}
}

func assertXattrAbsent(t *testing.T, path, attr string) {
	t.Helper()
	_, ok, err := getXattr(path, attr)
	if err != nil {
		t.Fatalf("getXattr(%q, %q): %v", path, attr, err)
	}
	if ok {
		t.Fatalf("expected xattr %q to be absent on %q", attr, path)
	}
}

func TestDarwinCopierClonefileAPFS(t *testing.T) {
	copier := NewDarwinCopier()
	ctx := context.Background()

	t.Run("CoW independence, metadata, custom xattr, and quarantine removal", func(t *testing.T) {
		tmp := t.TempDir()
		src := filepath.Join(tmp, "secret.key")
		dst := filepath.Join(tmp, "backup", "secret.key")
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}

		origData := []byte("private-key-material\n")
		if err := os.WriteFile(src, origData, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		pastTime := time.Date(2024, 5, 1, 12, 30, 0, 0, time.UTC)
		if err := os.Chtimes(src, pastTime, pastTime); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}

		customVal := []byte("shell-secret")
		if err := unix.Setxattr(src, "user.kura.tag", customVal, 0); err != nil {
			t.Fatalf("Setxattr user.kura.tag: %v", err)
		}
		quarantineVal := []byte("0081;65a00000;Safari;12345678-1234-1234-1234-1234567890AB")
		if err := unix.Setxattr(src, "com.apple.quarantine", quarantineVal, 0); err != nil {
			t.Fatalf("Setxattr com.apple.quarantine: %v", err)
		}

		method, err := copier.CopyFile(ctx, src, dst)
		if err != nil {
			t.Fatalf("CopyFile unexpected error: %v", err)
		}
		if method != CopyMethodClonefile {
			t.Fatalf("CopyFile method = %q, want %q", method, CopyMethodClonefile)
		}

		// Mutate source after clone to verify APFS copy-on-write independence.
		if err := os.WriteFile(src, []byte("mutated-after-clone"), 0o600); err != nil {
			t.Fatalf("mutate src: %v", err)
		}

		gotData, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("ReadFile(dst): %v", err)
		}
		if !bytes.Equal(gotData, origData) {
			t.Fatalf("dst content = %q, want %q (clone was not CoW-independent)", gotData, origData)
		}

		dstInfo, err := os.Lstat(dst)
		if err != nil {
			t.Fatalf("Lstat(dst): %v", err)
		}
		if gotPerm := dstInfo.Mode().Perm(); gotPerm != 0o600 {
			t.Fatalf("dst mode = %#o, want 0600", gotPerm)
		}
		if !dstInfo.ModTime().Equal(pastTime) {
			t.Fatalf("dst mtime = %v, want %v", dstInfo.ModTime(), pastTime)
		}

		assertXattrValue(t, dst, "user.kura.tag", customVal)
		assertXattrAbsent(t, dst, "com.apple.quarantine")
		assertNoTempFiles(t, filepath.Dir(dst))
	})

	t.Run("read-only 0400 source strips quarantine and restores mode", func(t *testing.T) {
		tmp := t.TempDir()
		src := filepath.Join(tmp, "readonly.pem")
		dst := filepath.Join(tmp, "dst.pem")

		if err := os.WriteFile(src, []byte("cert-data"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := unix.Setxattr(src, "com.apple.quarantine", []byte("0081;65a00000;curl;"), 0); err != nil {
			t.Fatalf("Setxattr com.apple.quarantine: %v", err)
		}
		pastTime := time.Date(2023, 11, 20, 8, 15, 0, 0, time.UTC)
		if err := os.Chtimes(src, pastTime, pastTime); err != nil {
			t.Fatalf("Chtimes: %v", err)
		}
		if err := os.Chmod(src, 0o400); err != nil {
			t.Fatalf("Chmod: %v", err)
		}

		method, err := copier.CopyFile(ctx, src, dst)
		if err != nil {
			t.Fatalf("CopyFile unexpected error: %v", err)
		}
		if method != CopyMethodClonefile {
			t.Fatalf("CopyFile method = %q, want %q", method, CopyMethodClonefile)
		}

		dstInfo, err := os.Lstat(dst)
		if err != nil {
			t.Fatalf("Lstat(dst): %v", err)
		}
		if gotPerm := dstInfo.Mode().Perm(); gotPerm != 0o400 {
			t.Fatalf("dst mode = %#o, want 0400", gotPerm)
		}
		if !dstInfo.ModTime().Equal(pastTime) {
			t.Fatalf("dst mtime = %v, want %v", dstInfo.ModTime(), pastTime)
		}
		assertXattrAbsent(t, dst, "com.apple.quarantine")
		assertNoTempFiles(t, tmp)
	})

	t.Run("long filename respects APFS NAME_MAX", func(t *testing.T) {
		tmp := t.TempDir()
		longName := strings.Repeat("a", 210)
		src := filepath.Join(tmp, "src-file")
		if err := os.WriteFile(src, []byte("long-name-data"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		dstDir := filepath.Join(tmp, "dest")
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		dstPath := filepath.Join(dstDir, longName)
		tmpCandidate, err := tempSiblingPath(dstPath)
		if err != nil {
			t.Fatalf("tempSiblingPath: %v", err)
		}
		if len(filepath.Base(tmpCandidate)) > 255 {
			t.Fatalf("temp sibling filename length %d exceeds 255", len(filepath.Base(tmpCandidate)))
		}
		if _, err := copier.CopyFile(ctx, src, dstPath); err != nil {
			t.Fatalf("CopyFile long filename unexpected error: %v", err)
		}
		assertNoTempFiles(t, dstDir)
	})
}

func TestDarwinCopierStreamFallback(t *testing.T) {
	copier := &DarwinCopier{forceStream: true}
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		mode os.FileMode
	}{
		{name: "0600 secret", mode: 0o600},
		{name: "0755 executable", mode: 0o755},
		{name: "0400 readonly", mode: 0o400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			src := filepath.Join(tmp, "src")
			dst := filepath.Join(tmp, "dst")

			if err := os.WriteFile(dst, []byte("stale-backup"), 0o644); err != nil {
				t.Fatalf("WriteFile(dst): %v", err)
			}

			payload := bytes.Repeat([]byte("kura-stream-block-"), 2048)
			if err := os.WriteFile(src, payload, 0o600); err != nil {
				t.Fatalf("WriteFile(src): %v", err)
			}

			customVal := []byte("custom-meta")
			if err := unix.Setxattr(src, "user.kura.custom", customVal, 0); err != nil {
				t.Fatalf("Setxattr user.kura.custom: %v", err)
			}
			if err := unix.Setxattr(src, "com.apple.quarantine", []byte("0081;65a00000;Chrome;"), 0); err != nil {
				t.Fatalf("Setxattr com.apple.quarantine: %v", err)
			}

			pastTime := time.Date(2024, 1, 15, 9, 45, 0, 0, time.UTC)
			if err := os.Chtimes(src, pastTime, pastTime); err != nil {
				t.Fatalf("Chtimes: %v", err)
			}
			if err := os.Chmod(src, tc.mode); err != nil {
				t.Fatalf("Chmod: %v", err)
			}

			method, err := copier.CopyFile(ctx, src, dst)
			if err != nil {
				t.Fatalf("CopyFile unexpected error: %v", err)
			}
			if method != CopyMethodStream {
				t.Fatalf("CopyFile method = %q, want %q", method, CopyMethodStream)
			}

			got, err := os.ReadFile(dst)
			if err != nil {
				t.Fatalf("ReadFile(dst): %v", err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("dst bytes len=%d did not match payload len=%d", len(got), len(payload))
			}

			dstInfo, err := os.Lstat(dst)
			if err != nil {
				t.Fatalf("Lstat(dst): %v", err)
			}
			if gotPerm := dstInfo.Mode().Perm(); gotPerm != tc.mode {
				t.Fatalf("dst mode = %#o, want %#o", gotPerm, tc.mode)
			}
			if !dstInfo.ModTime().Equal(pastTime) {
				t.Fatalf("dst mtime = %v, want %v", dstInfo.ModTime(), pastTime)
			}

			assertXattrValue(t, dst, "user.kura.custom", customVal)
			assertXattrAbsent(t, dst, "com.apple.quarantine")
			assertNoTempFiles(t, tmp)
		})
	}
}

type cancelAfterFirstReadReader struct {
	reads  int
	cancel context.CancelFunc
}

func (r *cancelAfterFirstReadReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 1 {
		for i := range p {
			p[i] = 'x'
		}
		r.cancel()
		return len(p), nil
	}
	return 0, io.EOF
}

func TestDarwinCopierAtomicRollbackOnCancel(t *testing.T) {
	t.Run("cancelled context preserves existing backup and leaves no temp files", func(t *testing.T) {
		tmp := t.TempDir()
		src := filepath.Join(tmp, "src")
		dst := filepath.Join(tmp, "dst")

		if err := os.WriteFile(src, []byte("new-content"), 0o600); err != nil {
			t.Fatalf("WriteFile(src): %v", err)
		}
		if err := os.WriteFile(dst, []byte("original-backup"), 0o600); err != nil {
			t.Fatalf("WriteFile(dst): %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		copier := &DarwinCopier{forceStream: true}
		if _, err := copier.CopyFile(ctx, src, dst); !errors.Is(err, context.Canceled) {
			t.Fatalf("CopyFile cancelled ctx error = %v, want context.Canceled", err)
		}

		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatalf("ReadFile(dst): %v", err)
		}
		if string(got) != "original-backup" {
			t.Fatalf("dst content = %q, want %q", got, "original-backup")
		}
		assertNoTempFiles(t, tmp)
	})

	t.Run("mid-stream cancellation aborts copyWithContext", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		reader := &cancelAfterFirstReadReader{cancel: cancel}
		var dst bytes.Buffer

		err := copyWithContext(ctx, &dst, reader)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("copyWithContext error = %v, want context.Canceled", err)
		}
		if reader.reads != 1 {
			t.Fatalf("reads = %d, want 1", reader.reads)
		}
	})
}

func TestDarwinCopierErrorCases(t *testing.T) {
	copier := NewDarwinCopier()
	ctx := context.Background()
	tmp := t.TempDir()

	t.Run("missing source", func(t *testing.T) {
		_, err := copier.CopyFile(ctx, filepath.Join(tmp, "missing"), filepath.Join(tmp, "dst"))
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected os.ErrNotExist, got %v", err)
		}
	})

	t.Run("directory source rejected", func(t *testing.T) {
		dir := filepath.Join(tmp, "dir")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if _, err := copier.CopyFile(ctx, dir, filepath.Join(tmp, "dst")); err == nil {
			t.Fatal("expected error copying directory via CopyFile, got nil")
		}
	})

	t.Run("symlink source rejected in CopyFile", func(t *testing.T) {
		target := filepath.Join(tmp, "target")
		if err := os.WriteFile(target, []byte("hi"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		link := filepath.Join(tmp, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if _, err := copier.CopyFile(ctx, link, filepath.Join(tmp, "dst")); err == nil {
			t.Fatal("expected error copying symlink via CopyFile, got nil")
		}
	})

	t.Run("existing directory at dst rejected", func(t *testing.T) {
		src := filepath.Join(tmp, "regular")
		if err := os.WriteFile(src, []byte("data"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		dstDir := filepath.Join(tmp, "existing-dir")
		if err := os.Mkdir(dstDir, 0o755); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if _, err := copier.CopyFile(ctx, src, dstDir); err == nil {
			t.Fatal("expected error when dst is an existing directory, got nil")
		}
	})
}

func TestCopySymlink(t *testing.T) {
	copier := NewDarwinCopier()
	ctx := context.Background()

	t.Run("relative and dangling symlinks preserved and atomic overwrite", func(t *testing.T) {
		tmp := t.TempDir()
		srcDir := filepath.Join(tmp, "src")
		dstDir := filepath.Join(tmp, "dst")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatalf("MkdirAll src: %v", err)
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatalf("MkdirAll dst: %v", err)
		}

		// Valid relative symlink.
		validLink := filepath.Join(srcDir, "current")
		if err := os.Symlink("../shared/config", validLink); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		dstValid := filepath.Join(dstDir, "current")
		if err := os.WriteFile(dstValid, []byte("old-regular-file"), 0o644); err != nil {
			t.Fatalf("WriteFile(dstValid): %v", err)
		}
		if err := copier.CopySymlink(ctx, validLink, dstValid); err != nil {
			t.Fatalf("CopySymlink valid unexpected error: %v", err)
		}
		gotTarget, err := os.Readlink(dstValid)
		if err != nil {
			t.Fatalf("Readlink(dstValid): %v", err)
		}
		if gotTarget != "../shared/config" {
			t.Fatalf("Readlink(dstValid) = %q, want %q", gotTarget, "../shared/config")
		}

		// Dangling symlink overwriting an existing symlink.
		danglingLink := filepath.Join(srcDir, "dangling")
		if err := os.Symlink("./does-not-exist", danglingLink); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		dstDangling := filepath.Join(dstDir, "dangling")
		if err := os.Symlink("./old-target", dstDangling); err != nil {
			t.Fatalf("Symlink(dstDangling): %v", err)
		}
		if err := copier.CopySymlink(ctx, danglingLink, dstDangling); err != nil {
			t.Fatalf("CopySymlink dangling unexpected error: %v", err)
		}
		gotDangling, err := os.Readlink(dstDangling)
		if err != nil {
			t.Fatalf("Readlink(dstDangling): %v", err)
		}
		if gotDangling != "./does-not-exist" {
			t.Fatalf("Readlink(dstDangling) = %q, want %q", gotDangling, "./does-not-exist")
		}
		assertNoTempFiles(t, dstDir)
	})

	t.Run("error cases and cancelled context", func(t *testing.T) {
		tmp := t.TempDir()
		regular := filepath.Join(tmp, "regular")
		if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := copier.CopySymlink(ctx, regular, filepath.Join(tmp, "out")); err == nil {
			t.Fatal("expected error when src is not a symlink")
		}

		link := filepath.Join(tmp, "link")
		if err := os.Symlink("target", link); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		dstDir := filepath.Join(tmp, "dst-dir")
		if err := os.Mkdir(dstDir, 0o755); err != nil {
			t.Fatalf("Mkdir: %v", err)
		}
		if err := copier.CopySymlink(ctx, link, dstDir); err == nil {
			t.Fatal("expected error when dst is a directory")
		}

		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if err := copier.CopySymlink(cancelled, link, regular); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		assertNoTempFiles(t, tmp)
	})
}

func TestCycleDetector(t *testing.T) {
	t.Run("detects indirect symlink cycle", func(t *testing.T) {
		tmp := t.TempDir()
		dirA := filepath.Join(tmp, "dirA")
		dirB := filepath.Join(tmp, "dirB")
		if err := os.MkdirAll(dirA, 0o755); err != nil {
			t.Fatalf("MkdirAll dirA: %v", err)
		}
		if err := os.MkdirAll(dirB, 0o755); err != nil {
			t.Fatalf("MkdirAll dirB: %v", err)
		}
		linkAB := filepath.Join(dirA, "toB")
		linkBA := filepath.Join(dirB, "toA")
		if err := os.Symlink(dirB, linkAB); err != nil {
			t.Fatalf("Symlink toB: %v", err)
		}
		if err := os.Symlink(dirA, linkBA); err != nil {
			t.Fatalf("Symlink toA: %v", err)
		}

		detector := NewCycleDetector()
		idA, entered, err := detector.Enter(dirA)
		if err != nil || !entered {
			t.Fatalf("Enter(dirA) = (%+v, %v, %v), want entered=true", idA, entered, err)
		}
		idB, entered, err := detector.Enter(linkAB)
		if err != nil || !entered {
			t.Fatalf("Enter(linkAB) = (%+v, %v, %v), want entered=true", idB, entered, err)
		}
		_, entered, err = detector.Enter(linkBA)
		if err != nil {
			t.Fatalf("Enter(linkBA) unexpected error: %v", err)
		}
		if entered {
			t.Fatal("Enter(linkBA) = true, want false (cycle back to dirA)")
		}
	})

	t.Run("diamond DAG allowed with Leave", func(t *testing.T) {
		tmp := t.TempDir()
		shared := filepath.Join(tmp, "shared")
		dirA := filepath.Join(tmp, "dirA")
		if err := os.MkdirAll(shared, 0o755); err != nil {
			t.Fatalf("MkdirAll shared: %v", err)
		}
		if err := os.MkdirAll(dirA, 0o755); err != nil {
			t.Fatalf("MkdirAll dirA: %v", err)
		}
		link1 := filepath.Join(dirA, "link1")
		link2 := filepath.Join(dirA, "link2")
		if err := os.Symlink(shared, link1); err != nil {
			t.Fatalf("Symlink link1: %v", err)
		}
		if err := os.Symlink(shared, link2); err != nil {
			t.Fatalf("Symlink link2: %v", err)
		}

		detector := NewCycleDetector()
		id1, entered, err := detector.Enter(link1)
		if err != nil || !entered {
			t.Fatalf("Enter(link1) = (%+v, %v, %v), want entered=true", id1, entered, err)
		}
		detector.Leave(id1)

		id2, entered, err := detector.Enter(link2)
		if err != nil || !entered {
			t.Fatalf("Enter(link2) = (%+v, %v, %v), want entered=true after Leave", id2, entered, err)
		}
		detector.Leave(id2)
	})
}
