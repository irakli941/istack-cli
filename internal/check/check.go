// Package check runs every check a merge needs on this machine and prints the summary that
// goes in the pull request.
package check

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
)

// ErrInterrupted is returned when Ctrl-C stopped the run.
var ErrInterrupted = errors.New("interrupted")

// Options says where to run and where to print.
type Options struct {
	Root   string
	PR     int // 0 when no pull request was named
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Events events.Log
}

// Run runs the checks of cfg in order and stops at the first failure. Every run also switches
// the project's git hooks on. It reports whether every check passed.
func Run(ctx context.Context, cfg config.Config, o Options) (bool, error) {
	if _, err := git.Output(ctx, o.Root, "config", "core.hooksPath", ".githooks"); err != nil {
		return false, err
	}
	for _, needed := range []string{"lint", "test"} {
		if !cfg.Has(needed) {
			return false, fmt.Errorf("%s has no \"check %s: <command>\". Every project has a strict linter and tests", config.Path, needed)
		}
	}

	held, err := takePlace(ctx, o.Stdout)
	if err != nil {
		return false, err
	}
	defer held.Close()

	var summary []string
	passed, failed := true, ""
	for _, c := range cfg.Checks {
		switch {
		case !passed:
			summary = append(summary, "- not run: "+c.Name)
		case len(config.Blanks(c.Command)) > 0:
			summary = append(summary, fmt.Sprintf("- skip %s: not chosen yet", c.Name))
		default:
			fmt.Fprintf(o.Stdout, "\n> %s: %s\n", c.Name, c.Command)
			started := time.Now()
			var reason string
			reason, err = shell(ctx, o, c.Command)
			if err != nil {
				return false, err
			}
			if reason != "" {
				passed, failed = false, c.Name
			}
			o.record(c.Name, reason)
			summary = append(summary, fmt.Sprintf("- %s %s: %ds", verdict(passed), c.Name, int(time.Since(started).Seconds())))
		}
	}
	if o.PR != 0 && passed {
		var note string
		passed, note = screens(ctx, o, cfg.Screens)
		if passed {
			o.record("screens", "")
		} else {
			failed = "screens"
			o.record("screens", note)
		}
		summary = append(summary, fmt.Sprintf("- %s screens: %s", verdict(passed), note))
	}

	// The line without a check closes the run. A run that was stopped never writes it.
	if passed {
		o.record("", "")
	} else {
		o.record("", failed+" failed")
	}

	fmt.Fprintf(o.Stdout, "\n## Local checks (%s, %s)\n", revision(ctx, o.Root), time.Now().UTC().Format("2006-01-02 15:04 UTC"))
	for _, line := range summary {
		fmt.Fprintln(o.Stdout, line)
	}
	return passed, nil
}

// record logs one check: passed when reason is empty.
func (o Options) record(check, reason string) {
	result := events.Pass
	if reason != "" {
		result = events.Fail
	}
	o.Events.Record(events.Event{Project: o.Root, Command: "check", Check: check, Result: result, Reason: reason})
}

func verdict(passed bool) string {
	if passed {
		return "pass"
	}
	return "FAIL"
}

// shell runs one check through /bin/sh, so a check is any command in any language. It returns
// why the check failed, or "" when it passed.
func shell(ctx context.Context, o Options, command string) (reason string, err error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = o.Root
	cmd.Stdin, cmd.Stdout, cmd.Stderr = o.Stdin, o.Stdout, o.Stderr
	cmd.Env = append(os.Environ(), events.RunEnv+"="+o.Events.Run)
	// Ctrl-C reaches the check as the interrupt it expects, not as a kill.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second

	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil || interrupted(err):
		return "", ErrInterrupted
	case err == nil:
		return "", nil
	case errors.As(err, &exit):
		return exit.Error(), nil
	default:
		return "", fmt.Errorf("can't run /bin/sh: %w", err)
	}
}

// A Ctrl-C in the terminal reaches the check directly, and it can end before this process has
// seen the signal.
func interrupted(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGINT
}

func revision(ctx context.Context, root string) string {
	head, err := git.Output(ctx, root, "rev-parse", "--short", "HEAD")
	if err != nil {
		head = "no commits yet"
	}
	if changes, err := git.Output(ctx, root, "status", "--porcelain"); err == nil && changes != "" {
		head += ", with uncommitted changes"
	}
	return head
}
