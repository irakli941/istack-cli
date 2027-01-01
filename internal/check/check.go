// Package check runs every check a merge needs on this machine and prints the summary that
// goes in the pull request.
package check

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/place"
	"github.com/irakli941/istack-cli/internal/pull"
	"github.com/irakli941/istack-cli/internal/shell"
)

// Options says where to run and where to print.
type Options struct {
	Root   string
	PR     int // 0 when no pull request was named
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Events events.Log
	// The Claude Code session this runs in, "" outside one.
	Session string
	// The commit a merge goes on top of. With it, a full run of the tests on this branch counts after
	// a small repair. Without it every test runs.
	Base string
}

// run is one run of the checks as it goes.
type run struct {
	Options
	cfg     config.Config
	summary []string
	failed  string // the first check that failed
	skipped bool   // a check said that it could not run here or had nothing to do
	at      string // the commit it started on
}

// Run runs the checks of cfg in order, all of them, so one run shows everything that is wrong.
// Every run also switches the project's git hooks on. It reports whether every check passed.
func Run(ctx context.Context, cfg config.Config, o Options) (bool, error) {
	if _, err := git.Output(ctx, o.Root, "config", "core.hooksPath", ".githooks"); err != nil {
		return false, err
	}
	for _, needed := range []string{"lint", "test"} {
		if !cfg.Has(needed) {
			return false, fmt.Errorf("%s has no \"check %s: <command>\". Every project has a strict linter and tests", config.Path, needed)
		}
	}

	SendFull(ctx, o)
	r := &run{Options: o, cfg: cfg, at: revision(ctx, o.Root)}
	// The pull request's own rules answer in seconds, so they go before checks that take minutes.
	if o.PR != 0 && cfg.Level >= 2 {
		if err := r.pullRequest(ctx); err != nil {
			return false, err
		}
	}
	if err := r.checks(ctx); err != nil {
		return false, err
	}
	if o.PR != 0 && cfg.Level < 2 && r.failed == "" {
		for _, v := range pull.Level1(ctx, o.Root, cfg, o.PR, o.Stderr) {
			r.verdict(v)
		}
	}

	// The line without a check closes the run. A run that was stopped never writes it.
	if r.failed == "" {
		r.record("", "")
	} else {
		r.record("", r.failed+" failed")
	}
	fmt.Fprintf(o.Stdout, "\n## Local checks (%s, %s)\n%s\n", r.at, now(), strings.Join(r.summary, "\n"))
	return r.failed == "", nil
}

func now() string { return time.Now().UTC().Format("2006-01-02 15:04 UTC") }

func (r *run) pullRequest(ctx context.Context) error {
	request, err := pull.View(ctx, r.Root, r.PR)
	if err != nil {
		return err
	}
	verdicts, err := pull.Rules(ctx, r.Root, r.cfg, request, r.Events, r.Session)
	if err != nil {
		return err
	}
	for _, v := range verdicts {
		r.verdict(v)
	}
	// A pull request onto another branch brings that branch's changes too, and this wouldn't see them.
	if r.cfg.Trunk == 0 || request.Base != "main" {
		return nil
	}
	// With a "trunk:" line the merge runs only some tests, and so does the check before it.
	base, err := git.Fetch(ctx, r.Root, request.Base)
	if err != nil {
		return err
	}
	if in, err := git.Contains(ctx, r.Root, "HEAD", base); err != nil {
		return err
	} else if !in {
		fmt.Fprintln(r.Stdout, "Every test runs: this branch doesn't have the newest main. Bring it in first, or the merge can't use this pass")
		return nil
	}
	r.Base = base
	return nil
}

func (r *run) verdict(v pull.Verdict) {
	word, reason := "pass", ""
	if !v.Passed {
		word, reason = "FAIL", v.Note
		r.fail(v.Rule)
	}
	r.record(v.Rule, reason)
	r.summary = append(r.summary, fmt.Sprintf("- %s %s: %s", word, v.Rule, v.Note))
}

func (r *run) fail(name string) {
	if r.failed == "" {
		r.failed = name
	}
}

// checks runs the project's own commands. When all of them pass on a commit with nothing beside
// it, the pass is kept, so the merge of the same files doesn't run them again.
func (r *run) checks(ctx context.Context) error {
	first := len(r.summary)
	held, err := place.Take(ctx, r.Stdout)
	if err != nil {
		return err
	}
	defer held.Close()
	// A check can install packages, and then a tool started beside it finds half of them.
	fmt.Fprintln(r.Stdout, "The checks run in this folder now. Run and change nothing else in it until they are done")
	before := r.failed
	r.failed = ""
	clean := git.Clean(ctx, r.Root) == nil
	files, _ := git.Output(ctx, r.Root, "rev-parse", "HEAD^{tree}")

	for _, c := range r.cfg.Checks {
		if len(config.Blanks(c.Command)) > 0 {
			r.summary = append(r.summary, fmt.Sprintf("- skip %s: not chosen yet", c.Name))
			continue
		}
		if err := r.check(ctx, c); err != nil {
			return err
		}
	}

	failed := r.failed != ""
	r.failed = cmp.Or(before, r.failed)
	// A broken rule of the pull request says nothing about the files.
	if failed || !clean {
		return nil
	}
	after, err := git.Output(ctx, r.Root, "rev-parse", "HEAD^{tree}")
	if err != nil || after != files || git.Clean(ctx, r.Root) != nil {
		return nil //nolint:nilerr // A checkout that moved while it was checked only means the pass is not kept.
	}
	if err := keepPass(ctx, r.Root, files, r.summary[first:]); err != nil || r.skipped {
		return err // What another machine couldn't check may matter there.
	}
	if err := sharePass(ctx, r.Root, files, r.at, r.summary[first:]); err != nil {
		fmt.Fprintf(r.Stderr, "could not tell other machines that this passed, so a merge there runs the checks again: %v\n", err)
	}
	return nil
}

func (r *run) check(ctx context.Context, c config.Check) error {
	fmt.Fprintf(r.Stdout, "\n> %s: %s\n", c.Name, c.Command)
	started := time.Now()
	env := []string{events.RunEnv + "=" + r.Events.Run}
	var result shell.Result
	var err error
	log, note := "", ""
	if r.cfg.Level >= 2 {
		if log, err = logFile(ctx, r.Root, c.Name); err != nil {
			return err
		}
		if c.Name == "test" {
			result, note, err = r.tests(ctx, c, log, env)
		} else {
			result, err = shell.Quiet(ctx, r.Root, c.Command, log, env)
		}
	} else {
		result, err = shell.Stream(ctx, r.Root, c.Command, r.Stdin, r.Stdout, r.Stderr, env)
	}
	if err != nil {
		return err
	}
	took := int(time.Since(started).Seconds())
	if note != "" {
		note = ". " + note
	}

	switch {
	case result.Reason == "":
		r.summary = append(r.summary, fmt.Sprintf("- pass %s: %ds%s", c.Name, took, note))
		if log != "" {
			fmt.Fprintf(r.Stdout, "pass, %ds%s\n", took, warnings(log))
		}
	case r.maySkip(c) && result.Skipped:
		r.skipped = true
		_, last, _ := cutLast(result.Tail)
		r.summary = append(r.summary, fmt.Sprintf("- skip %s: %s", c.Name, last))
		fmt.Fprintf(r.Stdout, "skipped: %s\n", last)
		return nil // The log has passes and failures. This was neither.
	default:
		r.fail(c.Name)
		r.summary = append(r.summary, fmt.Sprintf("- FAIL %s: %ds%s", c.Name, took, note))
		if log != "" {
			fmt.Fprintf(r.Stdout, "%s\nFAIL, %ds. The whole output: %s\n", result.Tail, took, log)
		}
		if others := busy(ctx); others != "" {
			fmt.Fprintln(r.Stdout, others)
		}
	}
	r.record(c.Name, result.Reason)
	return nil
}

var (
	aWarning   = regexp.MustCompile(`(?i)\bwarn(?:ings?)?\b`)
	noWarnings = regexp.MustCompile(`(?i)\b(?:0|no) warnings?\b`)
)

// warnings says how many lines of a passed check's output are about a warning, since nothing
// else of that output is shown.
func warnings(log string) string {
	output, err := os.ReadFile(log)
	if err != nil {
		return ""
	}
	count := 0
	for line := range bytes.Lines(output) {
		if aWarning.Match(noWarnings.ReplaceAll(line, nil)) {
			count++
		}
	}
	switch count {
	case 0:
		return ""
	case 1:
		return ". 1 line mentions a warning: " + log
	}
	return fmt.Sprintf(". %d lines mention a warning: %s", count, log)
}

// maySkip reports whether a check can say that it had nothing to do. The linter and the tests
// always have.
func (r *run) maySkip(c config.Check) bool {
	return r.cfg.Level >= 2 && c.Name != "lint" && c.Name != "test"
}

func cutLast(text string) (before, last string, found bool) {
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		return text[:i], text[i+1:], true
	}
	return "", text, false
}

// record logs one check: passed when reason is empty.
func (r *run) record(check, reason string) {
	result := events.Pass
	if reason != "" {
		result = events.Fail
	}
	r.Events.Record(events.Event{Project: r.Root, Command: "check", Check: check, Result: result, Reason: reason})
}

// logFile is where a check's output goes: one file for each check of each worktree, written over
// by the next run.
func logFile(ctx context.Context, root, name string) (string, error) {
	gitDir, err := git.Output(ctx, root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	folder := filepath.Join(gitDir, "istack-logs")
	return filepath.Join(folder, strings.ReplaceAll(name, "/", "-")+".log"), os.MkdirAll(folder, 0o700)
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
