// Package prove shows that a test catches the bug it was written for: it passes with the fix, and
// without it the same test fails on its own check. A test that passes both ways proves nothing, and
// neither does one that never ran, or that failed because a name went away with the fix.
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
	"github.com/irakli941/istack-cli/internal/ledger"
	"github.com/irakli941/istack-cli/internal/place"
	"github.com/irakli941/istack-cli/internal/shell"
)

const (
	proofs    = "proofs"
	sharedFor = 30 // days that a proof from another machine counts
)

// proof is what a run that proved something leaves for the merge.
type proof struct {
	Command string
	Files   []string // the test and the fix
	Change  string   // the fingerprint of what the branch did to them
	Saw     string   // how the test failed; a proof from before v0.8.0 doesn't say, so it is none
}

// Trial is what to prove, and how.
type Trial struct {
	Command string
	Base    string // the branch the pull request goes into
	Since   string // the commit before the fix, when the code it fixes isn't on Base yet
	Failure string // what the test prints when it finds the bug
	Helper  string // a new file outside the tests that only the test uses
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

// Run runs the command with the fix, takes everything but the tests back to before the fix, runs
// it again and puts the fix back. It reports whether a test that passed with the fix failed on its
// own check without it, and remembers that for the merge.
func Run(ctx context.Context, root string, cfg config.Config, t Trial, out io.Writer) (bool, error) {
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
	base, err := git.Fetch(ctx, root, t.Base)
	if err != nil {
		return false, err
	}
	fork, err := git.Output(ctx, root, "merge-base", base, "HEAD")
	if err != nil {
		return false, err
	}
	before, err := t.before(ctx, root, base, fork)
	if err != nil {
		return false, err
	}
	between := func(from string, paths []string) ([]string, error) {
		listed, err := git.Output(ctx, root, append([]string{"diff", "--name-only", "-z", "--no-renames", from, "HEAD", "--"}, paths...)...)
		return git.Paths(listed), err
	}
	changed := func(paths ...string) ([]string, error) {
		files, err := between(before, paths)
		if err != nil || before == fork {
			return files, err
		}
		// The base may have come in after that commit. What only it changed is not the fix.
		mine, err := between(fork, paths)
		return slices.DeleteFunc(files, func(file string) bool { return !slices.Contains(mine, file) }), err
	}
	tests, err := changed(cfg.Tests...)
	if err != nil {
		return false, err
	}
	all, err := changed()
	if err != nil {
		return false, err
	}
	if t.Helper != "" {
		if err := t.helps(ctx, root, before, all); err != nil {
			return false, err
		}
	}
	fix := slices.DeleteFunc(slices.Clone(all), func(file string) bool { return slices.Contains(tests, file) || file == t.Helper })
	if len(tests) == 0 || len(fix) == 0 {
		return false, fmt.Errorf("this branch has %d changed tests and %d other changed files. A proof needs both, committed", len(tests), len(fix))
	}
	reader := readable(t.Command)
	if err := t.nameable(root, reader, tests); err != nil {
		return false, err
	}

	scratch, err := os.MkdirTemp("", "istack-prove-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	try := func(what string) (attempt, error) {
		fmt.Fprintf(out, "> %s: %s\n", what, t.Command)
		return t.run(ctx, root, scratch, reader, out)
	}

	// A test that runs out of time beside a whole test run would prove the wrong thing.
	held, err := place.Take(ctx, out)
	if err != nil {
		return false, err
	}
	defer held.Close()
	// What was read above may have changed during a long wait.
	if err := git.Clean(ctx, root); err != nil {
		return false, err
	}
	if now, err := git.Output(ctx, root, "rev-parse", "HEAD"); err != nil {
		return false, err
	} else if now != head {
		return false, errors.New("this branch got new commits while istack waited for a place. Run it again")
	}
	with, err := try("with the fix")
	if err != nil {
		return false, err
	}
	if reader != nil && with.report == nil && !with.failed {
		if err := t.nameable(root, nil, tests); err != nil {
			return false, fmt.Errorf("%s passed but left no report. %w", reader.name, err)
		}
		reader = nil
		fmt.Fprintln(out, "It left no report, so istack goes by what it prints")
		if with, err = try("with the fix"); err != nil {
			return false, err
		}
	}
	if problem := t.fits(with); problem != "" {
		fmt.Fprintln(out, "not proved: "+problem)
		return false, nil
	}
	if err := git.Clean(ctx, root); err != nil {
		return false, fmt.Errorf("the test changed the checkout: %w", err)
	}

	var bare attempt
	err = without(ctx, root, before, fix, out, func() (err error) {
		bare, err = try("without the fix")
		return err
	})
	if err != nil {
		return false, err
	}
	saw, problem := t.caught(with, bare)
	if problem != "" {
		fmt.Fprintln(out, "not proved: "+problem)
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
	if t.Helper != "" {
		proven = append(proven, t.Helper)
	}
	change, err := fingerprint(ctx, root, fork+"..HEAD", proven)
	if err != nil {
		return false, err
	}
	data, err := json.Marshal(proof{t.Command, proven, change, saw})
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(filepath.Join(folder, head), data, 0o600); err != nil {
		return false, err
	}
	if err := ledger.Keep(ctx, root, proofs, head, string(data)); err != nil {
		fmt.Fprintf(out, "could not tell other machines about this proof, so a merge there asks for it again: %v\n", err)
	}
	fmt.Fprintln(out, "proved: it passes with the fix, and without it "+saw)
	return true, nil
}

// before returns the commit the fix is taken back to: where the branch left its base, or the one
// that was named, which has to be a commit of this branch.
func (t Trial) before(ctx context.Context, root, base, fork string) (string, error) {
	if t.Since == "" {
		return fork, nil
	}
	since, err := git.Output(ctx, root, "rev-parse", "--verify", "--quiet", "--end-of-options", t.Since+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("--since %s is no commit here", t.Since)
	}
	theirs, err := git.Contains(ctx, root, base, since)
	if err != nil {
		return "", err
	}
	mine, err := git.Contains(ctx, root, "HEAD", since)
	if err != nil {
		return "", err
	}
	if !mine || theirs && since != fork {
		return "", fmt.Errorf("--since %s is not a commit of this branch", t.Since)
	}
	return since, nil
}

// helps makes sure that the helper is new, so the code that had the bug can't have used it.
func (t Trial) helps(ctx context.Context, root, before string, changed []string) error {
	if !slices.Contains(changed, t.Helper) {
		return fmt.Errorf("--helper %s is not a file this branch changes. Write its path from the root of the project", t.Helper)
	}
	if _, err := git.Output(ctx, root, "cat-file", "-e", before+":"+t.Helper); err == nil {
		return fmt.Errorf("--helper %s was there before the fix, so it may be part of it. Only a new file can be left in", t.Helper)
	}
	return nil
}

// nameable makes sure that the reason of a failure can be known: from the runner's report, or from
// a text the test itself holds. A text from anywhere else could be any failure.
func (t Trial) nameable(root string, reader *runner, tests []string) error {
	if reader != nil {
		return nil
	}
	if t.Failure == "" {
		return errors.New(`istack can't read which test ran in this command, so it can't tell the bug from broken code. It reads go test, vitest, jest and pytest, called by name with nothing joined to it. For anything else, let the test print a text when it finds the bug and name it: istack prove --failure '<text>' <command>`)
	}
	for _, test := range tests {
		// A deleted test is a changed one too.
		if text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(test))); err == nil && strings.Contains(string(text), t.Failure) {
			return nil
		}
	}
	return fmt.Errorf("--failure %q is in none of the tests this branch changes, so it could be any failure. Name a text the test itself prints", t.Failure)
}

// attempt is one run of the command.
type attempt struct {
	failed  bool
	report  *report // nil when istack can't read this runner
	printed string
}

func (t Trial) run(ctx context.Context, root, scratch string, reader *runner, out io.Writer) (attempt, error) {
	log, file := filepath.Join(scratch, "log"), filepath.Join(scratch, "report")
	if err := os.RemoveAll(file); err != nil {
		return attempt{}, err
	}
	command := t.Command
	if reader != nil {
		command = reader.asked(command, file)
	}
	ended, err := shell.Quiet(ctx, root, command, log, nil)
	if err != nil {
		return attempt{}, err
	}
	a := attempt{failed: ended.Reason != ""}
	if reader == nil {
		printed, err := os.ReadFile(log)
		if err != nil {
			return attempt{}, err
		}
		a.printed = colour.ReplaceAllString(string(printed), "")
		if a.failed {
			fmt.Fprintln(out, ended.Tail)
		}
		return a, nil
	}
	said, err := reader.load(file, log)
	if err != nil {
		return attempt{}, fmt.Errorf("can't read the report of %s: %w", reader.name, err)
	}
	a.report = said
	switch {
	case a.failed && said == nil:
		fmt.Fprintln(out, ended.Tail)
	case a.failed:
		said.write(out, ended.Tail)
	}
	return a, nil
}

// write prints why a run failed: each failed test, or else what the command said.
func (r report) write(out io.Writer, tail string) {
	const most = 5
	shown := 0
	for _, t := range r.results {
		if t.passed {
			continue
		}
		if shown++; shown <= most {
			fmt.Fprintf(out, "  %s: %s\n", t.name, short(t.why))
		}
	}
	switch {
	case shown > most:
		fmt.Fprintf(out, "  and %d more\n", shown-most)
	case shown == 0 && r.broken != "":
		fmt.Fprintln(out, r.broken)
	case shown == 0:
		fmt.Fprintln(out, tail)
	}
}

// fits says what is wrong with the run that has the fix, or "".
func (t Trial) fits(with attempt) string {
	switch {
	case with.report != nil && len(with.report.results) == 0:
		return "no test ran, with the fix in place. Is its name right?"
	case with.failed:
		return "the test fails with the fix too"
	case with.report == nil && strings.Contains(with.printed, t.Failure):
		return fmt.Sprintf("the command prints %q with the fix too", t.Failure)
	}
	return ""
}

// caught returns how the test failed without the fix, or why that failure proves nothing.
func (t Trial) caught(with, bare attempt) (saw, problem string) {
	if !bare.failed {
		return "", "the test passes without the fix, so it doesn't catch the bug"
	}
	if with.report != nil && bare.report == nil {
		return "", neverRan
	}
	if bare.report == nil {
		blocked := ""
		for line := range strings.Lines(bare.printed) {
			switch {
			case !strings.Contains(line, t.Failure):
			case missing.MatchString(strings.TrimSpace(line)):
				blocked = line
			default:
				return "it prints: " + short(line), ""
			}
		}
		if blocked != "" {
			return "", "without the fix something is missing: " + short(blocked) + ". " + untold
		}
		return "", fmt.Sprintf("without the fix the command failed, but never printed %q, so it failed for another reason", t.Failure)
	}
	passed := map[string]bool{}
	for _, r := range with.report.results {
		passed[r.key] = passed[r.key] || r.passed
	}
	var other *result
	for _, r := range bare.report.results {
		if r.passed || !passed[r.key] {
			continue
		}
		named := t.Failure != "" && strings.Contains(r.why, t.Failure)
		if (r.own && t.Failure == "" || named && !hidden(r.why)) && !missing.MatchString(r.why) {
			return fmt.Sprintf("%q fails on: %s", r.name, short(r.why)), ""
		}
		if other == nil {
			other = &r
		}
	}
	switch {
	case other == nil && len(bare.report.results) == 0:
		return "", neverRan
	case other == nil:
		return "", "without the fix something failed, but no test that passed with it"
	case missing.MatchString(other.why):
		return "", fmt.Sprintf("without the fix %q fails because something is missing: %s. %s", other.name, short(other.why), untold)
	case hidden(other.why):
		return "", fmt.Sprintf("%q is a property test that doesn't say why it failed. Give fc.assert the option includeErrorInReport: true, then try again", other.name)
	case t.Failure != "":
		return "", fmt.Sprintf("without the fix %q fails, but doesn't say %q: %s", other.name, t.Failure, short(other.why))
	}
	return "", fmt.Sprintf("without the fix %q stops on an error before its own check: %s. If that error is the bug, name it: istack prove --failure '<words of the error>' <command>", other.name, short(other.why))
}

const neverRan = "without the fix the test never ran, because the code broke first. That says nothing about the bug. " + takeLess

const untold = "istack can't tell that from code that went away with the fix, also when --failure names it. " + takeLess + `. If the missing thing is the bug itself, write "No failing test: <why>" in the PR body`

const takeLess = "When the code it fixes is new on this branch, take out only the fix: istack prove --since <the commit before the fix> <command>. When the test uses a helper file that is new on this branch, leave that in: istack prove --helper <its path> <command>"

// short is the first line of a failure that says something, cut to a readable length.
func short(why string) string {
	const most = 200
	line, _, _ := strings.Cut(strings.TrimSpace(why), "\n")
	if line == "" {
		return "no reason given"
	}
	if len(line) > most {
		line = strings.ToValidUTF8(line[:most], "") + "…"
	}
	return line
}

// without calls run while files are as they were at commit, and puts them back however run ends.
func without(ctx context.Context, root, commit string, files []string, out io.Writer, run func() error) (err error) {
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
		return err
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
	page, err := ledger.Open(ctx, root)
	if err != nil {
		return "", err
	}
	for commit := range strings.FieldsSeq(commits) {
		data, err := os.ReadFile(filepath.Join(folder, commit))
		if err != nil {
			// Another machine may have proved it.
			shared, err := page.Find(ctx, proofs, commit, sharedFor)
			if err != nil {
				return "", err
			}
			if shared == "" {
				continue
			}
			data = []byte(shared)
		}
		var p proof
		if err := json.Unmarshal(data, &p); err != nil {
			return "", err
		}
		if p.Saw == "" {
			continue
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
