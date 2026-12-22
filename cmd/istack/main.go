// Command istack runs the checks of a project made from the istack template.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/events"
)

// Set by the release build. A "go install" build reads the module's version instead.
var version string

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "istack: %v\n", err)
		return cli.Error
	}
	return cli.Run(ctx, cli.Process{
		Args:    os.Args[1:],
		Dir:     dir,
		Project: os.Getenv("CLAUDE_PROJECT_DIR"),
		Version: buildVersion(),
		Events:  events.Default(),
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	})
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "unknown"
}
