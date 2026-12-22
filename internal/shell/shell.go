// Package shell runs a project's own commands through /bin/sh, so a check is any command in
// any language.
package shell

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// ErrInterrupted is returned when Ctrl-C stopped a command.
var ErrInterrupted = errors.New("interrupted")

// SkipCode is the exit code of a check that had nothing to do or could not run, as in Automake.
const SkipCode = 77

// How much of a failed command's output is worth reading again.
const (
	tailLines = 100
	tailWidth = 500
)

// Result is how a command ended.
type Result struct {
	Reason  string // why it failed, "" when it passed
	Skipped bool   // it ended with SkipCode
	Tail    string // the end of what it printed; only Quiet fills it
}

// Stream runs command with its output going where the caller's goes.
func Stream(ctx context.Context, dir, command string, stdin io.Reader, stdout, stderr io.Writer, env []string) (Result, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Env = append(os.Environ(), env...)
	// Ctrl-C reaches the command as the interrupt it expects, not as a kill.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second

	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil || interrupted(err):
		return Result{}, ErrInterrupted
	case err == nil:
		return Result{}, nil
	case errors.As(err, &exit):
		return Result{Reason: exit.Error(), Skipped: exit.ExitCode() == SkipCode}, nil
	default:
		return Result{}, fmt.Errorf("can't run /bin/sh: %w", err)
	}
}

// Quiet runs command with its output going to the file log, and returns the end of it.
func Quiet(ctx context.Context, dir, command, log string, env []string) (Result, error) {
	file, err := os.OpenFile(log, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	if err != nil {
		return Result{}, err
	}
	defer file.Close()
	result, err := Stream(ctx, dir, command, nil, file, file, env)
	if err != nil {
		return Result{}, err
	}
	result.Tail, err = tail(file)
	return result, err
}

func tail(file io.ReadSeeker) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	var kept []string
	lines := bufio.NewReader(file)
	for {
		line, err := lines.ReadString('\n')
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			if len(line) > tailWidth {
				line = strings.ToValidUTF8(line[:tailWidth], "") + "…"
			}
			kept = append(kept, line)
			kept = kept[max(0, len(kept)-tailLines):]
		}
		if errors.Is(err, io.EOF) {
			return strings.Join(kept, "\n"), nil
		}
		if err != nil {
			return "", err
		}
	}
}

// A Ctrl-C in the terminal reaches the command directly, and it can end before this process has
// seen the signal.
func interrupted(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGINT
}
