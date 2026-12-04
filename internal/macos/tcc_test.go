package macos

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAnnotateTCCError(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	tccTests := []struct {
		name string
		path string
		err  error
	}{
		{
			name: "Desktop with EPERM",
			path: "~/Desktop/a",
			err:  syscall.EPERM,
		},
		{
			name: "Documents with EACCES",
			path: "~/Documents",
			err:  syscall.EACCES,
		},
		{
			name: "Downloads with os.ErrPermission",
			path: "~/Downloads/x",
			err:  os.ErrPermission,
		},
		{
			name: "Library/Safari with wrapped PathError",
			path: "~/Library/Safari/Bookmarks.plist",
			err:  &os.PathError{Op: "open", Path: "~/Library/Safari/Bookmarks.plist", Err: syscall.EPERM},
		},
		{
			name: "Library/Mobile Documents",
			path: "~/Library/Mobile Documents/com~apple~CloudDocs/file",
			err:  syscall.EPERM,
		},
		{
			name: "Library/Calendars",
			path: filepath.Join(fakeHome, "Library", "Calendars", "Calendar.sqlitedb"),
			err:  syscall.EPERM,
		},
		{
			name: "Library/Contacts",
			path: filepath.Join(fakeHome, "Library", "Contacts", "AddressBook.abcddb"),
			err:  syscall.EACCES,
		},
		{
			name: "Library/Mail",
			path: filepath.Join(fakeHome, "Library", "Mail", "V10"),
			err:  syscall.EPERM,
		},
		{
			name: "Library/Messages",
			path: filepath.Join(fakeHome, "Library", "Messages", "chat.db"),
			err:  syscall.EPERM,
		},
		{
			name: "Volumes prefix",
			path: "/Volumes/WorkBackup/dotfiles",
			err:  syscall.EACCES,
		},
		{
			name: "mixed-case Documents",
			path: "~/documents/note.txt",
			err:  syscall.EPERM,
		},
	}

	for _, tc := range tccTests {
		t.Run(tc.name, func(t *testing.T) {
			got := AnnotateTCCError(tc.path, tc.err)
			var tccErr *TCCError
			if !errors.As(got, &tccErr) {
				t.Fatalf("AnnotateTCCError(%q, %v) expected *TCCError, got %T (%v)", tc.path, tc.err, got, got)
			}
			if !errors.Is(got, tc.err) {
				t.Fatalf("AnnotateTCCError(%q, %v) lost underlying error via Unwrap()", tc.path, tc.err)
			}
			if !errors.Is(got, os.ErrPermission) && !errors.Is(got, syscall.EPERM) && !errors.Is(got, syscall.EACCES) {
				t.Fatalf("AnnotateTCCError(%q, %v) did not preserve permission error identity", tc.path, tc.err)
			}

			msg := got.Error()
			for _, wantSubstr := range []string{"Full Disk Access", "System Settings", "launchd"} {
				if !strings.Contains(msg, wantSubstr) {
					t.Fatalf("TCCError.Error() = %q, missing %q", msg, wantSubstr)
				}
			}
		})
	}

	t.Run("non-TCC paths remain unchanged", func(t *testing.T) {
		for _, path := range []string{
			"~/.config/kura/config.yaml",
			"~/.ssh/config",
			"/tmp/foo",
		} {
			orig := &os.PathError{Op: "open", Path: path, Err: syscall.EPERM}
			got := AnnotateTCCError(path, orig)
			var tccErr *TCCError
			if errors.As(got, &tccErr) {
				t.Fatalf("AnnotateTCCError(%q) unexpectedly wrapped non-TCC path in *TCCError", path)
			}
			if !errors.Is(got, orig) {
				t.Fatalf("AnnotateTCCError(%q) changed error: got %v, want %v", path, got, orig)
			}
		}
	})

	t.Run("non-permission errors on TCC path remain unchanged", func(t *testing.T) {
		for _, orig := range []error{os.ErrNotExist, syscall.ENOENT} {
			got := AnnotateTCCError("~/Documents/missing", orig)
			var tccErr *TCCError
			if errors.As(got, &tccErr) {
				t.Fatalf("AnnotateTCCError unexpectedly wrapped non-permission error %v", orig)
			}
			if !errors.Is(got, orig) {
				t.Fatalf("AnnotateTCCError changed error: got %v, want %v", got, orig)
			}
		}
	})

	t.Run("nil error returns nil", func(t *testing.T) {
		if got := AnnotateTCCError("~/Documents/a", nil); got != nil {
			t.Fatalf("AnnotateTCCError(nil) = %v, want nil", got)
		}
	})

	t.Run("idempotent on existing TCCError", func(t *testing.T) {
		first := AnnotateTCCError("~/Documents/secret", syscall.EPERM)
		second := AnnotateTCCError("~/Documents/secret", first)
		if second != first { //nolint:errorlint // intentionally checking pointer identity for idempotency
			t.Fatalf("AnnotateTCCError double-wrapped *TCCError: got %v, want %v", second, first)
		}
	})
}

func TestIsTCCProtected(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "desktop exact", path: "~/Desktop", want: true},
		{name: "desktop child", path: "~/Desktop/file.txt", want: true},
		{name: "documents mixed case", path: "~/dOcUmEnTs/notes.md", want: true},
		{name: "sibling prefix DesktopBackup", path: "~/DesktopBackup/file.txt", want: false},
		{name: "volumes child", path: "/Volumes/Drive/data", want: true},
		{name: "sibling prefix VolumesBackup", path: "/VolumesBackup/data", want: false},
		{name: "config dir", path: "~/.config/kura/config.yaml", want: false},
		{name: "empty path", path: "", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTCCProtected(tc.path); got != tc.want {
				t.Fatalf("IsTCCProtected(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}
