// Package git runs the few git commands istack needs.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const notARepository = 128 // what git exits with outside a work tree

// Environ is the environment without what names a repository. The folder a command runs in names
// it, and a GIT_DIR or GIT_INDEX_FILE left by a git hook would name another.
func Environ() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX"}, name)
	})
}

// Output runs git in dir and returns what it printed, without the final newline.
func Output(ctx context.Context, dir string, args ...string) (string, error) {
	return output(ctx, dir, Environ(), "", args, 0)
}

// Contact is Output for a command that talks to GitHub. A connection can get no answer at all, and
// git would wait minutes for it. So one that takes longer than patience is stopped. The error is
// context.DeadlineExceeded then, unless ctx itself ended.
func Contact(ctx context.Context, dir string, patience time.Duration, args ...string) (string, error) {
	one, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	// The program that git talks to GitHub with can outlive it and hold the output open.
	out, err := output(one, dir, Environ(), "", args, time.Second)
	if err != nil && ctx.Err() == nil && one.Err() != nil {
		return "", fmt.Errorf("git %s: no answer within %s: %w", strings.Join(args, " "), patience, one.Err())
	}
	return out, err
}

// Input is Output for a command that reads text.
func Input(ctx context.Context, dir, text string, args ...string) (string, error) {
	return output(ctx, dir, Environ(), text, args, 0)
}

// InHook is Output for a command that git itself started from a hook. It reads and writes the
// index git named there, which "git commit -a" keeps apart from the usual one.
func InHook(ctx context.Context, dir string, args ...string) (string, error) {
	return output(ctx, dir, os.Environ(), "", args, 0)
}

func output(ctx context.Context, dir string, env []string, stdin string, args []string, leave time.Duration) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	Gently(cmd)
	cmd.WaitDelay = leave
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	// Git itself ended well then, and only a program it started, such as ssh, stays.
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

// Clashes names the files that git can't merge by itself when it merges two commits.
func Clashes(ctx context.Context, dir, one, two string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", one, two)
	cmd.Dir = dir
	cmd.Env = Environ()
	Gently(cmd)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err == nil {
		return nil, nil
	}
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return nil, fmt.Errorf("git merge-tree: %w", err)
	}
	return Paths(string(out))[1:], nil // The tree comes first.
}

// Gently makes a stopped run interrupt git instead of killing it, so git takes its lock files
// away and the next command works.
func Gently(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
}

// Toplevel returns the root of the repository that holds dir.
func Toplevel(ctx context.Context, dir string) (string, error) {
	root, err := Output(ctx, dir, "rev-parse", "--show-toplevel")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == notARepository {
		return "", errors.New("not in a git repository")
	}
	return root, err
}

// CommonDir returns the folder that holds the repository of dir. Every worktree of one
// repository has the same one.
func CommonDir(ctx context.Context, dir string) (string, error) {
	// git before 2.31 has no --path-format and answers from dir, so the path is resolved here.
	common, err := Output(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	return filepath.EvalSymlinks(common)
}

// Main returns the folder of the repository's main checkout. Every worktree has the same one,
// also after the worktree is deleted.
func Main(ctx context.Context, dir string) (string, error) {
	common, err := CommonDir(ctx, dir)
	if err != nil {
		return "", err
	}
	// A submodule and a bare repository have no checkout around their git folder.
	if filepath.Base(common) != ".git" {
		return common, nil
	}
	return filepath.Dir(common), nil
}

// Keep returns a folder for istack's own files inside the repository's git folder, where they
// are never committed. Every worktree of one repository has the same one.
func Keep(ctx context.Context, dir string, parts ...string) (string, error) {
	common, err := CommonDir(ctx, dir)
	if err != nil {
		return "", err
	}
	folder := filepath.Join(append([]string{common, "istack"}, parts...)...)
	return folder, os.MkdirAll(folder, 0o700)
}

// ExitCode is what a failed git command ended with, 0 for anything else.
func ExitCode(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	return 0
}

// Clean fails when the checkout holds anything that is not committed, new files included.
func Clean(ctx context.Context, dir string) error {
	// Said out loud, because a user can hide new files in their own settings.
	changes, err := Output(ctx, dir, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return err
	}
	if changes != "" {
		return fmt.Errorf("these files are not committed. Commit them, or add them to .gitignore:\n%s", changes)
	}
	return nil
}

// Contains reports whether commit is part of the history of head.
func Contains(ctx context.Context, dir, head, commit string) (bool, error) {
	_, err := Output(ctx, dir, "merge-base", "--is-ancestor", commit, head)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// Fetch brings one branch from origin and returns its newest commit.
func Fetch(ctx context.Context, dir, branch string) (string, error) {
	if _, err := Output(ctx, dir, "fetch", "--quiet", "origin", "refs/heads/"+branch); err != nil {
		return "", err
	}
	return Output(ctx, dir, "rev-parse", "FETCH_HEAD")
}

// Paths splits what git prints with -z.
func Paths(output string) []string {
	return strings.FieldsFunc(output, func(r rune) bool { return r == 0 })
}
