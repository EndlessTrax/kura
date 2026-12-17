package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func loadFromYAML(t *testing.T, home, content string) (*ResolvedConfig, error) {
	t.Helper()
	return LoadFromReader(strings.NewReader(content), LoadOptions{
		ConfigPath: "test-config.yaml",
		HomeDir:    home,
	})
}

func assertConfigError(t *testing.T, err error, wantSubstr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected *config.Error containing %q, got nil", wantSubstr)
	}
	var cfgErr *Error
	if !errors.As(err, &cfgErr) {
		t.Fatalf("expected *config.Error, got %T (%v)", err, err)
	}
	if wantSubstr != "" && !strings.Contains(err.Error(), wantSubstr) {
		t.Fatalf("error = %q, want substring %q", err.Error(), wantSubstr)
	}
}

func TestLoadValidConfigAndInheritance(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("CUSTOM_CFG_DIR", "custom-tools")

	yamlCfg := `
version: 1
defaults:
  destination: "~/Backups/dotfiles"
  exclude:
    - "**/.git/**"
  sources:
    - "~/.gitconfig"
    - path: ".zshrc"
      exclude:
        - "*.bak"
profiles:
  zeta:
    sources:
      - "~/.config/$CUSTOM_CFG_DIR/settings.toml"
      - path: "/etc/hosts"
  alpha:
    symlinks: follow
    destination: "~/AltBackups"
    sources:
      - path: "~/.Brewfile"
        dest: "homebrew/Brewfile"
`

	cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
	if err != nil {
		t.Fatalf("LoadFromReader unexpected error: %v", err)
	}

	if cfg.Version != CurrentVersion {
		t.Fatalf("Version = %d, want %d", cfg.Version, CurrentVersion)
	}
	if got, want := cfg.ProfileNames(), []string{"alpha", "zeta"}; !slices.Equal(got, want) {
		t.Fatalf("ProfileNames() = %v, want %v", got, want)
	}

	zeta := cfg.Profiles["zeta"]
	if !zeta.MirrorPaths || !zeta.UseDefaultExcludes || !zeta.InheritDefaults {
		t.Fatalf("expected bool defaults to be true on zeta: %+v", zeta)
	}
	if zeta.Symlinks != SymlinkPreserve {
		t.Fatalf("zeta.Symlinks = %q, want %q", zeta.Symlinks, SymlinkPreserve)
	}
	if len(zeta.Sources) != 4 {
		t.Fatalf("len(zeta.Sources) = %d, want 4", len(zeta.Sources))
	}

	// Verify inherited defaults + profile sources + exclude layering.
	if !zeta.Sources[0].FromDefaults || zeta.Sources[0].DestPath != filepath.Join(fakeHome, "Backups", "dotfiles", ".gitconfig") {
		t.Fatalf("unexpected zeta.Sources[0]: %+v", zeta.Sources[0])
	}
	if !zeta.Sources[1].FromDefaults || !slices.Contains(zeta.Sources[1].Excludes, "*.bak") || !slices.Contains(zeta.Sources[1].Excludes, "**/.DS_Store") {
		t.Fatalf("unexpected zeta.Sources[1]: %+v", zeta.Sources[1])
	}
	if zeta.Sources[2].FromDefaults || zeta.Sources[2].DestPath != filepath.Join(fakeHome, "Backups", "dotfiles", ".config", "custom-tools", "settings.toml") {
		t.Fatalf("unexpected zeta.Sources[2]: %+v", zeta.Sources[2])
	}
	if zeta.Sources[3].DestPath != filepath.Join(fakeHome, "Backups", "dotfiles", "_root", "etc", "hosts") {
		t.Fatalf("outside-$HOME mapping = %q", zeta.Sources[3].DestPath)
	}

	alpha := cfg.Profiles["alpha"]
	if alpha.Symlinks != SymlinkFollow {
		t.Fatalf("alpha.Symlinks = %q, want %q", alpha.Symlinks, SymlinkFollow)
	}
	if alpha.Sources[2].DestPath != filepath.Join(fakeHome, "AltBackups", "homebrew", "Brewfile") {
		t.Fatalf("explicit dest mapping = %q", alpha.Sources[2].DestPath)
	}
}

func TestProfileOverridesDefaultSource(t *testing.T) {
	fakeHome := t.TempDir()
	yamlCfg := `
version: 1
defaults:
  destination: "~/Backups"
  sources:
    - "~/.gitconfig"
    - path: "~/.ssh"
      exclude:
        - "**/id_*"
profiles:
  shell:
    sources:
      - path: ".SSH"
        dest: "ssh-override"
        exclude:
          - "**/known_hosts.old"
`
	cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
	if err != nil {
		t.Fatalf("LoadFromReader unexpected error: %v", err)
	}

	shell := cfg.Profiles["shell"]
	if len(shell.Sources) != 2 {
		t.Fatalf("len(shell.Sources) = %d, want 2 (override in place)", len(shell.Sources))
	}

	overridden := shell.Sources[1]
	if overridden.FromDefaults {
		t.Fatalf("expected overridden source FromDefaults=false, got true")
	}
	if overridden.DestPath != filepath.Join(fakeHome, "Backups", "ssh-override") {
		t.Fatalf("overridden.DestPath = %q", overridden.DestPath)
	}
	if !slices.Contains(overridden.Excludes, "**/known_hosts.old") {
		t.Fatalf("expected profile source exclude in %v", overridden.Excludes)
	}
	if slices.Contains(overridden.Excludes, "**/id_*") {
		t.Fatalf("overridden default source exclude should have been replaced, got %v", overridden.Excludes)
	}
}

func TestPointerBoolExplicitFalseAndInheritDefaultsFalse(t *testing.T) {
	fakeHome := t.TempDir()
	yamlCfg := `
version: 1
defaults:
  destination: "~/Backups"
  symlinks: follow
  sources:
    - "~/.zshrc"
profiles:
  minimal:
    inherit_defaults: false
    mirror_paths: false
    use_default_excludes: false
    sources:
      - "~/.config/ghostty/config"
`
	cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
	if err != nil {
		t.Fatalf("LoadFromReader unexpected error: %v", err)
	}

	p := cfg.Profiles["minimal"]
	if p.InheritDefaults || p.MirrorPaths || p.UseDefaultExcludes {
		t.Fatalf("expected all bool flags false, got %+v", p)
	}
	if p.Destination != filepath.Join(fakeHome, "Backups") {
		t.Fatalf("expected inherited destination, got %q", p.Destination)
	}
	if p.Symlinks != SymlinkFollow {
		t.Fatalf("expected inherited symlinks=follow, got %q", p.Symlinks)
	}
	if len(p.Excludes) != 0 {
		t.Fatalf("expected zero excludes when use_default_excludes=false, got %v", p.Excludes)
	}
	if len(p.Sources) != 1 || p.Sources[0].DestPath != filepath.Join(fakeHome, "Backups", "config") {
		t.Fatalf("expected flat destination without defaults.sources, got %+v", p.Sources)
	}
}

func TestStrictSchemaAndSourceEntryErrors(t *testing.T) {
	fakeHome := t.TempDir()

	tests := []struct {
		name       string
		yaml       string
		wantSubstr string
	}{
		{
			name:       "empty file",
			yaml:       "   \n",
			wantSubstr: "empty",
		},
		{
			name: "multi-document YAML",
			yaml: `
version: 1
profiles:
  a:
    destination: "~/B"
    sources: ["~/.zshrc"]
---
version: 1
`,
			wantSubstr: "multiple YAML documents",
		},
		{
			name: "missing version",
			yaml: `
profiles:
  a:
    destination: "~/B"
    sources: ["~/.zshrc"]
`,
			wantSubstr: "missing required field \"version\"",
		},
		{
			name: "unsupported version",
			yaml: `
version: 2
profiles:
  a:
    destination: "~/B"
    sources: ["~/.zshrc"]
`,
			wantSubstr: "unsupported config version 2",
		},
		{
			name: "unknown top-level field",
			yaml: `
version: 1
backup_destination: "~/B"
profiles:
  a:
    destination: "~/B"
    sources: ["~/.zshrc"]
`,
			wantSubstr: "backup_destination",
		},
		{
			name: "unknown defaults field",
			yaml: `
version: 1
defaults:
  unknown_opt: true
profiles:
  a:
    destination: "~/B"
    sources: ["~/.zshrc"]
`,
			wantSubstr: "unknown_opt",
		},
		{
			name: "unknown profile field",
			yaml: `
version: 1
profiles:
  a:
    destination: "~/B"
    typo_flag: true
    sources: ["~/.zshrc"]
`,
			wantSubstr: "typo_flag",
		},
		{
			name: "unknown source entry field includes line and column",
			yaml: `version: 1
profiles:
  a:
    destination: "~/B"
    sources:
      - path: "~/.zshrc"
        target: "zshrc"
`,
			wantSubstr: "line 7, column 9: unknown field \"target\" in source entry",
		},
		{
			name: "duplicate key in source entry",
			yaml: `version: 1
profiles:
  a:
    destination: "~/B"
    sources:
      - path: "~/.zshrc"
        path: "~/.bashrc"
`,
			wantSubstr: "duplicate field \"path\"",
		},
		{
			name: "unquoted tilde null in source entry",
			yaml: `version: 1
profiles:
  a:
    destination: "~/B"
    sources:
      - "~/.zshrc"
      - ~
`,
			wantSubstr: "must be a string path",
		},
		{
			name: "integer scalar in source entry",
			yaml: `version: 1
profiles:
  a:
    destination: "~/B"
    sources:
      - 123
`,
			wantSubstr: "must be a string path",
		},
		{
			name: "non-string exclude item in source entry",
			yaml: `version: 1
profiles:
  a:
    destination: "~/B"
    sources:
      - path: "~/.ssh"
        exclude:
          - 123
`,
			wantSubstr: "exclude item must be a string",
		},
		{
			name: "invalid defaults symlinks mode",
			yaml: `
version: 1
defaults:
  symlinks: copy
profiles:
  a:
    destination: "~/B"
    sources: ["~/.zshrc"]
`,
			wantSubstr: "defaults.symlinks: invalid mode \"copy\"",
		},
		{
			name: "invalid profile symlinks mode",
			yaml: `
version: 1
profiles:
  a:
    destination: "~/B"
    symlinks: dereference
    sources: ["~/.zshrc"]
`,
			wantSubstr: "profiles.a.symlinks: invalid mode \"dereference\"",
		},
		{
			name: "no profiles defined",
			yaml: `
version: 1
defaults:
  destination: "~/B"
`,
			wantSubstr: "at least one profile must be defined",
		},
		{
			name: "missing destination",
			yaml: `
version: 1
profiles:
  a:
    sources: ["~/.zshrc"]
`,
			wantSubstr: "destination is required",
		},
		{
			name: "profile has no sources",
			yaml: `
version: 1
defaults:
  destination: "~/B"
profiles:
  a: {}
`,
			wantSubstr: "no sources configured",
		},
		{
			name: "duplicate source inside same profile",
			yaml: `
version: 1
defaults:
  destination: "~/B"
profiles:
  a:
    sources:
      - "~/.zshrc"
      - ".zshrc"
`,
			wantSubstr: "duplicate source path",
		},
		{
			name: "duplicate source inside defaults",
			yaml: `
version: 1
defaults:
  destination: "~/B"
  sources:
    - "~/.zshrc"
    - ".zshrc"
profiles:
  a: {}
`,
			wantSubstr: "defaults.sources[1]: duplicate source path",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadFromYAML(t, fakeHome, tc.yaml)
			assertConfigError(t, err, tc.wantSubstr)
		})
	}
}

func TestExplicitDestTraversalAndValidation(t *testing.T) {
	fakeHome := t.TempDir()

	for _, badDest := range []string{
		"/abs/path",
		"..",
		"../escape",
		"a/../../escape",
		".",
		"   ",
	} {
		t.Run("reject_"+badDest, func(t *testing.T) {
			yamlCfg := `
version: 1
profiles:
  a:
    destination: "~/Backups"
    sources:
      - path: "~/.zshrc"
        dest: "` + badDest + `"
`
			_, err := loadFromYAML(t, fakeHome, yamlCfg)
			assertConfigError(t, err, "dest")
		})
	}
}

func TestCollisionDetection(t *testing.T) {
	fakeHome := t.TempDir()

	t.Run("mirror_paths false flat basename collision", func(t *testing.T) {
		yamlCfg := `
version: 1
profiles:
  shell:
    destination: "~/Backups"
    mirror_paths: false
    sources:
      - "~/.config/ghostty/config"
      - "~/.ssh/config"
`
		_, err := loadFromYAML(t, fakeHome, yamlCfg)
		assertConfigError(t, err, "destination collision")
	})

	t.Run("APFS case-insensitive explicit dest collision", func(t *testing.T) {
		yamlCfg := `
version: 1
profiles:
  shell:
    destination: "~/Backups"
    sources:
      - path: "~/.config/ghostty/config"
        dest: "Config"
      - path: "~/.ssh/config"
        dest: "config"
`
		_, err := loadFromYAML(t, fakeHome, yamlCfg)
		assertConfigError(t, err, "destination collision")
	})

	t.Run("cross-profile collision between distinct sources", func(t *testing.T) {
		yamlCfg := `
version: 1
defaults:
  destination: "~/Backups"
  mirror_paths: false
profiles:
  alpha:
    sources:
      - "~/.config/ghostty/config"
  beta:
    sources:
      - "~/.ssh/config"
`
		_, err := loadFromYAML(t, fakeHome, yamlCfg)
		assertConfigError(t, err, "between profiles.alpha")
	})

	t.Run("cross-profile shared defaults sources allowed", func(t *testing.T) {
		yamlCfg := `
version: 1
defaults:
  destination: "~/Backups"
  sources:
    - "~/.gitconfig"
profiles:
  alpha:
    sources:
      - "~/.zshrc"
  beta:
    sources:
      - "~/.zprofile"
`
		if _, err := loadFromYAML(t, fakeHome, yamlCfg); err != nil {
			t.Fatalf("shared defaults.sources should not trigger collision: %v", err)
		}
	})
}

func TestInvalidGlobValidation(t *testing.T) {
	fakeHome := t.TempDir()

	tests := []struct {
		name string
		yaml string
	}{
		{
			name: "defaults exclude",
			yaml: `
version: 1
defaults:
  destination: "~/B"
  exclude: ["[invalid"]
profiles:
  a:
    sources: ["~/.zshrc"]
`,
		},
		{
			name: "profile exclude",
			yaml: `
version: 1
profiles:
  a:
    destination: "~/B"
    exclude: ["[invalid"]
    sources: ["~/.zshrc"]
`,
		},
		{
			name: "source exclude",
			yaml: `
version: 1
profiles:
  a:
    destination: "~/B"
    sources:
      - path: "~/.ssh"
        exclude: ["[invalid"]
`,
		},
		{
			name: "empty exclude pattern",
			yaml: `
version: 1
profiles:
  a:
    destination: "~/B"
    exclude: ["  "]
    sources: ["~/.zshrc"]
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadFromYAML(t, fakeHome, tc.yaml)
			assertConfigError(t, err, "exclude")
		})
	}
}

func TestLoadFromDiskAndExampleConfig(t *testing.T) {
	t.Run("examples/config.yaml loads cleanly", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)

		cfg, err := Load(filepath.Join("..", "..", "examples", "config.yaml"))
		if err != nil {
			t.Fatalf("Load(examples/config.yaml) unexpected error: %v", err)
		}
		wantProfiles := []string{"macos-apps", "shell", "work"}
		if got := cfg.ProfileNames(); !slices.Equal(got, wantProfiles) {
			t.Fatalf("ProfileNames() = %v, want %v", got, wantProfiles)
		}
	})

	t.Run("missing file wraps os.ErrNotExist in config.Error", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing.yaml")
		_, err := Load(missing)
		assertConfigError(t, err, missing)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected os.ErrNotExist in error chain, got %v", err)
		}
	})

	t.Run("empty path fails with config.Error", func(t *testing.T) {
		_, err := Load("  ")
		assertConfigError(t, err, "cannot be empty")
	})
}

func TestDeleteExtraneousInheritanceAndValidation(t *testing.T) {
	fakeHome := t.TempDir()

	t.Run("defaults false and cascades across defaults, profile, and source", func(t *testing.T) {
		yamlCfg := `
version: 1
defaults:
  destination: "~/Backups"
  delete_extraneous: true
  sources:
    - "~/.ssh"
    - path: "~/.config/nvim"
      delete_extraneous: false
profiles:
  inherit_all:
    sources:
      - "~/.config/ghostty"
      - path: "~/.config/alacritty"
        delete_extraneous: null
  profile_false:
    delete_extraneous: false
    sources:
      - "~/.config/tmux"
      - path: "~/.config/wezterm"
        delete_extraneous: true
  no_inherit_defaults_sources:
    inherit_defaults: false
    sources:
      - "~/.config/kitty"
`
		cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
		if err != nil {
			t.Fatalf("LoadFromReader unexpected error: %v", err)
		}

		pInherit := cfg.Profiles["inherit_all"]
		if !pInherit.DeleteExtraneous {
			t.Fatalf("expected inherit_all.DeleteExtraneous=true")
		}
		if !pInherit.Sources[0].DeleteExtraneous {
			t.Fatalf("expected inherited ~/.ssh DeleteExtraneous=true")
		}
		if pInherit.Sources[1].DeleteExtraneous {
			t.Fatalf("expected inherited ~/.config/nvim DeleteExtraneous=false override")
		}
		if !pInherit.Sources[2].DeleteExtraneous || !pInherit.Sources[3].DeleteExtraneous {
			t.Fatalf("expected profile sources to inherit DeleteExtraneous=true: %+v", pInherit.Sources)
		}

		pFalse := cfg.Profiles["profile_false"]
		if pFalse.DeleteExtraneous {
			t.Fatalf("expected profile_false.DeleteExtraneous=false")
		}
		if pFalse.Sources[0].DeleteExtraneous || pFalse.Sources[1].DeleteExtraneous || pFalse.Sources[2].DeleteExtraneous {
			t.Fatalf("expected profile_false sources 0..2 to be false: %+v", pFalse.Sources)
		}
		if !pFalse.Sources[3].DeleteExtraneous {
			t.Fatalf("expected wezterm source override DeleteExtraneous=true")
		}

		pNoInherit := cfg.Profiles["no_inherit_defaults_sources"]
		if !pNoInherit.DeleteExtraneous || !pNoInherit.Sources[0].DeleteExtraneous {
			t.Fatalf("expected inherit_defaults: false to still inherit defaults.delete_extraneous=true")
		}
	})

	t.Run("profile overrides inherited default source delete_extraneous in place", func(t *testing.T) {
		yamlCfg := `
version: 1
defaults:
  destination: "~/Backups"
  sources:
    - path: "~/.ssh"
      delete_extraneous: true
profiles:
  safe:
    sources:
      - path: "~/.ssh"
        delete_extraneous: false
`
		cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
		if err != nil {
			t.Fatalf("LoadFromReader unexpected error: %v", err)
		}
		safe := cfg.Profiles["safe"]
		if len(safe.Sources) != 1 || safe.Sources[0].DeleteExtraneous {
			t.Fatalf("expected overridden source DeleteExtraneous=false, got %+v", safe.Sources)
		}
	})

	t.Run("default delete_extraneous is false when omitted", func(t *testing.T) {
		yamlCfg := `
version: 1
profiles:
  shell:
    destination: "~/Backups"
    sources: ["~/.ssh"]
`
		cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
		if err != nil {
			t.Fatalf("LoadFromReader unexpected error: %v", err)
		}
		shell := cfg.Profiles["shell"]
		if shell.DeleteExtraneous || shell.Sources[0].DeleteExtraneous {
			t.Fatalf("expected DeleteExtraneous=false by default, got profile=%v source=%v", shell.DeleteExtraneous, shell.Sources[0].DeleteExtraneous)
		}
	})

	t.Run("non-boolean and YAML 1.1 boolean aliases rejected at defaults, profile, and source levels", func(t *testing.T) {
		for _, val := range []string{`yes`, `on`, `no`, `off`, `"true"`, `"yes"`, `1`, `[]`, `!!bool yes`} {
			srcYAML := "version: 1\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources:\n      - path: \"~/.ssh\"\n        delete_extraneous: " + val + "\n"
			_, err := loadFromYAML(t, fakeHome, srcYAML)
			assertConfigError(t, err, "line 7, column 28: source entry \"delete_extraneous\" must be a boolean")

			defYAML := "version: 1\ndefaults:\n  destination: \"~/B\"\n  delete_extraneous: " + val + "\nprofiles:\n  a:\n    sources: [\"~/.ssh\"]\n"
			_, err = loadFromYAML(t, fakeHome, defYAML)
			assertConfigError(t, err, "must be a boolean (true or false)")

			profYAML := "version: 1\nprofiles:\n  a:\n    destination: \"~/B\"\n    delete_extraneous: " + val + "\n    sources: [\"~/.ssh\"]\n"
			_, err = loadFromYAML(t, fakeHome, profYAML)
			assertConfigError(t, err, "must be a boolean (true or false)")
		}
	})

	t.Run("null delete_extraneous resets to inherited or default value at all levels", func(t *testing.T) {
		yamlCfg := `
version: 1
defaults:
  destination: "~/B"
  delete_extraneous: null
profiles:
  a:
    delete_extraneous: null
    sources:
      - path: "~/.ssh"
        delete_extraneous: null
`
		cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
		if err != nil {
			t.Fatalf("LoadFromReader unexpected error: %v", err)
		}
		if cfg.Profiles["a"].DeleteExtraneous || cfg.Profiles["a"].Sources[0].DeleteExtraneous {
			t.Fatalf("expected null delete_extraneous to fall back to false: %+v", cfg.Profiles["a"])
		}
	})
}

func TestHooksParsingAndValidation(t *testing.T) {
	fakeHome := t.TempDir()

	t.Run("parses global and profile hooks with defaults and workdir fallbacks", func(t *testing.T) {
		t.Setenv("HOOK_DIR", "custom-hooks")

		yamlCfg := `
version: 1
defaults:
  destination: "~/Backups/main"
hooks:
  post_backup:
    - "git status"
    - command: "git commit -m done"
      workdir: "~/$HOOK_DIR"
      timeout: "2m30s"
      on_error: warn
profiles:
  shell:
    destination: "~/Backups/shell"
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - "echo profile"
        - command: "make sync"
          workdir: "~/work/sync"
          timeout: "15s"
          on_error: fail
`
		cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
		if err != nil {
			t.Fatalf("LoadFromReader unexpected error: %v", err)
		}

		if cfg.DefaultDestination != filepath.Join(fakeHome, "Backups", "main") {
			t.Fatalf("DefaultDestination = %q", cfg.DefaultDestination)
		}
		if len(cfg.PostBackupHooks) != 2 {
			t.Fatalf("len(PostBackupHooks) = %d, want 2", len(cfg.PostBackupHooks))
		}
		g0 := cfg.PostBackupHooks[0]
		if g0.Command != "git status" || g0.Workdir != filepath.Join(fakeHome, "Backups", "main") || g0.Timeout != DefaultHookTimeout || g0.OnError != HookOnErrorFail {
			t.Fatalf("unexpected global hook[0]: %+v", g0)
		}
		g1 := cfg.PostBackupHooks[1]
		if g1.Command != "git commit -m done" || g1.Workdir != filepath.Join(fakeHome, "custom-hooks") || g1.Timeout != 150*time.Second || g1.OnError != HookOnErrorWarn {
			t.Fatalf("unexpected global hook[1]: %+v", g1)
		}

		shell := cfg.Profiles["shell"]
		if len(shell.PostBackupHooks) != 2 {
			t.Fatalf("len(shell.PostBackupHooks) = %d, want 2", len(shell.PostBackupHooks))
		}
		p0 := shell.PostBackupHooks[0]
		if p0.Command != "echo profile" || p0.Workdir != filepath.Join(fakeHome, "Backups", "shell") || p0.Timeout != DefaultHookTimeout || p0.OnError != HookOnErrorFail {
			t.Fatalf("unexpected profile hook[0]: %+v", p0)
		}
		p1 := shell.PostBackupHooks[1]
		if p1.Command != "make sync" || p1.Workdir != filepath.Join(fakeHome, "work", "sync") || p1.Timeout != 15*time.Second || p1.OnError != HookOnErrorFail {
			t.Fatalf("unexpected profile hook[1]: %+v", p1)
		}
	})

	t.Run("global hook falls back to HomeDir when defaults.destination is empty", func(t *testing.T) {
		yamlCfg := `
version: 1
hooks:
  post_backup:
    - "echo home"
profiles:
  shell:
    destination: "~/Backups/shell"
    sources: ["~/.zshrc"]
`
		cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
		if err != nil {
			t.Fatalf("LoadFromReader unexpected error: %v", err)
		}
		if cfg.DefaultDestination != "" {
			t.Fatalf("DefaultDestination = %q, want empty", cfg.DefaultDestination)
		}
		if len(cfg.PostBackupHooks) != 1 || cfg.PostBackupHooks[0].Workdir != fakeHome {
			t.Fatalf("expected global hook workdir=%q, got %+v", fakeHome, cfg.PostBackupHooks)
		}
	})

	t.Run("null optional hook fields fall back to defaults", func(t *testing.T) {
		yamlCfg := `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - command: "echo ok"
          workdir: null
          timeout: null
          on_error: null
`
		cfg, err := loadFromYAML(t, fakeHome, yamlCfg)
		if err != nil {
			t.Fatalf("LoadFromReader unexpected error: %v", err)
		}
		h := cfg.Profiles["shell"].PostBackupHooks[0]
		if h.Workdir != filepath.Join(fakeHome, "Backups") || h.Timeout != DefaultHookTimeout || h.OnError != HookOnErrorFail {
			t.Fatalf("unexpected fallback hook: %+v", h)
		}
	})

	t.Run("rejects defaults.hooks and invalid hook definitions with line/column", func(t *testing.T) {
		cases := []struct {
			name string
			yaml string
			want string
		}{
			{
				name: "defaults.hooks rejected by KnownFields",
				yaml: "version: 1\ndefaults:\n  destination: \"~/B\"\n  hooks:\n    post_backup:\n      - \"echo no\"\nprofiles:\n  a:\n    sources: [\"~/.zshrc\"]\n",
				want: "field hooks not found in type config.DefaultsConfig",
			},
			{
				name: "unknown key under hooks",
				yaml: "version: 1\nhooks:\n  pre_backup:\n    - \"echo no\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "field pre_backup not found in type config.HooksConfig",
			},
			{
				name: "non-sequence post_backup",
				yaml: "version: 1\nhooks:\n  post_backup: \"echo no\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 3, column 16: post_backup hooks must be a sequence",
			},
			{
				name: "null item in post_backup sequence",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - ~\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 4, column 7: hook entry must be a command string, got !!null",
			},
			{
				name: "empty scalar hook command",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - \"   \"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 4, column 7: hook command cannot be empty",
			},
			{
				name: "mapping missing command",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - timeout: \"5s\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 4, column 7: hook entry missing required field \"command\"",
			},
			{
				name: "unknown key in hook mapping",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo hi\"\n      bogus: true\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 7: unknown field \"bogus\" in hook entry",
			},
			{
				name: "duplicate key in hook mapping",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      command: \"echo b\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 7: duplicate field \"command\" in hook entry",
			},
			{
				name: "invalid timeout duration",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      timeout: \"not-a-duration\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 16: hook entry \"timeout\" invalid duration",
			},
			{
				name: "non-positive timeout duration",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      timeout: \"0s\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 16: hook entry \"timeout\" must be positive",
			},
			{
				name: "negative timeout duration",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      timeout: \"-5s\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 16: hook entry \"timeout\" must be positive",
			},
			{
				name: "non-string timeout",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      timeout: 10\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 16: hook entry \"timeout\" must be a duration string",
			},
			{
				name: "invalid on_error value",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      on_error: ignore\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 17: hook entry \"on_error\" must be \"fail\" or \"warn\", got \"ignore\"",
			},
			{
				name: "whitespace workdir",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      workdir: \"   \"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "line 5, column 16: hook entry \"workdir\" cannot be empty",
			},
			{
				name: "unsupported tilde user in workdir",
				yaml: "version: 1\nhooks:\n  post_backup:\n    - command: \"echo a\"\n      workdir: \"~otheruser/dir\"\nprofiles:\n  a:\n    destination: \"~/B\"\n    sources: [\"~/.zshrc\"]\n",
				want: "hooks.post_backup[0].workdir: unsupported tilde expansion",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := loadFromYAML(t, fakeHome, tc.yaml)
				assertConfigError(t, err, tc.want)
			})
		}
	})
}
