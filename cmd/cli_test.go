package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func loadStarter(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "examples", "config.yaml"))
	if err != nil {
		t.Fatalf("ReadFile examples/config.yaml: %v", err)
	}
	return data
}

func runCLI(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	var stdout, stderr bytes.Buffer
	code := Execute(context.Background(), args, AppOptions{
		Version:       "0.1.0-test",
		Commit:        "deadbeef",
		Date:          "2026-12-04",
		StarterConfig: loadStarter(t),
		Stdout:        &stdout,
		Stderr:        &stderr,
	})
	return code, stdout.String(), stderr.String()
}

func decodeSingleJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(raw))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		t.Fatalf("failed to decode JSON stdout %q: %v", raw, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		t.Fatalf("expected single JSON document on stdout, found trailing value %v in %q", trailing, raw)
	}
	return obj
}

func TestCLIInit(t *testing.T) {
	home := t.TempDir()
	wantCfg := filepath.Join(home, ".config", "kura", "config.yaml")

	code, stdout, stderr := runCLI(t, home, "init")
	if code != ExitSuccess {
		t.Fatalf("init exit=%d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if _, err := os.Stat(wantCfg); err != nil {
		t.Fatalf("expected initialized config at %q: %v", wantCfg, err)
	}

	// Second init without --force refuses to overwrite.
	code, stdout, stderr = runCLI(t, home, "init")
	if code != ExitRuntime {
		t.Fatalf("second init exit=%d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "already exists") {
		t.Fatalf("stderr = %q", stderr)
	}

	// init --force --json overwrites cleanly.
	code, stdout, stderr = runCLI(t, home, "init", "--force", "--json")
	if code != ExitSuccess {
		t.Fatalf("init --force exit=%d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	if stderr != "" {
		t.Fatalf("expected empty stderr in JSON mode, got %q", stderr)
	}
	parsed := decodeSingleJSON(t, stdout)
	if parsed["overwritten"] != true || parsed["path"] != wantCfg {
		t.Fatalf("unexpected JSON: %v", parsed)
	}
}

func TestCLIListAndValidate(t *testing.T) {
	home := t.TempDir()
	destDir := filepath.Join(home, "Backups")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("zsh"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfgPath := filepath.Join(home, "kura.yaml")
	validCfg := `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  alpha:
    sources: ["~/.zshrc"]
  beta:
    sources: ["~/.zshrc"]
`
	if err := os.WriteFile(cfgPath, []byte(validCfg), 0o600); err != nil {
		t.Fatalf("WriteFile cfg: %v", err)
	}

	t.Run("list human and JSON", func(t *testing.T) {
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "list")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("list code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "alpha") || !strings.Contains(stdout, "beta") {
			t.Fatalf("stdout = %q", stdout)
		}

		code, stdout, stderr = runCLI(t, home, "-c", cfgPath, "--json", "list")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("list --json code=%d stderr=%q", code, stderr)
		}
		parsed := decodeSingleJSON(t, stdout)
		profs, ok := parsed["profiles"].([]any)
		if !ok || len(profs) != 2 {
			t.Fatalf("unexpected profiles JSON: %v", parsed)
		}
	})

	t.Run("validate valid config exits 0", func(t *testing.T) {
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "validate")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("validate code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "valid") {
			t.Fatalf("stdout = %q", stdout)
		}

		code, stdout, stderr = runCLI(t, home, "-c", cfgPath, "--json", "validate")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("validate --json code=%d stderr=%q", code, stderr)
		}
		parsed := decodeSingleJSON(t, stdout)
		if parsed["valid"] != true {
			t.Fatalf("unexpected valid JSON: %v", parsed)
		}
	})

	t.Run("validate schema/collision/self-containment exits 2", func(t *testing.T) {
		badPath := filepath.Join(home, "bad.yaml")
		if err := os.WriteFile(badPath, []byte("version: 1\nunknown_field: true\n"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		code, stdout, stderr := runCLI(t, home, "-c", badPath, "--json", "validate")
		if code != ExitUsage || stderr != "" {
			t.Fatalf("bad yaml code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		parsed := decodeSingleJSON(t, stdout)
		if parsed["exit_code"] != float64(ExitUsage) {
			t.Fatalf("unexpected JSON: %v", parsed)
		}

		selfContainPath := filepath.Join(home, "self.yaml")
		if err := os.MkdirAll(filepath.Join(home, "src"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(selfContainPath, []byte(`
version: 1
profiles:
  p:
    destination: "~/src/backups"
    sources: ["~/src"]
`), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		code, _, _ = runCLI(t, home, "-c", selfContainPath, "validate")
		if code != ExitUsage {
			t.Fatalf("self-containment validate exit=%d, want 2", code)
		}
	})

	t.Run("validate read-only destination exits 1", func(t *testing.T) {
		roDir := filepath.Join(home, "readonly-parent")
		if err := os.MkdirAll(roDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Chmod(roDir, 0o500); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(roDir, 0o755)
		})

		roCfg := filepath.Join(home, "ro.yaml")
		if err := os.WriteFile(roCfg, []byte(`
version: 1
profiles:
  p:
    destination: "~/readonly-parent/backups"
    sources: ["~/.zshrc"]
`), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		code, stdout, stderr := runCLI(t, home, "-c", roCfg, "--json", "validate")
		if code != ExitRuntime || stderr != "" {
			t.Fatalf("readonly validate code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		parsed := decodeSingleJSON(t, stdout)
		if parsed["valid"] != false {
			t.Fatalf("expected valid=false in JSON, got %v", parsed)
		}
	})

	t.Run("validate unmounted /Volumes destination exits 1", func(t *testing.T) {
		volCfg := filepath.Join(home, "vol.yaml")
		if err := os.WriteFile(volCfg, []byte(`
version: 1
profiles:
  work:
    destination: "/Volumes/KuraNonExistentVol999/backup"
    sources: ["~/.zshrc"]
`), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		code, stdout, stderr := runCLI(t, home, "-c", volCfg, "validate")
		if code != ExitRuntime {
			t.Fatalf("unmounted volume validate code=%d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "not mounted") {
			t.Fatalf("stderr = %q", stderr)
		}
	})
}

func TestCLIBackup(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte("Host *\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("export PATH\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfgPath := filepath.Join(home, "kura.yaml")
	if err := os.WriteFile(cfgPath, []byte(`
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    sources:
      - "~/.ssh"
      - "~/.zshrc"
  partial:
    sources:
      - "~/missing-a"
      - "~/missing-b"
      - "~/.zshrc"
`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	t.Run("dry-run writes nothing and emits valid JSON", func(t *testing.T) {
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "--json", "backup", "-p", "shell", "-n")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("dry-run code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if _, statErr := os.Stat(filepath.Join(home, "Backups")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected Backups not created during dry-run, statErr=%v", statErr)
		}
		parsed := decodeSingleJSON(t, stdout)
		if parsed["dry_run"] != true {
			t.Fatalf("expected dry_run=true, got %v", parsed)
		}
	})

	t.Run("real APFS backup verbose reports clonefile", func(t *testing.T) {
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "-v", "backup", "-p", "shell")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("backup code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "clonefile") {
			t.Fatalf("expected verbose output to contain clonefile, got %q", stdout)
		}
		gotBytes, err := os.ReadFile(filepath.Join(home, "Backups", ".ssh", "config"))
		if err != nil || string(gotBytes) != "Host *\n" {
			t.Fatalf("backed up file = %q, err=%v", gotBytes, err)
		}
	})

	t.Run("missing source exits 1 with single JSON document", func(t *testing.T) {
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "--json", "backup", "-p", "partial")
		if code != ExitRuntime || stderr != "" {
			t.Fatalf("partial code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		parsed := decodeSingleJSON(t, stdout)
		errs, ok := parsed["errors"].([]any)
		if !ok || len(errs) != 2 {
			t.Fatalf("expected 2 errors in JSON, got %v", parsed)
		}
	})

	t.Run("fail-fast sets aborted=true in JSON", func(t *testing.T) {
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "--json", "backup", "-p", "partial", "--fail-fast")
		if code != ExitRuntime || stderr != "" {
			t.Fatalf("fail-fast code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		parsed := decodeSingleJSON(t, stdout)
		if parsed["aborted"] != true {
			t.Fatalf("expected aborted=true, got %v", parsed)
		}
	})

	t.Run("unknown profile exits 2", func(t *testing.T) {
		code, _, stderr := runCLI(t, home, "-c", cfgPath, "backup", "-p", "nope")
		if code != ExitUsage {
			t.Fatalf("unknown profile code=%d, want 2 (stderr=%q)", code, stderr)
		}
	})
}

func TestCLICompletionVersionAndUsageErrors(t *testing.T) {
	home := t.TempDir()

	for _, shell := range []string{"zsh", "bash", "fish"} {
		t.Run("completion_"+shell, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, home, "completion", shell)
			if code != ExitSuccess || stderr != "" {
				t.Fatalf("completion %s code=%d stderr=%q", shell, code, stderr)
			}
			if len(strings.TrimSpace(stdout)) == 0 {
				t.Fatalf("expected non-empty %s completion output", shell)
			}
		})
	}

	t.Run("completion invalid args exit 2", func(t *testing.T) {
		if code, _, _ := runCLI(t, home, "completion"); code != ExitUsage {
			t.Fatalf("missing arg completion exit=%d, want 2", code)
		}
		if code, _, _ := runCLI(t, home, "completion", "powershell"); code != ExitUsage {
			t.Fatalf("unsupported shell exit=%d, want 2", code)
		}
	})

	t.Run("version human and JSON", func(t *testing.T) {
		code, stdout, stderr := runCLI(t, home, "version")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("version code=%d stderr=%q", code, stderr)
		}
		for _, want := range []string{"0.1.0-test", "deadbeef", "2026-12-04", runtime.Version()} {
			if !strings.Contains(stdout, want) {
				t.Fatalf("version stdout %q missing %q", stdout, want)
			}
		}

		code, stdout, stderr = runCLI(t, home, "--json", "version")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("version --json code=%d stderr=%q", code, stderr)
		}
		parsed := decodeSingleJSON(t, stdout)
		if parsed["version"] != "0.1.0-test" || parsed["go_version"] != runtime.Version() {
			t.Fatalf("unexpected version JSON: %v", parsed)
		}
	})

	t.Run("unknown flag and unknown command exit 2", func(t *testing.T) {
		if code, _, _ := runCLI(t, home, "nope"); code != ExitUsage {
			t.Fatalf("unknown cmd exit=%d, want 2", code)
		}
		if code, _, _ := runCLI(t, home, "backup", "--bogus"); code != ExitUsage {
			t.Fatalf("unknown flag exit=%d, want 2", code)
		}
	})
}

func TestCLIDeleteExtraneous(t *testing.T) {
	home := t.TempDir()
	appDir := filepath.Join(home, ".config", "app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	keepFile := filepath.Join(appDir, "keep.conf")
	dropFile := filepath.Join(appDir, "drop.conf")
	logFile := filepath.Join(appDir, "debug.log")
	for _, f := range []string{keepFile, dropFile, logFile} {
		if err := os.WriteFile(f, []byte("data"), 0o644); err != nil {
			t.Fatalf("WriteFile(%q): %v", f, err)
		}
	}

	cfgPath := filepath.Join(home, "kura.yaml")
	writeCfg := func(content string) {
		t.Helper()
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile cfg: %v", err)
		}
	}

	writeCfg(`
version: 1
profiles:
  app:
    destination: "~/Backups"
    sources:
      - "~/.config/app"
`)

	// Initial backup copies all three files.
	if code, _, stderr := runCLI(t, home, "-c", cfgPath, "backup"); code != ExitSuccess {
		t.Fatalf("initial backup code=%d stderr=%q", code, stderr)
	}

	// Mutually exclusive flags exit 2.
	if code, _, _ := runCLI(t, home, "-c", cfgPath, "backup", "--delete", "--no-delete"); code != ExitUsage {
		t.Fatalf("--delete --no-delete exit=%d, want 2", code)
	}

	// Remove drop.conf and newly exclude *.log, plus enable delete_extraneous in config.
	if err := os.Remove(dropFile); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	writeCfg(`
version: 1
profiles:
  app:
    destination: "~/Backups"
    delete_extraneous: true
    exclude:
      - "**/*.log"
    sources:
      - "~/.config/app"
`)

	bakDrop := filepath.Join(home, "Backups", ".config", "app", "drop.conf")
	bakLog := filepath.Join(home, "Backups", ".config", "app", "debug.log")
	bakKeep := filepath.Join(home, "Backups", ".config", "app", "keep.conf")

	// Dry-run plans 2 deletions without removing files.
	code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "--json", "backup", "--dry-run")
	if code != ExitSuccess || stderr != "" {
		t.Fatalf("dry-run code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	dryJSON := decodeSingleJSON(t, stdout)
	dels, ok := dryJSON["deletions"].([]any)
	if !ok || len(dels) != 2 {
		t.Fatalf("expected 2 dry-run deletions in JSON, got %v", dryJSON)
	}
	if _, err := os.Stat(bakDrop); err != nil {
		t.Fatalf("dry-run should preserve %q: %v", bakDrop, err)
	}

	// --no-delete suppresses config delete_extraneous: true.
	code, stdout, stderr = runCLI(t, home, "-c", cfgPath, "--json", "backup", "--no-delete")
	if code != ExitSuccess || stderr != "" {
		t.Fatalf("--no-delete code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	if _, err := os.Stat(bakDrop); err != nil {
		t.Fatalf("--no-delete should preserve %q: %v", bakDrop, err)
	}

	// Switch config back to delete_extraneous: false and force deletion via --delete.
	writeCfg(`
version: 1
profiles:
  app:
    destination: "~/Backups"
    delete_extraneous: false
    exclude:
      - "**/*.log"
    sources:
      - "~/.config/app"
`)
	code, stdout, stderr = runCLI(t, home, "-c", cfgPath, "--json", "backup", "--delete")
	if code != ExitSuccess || stderr != "" {
		t.Fatalf("--delete code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	delJSON := decodeSingleJSON(t, stdout)
	totals, ok := delJSON["totals"].(map[string]any)
	if !ok || totals["deleted"] != float64(2) {
		t.Fatalf("expected totals.deleted=2 in JSON, got %v", delJSON)
	}
	if _, err := os.Stat(bakDrop); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %q deleted, err=%v", bakDrop, err)
	}
	if _, err := os.Stat(bakLog); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %q deleted, err=%v", bakLog, err)
	}
	if _, err := os.Stat(bakKeep); err != nil {
		t.Fatalf("expected %q kept, err=%v", bakKeep, err)
	}
}

func TestCLIBackupHooks(t *testing.T) {
	home := t.TempDir()
	srcFile := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(srcFile, []byte("export PATH=$PATH\n"), 0o644); err != nil {
		t.Fatalf("WriteFile src: %v", err)
	}

	destDir := filepath.Join(home, "Backups")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatalf("MkdirAll destDir: %v", err)
	}

	initGitCmd := exec.Command("git", "init", destDir)
	if out, err := initGitCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %q: %v (%s)", destDir, err, out)
	}

	cfgPath := filepath.Join(home, "kura.yaml")
	writeCfg := func(content string) {
		t.Helper()
		if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile cfg: %v", err)
		}
	}

	t.Run("end-to-end git hook, --dry-run, --no-hooks, and --json stdout purity", func(t *testing.T) {
		markerPath := filepath.Join(home, "hook.ran")
		gitHook := `git -c user.name=Kura -c user.email=kura@example.com add -A && git -c user.name=Kura -c user.email=kura@example.com commit --no-gpg-sign -m "backup" && echo "noisy stdout from hook" && echo "noisy stderr from hook" >&2`

		writeCfg(`
version: 1
defaults:
  destination: "~/Backups"
hooks:
  post_backup:
    - "touch ` + markerPath + ` && echo global-stdout"
profiles:
  shell:
    sources:
      - "~/.zshrc"
    hooks:
      post_backup:
        - '` + gitHook + `'
`)

		// 1. --dry-run emits [dry-run hook] lines without executing hooks.
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "backup", "--dry-run")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("dry-run code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if !strings.Contains(stdout, "[dry-run hook] (profile:shell)") || !strings.Contains(stdout, "[dry-run hook] (global)") {
			t.Fatalf("expected [dry-run hook] lines, got:\n%s", stdout)
		}
		if _, err := os.Stat(markerPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run must not execute hooks, marker stat=%v", err)
		}

		// 2. --no-hooks performs backup without running hooks.
		code, stdout, stderr = runCLI(t, home, "-c", cfgPath, "backup", "--no-hooks")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("--no-hooks code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if _, err := os.Stat(filepath.Join(destDir, ".zshrc")); err != nil {
			t.Fatalf("expected backed up .zshrc: %v", err)
		}
		if _, err := os.Stat(markerPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("--no-hooks must not execute hooks, marker stat=%v", err)
		}

		// 3. Real backup with --json runs hooks, creates git commit, and keeps stdout valid single JSON.
		code, stdout, stderr = runCLI(t, home, "-c", cfgPath, "--json", "backup")
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("json backup code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		if _, err := os.Stat(markerPath); err != nil {
			t.Fatalf("expected global hook marker %q: %v", markerPath, err)
		}

		revCmd := exec.Command("git", "-C", destDir, "rev-parse", "--verify", "HEAD")
		if out, err := revCmd.CombinedOutput(); err != nil {
			t.Fatalf("expected git commit created by post_backup hook: %v (%s)", err, out)
		}

		parsed := decodeSingleJSON(t, stdout)
		hooks, ok := parsed["hooks"].([]any)
		if !ok || len(hooks) != 2 {
			t.Fatalf("expected 2 hooks in JSON output, got %v", parsed)
		}
		h0, ok := hooks[0].(map[string]any)
		if !ok {
			t.Fatalf("hook[0] unexpected type: %T", hooks[0])
		}
		h0Stdout, _ := h0["stdout"].(string)
		if h0["status"] != "ok" || !strings.Contains(h0Stdout, "noisy stdout from hook") {
			t.Fatalf("unexpected profile hook JSON: %v", h0)
		}
		h1, ok := hooks[1].(map[string]any)
		if !ok {
			t.Fatalf("hook[1] unexpected type: %T", hooks[1])
		}
		h1Stdout, _ := h1["stdout"].(string)
		if h1["status"] != "ok" || h1["scope"] != "global" || !strings.Contains(h1Stdout, "global-stdout") {
			t.Fatalf("unexpected global hook JSON: %v", h1)
		}
	})

	t.Run("hook exit codes for warn, fail, and invalid defaults.hooks", func(t *testing.T) {
		// on_error: warn exits 0.
		writeCfg(`
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - command: "echo warn-out; exit 1"
          on_error: warn
`)
		code, _, stderr := runCLI(t, home, "-c", cfgPath, "backup")
		if code != ExitSuccess {
			t.Fatalf("warn hook exit=%d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(stderr, "warning (profile:shell)") {
			t.Fatalf("expected warning on stderr, got %q", stderr)
		}

		// on_error: fail profile hook exits 1.
		writeCfg(`
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - command: "exit 3"
          on_error: fail
`)
		code, _, stderr = runCLI(t, home, "-c", cfgPath, "backup")
		if code != ExitRuntime {
			t.Fatalf("fail profile hook exit=%d, want 1 (stderr=%q)", code, stderr)
		}

		// on_error: fail global hook exits 1 and reports failure in total.
		writeCfg(`
version: 1
defaults:
  destination: "~/Backups"
hooks:
  post_backup:
    - "exit 4"
profiles:
  shell:
    sources: ["~/.zshrc"]
`)
		code, stdout, stderr := runCLI(t, home, "-c", cfgPath, "backup")
		if code != ExitRuntime {
			t.Fatalf("fail global hook exit=%d, want 1 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "total (failed):") || !strings.Contains(stdout, "errors=1") {
			t.Fatalf("expected total (failed) and errors=1 in stdout, got %q", stdout)
		}
		if !strings.Contains(stderr, "error (global):") {
			t.Fatalf("expected error (global) on stderr, got %q", stderr)
		}

		// defaults.hooks exits 2.
		writeCfg(`
version: 1
defaults:
  destination: "~/Backups"
  hooks:
    post_backup:
      - "echo bad"
profiles:
  shell:
    sources: ["~/.zshrc"]
`)
		code, _, stderr = runCLI(t, home, "-c", cfgPath, "backup")
		if code != ExitUsage {
			t.Fatalf("defaults.hooks exit=%d, want 2 (stderr=%q)", code, stderr)
		}
	})

	t.Run("normalizes relative -c path in KURA_CONFIG_PATH for hooks", func(t *testing.T) {
		writeCfg(`
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - 'test -f "$KURA_CONFIG_PATH" && printf "%s" "$KURA_CONFIG_PATH"'
`)
		starter := loadStarter(t)
		t.Chdir(home)
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

		var stdoutBuf, stderrBuf bytes.Buffer
		code := Execute(context.Background(), []string{"-c", "./kura.yaml", "--json", "backup"}, AppOptions{
			Version:       "0.1.0-test",
			Commit:        "deadbeef",
			Date:          "2026-12-04",
			StarterConfig: starter,
			Stdout:        &stdoutBuf,
			Stderr:        &stderrBuf,
		})
		stdout := stdoutBuf.String()
		stderr := stderrBuf.String()
		if code != ExitSuccess || stderr != "" {
			t.Fatalf("relative -c backup code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		parsed := decodeSingleJSON(t, stdout)
		hooks, ok := parsed["hooks"].([]any)
		if !ok || len(hooks) != 1 {
			t.Fatalf("expected 1 hook in JSON output, got %v", parsed)
		}
		h0, ok := hooks[0].(map[string]any)
		if !ok {
			t.Fatalf("hook[0] unexpected type: %T", hooks[0])
		}
		gotCfgPath, _ := h0["stdout"].(string)
		wantAbsCfg, err := filepath.EvalSymlinks(cfgPath)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		gotEvalCfg, err := filepath.EvalSymlinks(gotCfgPath)
		if err != nil {
			t.Fatalf("EvalSymlinks(%q): %v", gotCfgPath, err)
		}
		if !filepath.IsAbs(gotCfgPath) || gotEvalCfg != wantAbsCfg {
			t.Fatalf("KURA_CONFIG_PATH = %q (resolved %q), want %q", gotCfgPath, gotEvalCfg, wantAbsCfg)
		}
	})

	t.Run("quiet canceled on_error fail hook prints error to stderr", func(t *testing.T) {
		startedFile := filepath.Join(destDir, "hook.started")
		_ = os.Remove(startedFile)

		writeCfg(`
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - command: "touch hook.started && sleep 30"
          on_error: fail
`)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		go func() {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(startedFile); err == nil {
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
		}()

		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		var stdout, stderr bytes.Buffer
		code := Execute(ctx, []string{"-c", cfgPath, "--quiet", "backup"}, AppOptions{
			Version:       "0.1.0-test",
			Commit:        "deadbeef",
			Date:          "2026-12-04",
			StarterConfig: loadStarter(t),
			Stdout:        &stdout,
			Stderr:        &stderr,
		})
		if code != ExitRuntime {
			t.Fatalf("canceled quiet backup exit=%d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), "error (shell):") || !strings.Contains(stderr.String(), "post-backup hook") {
			t.Fatalf("expected error diagnostic on stderr under --quiet, got %q", stderr.String())
		}
	})

	t.Run("preserves symlink components in KURA_CONFIG_PATH over decoy config", func(t *testing.T) {
		subTmp := t.TempDir()
		realSub := filepath.Join(subTmp, "real", "sub")
		if err := os.MkdirAll(realSub, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		realCfg := filepath.Join(subTmp, "real", "kura.yaml")
		decoyCfg := filepath.Join(subTmp, "kura.yaml")
		cfgBody := `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - 'printf "%s" "$KURA_CONFIG_PATH"'
`
		if err := os.WriteFile(realCfg, []byte(cfgBody), 0o600); err != nil {
			t.Fatalf("WriteFile realCfg: %v", err)
		}
		if err := os.WriteFile(decoyCfg, []byte("invalid: true\n"), 0o600); err != nil {
			t.Fatalf("WriteFile decoyCfg: %v", err)
		}
		if err := os.Symlink(realSub, filepath.Join(subTmp, "link")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		starter := loadStarter(t)
		t.Chdir(subTmp)
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

		var stdoutBuf, stderrBuf bytes.Buffer
		code := Execute(context.Background(), []string{"-c", "link/../kura.yaml", "--json", "backup"}, AppOptions{
			Version:       "0.1.0-test",
			Commit:        "deadbeef",
			Date:          "2026-12-04",
			StarterConfig: starter,
			Stdout:        &stdoutBuf,
			Stderr:        &stderrBuf,
		})
		if code != ExitSuccess || stderrBuf.Len() != 0 {
			t.Fatalf("symlink config backup code=%d stderr=%q stdout=%q", code, stderrBuf.String(), stdoutBuf.String())
		}

		parsed := decodeSingleJSON(t, stdoutBuf.String())
		hooks, ok := parsed["hooks"].([]any)
		if !ok || len(hooks) != 1 {
			t.Fatalf("expected 1 hook, got %v", parsed)
		}
		h0, ok := hooks[0].(map[string]any)
		if !ok {
			t.Fatalf("hook[0] unexpected type: %T", hooks[0])
		}
		gotCfg, _ := h0["stdout"].(string)
		gotEval, err := filepath.EvalSymlinks(gotCfg)
		if err != nil {
			t.Fatalf("EvalSymlinks(%q): %v", gotCfg, err)
		}
		wantEval, err := filepath.EvalSymlinks(realCfg)
		if err != nil {
			t.Fatalf("EvalSymlinks(%q): %v", realCfg, err)
		}
		if gotEval != wantEval {
			t.Fatalf("KURA_CONFIG_PATH resolved to %q, want %q", gotEval, wantEval)
		}
	})
}
