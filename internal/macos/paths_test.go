package macos

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigPath(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	t.Run("default without XDG_CONFIG_HOME", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		got, err := DefaultConfigPath()
		if err != nil {
			t.Fatalf("DefaultConfigPath() unexpected error: %v", err)
		}
		want := filepath.Join(fakeHome, ".config", "kura", "config.yaml")
		if got != want {
			t.Fatalf("DefaultConfigPath() = %q, want %q", got, want)
		}
	})

	t.Run("custom XDG_CONFIG_HOME", func(t *testing.T) {
		customXDG := filepath.Join(fakeHome, "xdg-cfg")
		t.Setenv("XDG_CONFIG_HOME", customXDG)
		got, err := DefaultConfigPath()
		if err != nil {
			t.Fatalf("DefaultConfigPath() unexpected error: %v", err)
		}
		want := filepath.Join(customXDG, "kura", "config.yaml")
		if got != want {
			t.Fatalf("DefaultConfigPath() = %q, want %q", got, want)
		}
	})

	t.Run("XDG_CONFIG_HOME containing tilde", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "~/custom-xdg")
		got, err := DefaultConfigPath()
		if err != nil {
			t.Fatalf("DefaultConfigPath() unexpected error: %v", err)
		}
		want := filepath.Join(fakeHome, "custom-xdg", "kura", "config.yaml")
		if got != want {
			t.Fatalf("DefaultConfigPath() = %q, want %q", got, want)
		}
	})
}

func TestDefaultLogDir(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	got, err := DefaultLogDir()
	if err != nil {
		t.Fatalf("DefaultLogDir() unexpected error: %v", err)
	}
	want := filepath.Join(fakeHome, "Library", "Logs", "kura")
	if got != want {
		t.Fatalf("DefaultLogDir() = %q, want %q", got, want)
	}
}

func TestExpandPath(t *testing.T) {
	fakeHome := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", fakeHome)
	t.Setenv("MY_ENV", "projects/kura")
	t.Setenv("MY_TILDE", "~/foo")
	t.Setenv("UNSET_EXPAND_VAR", "")

	tests := []struct {
		name    string
		raw     string
		home    string
		want    string
		wantErr string
	}{
		{
			name: "bare tilde",
			raw:  "~",
			home: fakeHome,
			want: fakeHome,
		},
		{
			name: "tilde subdir",
			raw:  "~/sub/file",
			home: fakeHome,
			want: filepath.Join(fakeHome, "sub", "file"),
		},
		{
			name: "tilde with empty home uses UserHomeDir",
			raw:  "~/.zshrc",
			home: "",
			want: filepath.Join(fakeHome, ".zshrc"),
		},
		{
			name: "env var relative",
			raw:  "$MY_ENV/file",
			home: fakeHome,
			want: filepath.Join(fakeHome, "projects", "kura", "file"),
		},
		{
			name: "tilde plus env var",
			raw:  "~/$MY_ENV",
			home: fakeHome,
			want: filepath.Join(fakeHome, "projects", "kura"),
		},
		{
			name: "env var containing tilde",
			raw:  "$MY_TILDE/file",
			home: fakeHome,
			want: filepath.Join(fakeHome, "foo", "file"),
		},
		{
			name: "relative path anchored to home",
			raw:  ".gitconfig",
			home: fakeHome,
			want: filepath.Join(fakeHome, ".gitconfig"),
		},
		{
			name: "absolute path",
			raw:  "/etc/hosts",
			home: fakeHome,
			want: "/etc/hosts",
		},
		{
			name:    "empty string",
			raw:     "",
			home:    fakeHome,
			wantErr: "path cannot be empty",
		},
		{
			name:    "whitespace only",
			raw:     "   \t  ",
			home:    fakeHome,
			wantErr: "path cannot be empty",
		},
		{
			name:    "unset env var expands to empty",
			raw:     "$UNSET_EXPAND_VAR",
			home:    fakeHome,
			wantErr: "expanded to empty string",
		},
		{
			name:    "unsupported other user tilde",
			raw:     "~otheruser/file",
			home:    fakeHome,
			wantErr: "unsupported tilde expansion",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExpandPath(tc.raw, tc.home)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("ExpandPath(%q, %q) expected error containing %q, got nil (path=%q)", tc.raw, tc.home, tc.wantErr, got)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ExpandPath(%q, %q) error = %q, want substring %q", tc.raw, tc.home, err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ExpandPath(%q, %q) unexpected error: %v", tc.raw, tc.home, err)
			}
			if got != tc.want {
				t.Fatalf("ExpandPath(%q, %q) = %q, want %q", tc.raw, tc.home, got, tc.want)
			}
		})
	}
}

func TestCanonicalize(t *testing.T) {
	tmp := t.TempDir()
	realTmp, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", tmp, err)
	}

	t.Run("existing temp dir resolves macOS var alias", func(t *testing.T) {
		got, err := Canonicalize(tmp)
		if err != nil {
			t.Fatalf("Canonicalize(%q) unexpected error: %v", tmp, err)
		}
		if got != realTmp {
			t.Fatalf("Canonicalize(%q) = %q, want %q", tmp, got, realTmp)
		}
	})

	t.Run("non-existent nested suffix under existing temp dir", func(t *testing.T) {
		target := filepath.Join(tmp, "does", "not", "exist")
		got, err := Canonicalize(target)
		if err != nil {
			t.Fatalf("Canonicalize(%q) unexpected error: %v", target, err)
		}
		want := filepath.Join(realTmp, "does", "not", "exist")
		if got != want {
			t.Fatalf("Canonicalize(%q) = %q, want %q", target, got, want)
		}
	})

	t.Run("symlinked directory plus non-existent child suffix", func(t *testing.T) {
		realDir := filepath.Join(tmp, "real-dir")
		if err := os.MkdirAll(realDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		linkDir := filepath.Join(tmp, "link-dir")
		if err := os.Symlink(realDir, linkDir); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		got, err := Canonicalize(filepath.Join(linkDir, "future", "leaf"))
		if err != nil {
			t.Fatalf("Canonicalize unexpected error: %v", err)
		}
		want := filepath.Join(realTmp, "real-dir", "future", "leaf")
		if got != want {
			t.Fatalf("Canonicalize = %q, want %q", got, want)
		}
	})

	t.Run("dangling symlink resolves parent cleanly", func(t *testing.T) {
		dangling := filepath.Join(tmp, "dangling")
		if err := os.Symlink(filepath.Join(tmp, "missing-target"), dangling); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		got, err := Canonicalize(dangling)
		if err != nil {
			t.Fatalf("Canonicalize(%q) unexpected error: %v", dangling, err)
		}
		want := filepath.Join(realTmp, "dangling")
		if got != want {
			t.Fatalf("Canonicalize(%q) = %q, want %q", dangling, got, want)
		}
	})

	t.Run("empty path returns error", func(t *testing.T) {
		if _, err := Canonicalize("  "); err == nil {
			t.Fatal("Canonicalize empty path expected error, got nil")
		}
	})
}

func TestIsSubpath(t *testing.T) {
	tmp := t.TempDir()
	base := filepath.Join(tmp, "Backups")
	if err := os.MkdirAll(filepath.Join(base, "dotfiles"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	aliasLink := filepath.Join(tmp, "alias-backups")
	if err := os.Symlink(base, aliasLink); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	tests := []struct {
		name   string
		parent string
		child  string
		want   bool
	}{
		{
			name:   "exact same path",
			parent: base,
			child:  base,
			want:   true,
		},
		{
			name:   "direct child",
			parent: base,
			child:  filepath.Join(base, "dotfiles"),
			want:   true,
		},
		{
			name:   "nested non-existent child",
			parent: base,
			child:  filepath.Join(base, "dotfiles", "ssh", "config"),
			want:   true,
		},
		{
			name:   "mixed-case APFS variant",
			parent: filepath.Join(tmp, "Backups"),
			child:  filepath.Join(tmp, "backups", "dotfiles"),
			want:   true,
		},
		{
			name:   "symlink alias",
			parent: aliasLink,
			child:  filepath.Join(base, "dotfiles"),
			want:   true,
		},
		{
			name:   "macOS /tmp vs /private/tmp alias",
			parent: "/tmp",
			child:  "/private/tmp/kura-check",
			want:   true,
		},
		{
			name:   "sibling prefix trap",
			parent: filepath.Join(tmp, "back"),
			child:  filepath.Join(tmp, "backups"),
			want:   false,
		},
		{
			name:   "reversed parent and child",
			parent: filepath.Join(base, "dotfiles"),
			child:  base,
			want:   false,
		},
		{
			name:   "root contains any absolute path",
			parent: "/",
			child:  filepath.Join(base, "dotfiles"),
			want:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := IsSubpath(tc.parent, tc.child)
			if err != nil {
				t.Fatalf("IsSubpath(%q, %q) unexpected error: %v", tc.parent, tc.child, err)
			}
			if got != tc.want {
				t.Fatalf("IsSubpath(%q, %q) = %v, want %v", tc.parent, tc.child, got, tc.want)
			}
		})
	}
}
