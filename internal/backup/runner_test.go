package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/EndlessTrax/kura/internal/config"
	"github.com/EndlessTrax/kura/internal/fsutil"
)

type mockCall struct {
	kind string
	src  string
	dst  string
}

type mockCopier struct {
	calls     []mockCall
	onFile    func(ctx context.Context, src, dst string) (fsutil.CopyMethod, error)
	onSymlink func(ctx context.Context, src, dst string) error
}

func (m *mockCopier) CopyFile(ctx context.Context, src, dst string) (fsutil.CopyMethod, error) {
	m.calls = append(m.calls, mockCall{kind: "file", src: src, dst: dst})
	if m.onFile != nil {
		return m.onFile(ctx, src, dst)
	}
	return fsutil.CopyMethodClonefile, nil
}

func (m *mockCopier) CopySymlink(ctx context.Context, src, dst string) error {
	m.calls = append(m.calls, mockCall{kind: "symlink", src: src, dst: dst})
	if m.onSymlink != nil {
		return m.onSymlink(ctx, src, dst)
	}
	return nil
}

func TestRunnerDryRunPerformsZeroWrites(t *testing.T) {
	home := t.TempDir()
	destRoot := filepath.Join(home, "Backups")

	plan := &Plan{
		Profiles: []string{"shell"},
		Operations: []Operation{
			{Profile: "shell", SourcePath: filepath.Join(home, ".ssh"), DestPath: filepath.Join(destRoot, ".ssh"), Kind: KindDir, Mode: 0o700},
			{Profile: "shell", SourcePath: filepath.Join(home, ".ssh", "config"), DestPath: filepath.Join(destRoot, ".ssh", "config"), Kind: KindFile, Mode: 0o600},
			{Profile: "shell", SourcePath: filepath.Join(home, ".zshrc"), DestPath: filepath.Join(destRoot, ".zshrc"), Kind: KindSymlink, Mode: 0o777},
		},
		Skipped: []SkippedEntry{
			{Profile: "shell", SourcePath: filepath.Join(home, ".DS_Store"), Reason: SkipExcluded},
		},
	}

	copier := &mockCopier{}
	summary, err := NewRunner().Run(context.Background(), plan, copier, RunOptions{DryRun: true})
	if err != nil {
		t.Fatalf("Run DryRun unexpected error: %v", err)
	}
	if !summary.DryRun {
		t.Fatal("expected summary.DryRun=true")
	}
	if len(copier.calls) != 0 {
		t.Fatalf("expected 0 copier calls during DryRun, got %d", len(copier.calls))
	}
	if _, statErr := os.Stat(destRoot); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected destination root not to exist during DryRun, stat err=%v", statErr)
	}
	if len(summary.Results) != 3 {
		t.Fatalf("len(summary.Results) = %d, want 3", len(summary.Results))
	}
	for _, res := range summary.Results {
		if !res.DryRun {
			t.Fatalf("expected DryRun=true on result %+v", res)
		}
	}
	if len(summary.Profiles) != 1 || summary.Profiles[0].Planned != 3 || summary.Profiles[0].Skipped != 1 {
		t.Fatalf("unexpected dry-run profile summary: %+v", summary.Profiles)
	}

	t.Run("DryRun still returns RuntimeError when PlanIssues exist", func(t *testing.T) {
		planWithIssue := &Plan{
			Profiles:   []string{"shell"},
			Operations: plan.Operations,
			Issues: []PlanIssue{
				{Profile: "shell", SourcePath: filepath.Join(home, "missing"), Err: os.ErrNotExist},
			},
		}
		summaryIssue, err := NewRunner().Run(context.Background(), planWithIssue, nil, RunOptions{DryRun: true})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", err, err)
		}
		if len(summaryIssue.Errors) != 1 || summaryIssue.Profiles[0].Errors != 1 {
			t.Fatalf("unexpected error summary: %+v", summaryIssue)
		}
	})
}

func TestRunnerMetricsFailFastAndCancellation(t *testing.T) {
	t.Run("aggregates counts across clonefile, stream, symlink, dirs, and errors", func(t *testing.T) {
		tmp := t.TempDir()
		plan := &Plan{
			Profiles: []string{"alpha", "beta"},
			Operations: []Operation{
				{Profile: "alpha", SourcePath: "/src/dir", DestPath: filepath.Join(tmp, "alpha", "dir"), Kind: KindDir, Mode: 0o700},
				{Profile: "alpha", SourcePath: "/src/cloned", DestPath: filepath.Join(tmp, "alpha", "cloned"), Kind: KindFile},
				{Profile: "alpha", SourcePath: "/src/streamed", DestPath: filepath.Join(tmp, "alpha", "streamed"), Kind: KindFile},
				{Profile: "alpha", SourcePath: "/src/link", DestPath: filepath.Join(tmp, "alpha", "link"), Kind: KindSymlink},
				{Profile: "beta", SourcePath: "/src/fail1", DestPath: filepath.Join(tmp, "beta", "fail1"), Kind: KindFile},
				{Profile: "beta", SourcePath: "/src/ok2", DestPath: filepath.Join(tmp, "beta", "ok2"), Kind: KindFile},
			},
			Skipped: []SkippedEntry{
				{Profile: "alpha", SourcePath: "/src/.DS_Store", Reason: SkipExcluded},
			},
		}

		copier := &mockCopier{
			onFile: func(_ context.Context, src, _ string) (fsutil.CopyMethod, error) {
				switch src {
				case "/src/streamed":
					return fsutil.CopyMethodStream, nil
				case "/src/fail1":
					return "", errors.New("disk write error")
				default:
					return fsutil.CopyMethodClonefile, nil
				}
			},
		}

		summary, err := NewRunner().Run(context.Background(), plan, copier, RunOptions{FailFast: false})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) || rtErr.Count != 1 {
			t.Fatalf("expected *RuntimeError(Count=1), got %T (%v)", err, err)
		}
		if summary.Aborted {
			t.Fatal("expected Aborted=false when FailFast=false")
		}
		if len(copier.calls) != 5 {
			t.Fatalf("expected all 5 file/symlink ops attempted, got %d", len(copier.calls))
		}

		alpha := summary.Profiles[0]
		if alpha.Profile != "alpha" || alpha.Planned != 4 || alpha.Copied != 2 || alpha.Cloned != 1 ||
			alpha.Streamed != 1 || alpha.Symlinks != 1 || alpha.Dirs != 1 || alpha.Skipped != 1 || alpha.Errors != 0 {
			t.Fatalf("unexpected alpha summary: %+v", alpha)
		}

		beta := summary.Profiles[1]
		if beta.Profile != "beta" || beta.Planned != 2 || beta.Copied != 1 || beta.Errors != 1 {
			t.Fatalf("unexpected beta summary: %+v", beta)
		}
	})

	t.Run("FailFast aborts on PlanIssue before executing operations", func(t *testing.T) {
		tmp := t.TempDir()
		plan := &Plan{
			Profiles: []string{"shell"},
			Issues: []PlanIssue{
				{Profile: "shell", SourcePath: "/missing", Err: os.ErrNotExist},
			},
			Operations: []Operation{
				{Profile: "shell", SourcePath: "/src/file", DestPath: filepath.Join(tmp, "file"), Kind: KindFile},
			},
		}
		copier := &mockCopier{}
		summary, err := NewRunner().Run(context.Background(), plan, copier, RunOptions{FailFast: true})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", err, err)
		}
		if !summary.Aborted {
			t.Fatal("expected summary.Aborted=true")
		}
		if len(copier.calls) != 0 {
			t.Fatalf("expected 0 copier calls after FailFast PlanIssue, got %d", len(copier.calls))
		}
	})

	t.Run("FailFast aborts on first operation failure", func(t *testing.T) {
		tmp := t.TempDir()
		plan := &Plan{
			Profiles: []string{"shell"},
			Operations: []Operation{
				{Profile: "shell", SourcePath: "/src/f1", DestPath: filepath.Join(tmp, "f1"), Kind: KindFile},
				{Profile: "shell", SourcePath: "/src/f2", DestPath: filepath.Join(tmp, "f2"), Kind: KindFile},
			},
		}
		copier := &mockCopier{
			onFile: func(_ context.Context, _, _ string) (fsutil.CopyMethod, error) {
				return "", errors.New("boom")
			},
		}
		summary, err := NewRunner().Run(context.Background(), plan, copier, RunOptions{FailFast: true})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", err, err)
		}
		if !summary.Aborted || len(copier.calls) != 1 {
			t.Fatalf("expected Aborted=true and 1 call, got Aborted=%v calls=%d", summary.Aborted, len(copier.calls))
		}
	})

	t.Run("context cancellation returns context.Canceled", func(t *testing.T) {
		tmp := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		plan := &Plan{
			Profiles: []string{"shell"},
			Operations: []Operation{
				{Profile: "shell", SourcePath: "/src/f1", DestPath: filepath.Join(tmp, "f1"), Kind: KindFile},
				{Profile: "shell", SourcePath: "/src/f2", DestPath: filepath.Join(tmp, "f2"), Kind: KindFile},
			},
		}
		copier := &mockCopier{
			onFile: func(_ context.Context, _, _ string) (fsutil.CopyMethod, error) {
				cancel()
				return fsutil.CopyMethodClonefile, nil
			},
		}
		summary, err := NewRunner().Run(ctx, plan, copier, RunOptions{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if !summary.Aborted || len(copier.calls) != 1 {
			t.Fatalf("expected Aborted=true and 1 call, got Aborted=%v calls=%d", summary.Aborted, len(copier.calls))
		}
	})
}

func TestPlannerAndRunnerEndToEndAPFS(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	emptyDir := filepath.Join(home, ".config", "empty-sub")
	projDir := filepath.Join(home, "proj")
	targetFile := filepath.Join(home, "shared.txt")

	for _, d := range []string{
		sshDir,
		emptyDir,
		filepath.Join(projDir, "node_modules"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", d, err)
		}
	}
	if err := os.Chmod(sshDir, 0o700); err != nil {
		t.Fatalf("Chmod sshDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "id_ed25519"), []byte("PRIVATE-KEY"), 0o600); err != nil {
		t.Fatalf("WriteFile key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".DS_Store"), []byte("junk"), 0o644); err != nil {
		t.Fatalf("WriteFile .DS_Store: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "node_modules", "ignored.js"), []byte("ignored"), 0o644); err != nil {
		t.Fatalf("WriteFile ignored.js: %v", err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ".DS_Store"), []byte("junk"), 0o644); err != nil {
		t.Fatalf("WriteFile proj .DS_Store: %v", err)
	}
	if err := os.WriteFile(targetFile, []byte("followed-content"), 0o644); err != nil {
		t.Fatalf("WriteFile shared.txt: %v", err)
	}
	if err := os.Symlink(targetFile, filepath.Join(projDir, "link.txt")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(projDir, "events.fifo"), 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}

	cfg, err := config.LoadFromReader(strings.NewReader(`
version: 1
defaults:
  destination: "~/Backups"
  exclude:
    - "**/node_modules/**"
profiles:
  preserve-prof:
    symlinks: preserve
    sources:
      - "~/.ssh"
      - "~/.config/empty-sub"
      - "~/proj"
  follow-prof:
    destination: "~/BackupsFollow"
    symlinks: follow
    sources:
      - "~/proj/link.txt"
`), config.LoadOptions{ConfigPath: "e2e.yaml", HomeDir: home})
	if err != nil {
		t.Fatalf("LoadFromReader: %v", err)
	}

	ctx := context.Background()
	plan, err := NewPlanner().Plan(ctx, cfg, nil)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan.Issues) != 0 {
		t.Fatalf("unexpected PlanIssues: %+v", plan.Issues)
	}

	summary, err := NewRunner().Run(ctx, plan, fsutil.NewDarwinCopier(), RunOptions{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if summary.HasErrors() {
		t.Fatalf("unexpected Summary errors: %+v", summary.Errors)
	}

	// Verify 0700 directory and 0600 key preserved.
	dstSSH := filepath.Join(home, "Backups", ".ssh")
	sshInfo, err := os.Lstat(dstSSH)
	if err != nil {
		t.Fatalf("Lstat(dstSSH): %v", err)
	}
	if sshInfo.Mode().Perm() != 0o700 {
		t.Fatalf("dstSSH mode = %#o, want 0700", sshInfo.Mode().Perm())
	}
	dstKey := filepath.Join(dstSSH, "id_ed25519")
	keyBytes, err := os.ReadFile(dstKey)
	if err != nil {
		t.Fatalf("ReadFile(dstKey): %v", err)
	}
	if string(keyBytes) != "PRIVATE-KEY" {
		t.Fatalf("dstKey content = %q", keyBytes)
	}
	keyInfo, err := os.Lstat(dstKey)
	if err != nil {
		t.Fatalf("Lstat(dstKey): %v", err)
	}
	if keyInfo.Mode().Perm() != 0o600 {
		t.Fatalf("dstKey mode = %#o, want 0600", keyInfo.Mode().Perm())
	}

	// Verify empty subdir created.
	emptyInfo, err := os.Lstat(filepath.Join(home, "Backups", ".config", "empty-sub"))
	if err != nil || !emptyInfo.IsDir() {
		t.Fatalf("expected empty-sub directory created, err=%v", err)
	}

	// Verify symlink preserved in preserve-prof and followed as regular file in follow-prof.
	dstLink := filepath.Join(home, "Backups", "proj", "link.txt")
	linkInfo, err := os.Lstat(dstLink)
	if err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink at %q, info=%v err=%v", dstLink, linkInfo, err)
	}

	dstFollowed := filepath.Join(home, "BackupsFollow", "proj", "link.txt")
	followedInfo, err := os.Lstat(dstFollowed)
	if err != nil || !followedInfo.Mode().IsRegular() {
		t.Fatalf("expected regular copied file at %q, info=%v err=%v", dstFollowed, followedInfo, err)
	}
	followedBytes, err := os.ReadFile(dstFollowed)
	if err != nil || string(followedBytes) != "followed-content" {
		t.Fatalf("followed file content = %q, err=%v", followedBytes, err)
	}

	// Verify excluded and FIFO entries were not copied.
	for _, absent := range []string{
		filepath.Join(home, "Backups", "proj", ".DS_Store"),
		filepath.Join(home, "Backups", "proj", "node_modules"),
		filepath.Join(home, "Backups", "proj", "events.fifo"),
	} {
		if _, statErr := os.Lstat(absent); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %q to be absent, statErr=%v", absent, statErr)
		}
	}

	// Verify Cloned > 0 across the run.
	var totalCloned int
	for _, ps := range summary.Profiles {
		totalCloned += ps.Cloned
	}
	if totalCloned == 0 {
		t.Fatalf("expected Cloned > 0 on APFS, got %+v", summary.Profiles)
	}
}

func TestRunnerDeleteExtraneous(t *testing.T) {
	ctx := context.Background()

	t.Run("deletes extraneous files, symlinks, and read-only nested dirs", func(t *testing.T) {
		home := t.TempDir()
		srcDir := filepath.Join(home, "cfg_dir")
		outside := filepath.Join(home, "outside")
		dstDir := filepath.Join(home, "Backups", "cfg_dir")
		staleSub := filepath.Join(dstDir, "stale_dir")

		for _, d := range []string{srcDir, outside, staleSub} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(srcDir, "keep.txt"), []byte("keep"), 0o400); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(outside, "keep_outside.txt"), []byte("safe"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, "keep.txt"), []byte("keep"), 0o400); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, "stale_ro.txt"), []byte("stale"), 0o400); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(staleSub, "leaf.txt"), []byte("leaf"), 0o400); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(outside, filepath.Join(dstDir, "stale_link")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		// Make stale_dir read-only (0555) so removeExtraneous exercises parent u+w fallback.
		if err := os.Chmod(staleSub, 0o555); err != nil {
			t.Fatalf("Chmod staleSub: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(staleSub, 0o755) })

		cfg, err := config.LoadFromReader(strings.NewReader(`
version: 1
profiles:
  p:
    destination: "~/Backups"
    delete_extraneous: true
    sources: ["~/cfg_dir"]
`), config.LoadOptions{ConfigPath: "del.yaml", HomeDir: home})
		if err != nil {
			t.Fatalf("LoadFromReader: %v", err)
		}

		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if len(plan.Deletions) != 4 {
			t.Fatalf("expected 4 planned deletions, got %+v", plan.Deletions)
		}

		// Dry-run removes nothing.
		drySummary, err := NewRunner().Run(ctx, plan, nil, RunOptions{DryRun: true})
		if err != nil {
			t.Fatalf("DryRun: %v", err)
		}
		if len(drySummary.DeleteResults) != 4 || drySummary.Profiles[0].PlannedDeletes != 4 || drySummary.Profiles[0].Deleted != 0 {
			t.Fatalf("unexpected dry-run delete summary: %+v", drySummary)
		}
		if _, statErr := os.Lstat(filepath.Join(dstDir, "stale_ro.txt")); statErr != nil {
			t.Fatalf("dry-run should not remove files, err=%v", statErr)
		}

		// Real run deletes all 4 extraneous items.
		summary, err := NewRunner().Run(ctx, plan, fsutil.NewDarwinCopier(), RunOptions{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if summary.Profiles[0].Deleted != 4 || len(summary.DeleteResults) != 4 {
			t.Fatalf("expected 4 deletions, got profile=%+v results=%+v", summary.Profiles[0], summary.DeleteResults)
		}

		for _, removed := range []string{
			filepath.Join(dstDir, "stale_ro.txt"),
			staleSub,
			filepath.Join(dstDir, "stale_link"),
		} {
			if _, statErr := os.Lstat(removed); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected %q removed, statErr=%v", removed, statErr)
			}
		}
		if _, statErr := os.Stat(filepath.Join(outside, "keep_outside.txt")); statErr != nil {
			t.Fatalf("external symlink target should be untouched, err=%v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(dstDir, "keep.txt")); statErr != nil {
			t.Fatalf("keep.txt should remain intact, err=%v", statErr)
		}
	})

	t.Run("removeExtraneous restores mode and sticky bit on retained read-only parent", func(t *testing.T) {
		destRoot := t.TempDir()
		dir := filepath.Join(destRoot, "ro-parent")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		target := filepath.Join(dir, "stale.txt")
		if err := os.WriteFile(target, []byte("x"), 0o400); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		wantMode := fs.FileMode(0o500) | fs.ModeSticky
		if err := os.Chmod(dir, wantMode); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		removed, err := removeExtraneous(DeleteOperation{
			Profile:  "p",
			DestRoot: destRoot,
			DestPath: target,
			Kind:     KindFile,
		})
		if err != nil || !removed {
			t.Fatalf("removeExtraneous = (%v, %v), want (true, nil)", removed, err)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatalf("Lstat: %v", err)
		}
		gotMode := info.Mode() & chmodModeMask
		if gotMode != wantMode {
			t.Fatalf("parent mode = %v (%#o), want %v (%#o)", gotMode, gotMode, wantMode, wantMode)
		}
	})

	t.Run("removeExtraneous refuses deletion through symlinked ancestor or outside DestRoot", func(t *testing.T) {
		destRoot := t.TempDir()
		outside := t.TempDir()
		outsideSub := filepath.Join(outside, "sub")
		if err := os.MkdirAll(outsideSub, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		outsideTarget := filepath.Join(outsideSub, "precious.txt")
		if err := os.WriteFile(outsideTarget, []byte("safe"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(outsideSub, filepath.Join(destRoot, "escape")); err != nil {
			t.Fatalf("Symlink external: %v", err)
		}

		insideReal := filepath.Join(destRoot, "real")
		if err := os.MkdirAll(insideReal, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		insideTarget := filepath.Join(insideReal, "keep.txt")
		if err := os.WriteFile(insideTarget, []byte("keep"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Symlink(insideReal, filepath.Join(destRoot, "alias")); err != nil {
			t.Fatalf("Symlink internal: %v", err)
		}

		for _, tc := range []struct {
			name string
			del  DeleteOperation
			want string
		}{
			{
				name: "external symlink ancestor",
				del:  DeleteOperation{Profile: "p", DestRoot: destRoot, DestPath: filepath.Join(destRoot, "escape", "precious.txt"), Kind: KindFile},
				want: "symlinked backup ancestor",
			},
			{
				name: "internal symlink ancestor",
				del:  DeleteOperation{Profile: "p", DestRoot: destRoot, DestPath: filepath.Join(destRoot, "alias", "keep.txt"), Kind: KindFile},
				want: "symlinked backup ancestor",
			},
			{
				name: "target equals DestRoot",
				del:  DeleteOperation{Profile: "p", DestRoot: destRoot, DestPath: destRoot, Kind: KindDir},
				want: "outside destination root",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				removed, err := removeExtraneous(tc.del)
				if removed || err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("removeExtraneous = (%v, %v), want false and error containing %q", removed, err, tc.want)
				}
			})
		}

		if _, err := os.Stat(outsideTarget); err != nil {
			t.Fatalf("outsideTarget should remain untouched: %v", err)
		}
		if _, err := os.Stat(insideTarget); err != nil {
			t.Fatalf("insideTarget should remain untouched: %v", err)
		}
	})

	t.Run("removeExtraneousWithChmod propagates permission restoration errors", func(t *testing.T) {
		destRoot := t.TempDir()
		dir := filepath.Join(destRoot, "ro-parent")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		target := filepath.Join(dir, "stale.txt")
		if err := os.WriteFile(target, []byte("x"), 0o400); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		// Case 1: removal succeeds, but restoring original 0500 mode fails -> returns removed=true and restore error.
		calls := 0
		removed, err := removeExtraneousWithChmod(
			DeleteOperation{Profile: "p", DestRoot: destRoot, DestPath: target, Kind: KindFile},
			func(root *os.Root, rel string, mode fs.FileMode) error {
				calls++
				if calls == 2 {
					return errors.New("chmod restore failed")
				}
				return root.Chmod(rel, mode)
			},
		)
		if !removed || err == nil || !strings.Contains(err.Error(), "restore permissions") {
			t.Fatalf("Case 1 removeExtraneousWithChmod = (%v, %v), want removed=true and restore permissions error", removed, err)
		}

		// Case 2: removal fails (non-empty directory) AND restore fails -> both errors reported.
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		nonEmpty := filepath.Join(dir, "nonempty")
		if err := os.MkdirAll(nonEmpty, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(nonEmpty, "child.txt"), []byte("c"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatalf("Chmod: %v", err)
		}

		calls = 0
		removed, err = removeExtraneousWithChmod(
			DeleteOperation{Profile: "p", DestRoot: destRoot, DestPath: nonEmpty, Kind: KindDir},
			func(root *os.Root, rel string, mode fs.FileMode) error {
				calls++
				if calls == 2 {
					return errors.New("chmod restore failed")
				}
				return root.Chmod(rel, mode)
			},
		)
		if removed || err == nil || !strings.Contains(err.Error(), "delete extraneous") || !strings.Contains(err.Error(), "restore permissions") {
			t.Fatalf("Case 2 removeExtraneousWithChmod = (%v, %v), want both delete and restore errors", removed, err)
		}
	})

	t.Run("fail-fast aborts before deletions on copy failure and on first delete failure", func(t *testing.T) {
		tmp := t.TempDir()
		nonEmptyDir := filepath.Join(tmp, "nonempty")
		if err := os.MkdirAll(nonEmptyDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(filepath.Join(nonEmptyDir, "child.txt"), []byte("x"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		staleFile := filepath.Join(tmp, "stale.txt")
		if err := os.WriteFile(staleFile, []byte("s"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		plan := &Plan{
			Profiles: []string{"p"},
			Operations: []Operation{
				{Profile: "p", SourcePath: "/src/f", DestPath: filepath.Join(tmp, "f"), Kind: KindFile},
			},
			Deletions: []DeleteOperation{
				{Profile: "p", DestRoot: tmp, DestPath: staleFile, Kind: KindFile},
			},
		}
		copier := &mockCopier{
			onFile: func(_ context.Context, _, _ string) (fsutil.CopyMethod, error) {
				return "", errors.New("copy failed")
			},
		}
		summary, err := NewRunner().Run(ctx, plan, copier, RunOptions{FailFast: true})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) || !summary.Aborted {
			t.Fatalf("expected aborted RuntimeError, got summary=%+v err=%v", summary, err)
		}
		if _, statErr := os.Stat(staleFile); statErr != nil {
			t.Fatalf("staleFile should not be deleted after FailFast copy failure: %v", statErr)
		}

		// Delete error (removing non-empty directory) aborts FailFast before second deletion.
		secondFile := filepath.Join(tmp, "second.txt")
		if err := os.WriteFile(secondFile, []byte("2"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		delPlan := &Plan{
			Profiles: []string{"p"},
			Deletions: []DeleteOperation{
				{Profile: "p", DestRoot: tmp, DestPath: nonEmptyDir, Kind: KindDir},
				{Profile: "p", DestRoot: tmp, DestPath: secondFile, Kind: KindFile},
			},
		}
		delSummary, delErr := NewRunner().Run(ctx, delPlan, copier, RunOptions{FailFast: true})
		if !errors.As(delErr, &rtErr) || !delSummary.Aborted || len(delSummary.Errors) != 1 {
			t.Fatalf("expected fail-fast delete error, got summary=%+v err=%v", delSummary, delErr)
		}
		if _, statErr := os.Stat(secondFile); statErr != nil {
			t.Fatalf("secondFile should remain untouched after FailFast delete error: %v", statErr)
		}
	})

	t.Run("skips deletions in subtrees with copy failures while deleting unrelated subtrees", func(t *testing.T) {
		home := t.TempDir()
		appDir := filepath.Join(home, ".config", "app")
		unrelatedDir := filepath.Join(home, ".config", "unrelated")
		destApp := filepath.Join(home, "Backups", ".config", "app")
		destUnrelated := filepath.Join(home, "Backups", ".config", "unrelated")

		for _, d := range []string{appDir, unrelatedDir, destApp, destUnrelated} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}

		// Simulate old.conf renamed to new.conf where copying new.conf fails across shared profiles.
		newConf := filepath.Join(appDir, "new.conf")
		if err := os.WriteFile(newConf, []byte("new"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(unrelatedDir, "keep.txt"), []byte("keep"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		oldBackup := filepath.Join(destApp, "old.conf")
		if err := os.WriteFile(oldBackup, []byte("only-backup"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		unrelatedExtra := filepath.Join(destUnrelated, "extra.txt")
		if err := os.WriteFile(unrelatedExtra, []byte("extra"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg, err := config.LoadFromReader(strings.NewReader(`
version: 1
defaults:
  destination: "~/Backups"
profiles:
  alpha:
    delete_extraneous: true
    sources:
      - "~/.config/app"
      - "~/.config/unrelated"
  beta:
    delete_extraneous: false
    sources:
      - path: "~/.config/app/new.conf"
        dest: ".config/app/new.conf"
`), config.LoadOptions{ConfigPath: "copy-fail.yaml", HomeDir: home})
		if err != nil {
			t.Fatalf("LoadFromReader: %v", err)
		}

		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		if len(plan.Deletions) != 2 {
			t.Fatalf("expected 2 planned deletions, got %+v", plan.Deletions)
		}

		copier := &mockCopier{
			onFile: func(_ context.Context, src, dst string) (fsutil.CopyMethod, error) {
				if src == newConf {
					return "", errors.New("simulated read error")
				}
				return fsutil.NewDarwinCopier().CopyFile(ctx, src, dst)
			},
		}

		summary, runErr := NewRunner().Run(ctx, plan, copier, RunOptions{FailFast: false})
		var rtErr *RuntimeError
		if !errors.As(runErr, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", runErr, runErr)
		}

		// oldBackup must NOT be deleted because copying new.conf in the same subtree failed.
		if _, err := os.Stat(oldBackup); err != nil {
			t.Fatalf("expected oldBackup preserved when copy in subtree failed, err=%v", err)
		}
		// unrelatedExtra MUST still be deleted.
		if _, err := os.Stat(unrelatedExtra); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected unrelatedExtra deleted, err=%v", err)
		}

		var skippedOld bool
		for _, sk := range summary.Skipped {
			if sk.Reason == SkipCopyFailed && sk.DestPath == oldBackup {
				skippedOld = true
			}
		}
		if !skippedOld {
			t.Fatalf("expected SkipCopyFailed entry for %q, got %+v", oldBackup, summary.Skipped)
		}
		if summary.Profiles[0].Deleted != 1 || summary.Profiles[0].Skipped != 1 {
			t.Fatalf("unexpected alpha profile counts: %+v", summary.Profiles[0])
		}
	})

	t.Run("end-to-end preserves ancestor of absent protected destination when both profiles run", func(t *testing.T) {
		home := t.TempDir()
		cfgDir := filepath.Join(home, ".config")
		workDir := filepath.Join(home, "work")
		destSub := filepath.Join(home, "Backups", ".config", "sub")

		for _, d := range []string{cfgDir, workDir, destSub} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "main.conf"), []byte("m"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "secret.conf"), []byte("secret"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		junk := filepath.Join(destSub, "junk.txt")
		if err := os.WriteFile(junk, []byte("junk"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg, err := config.LoadFromReader(strings.NewReader(`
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
`), config.LoadOptions{ConfigPath: "absent-ancestor.yaml", HomeDir: home})
		if err != nil {
			t.Fatalf("LoadFromReader: %v", err)
		}

		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}
		summary, err := NewRunner().Run(ctx, plan, fsutil.NewDarwinCopier(), RunOptions{})
		if err != nil {
			t.Fatalf("Run unexpected error: %v", err)
		}
		if summary.HasErrors() {
			t.Fatalf("unexpected summary errors: %+v", summary.Errors)
		}
		if _, err := os.Stat(filepath.Join(destSub, "secret.conf")); err != nil {
			t.Fatalf("expected secret.conf backed up into retained sub/, err=%v", err)
		}
		if _, err := os.Stat(junk); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected junk.txt pruned inside sub/, err=%v", err)
		}
	})

	t.Run("skips deletions on lexical overlap when failed operation traverses symlink outside destination", func(t *testing.T) {
		destRoot := t.TempDir()
		canonDestRoot, err := filepath.EvalSymlinks(destRoot)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		outsideSub := filepath.Join(t.TempDir(), "outside-sub")
		appDir := filepath.Join(destRoot, "app")
		otherDir := filepath.Join(destRoot, "other")
		for _, d := range []string{outsideSub, appDir, otherDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q): %v", d, err)
			}
		}
		if err := os.Symlink(outsideSub, filepath.Join(appDir, "sub")); err != nil {
			t.Fatalf("Symlink: %v", err)
		}
		oldBackup := filepath.Join(appDir, "old.conf")
		if err := os.WriteFile(oldBackup, []byte("keep-safe"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		otherExtra := filepath.Join(otherDir, "extra.txt")
		if err := os.WriteFile(otherExtra, []byte("drop"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		// Failed op sits under /private/.../app/sub/new.conf while del.DestRoot uses /var/.../destRoot.
		failedDest := filepath.Join(canonDestRoot, "app", "sub", "new.conf")
		plan := &Plan{
			Profiles: []string{"p"},
			Operations: []Operation{
				{Profile: "p", SourcePath: "/src/new.conf", DestPath: failedDest, Kind: KindFile},
			},
			Deletions: []DeleteOperation{
				{Profile: "p", DestRoot: destRoot, ManagedRoot: appDir, DestPath: oldBackup, Kind: KindFile},
				{Profile: "p", DestRoot: destRoot, ManagedRoot: otherDir, DestPath: otherExtra, Kind: KindFile},
			},
		}
		copier := &mockCopier{
			onFile: func(_ context.Context, _, _ string) (fsutil.CopyMethod, error) {
				return "", errors.New("copy failed across symlink")
			},
		}

		summary, runErr := NewRunner().Run(ctx, plan, copier, RunOptions{FailFast: false})
		var rtErr *RuntimeError
		if !errors.As(runErr, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", runErr, runErr)
		}
		if _, statErr := os.Stat(oldBackup); statErr != nil {
			t.Fatalf("expected oldBackup preserved via lexical overlap guard, err=%v", statErr)
		}
		if _, statErr := os.Stat(otherExtra); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected unrelated otherExtra deleted, err=%v", statErr)
		}
		if summary.Profiles[0].Deleted != 1 || summary.Profiles[0].Skipped != 1 {
			t.Fatalf("unexpected profile counts: %+v", summary.Profiles[0])
		}
	})
}

type mockHookExecutor struct {
	requests []HookRequest
	onHook   func(ctx context.Context, req HookRequest) HookResult
}

func (m *mockHookExecutor) RunHook(ctx context.Context, req HookRequest) HookResult {
	m.requests = append(m.requests, req)
	if m.onHook != nil {
		return m.onHook(ctx, req)
	}
	return HookResult{
		Scope:   req.Scope,
		Profile: req.Profile,
		Command: req.Hook.Command,
		Workdir: req.Hook.Workdir,
		OnError: req.Hook.OnError,
	}
}

func TestRunnerHooks(t *testing.T) {
	ctx := context.Background()

	makePlan := func(t *testing.T) *Plan {
		t.Helper()
		root := t.TempDir()
		defDest := filepath.Join(root, "default")
		alphaDest := filepath.Join(root, "alpha")
		betaDest := filepath.Join(root, "beta")
		return &Plan{
			ConfigPath:         "/etc/kura.yaml",
			DefaultDestination: defDest,
			Profiles:           []string{"beta", "alpha"},
			ProfileDestinations: map[string]string{
				"alpha": alphaDest,
				"beta":  betaDest,
			},
			ProfileHooks: map[string][]config.ResolvedHook{
				"alpha": {
					{Command: "alpha-1", Workdir: alphaDest, Timeout: 5 * time.Second, OnError: config.HookOnErrorFail},
					{Command: "alpha-2", Workdir: alphaDest, Timeout: 5 * time.Second, OnError: config.HookOnErrorFail},
				},
				"beta": {
					{Command: "beta-1", Workdir: betaDest, Timeout: 5 * time.Second, OnError: config.HookOnErrorFail},
				},
			},
			GlobalHooks: []config.ResolvedHook{
				{Command: "global-1", Workdir: defDest, Timeout: 5 * time.Second, OnError: config.HookOnErrorFail},
				{Command: "global-2", Workdir: defDest, Timeout: 5 * time.Second, OnError: config.HookOnErrorFail},
			},
			Operations: []Operation{
				{Profile: "alpha", SourcePath: "/src/a", DestPath: filepath.Join(alphaDest, "a"), Kind: KindFile},
				{Profile: "beta", SourcePath: "/src/b", DestPath: filepath.Join(betaDest, "b"), Kind: KindFile},
			},
		}
	}

	t.Run("runs sorted profile hooks before global hooks and injects KURA_* env", func(t *testing.T) {
		plan := makePlan(t)
		copier := &mockCopier{}
		hookExec := &mockHookExecutor{}

		summary, err := NewRunner().Run(ctx, plan, copier, RunOptions{HookExecutor: hookExec})
		if err != nil {
			t.Fatalf("Run unexpected error: %v", err)
		}

		gotOrder := make([]string, 0, len(hookExec.requests))
		for _, req := range hookExec.requests {
			gotOrder = append(gotOrder, req.Hook.Command)
		}
		wantOrder := []string{"alpha-1", "alpha-2", "beta-1", "global-1", "global-2"}
		if !slices.Equal(gotOrder, wantOrder) {
			t.Fatalf("hook execution order = %v, want %v", gotOrder, wantOrder)
		}
		if len(summary.Hooks) != 5 {
			t.Fatalf("len(summary.Hooks) = %d, want 5", len(summary.Hooks))
		}

		alphaEnv := hookExec.requests[0].Env
		for _, want := range []string{
			"KURA_CONFIG_PATH=/etc/kura.yaml",
			"KURA_PROFILES=alpha,beta",
			"KURA_PROFILE=alpha",
			"KURA_DESTINATION=" + plan.ProfileDestinations["alpha"],
			"KURA_COPIED=1",
			"KURA_DELETED=0",
			"KURA_ERRORS=0",
			"KURA_DRY_RUN=false",
		} {
			if !slices.Contains(alphaEnv, want) {
				t.Fatalf("alpha env missing %q in %v", want, alphaEnv)
			}
		}

		globalEnv := hookExec.requests[3].Env
		for _, want := range []string{
			"KURA_CONFIG_PATH=/etc/kura.yaml",
			"KURA_PROFILES=alpha,beta",
			"KURA_PROFILE=",
			"KURA_DESTINATION=" + plan.DefaultDestination,
			"KURA_COPIED=2",
			"KURA_DELETED=0",
			"KURA_ERRORS=0",
			"KURA_DRY_RUN=false",
		} {
			if !slices.Contains(globalEnv, want) {
				t.Fatalf("global env missing %q in %v", want, globalEnv)
			}
		}
	})

	t.Run("NoHooks skips all hooks even in DryRun", func(t *testing.T) {
		for _, dryRun := range []bool{false, true} {
			hookExec := &mockHookExecutor{}
			summary, err := NewRunner().Run(ctx, makePlan(t), &mockCopier{}, RunOptions{
				DryRun:       dryRun,
				NoHooks:      true,
				HookExecutor: hookExec,
			})
			if err != nil {
				t.Fatalf("Run(dryRun=%v) unexpected error: %v", dryRun, err)
			}
			if len(hookExec.requests) != 0 || len(summary.Hooks) != 0 {
				t.Fatalf("expected zero hooks when NoHooks=true, requests=%d summary.Hooks=%d", len(hookExec.requests), len(summary.Hooks))
			}
		}
	})

	t.Run("DryRun records planned hooks without invoking executor", func(t *testing.T) {
		hookExec := &mockHookExecutor{}
		summary, err := NewRunner().Run(ctx, makePlan(t), nil, RunOptions{
			DryRun:       true,
			HookExecutor: hookExec,
		})
		if err != nil {
			t.Fatalf("Run DryRun unexpected error: %v", err)
		}
		if len(hookExec.requests) != 0 {
			t.Fatalf("expected 0 HookExecutor calls under DryRun, got %d", len(hookExec.requests))
		}
		if len(summary.Hooks) != 5 {
			t.Fatalf("len(summary.Hooks) = %d, want 5", len(summary.Hooks))
		}
		for _, h := range summary.Hooks {
			if !h.DryRun {
				t.Fatalf("expected DryRun=true on hook %+v", h)
			}
		}
	})

	t.Run("skips profile hooks on profile backup error and skips global hooks on run error", func(t *testing.T) {
		plan := makePlan(t)
		copier := &mockCopier{
			onFile: func(_ context.Context, src, _ string) (fsutil.CopyMethod, error) {
				if src == "/src/a" {
					return "", errors.New("copy a failed")
				}
				return fsutil.CopyMethodClonefile, nil
			},
		}
		hookExec := &mockHookExecutor{}

		summary, err := NewRunner().Run(ctx, plan, copier, RunOptions{HookExecutor: hookExec})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", err, err)
		}

		// Only beta-1 should execute; alpha-1, alpha-2, global-1, global-2 are skipped.
		if len(hookExec.requests) != 1 || hookExec.requests[0].Hook.Command != "beta-1" {
			t.Fatalf("expected only beta-1 executed, got %+v", hookExec.requests)
		}
		if len(summary.Hooks) != 5 {
			t.Fatalf("len(summary.Hooks) = %d, want 5", len(summary.Hooks))
		}
		if !summary.Hooks[0].Skipped || !summary.Hooks[1].Skipped || summary.Hooks[2].Skipped || !summary.Hooks[3].Skipped || !summary.Hooks[4].Skipped {
			t.Fatalf("unexpected skipped states: %+v", summary.Hooks)
		}
	})

	t.Run("on_error warn records error on HookResult without failing run or blocking remaining hooks", func(t *testing.T) {
		plan := makePlan(t)
		plan.ProfileHooks["alpha"][0].OnError = config.HookOnErrorWarn
		plan.GlobalHooks[0].OnError = config.HookOnErrorWarn

		hookExec := &mockHookExecutor{
			onHook: func(_ context.Context, req HookRequest) HookResult {
				if req.Hook.Command == "alpha-1" || req.Hook.Command == "global-1" {
					return HookResult{ExitCode: 1, Err: errors.New("warn failure")}
				}
				return HookResult{}
			},
		}

		summary, err := NewRunner().Run(ctx, plan, &mockCopier{}, RunOptions{HookExecutor: hookExec})
		if err != nil {
			t.Fatalf("expected nil error with on_error=warn, got %v", err)
		}
		if summary.HasErrors() {
			t.Fatalf("expected no summary.Errors with on_error=warn, got %+v", summary.Errors)
		}
		if len(hookExec.requests) != 5 {
			t.Fatalf("expected all 5 hooks executed under warn, got %d", len(hookExec.requests))
		}
		if summary.Hooks[0].Err == nil || summary.Hooks[3].Err == nil {
			t.Fatalf("expected HookResult.Err preserved on warn hooks: %+v", summary.Hooks)
		}
	})

	t.Run("profile hook on_error fail stops profile sequence, skips global hooks, and fails run", func(t *testing.T) {
		plan := makePlan(t)
		hookExec := &mockHookExecutor{
			onHook: func(_ context.Context, req HookRequest) HookResult {
				if req.Hook.Command == "alpha-1" {
					return HookResult{ExitCode: 2, Err: errors.New("boom")}
				}
				return HookResult{}
			},
		}

		summary, err := NewRunner().Run(ctx, plan, &mockCopier{}, RunOptions{HookExecutor: hookExec})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", err, err)
		}
		if len(hookExec.requests) != 2 || hookExec.requests[0].Hook.Command != "alpha-1" || hookExec.requests[1].Hook.Command != "beta-1" {
			t.Fatalf("unexpected executed hooks: %+v", hookExec.requests)
		}
		// summary.Hooks order: alpha-1 (failed), alpha-2 (skipped), beta-1 (ok), global-1 (skipped), global-2 (skipped)
		if !summary.Hooks[1].Skipped || summary.Hooks[1].SkipReason != "previous hook failed" {
			t.Fatalf("expected alpha-2 skipped, got %+v", summary.Hooks[1])
		}
		if !summary.Hooks[3].Skipped || !summary.Hooks[4].Skipped {
			t.Fatalf("expected global hooks skipped, got %+v", summary.Hooks[3:])
		}
		if len(summary.Errors) != 1 || summary.Errors[0].Profile != "alpha" {
			t.Fatalf("unexpected summary.Errors: %+v", summary.Errors)
		}
	})

	t.Run("global hook on_error fail appends profile-less OperationError and stops remaining global hooks", func(t *testing.T) {
		plan := makePlan(t)
		hookExec := &mockHookExecutor{
			onHook: func(_ context.Context, req HookRequest) HookResult {
				if req.Hook.Command == "global-1" {
					return HookResult{ExitCode: 1, Err: errors.New("global failed")}
				}
				return HookResult{}
			},
		}

		summary, err := NewRunner().Run(ctx, plan, &mockCopier{}, RunOptions{HookExecutor: hookExec})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", err, err)
		}
		if len(hookExec.requests) != 4 {
			t.Fatalf("expected 4 hooks executed (alpha-1, alpha-2, beta-1, global-1), got %d", len(hookExec.requests))
		}
		if !summary.Hooks[4].Skipped || summary.Hooks[4].SkipReason != "previous hook failed" {
			t.Fatalf("expected global-2 skipped, got %+v", summary.Hooks[4])
		}
		if len(summary.Errors) != 1 || summary.Errors[0].Profile != "" {
			t.Fatalf("unexpected summary.Errors: %+v", summary.Errors)
		}
	})

	t.Run("FailFast aborts immediately on profile hook failure and marks remaining hooks skipped", func(t *testing.T) {
		plan := makePlan(t)
		hookExec := &mockHookExecutor{
			onHook: func(_ context.Context, req HookRequest) HookResult {
				if req.Hook.Command == "alpha-1" {
					return HookResult{ExitCode: 1, Err: errors.New("fast fail")}
				}
				return HookResult{}
			},
		}

		summary, err := NewRunner().Run(ctx, plan, &mockCopier{}, RunOptions{
			FailFast:     true,
			HookExecutor: hookExec,
		})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", err, err)
		}
		if !summary.Aborted {
			t.Fatal("expected summary.Aborted=true")
		}
		if len(hookExec.requests) != 1 {
			t.Fatalf("expected FailFast to stop after alpha-1, executed %d hooks", len(hookExec.requests))
		}
		// alpha-1 failed, alpha-2, beta-1, global-1, global-2 marked skipped with "backup run aborted".
		if len(summary.Hooks) != 5 {
			t.Fatalf("len(summary.Hooks) = %d, want 5", len(summary.Hooks))
		}
		for idx := 1; idx < len(summary.Hooks); idx++ {
			if !summary.Hooks[idx].Skipped || summary.Hooks[idx].SkipReason != "backup run aborted" {
				t.Fatalf("expected summary.Hooks[%d] aborted-skipped, got %+v", idx, summary.Hooks[idx])
			}
		}
	})

	t.Run("parent context cancellation records hook error and marks remaining hooks skipped", func(t *testing.T) {
		plan := makePlan(t)
		cancelCtx, cancel := context.WithCancel(context.Background())
		hookExec := &mockHookExecutor{
			onHook: func(_ context.Context, _ HookRequest) HookResult {
				cancel()
				return HookResult{ExitCode: -1, Err: context.Canceled}
			},
		}

		summary, err := NewRunner().Run(cancelCtx, plan, &mockCopier{}, RunOptions{HookExecutor: hookExec})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if !summary.Aborted {
			t.Fatal("expected summary.Aborted=true on context cancellation")
		}
		if len(summary.Errors) != 1 || summary.Errors[0].Profile != "alpha" {
			t.Fatalf("expected cancellation recorded in summary.Errors for alpha, got %+v", summary.Errors)
		}
		var alphaSummary *ProfileSummary
		for i := range summary.Profiles {
			if summary.Profiles[i].Profile == "alpha" {
				alphaSummary = &summary.Profiles[i]
				break
			}
		}
		if alphaSummary == nil || alphaSummary.Errors != 1 {
			t.Fatalf("expected alpha profile Errors=1, got %+v", summary.Profiles)
		}
		if len(summary.Hooks) != 5 {
			t.Fatalf("len(summary.Hooks) = %d, want 5", len(summary.Hooks))
		}
		for idx := 1; idx < len(summary.Hooks); idx++ {
			if !summary.Hooks[idx].Skipped || summary.Hooks[idx].SkipReason != "backup run aborted" {
				t.Fatalf("expected summary.Hooks[%d] aborted-skipped, got %+v", idx, summary.Hooks[idx])
			}
		}
	})

	t.Run("per-hook timeout with on_error warn does not abort run", func(t *testing.T) {
		plan := makePlan(t)
		plan.ProfileHooks["alpha"][0].OnError = config.HookOnErrorWarn

		hookExec := &mockHookExecutor{
			onHook: func(_ context.Context, req HookRequest) HookResult {
				if req.Hook.Command == "alpha-1" {
					return HookResult{ExitCode: -1, Err: errors.New("hook timed out after 100ms")}
				}
				return HookResult{}
			},
		}

		summary, err := NewRunner().Run(ctx, plan, &mockCopier{}, RunOptions{HookExecutor: hookExec})
		if err != nil {
			t.Fatalf("expected nil error when timed-out hook has on_error=warn, got %v", err)
		}
		if summary.Aborted || len(hookExec.requests) != 5 {
			t.Fatalf("expected run to continue through all hooks, aborted=%v requests=%d", summary.Aborted, len(hookExec.requests))
		}
	})

	t.Run("skips hooks for dependent profiles when deduplicated operation fails without double-counting errors", func(t *testing.T) {
		home := t.TempDir()
		sharedFile := filepath.Join(home, ".zshrc")
		if err := os.WriteFile(sharedFile, []byte("zsh"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		cfg, err := config.LoadFromReader(strings.NewReader(`
version: 1
defaults:
  destination: "~/Backups"
  sources:
    - "~/.zshrc"
hooks:
  post_backup:
    - "echo global"
profiles:
  alpha:
    hooks:
      post_backup:
        - "echo alpha"
  beta:
    hooks:
      post_backup:
        - "echo beta"
`), config.LoadOptions{ConfigPath: filepath.Join(home, "kura.yaml"), HomeDir: home})
		if err != nil {
			t.Fatalf("LoadFromReader: %v", err)
		}

		plan, err := NewPlanner().Plan(ctx, cfg, nil)
		if err != nil {
			t.Fatalf("Plan: %v", err)
		}

		copier := &mockCopier{
			onFile: func(_ context.Context, _, _ string) (fsutil.CopyMethod, error) {
				return "", errors.New("disk full")
			},
		}
		hookExec := &mockHookExecutor{}

		summary, runErr := NewRunner().Run(ctx, plan, copier, RunOptions{HookExecutor: hookExec})
		var rtErr *RuntimeError
		if !errors.As(runErr, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", runErr, runErr)
		}
		if len(hookExec.requests) != 0 {
			t.Fatalf("expected 0 hooks executed when shared operation failed, got %+v", hookExec.requests)
		}
		if len(summary.Hooks) != 3 {
			t.Fatalf("len(summary.Hooks) = %d, want 3", len(summary.Hooks))
		}
		for _, h := range summary.Hooks {
			if !h.Skipped {
				t.Fatalf("expected hook %+v to be skipped", h)
			}
		}
		if summary.Hooks[0].SkipReason != "profile had backup errors" || summary.Hooks[1].SkipReason != "profile had backup errors" {
			t.Fatalf("expected alpha and beta profile hooks skipped with backup errors, got %+v", summary.Hooks[:2])
		}
		if summary.Profiles[0].Errors != 1 || summary.Profiles[1].Errors != 0 {
			t.Fatalf("expected alpha Errors=1 and beta Errors=0 (no double count), got %+v", summary.Profiles)
		}
	})

	t.Run("records skipped hooks on PlanIssue and Operation FailFast abort paths and respects NoHooks", func(t *testing.T) {
		for _, dryRun := range []bool{false, true} {
			planIssue := makePlan(t)
			planIssue.Issues = []PlanIssue{{Profile: "alpha", SourcePath: "/missing", Err: os.ErrNotExist}}

			hookExec := &mockHookExecutor{}
			summary, err := NewRunner().Run(ctx, planIssue, &mockCopier{}, RunOptions{
				DryRun:       dryRun,
				FailFast:     true,
				HookExecutor: hookExec,
			})
			var rtErr *RuntimeError
			if !errors.As(err, &rtErr) || !summary.Aborted {
				t.Fatalf("dryRun=%v expected aborted *RuntimeError, got summary=%+v err=%v", dryRun, summary, err)
			}
			if len(hookExec.requests) != 0 || len(summary.Hooks) != 5 {
				t.Fatalf("dryRun=%v expected 5 aborted-skipped hooks, got requests=%d hooks=%+v", dryRun, len(hookExec.requests), summary.Hooks)
			}
			for _, h := range summary.Hooks {
				if !h.Skipped || h.DryRun || h.SkipReason != "backup run aborted" {
					t.Fatalf("dryRun=%v expected Skipped=true DryRun=false reason='backup run aborted', got %+v", dryRun, h)
				}
			}

			summaryNoHooks, _ := NewRunner().Run(ctx, planIssue, &mockCopier{}, RunOptions{
				DryRun:       dryRun,
				FailFast:     true,
				NoHooks:      true,
				HookExecutor: hookExec,
			})
			if len(summaryNoHooks.Hooks) != 0 {
				t.Fatalf("dryRun=%v expected 0 hooks with NoHooks=true, got %+v", dryRun, summaryNoHooks.Hooks)
			}
		}

		planOp := makePlan(t)
		hookExec := &mockHookExecutor{}
		summary, err := NewRunner().Run(ctx, planOp, &mockCopier{
			onFile: func(_ context.Context, _, _ string) (fsutil.CopyMethod, error) {
				return "", errors.New("copy boom")
			},
		}, RunOptions{
			FailFast:     true,
			HookExecutor: hookExec,
		})
		var rtErr *RuntimeError
		if !errors.As(err, &rtErr) || !summary.Aborted {
			t.Fatalf("expected aborted *RuntimeError, got summary=%+v err=%v", summary, err)
		}
		if len(hookExec.requests) != 0 || len(summary.Hooks) != 5 {
			t.Fatalf("expected 5 skipped hooks on op fail-fast abort, got %d (%+v)", len(summary.Hooks), summary.Hooks)
		}
		for _, h := range summary.Hooks {
			if !h.Skipped || h.SkipReason != "backup run aborted" {
				t.Fatalf("expected skipped aborted hook, got %+v", h)
			}
		}
	})

	t.Run("skips profile hooks when pruning was suppressed during planning or execution", func(t *testing.T) {
		planSuppressed := makePlan(t)
		planSuppressed.SuppressedDeleteProfiles = []string{"alpha"}
		hookExec := &mockHookExecutor{}

		summary, err := NewRunner().Run(ctx, planSuppressed, &mockCopier{}, RunOptions{HookExecutor: hookExec})
		if err != nil {
			t.Fatalf("Run unexpected error: %v", err)
		}
		// alpha-1 and alpha-2 skipped, beta-1, global-1, global-2 executed.
		if len(hookExec.requests) != 3 {
			t.Fatalf("expected 3 hooks executed (beta-1, global-1, global-2), got %d", len(hookExec.requests))
		}
		if !summary.Hooks[0].Skipped || summary.Hooks[0].SkipReason != "profile pruning skipped due to backup errors" {
			t.Fatalf("expected alpha-1 skipped for suppressed pruning, got %+v", summary.Hooks[0])
		}
		if !summary.Hooks[1].Skipped || summary.Hooks[1].SkipReason != "profile pruning skipped due to backup errors" {
			t.Fatalf("expected alpha-2 skipped for suppressed pruning, got %+v", summary.Hooks[1])
		}

		// Execution-time SkipCopyFailed: beta's failed copy overlaps alpha's deletion root.
		root := t.TempDir()
		sharedDir := filepath.Join(root, "bak", ".config")
		stale := filepath.Join(sharedDir, "stale.txt")
		if err := os.MkdirAll(sharedDir, 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		planSkipDel := &Plan{
			DefaultDestination: filepath.Join(root, "bak"),
			Profiles:           []string{"alpha", "beta"},
			ProfileDestinations: map[string]string{
				"alpha": filepath.Join(root, "bak"),
				"beta":  filepath.Join(root, "bak"),
			},
			ProfileHooks: map[string][]config.ResolvedHook{
				"alpha": {{Command: "echo alpha", Workdir: filepath.Join(root, "bak"), Timeout: 5 * time.Second}},
				"beta":  {{Command: "echo beta", Workdir: filepath.Join(root, "bak"), Timeout: 5 * time.Second}},
			},
			Operations: []Operation{
				{Profile: "beta", SourcePath: "/src/fail", DestPath: filepath.Join(sharedDir, "new.conf"), Kind: KindFile},
			},
			Deletions: []DeleteOperation{
				{Profile: "alpha", DestRoot: filepath.Join(root, "bak"), ManagedRoot: sharedDir, DestPath: stale, Kind: KindFile},
			},
		}
		hookExecExec := &mockHookExecutor{}
		summaryExec, runErr := NewRunner().Run(ctx, planSkipDel, &mockCopier{
			onFile: func(_ context.Context, _, _ string) (fsutil.CopyMethod, error) {
				return "", errors.New("beta copy failed")
			},
		}, RunOptions{HookExecutor: hookExecExec})
		var rtErr *RuntimeError
		if !errors.As(runErr, &rtErr) {
			t.Fatalf("expected *RuntimeError, got %T (%v)", runErr, runErr)
		}
		if len(hookExecExec.requests) != 0 {
			t.Fatalf("expected 0 hooks executed when alpha deletion skipped and beta copy failed, got %d", len(hookExecExec.requests))
		}
		if len(summaryExec.Hooks) != 2 || summaryExec.Hooks[0].SkipReason != "profile pruning skipped due to backup errors" {
			t.Fatalf("unexpected hook results: %+v", summaryExec.Hooks)
		}
		if summaryExec.Profiles[0].Errors != 0 {
			t.Fatalf("expected alpha profile Errors=0 (no inflated error count), got %+v", summaryExec.Profiles[0])
		}
	})

	t.Run("records parent cancellation before hook start and during on_error warn hook", func(t *testing.T) {
		// 1. Pre-start cancellation after operations finish (e.g., canceled between alpha-1 and alpha-2).
		planPre := makePlan(t)
		cancelCtxPre, cancelPre := context.WithCancel(context.Background())
		hookExecPre := &mockHookExecutor{
			onHook: func(_ context.Context, req HookRequest) HookResult {
				if req.Hook.Command == "alpha-1" {
					cancelPre()
				}
				return HookResult{}
			},
		}
		summaryPre, errPre := NewRunner().Run(cancelCtxPre, planPre, &mockCopier{}, RunOptions{HookExecutor: hookExecPre})
		if !errors.Is(errPre, context.Canceled) || !summaryPre.Aborted {
			t.Fatalf("expected aborted context.Canceled, got err=%v aborted=%v", errPre, summaryPre.Aborted)
		}
		if len(summaryPre.Errors) != 1 || summaryPre.Errors[0].Profile != "alpha" {
			t.Fatalf("expected 1 cancellation error for alpha in summary.Errors, got %+v", summaryPre.Errors)
		}
		if !summaryPre.Hooks[1].Skipped || summaryPre.Hooks[1].SkipReason != "backup run aborted" {
			t.Fatalf("expected alpha-2 skipped on pre-start cancellation, got %+v", summaryPre.Hooks[1])
		}

		// 2. Cancellation during an on_error: warn hook still records cancellation in summary.Errors.
		planWarn := makePlan(t)
		planWarn.ProfileHooks["alpha"][0].OnError = config.HookOnErrorWarn
		cancelCtxWarn, cancelWarn := context.WithCancel(context.Background())
		hookExecWarn := &mockHookExecutor{
			onHook: func(_ context.Context, _ HookRequest) HookResult {
				cancelWarn()
				return HookResult{ExitCode: -1, Err: fmt.Errorf("hook canceled: %w", context.Canceled)}
			},
		}
		summaryWarn, errWarn := NewRunner().Run(cancelCtxWarn, planWarn, &mockCopier{}, RunOptions{HookExecutor: hookExecWarn})
		if !errors.Is(errWarn, context.Canceled) || !summaryWarn.Aborted {
			t.Fatalf("expected aborted context.Canceled, got err=%v aborted=%v", errWarn, summaryWarn.Aborted)
		}
		if len(summaryWarn.Errors) != 1 || summaryWarn.Errors[0].Profile != "alpha" {
			t.Fatalf("expected cancellation recorded in summary.Errors even for warn hook, got %+v", summaryWarn.Errors)
		}
	})
}
