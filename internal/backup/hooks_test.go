package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/EndlessTrax/kura/internal/config"
)

func TestShellHookExecutor(t *testing.T) {
	exec := NewShellHookExecutor()

	t.Run("runs command in workdir and captures stdout, stderr, and KURA_* env", func(t *testing.T) {
		workdir := t.TempDir()
		env := buildHookEnv("/tmp/kura.yaml", []string{"alpha", "beta"}, "alpha", workdir, 3, 1, 0)

		res := exec.RunHook(context.Background(), HookRequest{
			Scope:   HookScopeProfile,
			Profile: "alpha",
			Hook: config.ResolvedHook{
				Command: `printf "pwd=%s cfg=%s profs=%s prof=%s dst=%s c=%s d=%s e=%s dry=%s\n" "$(pwd -P)" "$KURA_CONFIG_PATH" "$KURA_PROFILES" "$KURA_PROFILE" "$KURA_DESTINATION" "$KURA_COPIED" "$KURA_DELETED" "$KURA_ERRORS" "$KURA_DRY_RUN"; echo "err-msg" >&2`,
				Workdir: workdir,
				Timeout: 5 * time.Second,
				OnError: config.HookOnErrorFail,
			},
			Env: env,
		})
		if res.Err != nil {
			t.Fatalf("RunHook unexpected error: %v (stderr=%q)", res.Err, res.Stderr)
		}
		if res.ExitCode != 0 {
			t.Fatalf("ExitCode = %d, want 0", res.ExitCode)
		}
		if res.Duration <= 0 {
			t.Fatalf("expected positive Duration, got %v", res.Duration)
		}

		canonWorkdir, err := filepath.EvalSymlinks(workdir)
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}
		wantStdout := "pwd=" + canonWorkdir + " cfg=/tmp/kura.yaml profs=alpha,beta prof=alpha dst=" + workdir + " c=3 d=1 e=0 dry=false\n"
		if res.Stdout != wantStdout {
			t.Fatalf("Stdout = %q, want %q", res.Stdout, wantStdout)
		}
		if res.Stderr != "err-msg\n" {
			t.Fatalf("Stderr = %q, want %q", res.Stderr, "err-msg\\n")
		}
	})

	t.Run("validates workdir and empty command before spawning shell", func(t *testing.T) {
		missingDir := filepath.Join(t.TempDir(), "does-not-exist")
		resMissing := exec.RunHook(context.Background(), HookRequest{
			Scope: HookScopeGlobal,
			Hook: config.ResolvedHook{
				Command: "echo hi",
				Workdir: missingDir,
				Timeout: time.Second,
			},
		})
		if resMissing.Err == nil || !strings.Contains(resMissing.Err.Error(), "hook workdir") {
			t.Fatalf("expected missing workdir error, got %+v", resMissing)
		}
		if resMissing.ExitCode != -1 {
			t.Fatalf("ExitCode = %d, want -1", resMissing.ExitCode)
		}

		fileWorkdir := filepath.Join(t.TempDir(), "file.txt")
		if err := os.WriteFile(fileWorkdir, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		resFile := exec.RunHook(context.Background(), HookRequest{
			Scope: HookScopeGlobal,
			Hook: config.ResolvedHook{
				Command: "echo hi",
				Workdir: fileWorkdir,
				Timeout: time.Second,
			},
		})
		if resFile.Err == nil || !strings.Contains(resFile.Err.Error(), "is not a directory") {
			t.Fatalf("expected non-dir workdir error, got %+v", resFile)
		}

		resEmpty := exec.RunHook(context.Background(), HookRequest{
			Scope: HookScopeGlobal,
			Hook: config.ResolvedHook{
				Command: "   ",
				Workdir: t.TempDir(),
			},
		})
		if resEmpty.Err == nil || !strings.Contains(resEmpty.Err.Error(), "cannot be empty") {
			t.Fatalf("expected empty command error, got %+v", resEmpty)
		}
	})

	t.Run("captures non-zero exit code", func(t *testing.T) {
		res := exec.RunHook(context.Background(), HookRequest{
			Scope: HookScopeGlobal,
			Hook: config.ResolvedHook{
				Command: "echo fail-out; echo fail-err >&2; exit 42",
				Workdir: t.TempDir(),
				Timeout: 5 * time.Second,
			},
		})
		if res.Err == nil || !strings.Contains(res.Err.Error(), "exited with status 42") {
			t.Fatalf("expected exit 42 error, got %+v", res)
		}
		if res.ExitCode != 42 {
			t.Fatalf("ExitCode = %d, want 42", res.ExitCode)
		}
		if res.Stdout != "fail-out\n" || res.Stderr != "fail-err\n" {
			t.Fatalf("unexpected outputs stdout=%q stderr=%q", res.Stdout, res.Stderr)
		}
	})

	t.Run("timeout kills spawned child subshell process group cleanly", func(t *testing.T) {
		workdir := t.TempDir()
		pidFile := filepath.Join(workdir, "child.pid")

		start := time.Now()
		res := exec.RunHook(context.Background(), HookRequest{
			Scope: HookScopeGlobal,
			Hook: config.ResolvedHook{
				Command: `sleep 30 & echo $! > child.pid; wait`,
				Workdir: workdir,
				Timeout: 150 * time.Millisecond,
				OnError: config.HookOnErrorFail,
			},
		})
		elapsed := time.Since(start)

		if elapsed > 2*time.Second {
			t.Fatalf("RunHook took too long to terminate on timeout: %v", elapsed)
		}
		if res.Err == nil || !strings.Contains(res.Err.Error(), "hook timed out") {
			t.Fatalf("expected timeout error, got %+v", res)
		}
		if errors.Is(res.Err, context.DeadlineExceeded) {
			t.Fatalf("per-hook timeout error should not wrap context.DeadlineExceeded: %v", res.Err)
		}
		if res.ExitCode != -1 {
			t.Fatalf("ExitCode = %d, want -1", res.ExitCode)
		}

		pidBytes, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("expected child.pid written before timeout: %v", err)
		}
		childPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
		if err != nil || childPID <= 0 {
			t.Fatalf("invalid child PID %q: %v", string(pidBytes), err)
		}

		deadline := time.Now().Add(time.Second)
		for {
			killErr := syscall.Kill(childPID, 0)
			if errors.Is(killErr, syscall.ESRCH) {
				break
			}
			if time.Now().After(deadline) {
				_ = syscall.Kill(childPID, syscall.SIGKILL)
				t.Fatalf("child process %d survived process-group kill (err=%v)", childPID, killErr)
			}
			time.Sleep(15 * time.Millisecond)
		}
	})

	t.Run("parent context cancellation propagates context.Canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(100 * time.Millisecond)
			cancel()
		}()

		res := exec.RunHook(ctx, HookRequest{
			Scope: HookScopeGlobal,
			Hook: config.ResolvedHook{
				Command: "sleep 30",
				Workdir: t.TempDir(),
				Timeout: 10 * time.Second,
			},
		})
		if !errors.Is(res.Err, context.Canceled) {
			t.Fatalf("expected context.Canceled error, got %+v", res)
		}
		if res.ExitCode != -1 {
			t.Fatalf("ExitCode = %d, want -1", res.ExitCode)
		}
	})

	t.Run("truncates stdout and stderr cleanly at 64 KiB without breaking child pipes", func(t *testing.T) {
		res := exec.RunHook(context.Background(), HookRequest{
			Scope: HookScopeGlobal,
			Hook: config.ResolvedHook{
				Command: `head -c 81920 /dev/zero | tr '\0' 'a'; head -c 81920 /dev/zero | tr '\0' 'b' >&2`,
				Workdir: t.TempDir(),
				Timeout: 10 * time.Second,
			},
		})
		if res.Err != nil || res.ExitCode != 0 {
			t.Fatalf("expected exit 0 even when exceeding buffer cap, got err=%v exit=%d", res.Err, res.ExitCode)
		}

		wantLen := maxHookOutputBytes + len(hookTruncationMarker)
		if len(res.Stdout) != wantLen || !strings.HasSuffix(res.Stdout, hookTruncationMarker) {
			t.Fatalf("unexpected Stdout len=%d want=%d hasSuffix=%v", len(res.Stdout), wantLen, strings.HasSuffix(res.Stdout, hookTruncationMarker))
		}
		if len(res.Stderr) != wantLen || !strings.HasSuffix(res.Stderr, hookTruncationMarker) {
			t.Fatalf("unexpected Stderr len=%d want=%d hasSuffix=%v", len(res.Stderr), wantLen, strings.HasSuffix(res.Stderr, hookTruncationMarker))
		}
	})
}
