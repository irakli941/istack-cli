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
)

const notARepository = 128 // what git exits with outside a work tree

// Output runs git in dir and returns what it printed, without the final newline.
func Output(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	// The folder names the repository. A GIT_DIR left in the environment would name another.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return name == "GIT_DIR" || name == "GIT_WORK_TREE" || name == "GIT_COMMON_DIR"
	})
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSuffix(string(out), "\n"), nil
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
