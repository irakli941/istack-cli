// Package prove shows that a test catches the bug it was written for: it passes with the fix
// and fails without it. A test that passes both ways proves nothing.
package prove

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/shell"
)

const proofs = "proofs"

// Run runs command with the fix, takes everything but the tests back to where the branch left
// main, runs it again and puts the fix back. It reports whether the test failed only without
// the fix, and remembers that for the merge.
func Run(ctx context.Context, root string, cfg config.Config, command string, out io.Writer) (bool, error) {
	if len(cfg.Tests) == 0 {
		return false, fmt.Errorf(`%s has no "tests: <path>" line, so there is no telling the test from the fix`, config.Path)
	}
	if err := git.Clean(ctx, root); err != nil {
		return false, err
	}
	head, err := git.Output(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	if _, err := git.Fetch(ctx, root, "main"); err != nil {
		return false, err
	}
	before, err := git.Output(ctx, root, "merge-base", "FETCH_HEAD", "HEAD")
	if err != nil {
		return false, err
	}
	changed := func(paths ...string) ([]string, error) {
		listed, err := git.Output(ctx, root, append([]string{"diff", "--name-only", "-z", "--no-renames", before, "HEAD", "--"}, paths...)...)
		return git.Paths(listed), err
	}
	tests, err := changed(cfg.Tests...)
	if err != nil {
		return false, err
	}
	all, err := changed()
	if err != nil {
		return false, err
	}
	fix := slices.DeleteFunc(all, func(file string) bool { return slices.Contains(tests, file) })
	if len(tests) == 0 || len(fix) == 0 {
		return false, fmt.Errorf("this branch has %d changed tests and %d other changed files. A proof needs both, committed", len(tests), len(fix))
	}

	log := filepath.Join(os.TempDir(), "istack-prove-"+head[:12]+".log")
	defer func() { _ = os.Remove(log) }()
	try := func(what string) (failed bool, err error) {
		fmt.Fprintf(out, "> %s: %s\n", what, command)
		result, err := shell.Quiet(ctx, root, command, log, nil)
		if err != nil {
			return false, err
		}
		if result.Reason != "" {
			fmt.Fprintln(out, result.Tail)
		}
		return result.Reason != "", nil
	}

	failed, err := try("with the fix")
	if err != nil {
		return false, err
	}
	if failed {
		fmt.Fprintln(out, "not proved: the test fails with the fix too")
		return false, nil
	}
	if err := git.Clean(ctx, root); err != nil {
		return false, fmt.Errorf("the test changed the checkout: %w", err)
	}

	failed, err = without(ctx, root, before, fix, out, func() (bool, error) { return try("without the fix") })
	if err != nil {
		return false, err
	}
	if !failed {
		fmt.Fprintln(out, "not proved: the test passes without the fix, so it doesn't catch the bug")
		return false, nil
	}
	folder, err := git.Keep(ctx, root, proofs)
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(folder, head), []byte(command), 0o600); err != nil {
		return false, err
	}
	fmt.Fprintln(out, "proved: it fails without the fix and passes with it. Read the failure above: it should be the bug, not a missing name")
	return true, nil
}

// without calls run while files are as they were at commit, and puts them back however run ends.
func without(ctx context.Context, root, commit string, files []string, out io.Writer, run func() (bool, error)) (failed bool, err error) {
	// Ctrl-C stops the test. It must not stop the way back.
	back := context.WithoutCancel(ctx)
	restore := func(source string) error {
		_, err := git.Output(back, root, append([]string{"--literal-pathspecs", "restore", "--source=" + source, "--staged", "--worktree", "--"}, files...)...)
		return err
	}
	fmt.Fprintln(out, "Taking the fix out for a moment. If this is cut short, bring it back with: git restore --source=HEAD --staged --worktree .")
	defer func() {
		if problem := restore("HEAD"); problem != nil {
			err = errors.Join(err, fmt.Errorf("could not bring the fix back. Run: git restore --source=HEAD --staged --worktree . (%w)", problem))
		}
	}()
	if err := restore(commit); err != nil {
		return false, err
	}
	return run()
}

// Find returns the command that proved a commit this branch has and base doesn't, or "".
func Find(ctx context.Context, root, base string) (string, error) {
	folder, err := git.Keep(ctx, root, proofs)
	if err != nil {
		return "", err
	}
	commits, err := git.Output(ctx, root, "rev-list", base+"..HEAD")
	if err != nil {
		return "", err
	}
	for commit := range strings.FieldsSeq(commits) {
		if command, err := os.ReadFile(filepath.Join(folder, commit)); err == nil {
			return string(command), nil
		}
	}
	return "", nil
}
