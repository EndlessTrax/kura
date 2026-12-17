package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/EndlessTrax/kura/internal/config"
)

func loadTestConfig(t *testing.T, home, yamlContent string) *config.ResolvedConfig {
	t.Helper()
	cfg, err := config.LoadFromReader(strings.NewReader(yamlContent), config.LoadOptions{
		ConfigPath: "test-config.yaml",
		HomeDir:    home,
	})
	if err != nil {
		t.Fatalf("LoadFromReader: %v", err)
	}
	return cfg
}

func makeUnreadableDir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("MkdirAll(%q): %v", path, err)
	}
	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatalf("Chmod(%q, 0000): %v", path, err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(path, 0o755)
	})
}

func TestPlannerUnknownProfileAndOrdering(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("z"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("g"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  zeta:
    sources: ["~/.zshrc"]
  alpha:
    sources: ["~/.gitconfig"]
`)

	planner := NewPlanner()
	ctx := context.Background()

	t.Run("unknown profile returns UsageError", func(t *testing.T) {
		_, err := planner.Plan(ctx, cfg, []string{"missing"})
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError, got %T (%v)", err, err)
		}
		if !strings.Contains(err.Error(), "unknown profile \"missing\"") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("nil config returns UsageError", func(t *testing.T) {
		_, err := planner.Plan(ctx, nil, nil)
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError, got %T (%v)", err, err)
		}
	})

	t.Run("deduplicates and sorts targeted profiles", func(t *testing.T) {
		plan, err := planner.Plan(ctx, cfg, []string{"zeta", "alpha", "zeta"})
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}
		if want := []string{"alpha", "zeta"}; !slices.Equal(plan.Profiles, want) {
			t.Fatalf("plan.Profiles = %v, want %v", plan.Profiles, want)
		}
		if len(plan.Operations) != 2 {
			t.Fatalf("len(plan.Operations) = %d, want 2", len(plan.Operations))
		}
		if plan.Operations[0].Profile != "alpha" || plan.Operations[1].Profile != "zeta" {
			t.Fatalf("operations not deterministically ordered: %+v", plan.Operations)
		}
	})
}

func TestPlannerSelfContainmentGuard(t *testing.T) {
	planner := NewPlanner()
	ctx := context.Background()

	t.Run("destination inside source rejected", func(t *testing.T) {
		home := t.TempDir()
		srcDir := filepath.Join(home, "MySrc")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/MySrc/backups"
    sources: ["~/MySrc"]
`)
		_, err := planner.Plan(ctx, cfg, nil)
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError, got %T (%v)", err, err)
		}
	})

	t.Run("mixed-case APFS self-containment rejected", func(t *testing.T) {
		home := t.TempDir()
		srcDir := filepath.Join(home, "MySrc")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/mysrc/backups"
    sources: ["~/MySrc"]
`)
		_, err := planner.Plan(ctx, cfg, nil)
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError on mixed-case APFS path, got %T (%v)", err, err)
		}
	})

	t.Run("equal source and destination rejected", func(t *testing.T) {
		home := t.TempDir()
		srcDir := filepath.Join(home, "vault")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/vault"
    sources: ["~/vault"]
`)
		_, err := planner.Plan(ctx, cfg, nil)
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError for equal source and destination, got %T (%v)", err, err)
		}
	})

	t.Run("follow-mode symlink targeting ancestor of destination rejected", func(t *testing.T) {
		home := t.TempDir()
		parentDir := filepath.Join(home, "workspace")
		destDir := filepath.Join(parentDir, "backups")
		srcRoot := filepath.Join(home, "src")
		if err := os.MkdirAll(destDir, 0o755); err != nil {
			t.Fatalf("MkdirAll dest: %v", err)
		}
		if err := os.MkdirAll(srcRoot, 0o755); err != nil {
			t.Fatalf("MkdirAll srcRoot: %v", err)
		}
		if err := os.Symlink(parentDir, filepath.Join(srcRoot, "escape")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    symlinks: follow
    destination: "~/workspace/backups"
    sources: ["~/src"]
`)
		_, err := planner.Plan(ctx, cfg, nil)
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError for followed symlink containing destination, got %T (%v)", err, err)
		}
	})
}

func TestPlannerExcludesAndEarlyPruning(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "proj")
	sshDir := filepath.Join(home, ".ssh")
	otherDir := filepath.Join(home, "other")

	for _, dir := range []string{
		proj,
		filepath.Join(proj, "node_modules", "pkg"),
		filepath.Join(proj, ".git", "objects"),
		sshDir,
		otherDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}

	// Unreadable subdirectories inside excluded trees must never be traversed.
	makeUnreadableDir(t, filepath.Join(proj, "node_modules", "locked"))
	makeUnreadableDir(t, filepath.Join(proj, ".git", "locked"))

	files := []string{
		filepath.Join(proj, "keep.txt"),
		filepath.Join(proj, ".DS_Store"),
		filepath.Join(proj, "._keep.txt"),
		filepath.Join(proj, ".Trashes"),
		filepath.Join(proj, "node_modules", "pkg", "index.js"),
		filepath.Join(proj, ".git", "objects", "obj"),
		filepath.Join(sshDir, "config"),
		filepath.Join(sshDir, "known_hosts.old"),
		filepath.Join(otherDir, "known_hosts.old"),
	}
	for _, f := range files {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatalf("WriteFile(%q): %v", f, err)
		}
	}

	cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
  exclude:
    - "**/node_modules/**"
    - "**/.git/**"
profiles:
  shell:
    sources:
      - "~/proj"
      - path: "~/.ssh"
        exclude:
          - "**/known_hosts.old"
      - "~/other"
`)

	plan, err := NewPlanner().Plan(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("Plan unexpected error: %v", err)
	}
	if len(plan.Issues) != 0 {
		t.Fatalf("expected 0 issues (excluded subtrees should be pruned early), got %+v", plan.Issues)
	}

	var plannedFiles []string
	for _, op := range plan.Operations {
		if op.Kind == KindFile {
			plannedFiles = append(plannedFiles, op.SourcePath)
		}
	}

	wantFiles := []string{
		filepath.Join(proj, "keep.txt"),
		filepath.Join(sshDir, "config"),
		filepath.Join(otherDir, "known_hosts.old"),
	}
	if !slices.Equal(plannedFiles, wantFiles) {
		t.Fatalf("planned files = %v, want %v", plannedFiles, wantFiles)
	}
	if len(plan.Skipped) < 5 {
		t.Fatalf("expected skipped entries for defaults and excludes, got %+v", plan.Skipped)
	}
}

func TestPlannerSymlinkModesAndCycles(t *testing.T) {
	home := t.TempDir()
	realFile := filepath.Join(home, "real-secret.txt")
	if err := os.WriteFile(realFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	realTarget, err := filepath.EvalSymlinks(realFile)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	subDir := filepath.Join(home, "subtarget")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "inside.txt"), []byte("inside"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	t.Run("preserve emits KindSymlink without recursing", func(t *testing.T) {
		srcDir := filepath.Join(home, "preserve-src")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink(realFile, filepath.Join(srcDir, "file-link")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := os.Symlink(subDir, filepath.Join(srcDir, "dir-link")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := os.Symlink("./dangling-target", filepath.Join(srcDir, "dangling-link")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups-preserve"
    symlinks: preserve
    sources: ["~/preserve-src"]
`)
		plan, err := NewPlanner().Plan(context.Background(), cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}
		if len(plan.Issues) != 0 {
			t.Fatalf("unexpected issues in preserve mode: %+v", plan.Issues)
		}

		// Expect 1 dir (preserve-src) + 3 symlinks (dir-link not traversed).
		if len(plan.Operations) != 4 {
			t.Fatalf("len(Operations) = %d, want 4: %+v", len(plan.Operations), plan.Operations)
		}
		var symlinks int
		for _, op := range plan.Operations {
			if op.Kind == KindSymlink {
				symlinks++
			}
		}
		if symlinks != 3 {
			t.Fatalf("symlinks = %d, want 3", symlinks)
		}
	})

	t.Run("follow dereferences, detects cycles, allows diamond DAG, records dangling issue", func(t *testing.T) {
		followSrc := filepath.Join(home, "follow-src")
		dirA := filepath.Join(followSrc, "dirA")
		dirB := filepath.Join(followSrc, "dirB")
		shared := filepath.Join(home, "shared-dag")
		for _, d := range []string{dirA, dirB, shared} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(shared, "leaf.txt"), []byte("leaf"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(realFile, filepath.Join(followSrc, "file-link")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := os.Symlink(dirB, filepath.Join(dirA, "toB")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := os.Symlink(dirA, filepath.Join(dirB, "toA")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := os.Symlink(shared, filepath.Join(followSrc, "dag1")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := os.Symlink(shared, filepath.Join(followSrc, "dag2")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		if err := os.Symlink("./nonexistent", filepath.Join(followSrc, "broken")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups-follow"
    symlinks: follow
    sources: ["~/follow-src"]
`)
		plan, err := NewPlanner().Plan(context.Background(), cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}

		if len(plan.Issues) != 1 || !strings.HasSuffix(plan.Issues[0].SourcePath, "broken") {
			t.Fatalf("expected 1 PlanIssue for broken symlink, got %+v", plan.Issues)
		}

		var foundResolvedFile bool
		var dagLeaves int
		for _, op := range plan.Operations {
			if op.Kind == KindFile && op.SourcePath == realTarget {
				foundResolvedFile = true
			}
			if op.Kind == KindFile && strings.HasSuffix(op.DestPath, "leaf.txt") {
				dagLeaves++
			}
		}
		if !foundResolvedFile {
			t.Fatalf("expected resolved regular file target %q in operations", realTarget)
		}
		if dagLeaves != 2 {
			t.Fatalf("expected diamond DAG leaf copied at both destinations (2), got %d", dagLeaves)
		}

		var cycleSkips int
		for _, sk := range plan.Skipped {
			if sk.Reason == SkipSymlinkCycle {
				cycleSkips++
			}
		}
		if cycleSkips == 0 {
			t.Fatal("expected at least 1 SkipSymlinkCycle skip for dirA<->dirB cycle")
		}
	})
}

func TestPlannerSpecialFilesIssuesCollisionsAndSharedDefaults(t *testing.T) {
	t.Run("skips FIFO special file and records missing or unreadable source as PlanIssue", func(t *testing.T) {
		home := t.TempDir()
		srcDir := filepath.Join(home, "mixed")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "ok.txt"), []byte("ok"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		fifoPath := filepath.Join(srcDir, "pipe.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("Mkfifo: %v", err)
		}
		unreadable := filepath.Join(srcDir, "locked")
		makeUnreadableDir(t, unreadable)

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups"
    sources:
      - "~/mixed"
      - "~/does-not-exist"
`)
		plan, err := NewPlanner().Plan(context.Background(), cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}

		var specialCount int
		for _, sk := range plan.Skipped {
			if sk.Reason == SkipSpecialFile && sk.SourcePath == fifoPath {
				specialCount++
			}
		}
		if specialCount != 1 {
			t.Fatalf("expected 1 SkipSpecialFile for FIFO, got %+v", plan.Skipped)
		}
		if len(plan.Issues) != 2 {
			t.Fatalf("expected 2 PlanIssues (unreadable dir + missing source), got %+v", plan.Issues)
		}
	})

	t.Run("walk-time case-insensitive destination collision returns UsageError", func(t *testing.T) {
		home := t.TempDir()
		dirA := filepath.Join(home, "dirA")
		dirB := filepath.Join(home, "dirB")
		for _, d := range []string{filepath.Join(dirA, "sub"), dirB} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
		}
		if err := os.WriteFile(filepath.Join(dirA, "sub", "Config"), []byte("a"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dirB, "config"), []byte("b"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups"
    sources:
      - path: "~/dirA"
        dest: "merged"
      - path: "~/dirB"
        dest: "merged/sub"
`)
		_, err := NewPlanner().Plan(context.Background(), cfg, nil)
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError for walk-time collision, got %T (%v)", err, err)
		}
		if !strings.Contains(err.Error(), "destination collision") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("shared defaults sources across profiles deduplicate cleanly", func(t *testing.T) {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("g"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("z"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(home, ".zprofile"), []byte("zp"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
  sources:
    - "~/.gitconfig"
profiles:
  alpha:
    sources: ["~/.zshrc"]
  beta:
    sources: ["~/.zprofile"]
`)
		plan, err := NewPlanner().Plan(context.Background(), cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}
		if len(plan.Operations) != 3 {
			t.Fatalf("expected 3 deduplicated operations, got %d: %+v", len(plan.Operations), plan.Operations)
		}
	})
}

func TestPlannerDeleteExtraneous(t *testing.T) {
	ctx := context.Background()

	t.Run("discovers extraneous files, bottom-up dirs, symlinks, and newly excluded files", func(t *testing.T) {
		home := t.TempDir()
		cfgDir := filepath.Join(home, ".config")
		outsideDir := filepath.Join(home, "outside")
		destRoot := filepath.Join(home, "Backups")

		for _, d := range []string{
			filepath.Join(cfgDir, "sub"),
			outsideDir,
			filepath.Join(destRoot, ".git"),
			filepath.Join(destRoot, ".config", "sub"),
			filepath.Join(destRoot, ".config", "old-dir", "nested"),
		} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}

		if err := os.WriteFile(filepath.Join(cfgDir, "keep.txt"), []byte("k"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "sub", "keep2.txt"), []byte("k2"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "ignored.log"), []byte("log"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(outsideDir, "precious.txt"), []byte("precious"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(cfgDir, "link")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		// Pre-populate backup destination, including destination-root files and extraneous subtree entries.
		for _, f := range []string{
			filepath.Join(destRoot, ".git", "HEAD"),
			filepath.Join(destRoot, "README.md"),
			filepath.Join(destRoot, ".config", "keep.txt"),
			filepath.Join(destRoot, ".config", "sub", "keep2.txt"),
			filepath.Join(destRoot, ".config", "stale.txt"),
			filepath.Join(destRoot, ".config", "ignored.log"),
			filepath.Join(destRoot, ".config", "old-dir", "nested", "deep.txt"),
		} {
			if err := os.WriteFile(f, []byte("old"), 0o644); err != nil {
				t.Fatalf("WriteFile(%q): %v", f, err)
			}
		}
		if err := os.Symlink(outsideDir, filepath.Join(destRoot, ".config", "link")); err != nil {
			t.Fatalf("Symlink existing expected link: %v", err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(destRoot, ".config", "stale-link")); err != nil {
			t.Fatalf("Symlink stale-link: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  shell:
    destination: "~/Backups"
    delete_extraneous: true
    exclude:
      - "**/*.log"
    sources:
      - "~/.config"
`)

		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}
		if len(plan.Issues) != 0 {
			t.Fatalf("unexpected issues: %+v", plan.Issues)
		}

		gotPaths := make([]string, 0, len(plan.Deletions))
		for _, del := range plan.Deletions {
			if !del.FromConfig {
				t.Fatalf("expected FromConfig=true on %+v", del)
			}
			rel, relErr := filepath.Rel(destRoot, del.DestPath)
			if relErr != nil {
				t.Fatalf("Rel: %v", relErr)
			}
			gotPaths = append(gotPaths, filepath.ToSlash(rel))
		}

		wantPaths := []string{
			".config/ignored.log",
			".config/old-dir/nested/deep.txt",
			".config/old-dir/nested",
			".config/old-dir",
			".config/stale-link",
			".config/stale.txt",
		}
		if !slices.Equal(gotPaths, wantPaths) {
			t.Fatalf("Deletions = %v, want %v", gotPaths, wantPaths)
		}
	})

	t.Run("fail-closed skips deletions when source directory has PlanIssue", func(t *testing.T) {
		home := t.TempDir()
		sshDir := filepath.Join(home, ".ssh")
		locked := filepath.Join(sshDir, "locked")
		destSSH := filepath.Join(home, "Backups", ".ssh")
		destMissing := filepath.Join(home, "Backups", "gone-dir")
		for _, d := range []string{sshDir, destSSH, destMissing} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
		}
		if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte("c"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		makeUnreadableDir(t, locked)
		if err := os.WriteFile(filepath.Join(destSSH, "stale.txt"), []byte("stale"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destMissing, "keep-safe.txt"), []byte("keep"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups"
    delete_extraneous: true
    sources:
      - "~/.ssh"
      - "~/gone-dir"
`)
		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}
		if len(plan.Issues) != 2 {
			t.Fatalf("expected 2 issues, got %+v", plan.Issues)
		}
		if len(plan.Deletions) != 0 {
			t.Fatalf("expected 0 deletions when source has PlanIssues, got %+v", plan.Deletions)
		}
	})

	t.Run("cross-profile protected descendants preserved during single-profile plan", func(t *testing.T) {
		home := t.TempDir()
		cfgDir := filepath.Join(home, ".config")
		workDir := filepath.Join(home, "work")
		destSub := filepath.Join(home, "Backups", ".config", "sub")
		for _, d := range []string{cfgDir, workDir, destSub} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "main.conf"), []byte("m"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "secret.conf"), []byte("s"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destSub, "secret.conf"), []byte("s"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destSub, "junk.txt"), []byte("j"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(home, "Backups", ".config", "other.txt"), []byte("o"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    delete_extraneous: true
    exclude:
      - "**/sub/**"
    sources:
      - "~/.config"
  work:
    sources:
      - path: "~/work/secret.conf"
        dest: ".config/sub/secret.conf"
`)
		plan, err := NewPlanner().PlanWithOptions(ctx, cfg, PlanOptions{Profiles: []string{"shell"}})
		if err != nil {
			t.Fatalf("PlanWithOptions unexpected error: %v", err)
		}

		got := make([]string, 0, len(plan.Deletions))
		for _, del := range plan.Deletions {
			got = append(got, filepath.Base(del.DestPath))
		}
		slices.Sort(got)
		if want := []string{"junk.txt", "other.txt"}; !slices.Equal(got, want) {
			t.Fatalf("expected only junk.txt and other.txt deleted (protecting secret.conf and sub/), got %v", got)
		}
	})

	t.Run("single-file source plans no deletions and CLI DeleteMode overrides config", func(t *testing.T) {
		home := t.TempDir()
		dir := filepath.Join(home, "docs")
		destDir := filepath.Join(home, "Backups", "docs")
		for _, d := range []string{dir, destDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll: %v", err)
			}
		}
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("z"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(home, "Backups", "unrelated.txt"), []byte("u"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("k"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destDir, "extra.txt"), []byte("e"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups"
    delete_extraneous: false
    sources:
      - path: "~/.zshrc"
        delete_extraneous: true
      - "~/docs"
`)

		// Default DeleteModeConfig: file source won't touch Backups/unrelated.txt, dir has delete_extraneous=false.
		planCfg, err := NewPlanner().PlanWithOptions(ctx, cfg, PlanOptions{DeleteMode: DeleteModeConfig})
		if err != nil {
			t.Fatalf("Plan DeleteModeConfig: %v", err)
		}
		if len(planCfg.Deletions) != 0 {
			t.Fatalf("expected 0 deletions under DeleteModeConfig, got %+v", planCfg.Deletions)
		}

		// DeleteModeForce enables extraneous deletion for directory source (FromConfig=false).
		planForce, err := NewPlanner().PlanWithOptions(ctx, cfg, PlanOptions{DeleteMode: DeleteModeForce})
		if err != nil {
			t.Fatalf("Plan DeleteModeForce: %v", err)
		}
		if len(planForce.Deletions) != 1 || planForce.Deletions[0].DestPath != filepath.Join(destDir, "extra.txt") || planForce.Deletions[0].FromConfig {
			t.Fatalf("unexpected DeleteModeForce deletions: %+v", planForce.Deletions)
		}

		// DeleteModeDisable disables deletion even when config sets true.
		cfgEnabled := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups"
    delete_extraneous: true
    sources: ["~/docs"]
`)
		planDisabled, err := NewPlanner().PlanWithOptions(ctx, cfgEnabled, PlanOptions{DeleteMode: DeleteModeDisable})
		if err != nil {
			t.Fatalf("Plan DeleteModeDisable: %v", err)
		}
		if len(planDisabled.Deletions) != 0 {
			t.Fatalf("expected 0 deletions under DeleteModeDisable, got %+v", planDisabled.Deletions)
		}
	})

	t.Run("does not register destination root itself when source is home directory", func(t *testing.T) {
		home := t.TempDir()
		extDest := filepath.Join(t.TempDir(), "vault")
		if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("z"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(extDest, ".git"), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(extDest, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(extDest, "README.md"), []byte("readme"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		yamlCfg := `
version: 1
profiles:
  full:
    destination: "` + extDest + `"
    delete_extraneous: true
    sources:
      - "~"
`
		cfg := loadTestConfig(t, home, yamlCfg)
		plan, err := NewPlanner().PlanWithOptions(ctx, cfg, PlanOptions{DeleteMode: DeleteModeForce})
		if err != nil {
			t.Fatalf("PlanWithOptions unexpected error: %v", err)
		}
		if len(plan.Deletions) != 0 {
			t.Fatalf("expected 0 deletions at destination root for source ~, got %+v", plan.Deletions)
		}
	})

	t.Run("detects physical collision through symlinked destination ancestor even with deletion disabled", func(t *testing.T) {
		home := t.TempDir()
		dirA := filepath.Join(home, "dirA")
		dirB := filepath.Join(home, "dirB")
		destRoot := filepath.Join(home, "Backups")
		for _, d := range []string{filepath.Join(dirA, "sub"), dirB, filepath.Join(destRoot, "merged"), filepath.Join(destRoot, "other")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(dirA, "sub", "config"), []byte("a"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dirB, "config"), []byte("b"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(filepath.Join(destRoot, "other"), filepath.Join(destRoot, "merged", "sub")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups"
    delete_extraneous: false
    sources:
      - path: "~/dirA"
        dest: "merged"
      - path: "~/dirB"
        dest: "other"
`)
		_, err := NewPlanner().Plan(ctx, cfg, nil)
		var usageErr *UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("expected *UsageError for physical symlink ancestor collision, got %T (%v)", err, err)
		}
		if !strings.Contains(err.Error(), "destination collision") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("refuses to scan extraneous files through symlinked backup ancestor", func(t *testing.T) {
		home := t.TempDir()
		srcDir := filepath.Join(home, ".config", "app")
		outside := filepath.Join(home, "outside")
		outsideApp := filepath.Join(outside, "app")
		destRoot := filepath.Join(home, "Backups")
		for _, d := range []string{srcDir, outsideApp, destRoot} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(srcDir, "keep.conf"), []byte("keep"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		outsideSecret := filepath.Join(outsideApp, "outside-secret.txt")
		if err := os.WriteFile(outsideSecret, []byte("precious"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(destRoot, ".config")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
profiles:
  p:
    destination: "~/Backups"
    delete_extraneous: true
    sources:
      - "~/.config/app"
`)
		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}
		if len(plan.Deletions) != 0 {
			t.Fatalf("expected 0 deletions through symlinked backup ancestor, got %+v", plan.Deletions)
		}
		if len(plan.Issues) != 1 || !strings.Contains(plan.Issues[0].Err.Error(), "symlinked backup path") {
			t.Fatalf("expected 1 PlanIssue mentioning symlinked backup path, got %+v", plan.Issues)
		}
		if _, err := os.Stat(outsideSecret); err != nil {
			t.Fatalf("expected outside file untouched, err=%v", err)
		}
	})

	t.Run("suppresses shared managed root pruning when another profile hits PlanIssue", func(t *testing.T) {
		home := t.TempDir()
		cfgDir := filepath.Join(home, ".config")
		lockedDir := filepath.Join(cfgDir, "locked")
		otherDir := filepath.Join(home, "other")
		destCfg := filepath.Join(home, "Backups", ".config")
		destOther := filepath.Join(home, "Backups", "other")

		for _, d := range []string{cfgDir, otherDir, filepath.Join(destCfg, "locked"), destOther} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "keep.conf"), []byte("k"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(otherDir, "keep.txt"), []byte("k"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		makeUnreadableDir(t, lockedDir)

		for _, f := range []string{
			filepath.Join(destCfg, "locked", "old.txt"),
			filepath.Join(destCfg, "stale.txt"),
			filepath.Join(destOther, "extra.txt"),
		} {
			if err := os.WriteFile(f, []byte("old"), 0o644); err != nil {
				t.Fatalf("WriteFile(%q): %v", f, err)
			}
		}

		cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
  sources:
    - "~/.config"
profiles:
  alpha:
    delete_extraneous: true
    exclude:
      - "**/locked/**"
    sources:
      - "~/other"
  beta:
    delete_extraneous: false
`)
		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan unexpected error: %v", err)
		}
		if len(plan.Issues) != 1 {
			t.Fatalf("expected 1 PlanIssue from beta walking locked/, got %+v", plan.Issues)
		}
		if len(plan.Deletions) != 1 || plan.Deletions[0].DestPath != filepath.Join(destOther, "extra.txt") {
			t.Fatalf("expected only unrelated ~/other/extra.txt deleted (and ~/.config suppressed), got %+v", plan.Deletions)
		}
		if !slices.Contains(plan.SuppressedDeleteProfiles, "alpha") {
			t.Fatalf("expected SuppressedDeleteProfiles to include alpha, got %+v", plan.SuppressedDeleteProfiles)
		}
	})

	t.Run("preserves ancestors of absent protected destinations while pruning unowned children", func(t *testing.T) {
		home := t.TempDir()
		cfgDir := filepath.Join(home, ".config")
		workDir := filepath.Join(home, "work")
		destSub := filepath.Join(home, "Backups", ".config", "sub")
		destEmptyNested := filepath.Join(destSub, "empty_nested")

		for _, d := range []string{cfgDir, workDir, destEmptyNested} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "main.conf"), []byte("m"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "secret.conf"), []byte("s"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		// Notice destSub/secret.conf does NOT exist yet on disk.
		if err := os.WriteFile(filepath.Join(destSub, "junk.txt"), []byte("j"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    delete_extraneous: true
    exclude:
      - "**/sub/**"
    sources:
      - "~/.config"
  work:
    sources:
      - path: "~/work/secret.conf"
        dest: ".config/sub/secret.conf"
`)

		// Single-profile plan for shell must prune junk.txt & empty_nested, while keeping sub/.
		planShell, err := NewPlanner().PlanWithOptions(ctx, cfg, PlanOptions{Profiles: []string{"shell"}})
		if err != nil {
			t.Fatalf("PlanWithOptions(shell): %v", err)
		}
		got := make([]string, 0, len(planShell.Deletions))
		for _, del := range planShell.Deletions {
			got = append(got, filepath.Base(del.DestPath))
		}
		if want := []string{"empty_nested", "junk.txt"}; !slices.Equal(got, want) {
			t.Fatalf("single-profile deletions = %v, want %v (sub/ ancestor must remain protected)", got, want)
		}

		// Multi-profile plan must also retain sub/ so work can write secret.conf without ENOTEMPTY.
		planAll, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan(all): %v", err)
		}
		gotAll := make([]string, 0, len(planAll.Deletions))
		for _, del := range planAll.Deletions {
			gotAll = append(gotAll, filepath.Base(del.DestPath))
		}
		if want := []string{"empty_nested", "junk.txt"}; !slices.Equal(gotAll, want) {
			t.Fatalf("multi-profile deletions = %v, want %v (sub/ ancestor must remain protected)", gotAll, want)
		}
	})

	t.Run("protects physical target when untargeted profile writes through symlinked ancestor", func(t *testing.T) {
		home := t.TempDir()
		cfgDir := filepath.Join(home, ".config")
		workDir := filepath.Join(home, "work")
		destCfg := filepath.Join(home, "Backups", ".config")
		destActual := filepath.Join(destCfg, "actual")

		for _, d := range []string{cfgDir, workDir, destActual} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "main.conf"), []byte("m"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "secret.conf"), []byte("s"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destActual, "secret.conf"), []byte("s"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destActual, "junk.txt"), []byte("j"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(destActual, filepath.Join(destCfg, "shared")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  shell:
    delete_extraneous: true
    exclude:
      - "**/shared"
      - "**/actual/**"
    sources:
      - "~/.config"
  work:
    sources:
      - path: "~/work/secret.conf"
        dest: ".config/shared/secret.conf"
`)
		plan, err := NewPlanner().PlanWithOptions(ctx, cfg, PlanOptions{Profiles: []string{"shell"}})
		if err != nil {
			t.Fatalf("PlanWithOptions: %v", err)
		}
		got := make([]string, 0, len(plan.Deletions))
		for _, del := range plan.Deletions {
			got = append(got, filepath.Base(del.DestPath))
		}
		if want := []string{"junk.txt", "shared"}; !slices.Equal(got, want) {
			t.Fatalf("deletions = %v, want %v (actual/secret.conf and actual/ must remain protected)", got, want)
		}
	})

	t.Run("suppresses physical overlap pruning when another profile hits PlanIssue through symlink", func(t *testing.T) {
		home := t.TempDir()
		actualSrc := filepath.Join(home, ".config", "actual")
		destCfg := filepath.Join(home, "Backups", ".config")
		destActual := filepath.Join(destCfg, "actual")

		for _, d := range []string{actualSrc, destActual} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(actualSrc, "keep.conf"), []byte("k"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destActual, "stale.txt"), []byte("s"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(destActual, filepath.Join(destCfg, "shared")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}

		cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
profiles:
  alpha:
    delete_extraneous: true
    sources:
      - "~/.config/actual"
  beta:
    sources:
      - path: "~/missing-item"
        dest: ".config/shared/item"
`)
		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if len(plan.Issues) != 1 {
			t.Fatalf("expected 1 PlanIssue from beta, got %+v", plan.Issues)
		}
		if len(plan.Deletions) != 0 {
			t.Fatalf("expected 0 deletions for alpha when beta failed through shared symlink, got %+v", plan.Deletions)
		}
	})
}

func TestPlannerPopulatesHookMetadata(t *testing.T) {
	home := t.TempDir()
	zshrc := filepath.Join(home, ".zshrc")
	gitconfig := filepath.Join(home, ".gitconfig")
	for _, p := range []string{zshrc, gitconfig} {
		if err := os.WriteFile(p, []byte("ok"), 0o644); err != nil {
			t.Fatalf("WriteFile(%q): %v", p, err)
		}
	}

	cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups/default"
hooks:
  post_backup:
    - "echo global"
profiles:
  alpha:
    sources: ["~/.zshrc"]
    hooks:
      post_backup:
        - "echo alpha"
  beta:
    destination: "~/Backups/beta"
    sources: ["~/.gitconfig"]
    hooks:
      post_backup:
        - command: "echo beta"
          on_error: warn
`)

	planAll, err := NewPlanner().Plan(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("Plan(all): %v", err)
	}
	wantConfigPath, err := filepath.Abs("test-config.yaml")
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}
	if planAll.ConfigPath != wantConfigPath {
		t.Fatalf("ConfigPath = %q, want %q", planAll.ConfigPath, wantConfigPath)
	}
	if planAll.DefaultDestination != filepath.Join(home, "Backups", "default") {
		t.Fatalf("DefaultDestination = %q", planAll.DefaultDestination)
	}
	if len(planAll.GlobalHooks) != 1 || planAll.GlobalHooks[0].Command != "echo global" {
		t.Fatalf("unexpected GlobalHooks: %+v", planAll.GlobalHooks)
	}
	if len(planAll.ProfileHooks["alpha"]) != 1 || len(planAll.ProfileHooks["beta"]) != 1 {
		t.Fatalf("unexpected ProfileHooks: %+v", planAll.ProfileHooks)
	}
	if planAll.ProfileDestinations["beta"] != filepath.Join(home, "Backups", "beta") {
		t.Fatalf("ProfileDestinations[beta] = %q", planAll.ProfileDestinations["beta"])
	}

	planBeta, err := NewPlanner().PlanWithOptions(context.Background(), cfg, PlanOptions{Profiles: []string{"beta"}})
	if err != nil {
		t.Fatalf("PlanWithOptions(beta): %v", err)
	}
	if _, hasAlpha := planBeta.ProfileHooks["alpha"]; hasAlpha {
		t.Fatalf("expected untargeted profile alpha hooks to be omitted: %+v", planBeta.ProfileHooks)
	}
	if len(planBeta.ProfileHooks["beta"]) != 1 || len(planBeta.GlobalHooks) != 1 {
		t.Fatalf("expected beta profile hook and global hook, got profile=%+v global=%+v", planBeta.ProfileHooks, planBeta.GlobalHooks)
	}
}

func TestPlannerTracksDependentProfilesOnDeduplicatedEntries(t *testing.T) {
	home := t.TempDir()
	sharedDir := filepath.Join(home, ".config", "shared")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sharedDir, "app.conf"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	staleFile := filepath.Join(home, "Backups", ".config", "shared", "stale.conf")
	if err := os.MkdirAll(filepath.Dir(staleFile), 0o755); err != nil {
		t.Fatalf("MkdirAll dest: %v", err)
	}
	if err := os.WriteFile(staleFile, []byte("stale"), 0o644); err != nil {
		t.Fatalf("WriteFile stale: %v", err)
	}

	cfg := loadTestConfig(t, home, `
version: 1
defaults:
  destination: "~/Backups"
  delete_extraneous: true
  sources:
    - "~/.config/shared"
profiles:
  alpha: {}
  beta: {}
`)

	plan, err := NewPlanner().Plan(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Operations) != 2 {
		t.Fatalf("expected 2 deduplicated operations (dir + file), got %+v", plan.Operations)
	}
	for _, op := range plan.Operations {
		if op.Profile != "alpha" || !slices.Equal(op.DependentProfiles, []string{"beta"}) {
			t.Fatalf("expected op owned by alpha with DependentProfiles=[beta], got %+v", op)
		}
	}
	if len(plan.Deletions) != 1 {
		t.Fatalf("expected 1 deduplicated deletion, got %+v", plan.Deletions)
	}
	if plan.Deletions[0].Profile != "alpha" || !slices.Equal(plan.Deletions[0].DependentProfiles, []string{"beta"}) {
		t.Fatalf("expected deletion owned by alpha with DependentProfiles=[beta], got %+v", plan.Deletions[0])
	}
}

func TestPlannerPreservesSymlinkComponentsInConfigPath(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	realSub := filepath.Join(tmp, "real", "sub")
	for _, d := range []string{home, realSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte("zsh"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	realCfg := filepath.Join(tmp, "real", "config.yaml")
	decoyCfg := filepath.Join(tmp, "config.yaml")
	cfgYAML := "version: 1\ndefaults:\n  destination: \"~/Backups\"\nprofiles:\n  shell:\n    sources: [\"~/.zshrc\"]\n"
	if err := os.WriteFile(realCfg, []byte(cfgYAML), 0o600); err != nil {
		t.Fatalf("WriteFile realCfg: %v", err)
	}
	if err := os.WriteFile(decoyCfg, []byte("invalid: true\n"), 0o600); err != nil {
		t.Fatalf("WriteFile decoyCfg: %v", err)
	}
	linkPath := filepath.Join(tmp, "link")
	if err := os.Symlink(realSub, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	t.Chdir(tmp)
	relThroughSymlink := "link" + string(filepath.Separator) + ".." + string(filepath.Separator) + "config.yaml"
	cfg, err := config.Load(relThroughSymlink)
	if err != nil {
		t.Fatalf("config.Load(%q): %v", relThroughSymlink, err)
	}

	plan, err := NewPlanner().Plan(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if !strings.Contains(plan.ConfigPath, relThroughSymlink) {
		t.Fatalf("expected symlink traversal components preserved in plan.ConfigPath, got %q", plan.ConfigPath)
	}
	gotEval, err := filepath.EvalSymlinks(plan.ConfigPath)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", plan.ConfigPath, err)
	}
	wantEval, err := filepath.EvalSymlinks(realCfg)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", realCfg, err)
	}
	if gotEval != wantEval {
		t.Fatalf("resolved ConfigPath = %q, want %q (not decoy %q)", gotEval, wantEval, decoyCfg)
	}
}
