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
