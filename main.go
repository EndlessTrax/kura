package main

import (
	"context"
	_ "embed"
	"os"
	"os/signal"
	"syscall"

	"github.com/EndlessTrax/kura/cmd"
)

//go:embed examples/config.yaml
var starterConfig []byte

// Build metadata injected via -ldflags at release time.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return cmd.Execute(ctx, os.Args[1:], cmd.AppOptions{
		Version:       version,
		Commit:        commit,
		Date:          date,
		StarterConfig: starterConfig,
		Stdout:        os.Stdout,
		Stderr:        os.Stderr,
	})
}
