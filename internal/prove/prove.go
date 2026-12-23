// Package prove shows that a test catches the bug it was written for: it passes with the fix
// and fails without it. A test that passes both ways proves nothing.
package prove

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

// proof is what a run that proved something leaves for the merge.
type proof struct {
	Command string
	Files   []string // the test and the fix
	Change  string   // the fingerprint of what the branch did to them
}

// fingerprint names what a range of commits does to files. It stays the same when the base
// changes other lines of them.
func fingerprint(ctx context.Context, root, commits string, files []string) (string, error) {
	args := []string{"--literal-pathspecs", "diff", "-U0", "--no-renames", "--binary", "--no-color", "--no-ext-diff", commits, "--"}
	diff, err := git.Output(ctx, root, append(args, files...)...)
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	for line := range strings.Lines(diff) {
		if !strings.HasPrefix(line, "@@ ") && !strings.HasPrefix(line, "index ") {
			_, _ = io.WriteString(sum, line)
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// Run runs command with the fix, takes everything but the tests back to where the branch left
// base, runs it again and puts the fix back. It reports whether the test failed only without
// the fix, and remembers that for the merge.
func Run(ctx context.Context, root string, cfg config.Config, base, command string, out io.Writer) (bool, error) {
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
	if _, err := git.Fetch(ctx, root, base); err != nil {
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
	fix := slices.DeleteFunc(slices.Clone(all), func(file string) bool { return slices.Contains(tests, file) })
	if len(tests) == 0 || len(fix) == 0 {
		return false, fmt.Errorf("this branch has %d changed tests and %d other changed files. A proof needs both, committed", len(tests), len(fix))
	}

	scratch, err := os.MkdirTemp("", "istack-prove-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	log := filepath.Join(scratch, "log")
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
	// A page in docs/ is no part of the proof, so writing the decision down later doesn't undo it.
	proven := slices.DeleteFunc(slices.Clone(fix), func(file string) bool {
		return strings.HasPrefix(file, "docs/") && strings.HasSuffix(file, ".md")
	})
	if len(proven) == 0 {
		proven = fix
	}
	proven = append(proven, tests...)
	change, err := fingerprint(ctx, root, before+"..HEAD", proven)
	if err != nil {
		return false, err
	}
	data, err := json.Marshal(proof{command, proven, change})
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(folder, head), data, 0o600); err != nil {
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

// Find returns the command that proved the fix on this branch, or "" when nothing did or when
// the test or the fix changed since.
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
		data, err := os.ReadFile(filepath.Join(folder, commit))
		if err != nil {
			continue
		}
		var p proof
		if err := json.Unmarshal(data, &p); err != nil {
			return "", err
		}
		change, err := fingerprint(ctx, root, base+"...HEAD", p.Files)
		if err != nil {
			return "", err
		}
		if change == p.Change {
			return p.Command, nil
		}
	}
	return "", nil
}
