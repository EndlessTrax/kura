package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/EndlessTrax/kura/internal/backup"
	"github.com/EndlessTrax/kura/internal/config"
	"github.com/EndlessTrax/kura/internal/fsutil"
)

func mustUnmarshalJSON(t *testing.T, data string) map[string]any {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal([]byte(data), &parsed); err != nil {
		t.Fatalf("invalid JSON %q: %v", data, err)
	}
	return parsed
}

func TestReporterColorDisablingAndLogger(t *testing.T) {
	t.Run("non-TTY buffer disables color", func(t *testing.T) {
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{})
		if rep.ColorEnabled() {
			t.Fatal("expected ColorEnabled=false on bytes.Buffer")
		}
	})

	t.Run("NO_COLOR and flags disable color", func(t *testing.T) {
		t.Setenv("NO_COLOR", "1")
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{})
		if rep.ColorEnabled() {
			t.Fatal("expected ColorEnabled=false when NO_COLOR is set")
		}

		repNoColor := NewReporter(&out, &errOut, Options{NoColor: true})
		if repNoColor.ColorEnabled() {
			t.Fatal("expected ColorEnabled=false when NoColor=true")
		}

		repJSON := NewReporter(&out, &errOut, Options{JSON: true})
		if repJSON.ColorEnabled() {
			t.Fatal("expected ColorEnabled=false when JSON=true")
		}
	})

	t.Run("logger writes to errOut only and respects JSON and levels", func(t *testing.T) {
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{JSON: true, Verbose: true})
		rep.Logger().Debug("debug-event", "file", "~/.zshrc")
		if out.Len() != 0 {
			t.Fatalf("expected slog output not to write to stdout, got %q", out.String())
		}
		entry := mustUnmarshalJSON(t, errOut.String())
		if entry["msg"] != "debug-event" {
			t.Fatalf("unexpected slog entry: %v", entry)
		}

		out.Reset()
		errOut.Reset()
		quietRep := NewReporter(&out, &errOut, Options{Quiet: true})
		quietRep.Logger().Info("suppressed")
		quietRep.Logger().Warn("visible-warning")
		if strings.Contains(errOut.String(), "suppressed") || !strings.Contains(errOut.String(), "visible-warning") {
			t.Fatalf("quiet slog output = %q", errOut.String())
		}
	})
}

func TestPrintBackupSummaryHumanAndJSON(t *testing.T) {
	sample := &backup.Summary{
		Profiles: []backup.ProfileSummary{
			{Profile: "shell", Planned: 4, Copied: 2, Cloned: 1, Streamed: 1, Symlinks: 1, Dirs: 1, Skipped: 1, Errors: 1},
		},
		Results: []backup.OperationResult{
			{
				Operation: backup.Operation{Profile: "shell", SourcePath: "/src/.zshrc", DestPath: "/dst/.zshrc", Kind: backup.KindFile},
				Method:    fsutil.CopyMethodClonefile,
			},
		},
		Skipped: []backup.SkippedEntry{
			{Profile: "shell", SourcePath: "/src/.DS_Store", Reason: backup.SkipExcluded, Detail: "**/.DS_Store"},
		},
		Errors: []backup.OperationError{
			{Profile: "shell", SourcePath: "/src/missing", DestPath: "/dst/missing", Err: os.ErrNotExist},
		},
	}

	t.Run("human default", func(t *testing.T) {
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{})
		if err := rep.PrintBackupSummary(sample); err != nil {
			t.Fatalf("PrintBackupSummary: %v", err)
		}
		if !strings.Contains(out.String(), "profile shell: copied=2 (clonefile=1, stream=1)") {
			t.Fatalf("stdout = %q", out.String())
		}
		if !strings.Contains(errOut.String(), "error (shell): /src/missing") {
			t.Fatalf("stderr = %q", errOut.String())
		}
	})

	t.Run("human verbose includes per-file and skipped lines", func(t *testing.T) {
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{Verbose: true})
		if err := rep.PrintBackupSummary(sample); err != nil {
			t.Fatalf("PrintBackupSummary: %v", err)
		}
		if !strings.Contains(out.String(), "[clonefile] (shell) /src/.zshrc -> /dst/.zshrc") {
			t.Fatalf("stdout missing per-file line: %q", out.String())
		}
		if !strings.Contains(out.String(), "[skip:excluded] (shell) /src/.DS_Store") {
			t.Fatalf("stdout missing skipped line: %q", out.String())
		}
	})

	t.Run("human quiet suppresses summary but preserves errors", func(t *testing.T) {
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{Quiet: true})
		if err := rep.PrintBackupSummary(sample); err != nil {
			t.Fatalf("PrintBackupSummary: %v", err)
		}
		if out.Len() != 0 {
			t.Fatalf("expected empty stdout in quiet mode, got %q", out.String())
		}
		if !strings.Contains(errOut.String(), "error (shell)") {
			t.Fatalf("expected error on stderr in quiet mode, got %q", errOut.String())
		}
	})

	t.Run("human dry-run prints planned operations", func(t *testing.T) {
		drySummary := &backup.Summary{
			DryRun:   true,
			Profiles: []backup.ProfileSummary{{Profile: "shell", Planned: 1}},
			Results: []backup.OperationResult{
				{
					Operation: backup.Operation{Profile: "shell", SourcePath: "/src/.zshrc", DestPath: "/dst/.zshrc", Kind: backup.KindFile},
					DryRun:    true,
				},
			},
		}
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{})
		if err := rep.PrintBackupSummary(drySummary); err != nil {
			t.Fatalf("PrintBackupSummary: %v", err)
		}
		if !strings.Contains(out.String(), "[dry-run file]") || !strings.Contains(out.String(), "dry-run") {
			t.Fatalf("stdout = %q", out.String())
		}
	})

	t.Run("JSON verbose encodes single valid JSON object with results, skipped, and errors", func(t *testing.T) {
		var out, errOut bytes.Buffer
		rep := NewReporter(&out, &errOut, Options{JSON: true, Verbose: true})
		if err := rep.PrintBackupSummary(sample); err != nil {
			t.Fatalf("PrintBackupSummary: %v", err)
		}
		if errOut.Len() != 0 {
			t.Fatalf("expected empty stderr in JSON mode, got %q", errOut.String())
		}
		parsed := mustUnmarshalJSON(t, out.String())
		if _, ok := parsed["results"]; !ok {
			t.Fatalf("expected results field in verbose JSON: %v", parsed)
		}
		if _, ok := parsed["skipped"]; !ok {
			t.Fatalf("expected skipped field in verbose JSON: %v", parsed)
		}
		if _, ok := parsed["errors"]; !ok {
			t.Fatalf("expected errors field in JSON: %v", parsed)
		}
	})

	t.Run("nil summary rejected", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{}).PrintBackupSummary(nil); err == nil {
			t.Fatal("expected error for nil summary")
		}
	})

	t.Run("deletions in verbose, dry-run, and JSON output", func(t *testing.T) {
		delSummary := &backup.Summary{
			Profiles: []backup.ProfileSummary{
				{Profile: "shell", Planned: 2, Copied: 1, Cloned: 1, Deleted: 1, PlannedDeletes: 1},
			},
			DeleteResults: []backup.DeleteResult{
				{Operation: backup.DeleteOperation{Profile: "shell", DestPath: "/dst/stale.txt", Kind: backup.KindFile}},
			},
			Errors: []backup.OperationError{
				{Profile: "shell", DestPath: "/dst/locked.txt", Err: errors.New("permission denied")},
			},
		}

		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{Verbose: true}).PrintBackupSummary(delSummary); err != nil {
			t.Fatalf("PrintBackupSummary verbose: %v", err)
		}
		if !strings.Contains(out.String(), "[delete:file] (shell) /dst/stale.txt") {
			t.Fatalf("stdout missing delete line: %q", out.String())
		}
		if !strings.Contains(out.String(), "deleted=1") {
			t.Fatalf("stdout missing deleted=1: %q", out.String())
		}
		if !strings.Contains(errOut.String(), "error (shell): /dst/locked.txt") {
			t.Fatalf("stderr missing fallback DestPath: %q", errOut.String())
		}

		out.Reset()
		errOut.Reset()
		dryDel := &backup.Summary{
			DryRun:   true,
			Profiles: []backup.ProfileSummary{{Profile: "shell", Planned: 1, PlannedDeletes: 1}},
			DeleteResults: []backup.DeleteResult{
				{Operation: backup.DeleteOperation{Profile: "shell", DestPath: "/dst/stale.txt", Kind: backup.KindFile}, DryRun: true},
			},
		}
		if err := NewReporter(&out, &errOut, Options{}).PrintBackupSummary(dryDel); err != nil {
			t.Fatalf("PrintBackupSummary dry-run: %v", err)
		}
		if !strings.Contains(out.String(), "[dry-run delete:file]") || !strings.Contains(out.String(), "planned_deletes=1") {
			t.Fatalf("dry-run stdout = %q", out.String())
		}

		out.Reset()
		errOut.Reset()
		if err := NewReporter(&out, &errOut, Options{JSON: true, Verbose: true}).PrintBackupSummary(delSummary); err != nil {
			t.Fatalf("PrintBackupSummary JSON: %v", err)
		}
		parsed := mustUnmarshalJSON(t, out.String())
		if _, ok := parsed["deletions"]; !ok {
			t.Fatalf("expected deletions field in verbose JSON: %v", parsed)
		}
		totals, ok := parsed["totals"].(map[string]any)
		if !ok || totals["deleted"] != float64(1) {
			t.Fatalf("expected totals.deleted=1 in JSON: %v", parsed)
		}
	})

	t.Run("skipped deletion without SourcePath uses DestPath in verbose and omits source_path in JSON", func(t *testing.T) {
		skipSummary := &backup.Summary{
			Profiles: []backup.ProfileSummary{{Profile: "shell", Skipped: 1}},
			Skipped: []backup.SkippedEntry{
				{
					Profile:  "shell",
					DestPath: "/dst/app/old.conf",
					Reason:   backup.SkipCopyFailed,
					Detail:   "skipped deletion due to failed backup operation in subtree",
				},
			},
		}

		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{Verbose: true}).PrintBackupSummary(skipSummary); err != nil {
			t.Fatalf("PrintBackupSummary verbose: %v", err)
		}
		if !strings.Contains(out.String(), "[skip:copy_failed] (shell) /dst/app/old.conf") {
			t.Fatalf("stdout missing DestPath skip fallback: %q", out.String())
		}

		out.Reset()
		if err := NewReporter(&out, &errOut, Options{JSON: true, Verbose: true}).PrintBackupSummary(skipSummary); err != nil {
			t.Fatalf("PrintBackupSummary JSON: %v", err)
		}
		parsed := mustUnmarshalJSON(t, out.String())
		skippedList, ok := parsed["skipped"].([]any)
		if !ok || len(skippedList) != 1 {
			t.Fatalf("unexpected skipped JSON: %v", parsed)
		}
		item, ok := skippedList[0].(map[string]any)
		if !ok {
			t.Fatalf("expected skipped entry object, got %T", skippedList[0])
		}
		if _, hasSrc := item["source_path"]; hasSrc {
			t.Fatalf("expected source_path omitted when empty, got %v", item)
		}
		if item["dest_path"] != "/dst/app/old.conf" {
			t.Fatalf("expected dest_path in skipped JSON, got %v", item)
		}
	})
}

func TestPrintListValidationInitVersionAndError(t *testing.T) {
	cfg := &config.ResolvedConfig{
		Version:    1,
		ConfigPath: "/tmp/kura/config.yaml",
		HomeDir:    "/Users/tester",
		Profiles: map[string]*config.ResolvedProfile{
			"shell": {
				Name:            "shell",
				Destination:     "/tmp/backups",
				MirrorPaths:     true,
				Symlinks:        config.SymlinkPreserve,
				InheritDefaults: true,
				Sources:         make([]config.ResolvedSource, 2),
			},
		},
	}

	t.Run("PrintProfileList human and JSON", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{}).PrintProfileList(cfg); err != nil {
			t.Fatalf("PrintProfileList human: %v", err)
		}
		if !strings.Contains(out.String(), "PROFILE") || !strings.Contains(out.String(), "shell") {
			t.Fatalf("stdout = %q", out.String())
		}

		out.Reset()
		if err := NewReporter(&out, &errOut, Options{JSON: true}).PrintProfileList(cfg); err != nil {
			t.Fatalf("PrintProfileList JSON: %v", err)
		}
		parsed := mustUnmarshalJSON(t, out.String())
		if parsed["config_path"] != "/tmp/kura/config.yaml" {
			t.Fatalf("unexpected JSON: %v", parsed)
		}
	})

	t.Run("PrintValidation human and JSON", func(t *testing.T) {
		report := ValidationReport{
			ConfigPath:   "/tmp/kura/config.yaml",
			Valid:        false,
			ProfileCount: 1,
			SourceCount:  2,
			Destinations: []DestinationCheck{
				{Profile: "shell", Destination: "/Volumes/Missing/dst", Reachable: false, Writable: false, Err: errors.New("not mounted")},
			},
			Warnings: []string{"missing source ~/.zshrc"},
		}

		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{}).PrintValidation(report); err != nil {
			t.Fatalf("PrintValidation human: %v", err)
		}
		if !strings.Contains(out.String(), "invalid") {
			t.Fatalf("stdout = %q", out.String())
		}
		if !strings.Contains(errOut.String(), "not mounted") || !strings.Contains(errOut.String(), "warning:") {
			t.Fatalf("stderr = %q", errOut.String())
		}

		out.Reset()
		errOut.Reset()
		if err := NewReporter(&out, &errOut, Options{JSON: true}).PrintValidation(report); err != nil {
			t.Fatalf("PrintValidation JSON: %v", err)
		}
		if errOut.Len() != 0 {
			t.Fatalf("expected empty stderr in JSON mode, got %q", errOut.String())
		}
		parsed := mustUnmarshalJSON(t, out.String())
		if parsed["valid"] != false {
			t.Fatalf("unexpected JSON valid=%v", parsed["valid"])
		}
	})

	t.Run("PrintInit human and JSON", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{}).PrintInit("/tmp/cfg.yaml", false); err != nil {
			t.Fatalf("PrintInit human: %v", err)
		}
		if !strings.Contains(out.String(), "Created config at /tmp/cfg.yaml") {
			t.Fatalf("stdout = %q", out.String())
		}

		out.Reset()
		if err := NewReporter(&out, &errOut, Options{JSON: true}).PrintInit("/tmp/cfg.yaml", true); err != nil {
			t.Fatalf("PrintInit JSON: %v", err)
		}
		parsed := mustUnmarshalJSON(t, out.String())
		if parsed["overwritten"] != true {
			t.Fatalf("unexpected JSON: %v", parsed)
		}
	})

	t.Run("PrintVersion human, quiet, and JSON", func(t *testing.T) {
		info := VersionInfo{
			Version:   "0.1.0",
			Commit:    "abc1234",
			Date:      "2026-12-04",
			GoVersion: runtime.Version(),
			OS:        runtime.GOOS,
			Arch:      runtime.GOARCH,
		}

		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{}).PrintVersion(info); err != nil {
			t.Fatalf("PrintVersion human: %v", err)
		}
		if !strings.Contains(out.String(), "kura 0.1.0") {
			t.Fatalf("stdout = %q", out.String())
		}

		out.Reset()
		if err := NewReporter(&out, &errOut, Options{Quiet: true}).PrintVersion(info); err != nil {
			t.Fatalf("PrintVersion quiet: %v", err)
		}
		if strings.TrimSpace(out.String()) != "0.1.0" {
			t.Fatalf("quiet stdout = %q", out.String())
		}

		out.Reset()
		if err := NewReporter(&out, &errOut, Options{JSON: true}).PrintVersion(info); err != nil {
			t.Fatalf("PrintVersion JSON: %v", err)
		}
		parsed := mustUnmarshalJSON(t, out.String())
		if parsed["version"] != "0.1.0" {
			t.Fatalf("unexpected JSON: %v", parsed)
		}
	})

	t.Run("PrintError human and JSON", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if err := NewReporter(&out, &errOut, Options{}).PrintError(2, errors.New("bad yaml")); err != nil {
			t.Fatalf("PrintError human: %v", err)
		}
		if out.Len() != 0 || !strings.Contains(errOut.String(), "bad yaml") {
			t.Fatalf("out=%q err=%q", out.String(), errOut.String())
		}

		out.Reset()
		errOut.Reset()
		if err := NewReporter(&out, &errOut, Options{JSON: true}).PrintError(2, errors.New("bad yaml")); err != nil {
			t.Fatalf("PrintError JSON: %v", err)
		}
		if errOut.Len() != 0 {
			t.Fatalf("expected empty stderr in JSON mode, got %q", errOut.String())
		}
		parsed := mustUnmarshalJSON(t, out.String())
		if parsed["exit_code"] != float64(2) || parsed["error"] != "bad yaml" {
			t.Fatalf("unexpected JSON: %v", parsed)
		}
	})
}
