package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"
)

// UpdateChildEnv and UpdateExitCode are shared across launcher and backend versions.
const (
	UpdateChildEnv = "WSB_UPDATE_CHILD"
	UpdateExitCode = 42
)

func RunUpdateLauncher() int {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runUpdateLauncher(ctx, executable, runUpdateChild)
}

func runUpdateLauncher(ctx context.Context, executable string, run func(context.Context, string) (int, time.Duration)) int {
	justUpdated := false
	for ctx.Err() == nil {
		code, lifetime := run(ctx, executable)
		if ctx.Err() != nil {
			return code
		}
		if code == UpdateExitCode {
			justUpdated = true
			continue
		}
		if !justUpdated || lifetime >= time.Minute {
			return code
		}
		if err := rollbackUpdate(executable); err != nil {
			fmt.Fprintln(os.Stderr, "Update rollback failed:", err)
			return 1
		}
		justUpdated = false
	}
	return 0
}

func runUpdateChild(ctx context.Context, executable string) (int, time.Duration) {
	cmd := exec.CommandContext(ctx, executable, os.Args[1:]...)
	cmd.Env = append(os.Environ(), UpdateChildEnv+"=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if runtime.GOOS == "windows" {
		// Windows console interrupts reach both processes in the same console.
		cmd.Cancel = nil
	} else {
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	}
	started := time.Now()
	if err := cmd.Run(); cmd.ProcessState == nil {
		fmt.Fprintln(os.Stderr, "Backend start failed:", err)
		return 1, 0
	}
	code := cmd.ProcessState.ExitCode()
	if code < 0 {
		code = 1
	}
	return code, time.Since(started)
}
