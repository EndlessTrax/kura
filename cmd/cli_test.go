package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
