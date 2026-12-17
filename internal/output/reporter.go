// Package output formats human TTY and structured JSON CLI output for kura.
package output

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/EndlessTrax/kura/internal/backup"
	"github.com/EndlessTrax/kura/internal/config"
)

const (
	ansiReset  = "\033[0m"
	ansiRed    = "\033[31m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiCyan   = "\033[36m"
)

// Options configures output verbosity, structured JSON mode, and color rendering.
type Options struct {
	Quiet   bool
	Verbose bool
	JSON    bool
	NoColor bool
}

// VersionInfo holds build and runtime version metadata for `kura version`.
type VersionInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

// DestinationCheck describes reachability and writability of a profile destination.
type DestinationCheck struct {
	Profile     string
	Destination string
	Reachable   bool
	Writable    bool
	Err         error
}

// ValidationReport summarizes the read-only validation of a config and its destinations.
type ValidationReport struct {
	ConfigPath   string
	Valid        bool
	ProfileCount int
	SourceCount  int
	Destinations []DestinationCheck
	Warnings     []string
}

// Reporter formats CLI output for interactive terminals, non-TTY streams, and --json mode.
type Reporter struct {
	out      io.Writer
	errOut   io.Writer
	opts     Options
	color    bool
	errColor bool
	logger   *slog.Logger
}

// NewReporter constructs a Reporter writing primary output to out and diagnostics to errOut.
func NewReporter(out, errOut io.Writer, opts Options) *Reporter {
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}

	allowColor := !opts.NoColor && !opts.JSON && os.Getenv("NO_COLOR") == ""

	level := slog.LevelInfo
	if opts.Quiet {
		level = slog.LevelWarn
	} else if opts.Verbose {
		level = slog.LevelDebug
	}

	handlerOpts := &slog.HandlerOptions{Level: level}
	var handler slog.Handler
	if opts.JSON {
		handler = slog.NewJSONHandler(errOut, handlerOpts)
	} else {
		handler = slog.NewTextHandler(errOut, handlerOpts)
	}

	return &Reporter{
		out:      out,
		errOut:   errOut,
		opts:     opts,
		color:    allowColor && isTerminal(out),
		errColor: allowColor && isTerminal(errOut),
		logger:   slog.New(handler),
	}
}

// Logger returns the structured slog.Logger bound to the diagnostic writer.
func (r *Reporter) Logger() *slog.Logger {
	return r.logger
}

// ColorEnabled reports whether ANSI colors are enabled on primary output.
func (r *Reporter) ColorEnabled() bool {
	return r.color
}

// PrintBackupSummary outputs the backup run or dry-run summary in human or JSON format.
func (r *Reporter) PrintBackupSummary(summary *backup.Summary) error {
	if summary == nil {
		return fmt.Errorf("backup summary cannot be nil")
	}

	if r.opts.JSON {
		return r.printBackupSummaryJSON(summary)
	}
	return r.printBackupSummaryHuman(summary)
}

type jsonProfileSummary struct {
	Profile  string `json:"profile"`
	Planned  int    `json:"planned"`
	Copied   int    `json:"copied"`
	Cloned   int    `json:"cloned"`
	Streamed int    `json:"streamed"`
	Symlinks int    `json:"symlinks"`
	Dirs     int    `json:"dirs"`
	Deleted  int    `json:"deleted"`
	Skipped  int    `json:"skipped"`
	Errors   int    `json:"errors"`
}

type jsonBackupTotals struct {
	Planned  int `json:"planned"`
	Copied   int `json:"copied"`
	Cloned   int `json:"cloned"`
	Streamed int `json:"streamed"`
	Symlinks int `json:"symlinks"`
	Dirs     int `json:"dirs"`
	Deleted  int `json:"deleted"`
	Skipped  int `json:"skipped"`
	Errors   int `json:"errors"`
}

type jsonOperationResult struct {
	Profile    string `json:"profile"`
	Kind       string `json:"kind"`
	SourcePath string `json:"source_path"`
	DestPath   string `json:"dest_path"`
	Method     string `json:"method,omitempty"`
	DryRun     bool   `json:"dry_run,omitempty"`
	Error      string `json:"error,omitempty"`
}

type jsonDeleteResult struct {
	Profile  string `json:"profile"`
	Kind     string `json:"kind"`
	DestPath string `json:"dest_path"`
	DryRun   bool   `json:"dry_run,omitempty"`
	Error    string `json:"error,omitempty"`
}

type jsonHookResult struct {
	Scope      string `json:"scope"`
	Profile    string `json:"profile,omitempty"`
	Command    string `json:"command"`
	Workdir    string `json:"workdir"`
	OnError    string `json:"on_error"`
	Status     string `json:"status"`
	DryRun     bool   `json:"dry_run,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"`
	SkipReason string `json:"skip_reason,omitempty"`
	ExitCode   int    `json:"exit_code,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Stdout     string `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	Error      string `json:"error,omitempty"`
}

type jsonSkippedEntry struct {
	Profile    string `json:"profile"`
	SourcePath string `json:"source_path,omitempty"`
	DestPath   string `json:"dest_path,omitempty"`
	Reason     string `json:"reason"`
	Detail     string `json:"detail,omitempty"`
}

type jsonOperationError struct {
	Profile    string `json:"profile,omitempty"`
	SourcePath string `json:"source_path,omitempty"`
	DestPath   string `json:"dest_path,omitempty"`
	Error      string `json:"error"`
}

type jsonBackupSummary struct {
	DryRun    bool                  `json:"dry_run"`
	Aborted   bool                  `json:"aborted"`
	Profiles  []jsonProfileSummary  `json:"profiles"`
	Totals    jsonBackupTotals      `json:"totals"`
	Results   []jsonOperationResult `json:"results,omitempty"`
	Deletions []jsonDeleteResult    `json:"deletions,omitempty"`
	Hooks     []jsonHookResult      `json:"hooks,omitempty"`
	Skipped   []jsonSkippedEntry    `json:"skipped,omitempty"`
	Errors    []jsonOperationError  `json:"errors,omitempty"`
}

func (r *Reporter) printBackupSummaryJSON(summary *backup.Summary) error {
	payload := jsonBackupSummary{
		DryRun:   summary.DryRun,
		Aborted:  summary.Aborted,
		Profiles: make([]jsonProfileSummary, 0, len(summary.Profiles)),
	}

	for _, ps := range summary.Profiles {
		payload.Profiles = append(payload.Profiles, jsonProfileSummary{
			Profile:  ps.Profile,
			Planned:  ps.Planned,
			Copied:   ps.Copied,
			Cloned:   ps.Cloned,
			Streamed: ps.Streamed,
			Symlinks: ps.Symlinks,
			Dirs:     ps.Dirs,
			Deleted:  ps.Deleted,
			Skipped:  ps.Skipped,
			Errors:   ps.Errors,
		})
		payload.Totals.Planned += ps.Planned
		payload.Totals.Copied += ps.Copied
		payload.Totals.Cloned += ps.Cloned
		payload.Totals.Streamed += ps.Streamed
		payload.Totals.Symlinks += ps.Symlinks
		payload.Totals.Dirs += ps.Dirs
		payload.Totals.Deleted += ps.Deleted
		payload.Totals.Skipped += ps.Skipped
		payload.Totals.Errors += ps.Errors
	}
	for _, opErr := range summary.Errors {
		if opErr.Profile == "" {
			payload.Totals.Errors++
		}
	}

	if summary.DryRun || r.opts.Verbose {
		payload.Results = make([]jsonOperationResult, 0, len(summary.Results))
		for _, res := range summary.Results {
			item := jsonOperationResult{
				Profile:    res.Operation.Profile,
				Kind:       string(res.Operation.Kind),
				SourcePath: res.Operation.SourcePath,
				DestPath:   res.Operation.DestPath,
				Method:     string(res.Method),
				DryRun:     res.DryRun,
			}
			if res.Err != nil {
				item.Error = res.Err.Error()
			}
			payload.Results = append(payload.Results, item)
		}

		if len(summary.DeleteResults) > 0 {
			payload.Deletions = make([]jsonDeleteResult, 0, len(summary.DeleteResults))
			for _, dres := range summary.DeleteResults {
				item := jsonDeleteResult{
					Profile:  dres.Operation.Profile,
					Kind:     string(dres.Operation.Kind),
					DestPath: dres.Operation.DestPath,
					DryRun:   dres.DryRun,
				}
				if dres.Err != nil {
					item.Error = dres.Err.Error()
				}
				payload.Deletions = append(payload.Deletions, item)
			}
		}
	}

	if len(summary.Hooks) > 0 {
		payload.Hooks = make([]jsonHookResult, 0, len(summary.Hooks))
		for _, h := range summary.Hooks {
			onError := h.OnError
			if onError == "" {
				onError = config.HookOnErrorFail
			}
			item := jsonHookResult{
				Scope:      string(h.Scope),
				Profile:    h.Profile,
				Command:    h.Command,
				Workdir:    h.Workdir,
				OnError:    string(onError),
				Status:     hookStatus(h),
				DryRun:     h.DryRun,
				Skipped:    h.Skipped,
				SkipReason: h.SkipReason,
				ExitCode:   h.ExitCode,
				DurationMs: h.Duration.Milliseconds(),
				Stdout:     h.Stdout,
				Stderr:     h.Stderr,
			}
			if h.Err != nil {
				item.Error = h.Err.Error()
			}
			payload.Hooks = append(payload.Hooks, item)
		}
	}

	if r.opts.Verbose && len(summary.Skipped) > 0 {
		payload.Skipped = make([]jsonSkippedEntry, 0, len(summary.Skipped))
		for _, sk := range summary.Skipped {
			payload.Skipped = append(payload.Skipped, jsonSkippedEntry{
				Profile:    sk.Profile,
				SourcePath: sk.SourcePath,
				DestPath:   sk.DestPath,
				Reason:     string(sk.Reason),
				Detail:     sk.Detail,
			})
		}
	}

	if len(summary.Errors) > 0 {
		payload.Errors = make([]jsonOperationError, 0, len(summary.Errors))
		for _, opErr := range summary.Errors {
			payload.Errors = append(payload.Errors, jsonOperationError{
				Profile:    opErr.Profile,
				SourcePath: opErr.SourcePath,
				DestPath:   opErr.DestPath,
				Error:      opErr.Err.Error(),
			})
		}
	}

	return r.writeJSON(payload)
}

func (r *Reporter) printBackupSummaryHuman(summary *backup.Summary) error {
	if (r.opts.Verbose || summary.DryRun) && !r.opts.Quiet {
		for _, res := range summary.Results {
			tag := string(res.Operation.Kind)
			if res.DryRun {
				tag = "dry-run " + string(res.Operation.Kind)
			} else if res.Method != "" {
				tag = string(res.Method)
			}
			if _, err := fmt.Fprintf(r.out, "  [%s] (%s) %s -> %s\n", tag, res.Operation.Profile, res.Operation.SourcePath, res.Operation.DestPath); err != nil {
				return err
			}
		}

		for _, dres := range summary.DeleteResults {
			tag := "delete:" + string(dres.Operation.Kind)
			if dres.DryRun {
				tag = "dry-run delete:" + string(dres.Operation.Kind)
			} else if dres.Err != nil {
				tag = "delete-error:" + string(dres.Operation.Kind)
			}
			if _, err := fmt.Fprintf(r.out, "  [%s] (%s) %s\n", tag, dres.Operation.Profile, dres.Operation.DestPath); err != nil {
				return err
			}
		}

		if r.opts.Verbose {
			for _, sk := range summary.Skipped {
				target := sk.SourcePath
				if target == "" {
					target = sk.DestPath
				}
				if _, err := fmt.Fprintf(r.out, "  [skip:%s] (%s) %s (%s)\n", sk.Reason, sk.Profile, target, sk.Detail); err != nil {
					return err
				}
			}
		}
	}

	if err := r.printHookResultsHuman(summary.Hooks); err != nil {
		return err
	}

	if !r.opts.Quiet {
		var totals backup.ProfileSummary
		for _, ps := range summary.Profiles {
			totals.Planned += ps.Planned
			totals.PlannedDeletes += ps.PlannedDeletes
			totals.Copied += ps.Copied
			totals.Cloned += ps.Cloned
			totals.Streamed += ps.Streamed
			totals.Symlinks += ps.Symlinks
			totals.Dirs += ps.Dirs
			totals.Deleted += ps.Deleted
			totals.Skipped += ps.Skipped
			totals.Errors += ps.Errors

			if err := r.printProfileSummaryLine(summary.DryRun, ps); err != nil {
				return err
			}
		}
		for _, opErr := range summary.Errors {
			if opErr.Profile == "" {
				totals.Errors++
			}
		}

		if err := r.printTotalSummaryLine(summary.DryRun, summary.Aborted, totals); err != nil {
			return err
		}
	}

	for _, opErr := range summary.Errors {
		prefix := colorize("error", ansiRed, r.errColor)
		scope := opErr.Profile
		if scope == "" {
			scope = "global"
		}
		target := opErr.SourcePath
		if target == "" {
			target = opErr.DestPath
		}
		if _, err := fmt.Fprintf(r.errOut, "%s (%s): %s: %v\n", prefix, scope, target, opErr.Err); err != nil {
			return err
		}
	}

	return nil
}

func (r *Reporter) printHookResultsHuman(hooks []backup.HookResult) error {
	for _, h := range hooks {
		scope := hookScopeLabel(h)
		switch {
		case h.DryRun:
			if !r.opts.Quiet {
				if _, err := fmt.Fprintf(r.out, "  [dry-run hook] (%s) %s (in %s)\n", scope, h.Command, h.Workdir); err != nil {
					return err
				}
			}

		case h.Skipped:
			if !r.opts.Quiet {
				if h.SkipReason != "" {
					if _, err := fmt.Fprintf(r.out, "  [hook:skipped] (%s) %s (%s)\n", scope, h.Command, h.SkipReason); err != nil {
						return err
					}
				} else if _, err := fmt.Fprintf(r.out, "  [hook:skipped] (%s) %s\n", scope, h.Command); err != nil {
					return err
				}
			}

		case h.Err == nil:
			if !r.opts.Quiet {
				if h.Duration > 0 {
					if _, err := fmt.Fprintf(r.out, "  [hook:ok] (%s) %s (%s)\n", scope, h.Command, h.Duration.Round(time.Millisecond)); err != nil {
						return err
					}
				} else if _, err := fmt.Fprintf(r.out, "  [hook:ok] (%s) %s\n", scope, h.Command); err != nil {
					return err
				}
				if r.opts.Verbose {
					if err := writeHookOutput(r.out, "stdout", h.Stdout); err != nil {
						return err
					}
					if err := writeHookOutput(r.out, "stderr", h.Stderr); err != nil {
						return err
					}
				}
			}

		case isHookWarnOnly(h):
			warnTag := colorize("warning", ansiYellow, r.errColor)
			if _, err := fmt.Fprintf(r.errOut, "%s (%s): post-backup hook %q: %v\n", warnTag, scope, h.Command, h.Err); err != nil {
				return err
			}
			if err := writeHookOutput(r.errOut, "stdout", h.Stdout); err != nil {
				return err
			}
			if err := writeHookOutput(r.errOut, "stderr", h.Stderr); err != nil {
				return err
			}

		default:
			if !r.opts.Quiet {
				if _, err := fmt.Fprintf(r.out, "  [hook:failed] (%s) %s\n", scope, h.Command); err != nil {
					return err
				}
			}
			if err := writeHookOutput(r.errOut, "stdout", h.Stdout); err != nil {
				return err
			}
			if err := writeHookOutput(r.errOut, "stderr", h.Stderr); err != nil {
				return err
			}
		}
	}
	return nil
}

func hookScopeLabel(h backup.HookResult) string {
	if h.Scope == backup.HookScopeProfile {
		return "profile:" + h.Profile
	}
	return "global"
}

func isHookWarnOnly(h backup.HookResult) bool {
	if h.OnError != config.HookOnErrorWarn {
		return false
	}
	return !errors.Is(h.Err, context.Canceled) && !errors.Is(h.Err, context.DeadlineExceeded)
}

func hookStatus(h backup.HookResult) string {
	switch {
	case h.DryRun:
		return "dry_run"
	case h.Skipped:
		return "skipped"
	case h.Err == nil:
		return "ok"
	case isHookWarnOnly(h):
		return "warn"
	default:
		return "failed"
	}
}

func writeHookOutput(w io.Writer, stream, content string) error {
	trimmed := strings.TrimRight(content, "\r\n")
	if trimmed == "" {
		return nil
	}
	for _, line := range strings.Split(trimmed, "\n") {
		if _, err := fmt.Fprintf(w, "    %s: %s\n", stream, line); err != nil {
			return err
		}
	}
	return nil
}

func (r *Reporter) printProfileSummaryLine(dryRun bool, ps backup.ProfileSummary) error {
	if dryRun {
		tag := colorize("[dry-run]", ansiCyan, r.color)
		if ps.PlannedDeletes > 0 {
			_, err := fmt.Fprintf(
				r.out,
				"%s profile %s: planned=%d, planned_deletes=%d, skipped=%d, errors=%d\n",
				tag, ps.Profile, ps.Planned, ps.PlannedDeletes, ps.Skipped, ps.Errors,
			)
			return err
		}
		_, err := fmt.Fprintf(
			r.out,
			"%s profile %s: planned=%d, skipped=%d, errors=%d\n",
			tag, ps.Profile, ps.Planned, ps.Skipped, ps.Errors,
		)
		return err
	}

	_, err := fmt.Fprintf(
		r.out,
		"profile %s: copied=%d (clonefile=%d, stream=%d), symlinks=%d, dirs=%d, deleted=%d, skipped=%d, errors=%d\n",
		ps.Profile, ps.Copied, ps.Cloned, ps.Streamed, ps.Symlinks, ps.Dirs, ps.Deleted, ps.Skipped, ps.Errors,
	)
	return err
}

func (r *Reporter) printTotalSummaryLine(dryRun, aborted bool, totals backup.ProfileSummary) error {
	status := colorize("ok", ansiGreen, r.color)
	if totals.Errors > 0 {
		status = colorize("failed", ansiRed, r.color)
	} else if aborted {
		status = colorize("aborted", ansiYellow, r.color)
	}

	if dryRun {
		if totals.PlannedDeletes > 0 {
			_, err := fmt.Fprintf(
				r.out,
				"total (%s, dry-run): planned=%d, planned_deletes=%d, skipped=%d, errors=%d\n",
				status, totals.Planned, totals.PlannedDeletes, totals.Skipped, totals.Errors,
			)
			return err
		}
		_, err := fmt.Fprintf(
			r.out,
			"total (%s, dry-run): planned=%d, skipped=%d, errors=%d\n",
			status, totals.Planned, totals.Skipped, totals.Errors,
		)
		return err
	}

	_, err := fmt.Fprintf(
		r.out,
		"total (%s): copied=%d (clonefile=%d, stream=%d), symlinks=%d, dirs=%d, deleted=%d, skipped=%d, errors=%d\n",
		status, totals.Copied, totals.Cloned, totals.Streamed, totals.Symlinks, totals.Dirs, totals.Deleted, totals.Skipped, totals.Errors,
	)
	return err
}

// PrintProfileList outputs configured profiles and resolved destinations.
func (r *Reporter) PrintProfileList(cfg *config.ResolvedConfig) error {
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}

	names := cfg.ProfileNames()
	if r.opts.JSON {
		type jsonProfileItem struct {
			Name             string `json:"name"`
			Destination      string `json:"destination"`
			Sources          int    `json:"sources"`
			MirrorPaths      bool   `json:"mirror_paths"`
			Symlinks         string `json:"symlinks"`
			InheritDefaults  bool   `json:"inherit_defaults"`
			DeleteExtraneous bool   `json:"delete_extraneous"`
		}
		payload := struct {
			ConfigPath string            `json:"config_path"`
			Profiles   []jsonProfileItem `json:"profiles"`
		}{
			ConfigPath: cfg.ConfigPath,
			Profiles:   make([]jsonProfileItem, 0, len(names)),
		}
		for _, name := range names {
			p := cfg.Profiles[name]
			payload.Profiles = append(payload.Profiles, jsonProfileItem{
				Name:             p.Name,
				Destination:      p.Destination,
				Sources:          len(p.Sources),
				MirrorPaths:      p.MirrorPaths,
				Symlinks:         string(p.Symlinks),
				InheritDefaults:  p.InheritDefaults,
				DeleteExtraneous: p.DeleteExtraneous,
			})
		}
		return r.writeJSON(payload)
	}

	if r.opts.Quiet {
		return nil
	}

	tw := tabwriter.NewWriter(r.out, 0, 2, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "PROFILE\tDESTINATION\tSOURCES\tSYMLINKS\tINHERIT"); err != nil {
		return err
	}
	for _, name := range names {
		p := cfg.Profiles[name]
		if _, err := fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%t\n", p.Name, p.Destination, len(p.Sources), p.Symlinks, p.InheritDefaults); err != nil {
			return err
		}
	}
	return tw.Flush()
}

// PrintValidation outputs config and destination check results.
func (r *Reporter) PrintValidation(report ValidationReport) error {
	if r.opts.JSON {
		type jsonDestCheck struct {
			Profile     string `json:"profile"`
			Destination string `json:"destination"`
			Reachable   bool   `json:"reachable"`
			Writable    bool   `json:"writable"`
			Error       string `json:"error,omitempty"`
		}
		payload := struct {
			ConfigPath   string          `json:"config_path"`
			Valid        bool            `json:"valid"`
			ProfileCount int             `json:"profile_count"`
			SourceCount  int             `json:"source_count"`
			Destinations []jsonDestCheck `json:"destinations"`
			Warnings     []string        `json:"warnings,omitempty"`
		}{
			ConfigPath:   report.ConfigPath,
			Valid:        report.Valid,
			ProfileCount: report.ProfileCount,
			SourceCount:  report.SourceCount,
			Destinations: make([]jsonDestCheck, 0, len(report.Destinations)),
			Warnings:     report.Warnings,
		}
		for _, d := range report.Destinations {
			item := jsonDestCheck{
				Profile:     d.Profile,
				Destination: d.Destination,
				Reachable:   d.Reachable,
				Writable:    d.Writable,
			}
			if d.Err != nil {
				item.Error = d.Err.Error()
			}
			payload.Destinations = append(payload.Destinations, item)
		}
		return r.writeJSON(payload)
	}

	if !r.opts.Quiet {
		status := colorize("valid", ansiGreen, r.color)
		if !report.Valid {
			status = colorize("invalid", ansiRed, r.color)
		}
		if _, err := fmt.Fprintf(
			r.out,
			"config %s (%s): %d profiles, %d sources\n",
			report.ConfigPath, status, report.ProfileCount, report.SourceCount,
		); err != nil {
			return err
		}
	}

	for _, d := range report.Destinations {
		if d.Reachable && d.Writable {
			if !r.opts.Quiet {
				okTag := colorize("ok", ansiGreen, r.color)
				if _, err := fmt.Fprintf(r.out, "  destination %s (%s): %s\n", d.Profile, d.Destination, okTag); err != nil {
					return err
				}
			}
			continue
		}

		errTag := colorize("error", ansiRed, r.errColor)
		if _, err := fmt.Fprintf(r.errOut, "  destination %s (%s): %s: %v\n", d.Profile, d.Destination, errTag, d.Err); err != nil {
			return err
		}
	}

	for _, warn := range report.Warnings {
		warnTag := colorize("warning", ansiYellow, r.errColor)
		if _, err := fmt.Fprintf(r.errOut, "%s: %s\n", warnTag, warn); err != nil {
			return err
		}
	}

	return nil
}

// PrintInit outputs the result of `kura init`.
func (r *Reporter) PrintInit(path string, overwritten bool) error {
	if r.opts.JSON {
		return r.writeJSON(struct {
			Path        string `json:"path"`
			Overwritten bool   `json:"overwritten"`
		}{
			Path:        path,
			Overwritten: overwritten,
		})
	}

	if r.opts.Quiet {
		return nil
	}

	action := "Created"
	if overwritten {
		action = "Overwrote"
	}
	if _, err := fmt.Fprintf(r.out, "%s config at %s\n", action, path); err != nil {
		return err
	}
	_, err := fmt.Fprintln(r.out, "Next: edit the file, then run `kura validate` and `kura backup --dry-run`.")
	return err
}

// PrintVersion outputs build and runtime version metadata.
func (r *Reporter) PrintVersion(info VersionInfo) error {
	if r.opts.JSON {
		return r.writeJSON(info)
	}

	if r.opts.Quiet {
		_, err := fmt.Fprintln(r.out, info.Version)
		return err
	}

	_, err := fmt.Fprintf(
		r.out,
		"kura %s (commit: %s, built: %s, go: %s, %s/%s)\n",
		info.Version, info.Commit, info.Date, info.GoVersion, info.OS, info.Arch,
	)
	return err
}

// PrintError outputs a fatal command error in human or JSON format.
func (r *Reporter) PrintError(code int, err error) error {
	if err == nil {
		return nil
	}

	if r.opts.JSON {
		return r.writeJSON(struct {
			Error    string `json:"error"`
			ExitCode int    `json:"exit_code"`
		}{
			Error:    err.Error(),
			ExitCode: code,
		})
	}

	prefix := colorize("error", ansiRed, r.errColor)
	_, wErr := fmt.Fprintf(r.errOut, "%s: %v\n", prefix, err)
	return wErr
}

func (r *Reporter) writeJSON(v any) error {
	enc := json.NewEncoder(r.out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode JSON output: %w", err)
	}
	return nil
}

func colorize(text, ansi string, enabled bool) string {
	if !enabled {
		return text
	}
	return ansi + text + ansiReset
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}
