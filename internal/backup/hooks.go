package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/EndlessTrax/kura/internal/config"
	"github.com/EndlessTrax/kura/internal/macos"
)

const (
	maxHookOutputBytes   = 64 * 1024
	hookWaitDelay        = 2 * time.Second
	hookShellPath        = "/bin/sh"
	hookTruncationMarker = "\n... [output truncated at 64 KiB]"
)

// HookScope identifies whether a post-backup hook runs per profile or globally.
type HookScope string

const (
	// HookScopeProfile indicates a hook configured under profiles.<name>.hooks.post_backup.
	HookScopeProfile HookScope = "profile"
	// HookScopeGlobal indicates a hook configured under top-level hooks.post_backup.
	HookScopeGlobal HookScope = "global"
)

// HookRequest supplies all inputs needed to execute a single post-backup hook.
type HookRequest struct {
	Scope   HookScope
	Profile string
	Hook    config.ResolvedHook
	Env     []string
}

// HookResult records the outcome, timing, and bounded output of a planned or executed hook.
type HookResult struct {
	Scope      HookScope
	Profile    string
	Command    string
	Workdir    string
	OnError    config.HookOnError
	DryRun     bool
	Skipped    bool
	SkipReason string
	Duration   time.Duration
	ExitCode   int
	Stdout     string
	Stderr     string
	Err        error
}

// HookExecutor runs a single post-backup hook request and returns its outcome.
type HookExecutor interface {
	RunHook(ctx context.Context, req HookRequest) HookResult
}

// ShellHookExecutor executes post-backup hooks using /bin/sh -c with bounded
// timeouts, process-group teardown, and capped stdout/stderr capture.
type ShellHookExecutor struct{}

// NewShellHookExecutor creates a ShellHookExecutor.
func NewShellHookExecutor() *ShellHookExecutor {
	return &ShellHookExecutor{}
}

// RunHook validates req.Hook.Workdir and runs req.Hook.Command via /bin/sh -c
// under a timeout derived from ctx.
func (e *ShellHookExecutor) RunHook(ctx context.Context, req HookRequest) HookResult {
	onError := req.Hook.OnError
	if onError == "" {
		onError = config.HookOnErrorFail
	}

	res := HookResult{
		Scope:   req.Scope,
		Profile: req.Profile,
		Command: req.Hook.Command,
		Workdir: req.Hook.Workdir,
		OnError: onError,
	}

	if err := ctx.Err(); err != nil {
		res.ExitCode = -1
		res.Err = fmt.Errorf("hook canceled: %w", err)
		return res
	}
	if strings.TrimSpace(req.Hook.Command) == "" {
		res.ExitCode = -1
		res.Err = fmt.Errorf("hook command cannot be empty")
		return res
	}
	if strings.TrimSpace(req.Hook.Workdir) == "" {
		res.ExitCode = -1
		res.Err = fmt.Errorf("hook workdir cannot be empty")
		return res
	}

	fi, err := os.Stat(req.Hook.Workdir)
	if err != nil {
		res.ExitCode = -1
		res.Err = macos.AnnotateTCCError(req.Hook.Workdir, fmt.Errorf("hook workdir %q: %w", req.Hook.Workdir, err))
		return res
	}
	if !fi.IsDir() {
		res.ExitCode = -1
		res.Err = fmt.Errorf("hook workdir %q is not a directory", req.Hook.Workdir)
		return res
	}

	timeout := req.Hook.Timeout
	if timeout <= 0 {
		timeout = config.DefaultHookTimeout
	}

	hookCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(hookCtx, hookShellPath, "-c", req.Hook.Command) //nolint:gosec // G204: user-configured post-backup hook
	cmd.Dir = req.Hook.Workdir
	cmd.Env = append(os.Environ(), req.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); killErr != nil {
			if errors.Is(killErr, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return killErr
		}
		return nil
	}
	cmd.WaitDelay = hookWaitDelay

	stdoutBuf := newLimitedBuffer(maxHookOutputBytes)
	stderrBuf := newLimitedBuffer(maxHookOutputBytes)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	start := time.Now()
	if startErr := cmd.Start(); startErr != nil {
		res.Duration = time.Since(start)
		if ctx.Err() != nil {
			res.ExitCode = -1
			res.Err = fmt.Errorf("hook canceled: %w", ctx.Err())
			return res
		}
		if errors.Is(hookCtx.Err(), context.DeadlineExceeded) {
			res.ExitCode = -1
			res.Err = fmt.Errorf("hook timed out after %s", timeout)
			return res
		}
		res.ExitCode = -1
		res.Err = fmt.Errorf("start hook: %w", startErr)
		return res
	}

	pgid := cmd.Process.Pid
	waitDone := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-hookCtx.Done():
			if pgid > 0 {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		case <-waitDone:
		}
	}()

	runErr := cmd.Wait()
	close(waitDone)
	<-watcherDone
	if pgid > 0 {
		// Tear down any backgrounded descendants left in the hook's process group
		// after the shell exited (including WaitDelay pipe-drain expirations).
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
	res.Duration = time.Since(start)
	res.Stdout = stdoutBuf.String()
	res.Stderr = stderrBuf.String()

	if ctx.Err() != nil {
		res.ExitCode = -1
		res.Err = fmt.Errorf("hook canceled: %w", ctx.Err())
		return res
	}
	if errors.Is(hookCtx.Err(), context.DeadlineExceeded) {
		res.ExitCode = -1
		res.Err = fmt.Errorf("hook timed out after %s", timeout)
		return res
	}
	if runErr == nil {
		res.ExitCode = 0
		return res
	}

	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		res.ExitCode = exitErr.ExitCode()
		if res.ExitCode >= 0 {
			res.Err = fmt.Errorf("hook exited with status %d", res.ExitCode)
		} else {
			res.Err = fmt.Errorf("hook terminated: %w", runErr)
		}
		return res
	}

	res.ExitCode = -1
	res.Err = fmt.Errorf("run hook: %w", runErr)
	return res
}

func buildHookEnv(configPath string, profiles []string, profile, destination string, copied, deleted, errCount int) []string {
	return []string{
		"KURA_CONFIG_PATH=" + configPath,
		"KURA_PROFILES=" + strings.Join(profiles, ","),
		"KURA_PROFILE=" + profile,
		"KURA_DESTINATION=" + destination,
		"KURA_COPIED=" + strconv.Itoa(copied),
		"KURA_DELETED=" + strconv.Itoa(deleted),
		"KURA_ERRORS=" + strconv.Itoa(errCount),
		"KURA_DRY_RUN=false",
	}
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.limit <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}

	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}
		return len(p), nil
	}

	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}

	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.truncated {
		return b.buf.String() + hookTruncationMarker
	}
	return b.buf.String()
}
