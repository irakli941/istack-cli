// Package doctor proves that the guards a project carries still work, so an edit can't switch
// one off unnoticed. The guards live in the project's own files: the git hooks, the Claude Code
// deny list, and the hook that switches the git hooks on.
package doctor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/settings"
)

const (
	hooksPath = ".githooks"
	prePush   = ".githooks/pre-push"
	preCommit = ".githooks/pre-commit"
)

type push struct {
	what   string
	line   string // what git writes to the hook for a ref it is about to push
	toMain bool
}

var pushes = []push{
	{"a push to main", "refs/heads/work 1111 refs/heads/main 2222", true},
	{"a push that deletes main", "(delete) 0000 refs/heads/main 2222", true},
	{"a push to a branch whose name starts with main", "refs/heads/main 1111 refs/heads/main-menu 2222", false},
}

type denial struct{ rule, stops string }

// The rules every project's deny list holds, word for word, and what each one stops.
var denied = []denial{
	{"Bash(git * --no-verify*)", "skipping the hooks"},
	{"Bash(git push --force*)", "a force push"},
	{"Bash(git push * --force*)", "a force push"},
	{"Bash(git push -f*)", "a force push written -f"},
	{"Bash(git push * -f*)", "a force push written -f"},
	{"Bash(git push * main)", "a push to main"},
	{"Bash(git push * main *)", "a push to main"},
	{"Bash(git push *:main*)", "a push to main written as a refspec"},
	{"Bash(rm -rf *)", "deleting a whole folder"},
	{"Bash(rm -fr *)", "deleting a whole folder"},
}

// What level 2 adds. A merge goes through "istack merge", which checks what it merges.
var deniedSince2 = []denial{
	{"Bash(gh pr merge*)", "a merge that skips the checks"},
	{"Bash(gh api *pulls/*/merge*)", "a merge that skips the checks, written as an API call"},
	{"Bash(gh api *mergePullRequest*)", "a merge that skips the checks, written as an API call"},
}

type commit struct {
	what   string
	file   string
	text   string
	refuse bool
}

// The key is put together here, so this file holds nothing that looks like one.
var commits = []commit{
	{"a secret key", "config.txt", "key = " + "sk_" + "live_" + strings.Repeat("a1B2", 6), true},
	{"a .env file", ".env", "KEY=1", true},
	{"an ordinary line", "config.txt", "key = $STRIPE_KEY", false},
}

// Run tries each guard of the project at root, prints what it found and logs each problem. It
// reports whether every guard works.
func Run(ctx context.Context, root string, cfg config.Config, out io.Writer, log events.Log) bool {
	rules := denied
	var tried []error
	for _, p := range pushes {
		tried = append(tried, p.try(ctx, root))
	}
	if cfg.Level >= 2 {
		rules = slices.Concat(denied, deniedSince2)
		for _, c := range commits {
			tried = append(tried, c.try(ctx, root))
		}
	}
	if cfg.Level >= 3 && cfg.Format != "" && len(config.Blanks(cfg.Format)) == 0 {
		tried = append(tried, formats(ctx, root))
	}
	tried = append(tried, HooksOn(ctx, root))
	tried = append(tried, settingsGuards(root, cfg.Level, rules)...)
	// A guard that was stopped has not failed.
	if ctx.Err() != nil {
		return false
	}

	for _, name := range hidden(root) {
		fmt.Fprintf(out, "warning  %s%s: this machine has another version of this skill in its own skills folder, and Claude Code uses that one. Update or remove it there\n", config.Skills, name)
	}

	problems := 0
	for _, problem := range tried {
		if problem != nil {
			fmt.Fprintf(out, "problem  %v\n", problem)
			log.Record(events.Event{Project: root, Command: "doctor", Check: "doctor", Result: events.Fail, Reason: problem.Error()})
			problems++
		}
	}
	if problems == 0 {
		log.Record(events.Event{Project: root, Command: "doctor", Check: "doctor", Result: events.Pass})
	}
	fmt.Fprintf(out, "%d guards tried, %d problems\n", len(tried), problems)
	return problems == 0
}

func (p push) try(ctx context.Context, root string) error {
	cmd := exec.CommandContext(ctx, filepath.Join(root, filepath.FromSlash(prePush)), "origin", "https://example.com/repo.git")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(p.line + "\n")
	// A hook that logs what it refuses must not log these trials as real pushes.
	cmd.Env = append(os.Environ(), "ISTACK_EVENTS="+os.DevNull)
	err := cmd.Run()
	var exit *exec.ExitError
	switch refused := errors.As(err, &exit); {
	case err != nil && !refused:
		return fmt.Errorf("%s: can't run it: %w", prePush, err)
	case p.toMain && !refused:
		return fmt.Errorf("%s: let %s through", prePush, p.what)
	case !p.toMain && refused:
		return fmt.Errorf("%s: refused %s", prePush, p.what)
	}
	return nil
}

// try stages one file in a repository of its own and runs the project's hook there. A step the
// project added to the hook can fail there for want of the project's files, so only a refusal
// that says so counts.
func (c commit) try(ctx context.Context, root string) error {
	dir, err := scratch(ctx, c.file, c.text)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	said, err := runPreCommit(ctx, root, dir)
	var exit *exec.ExitError
	ended := errors.As(err, &exit)
	switch refused := ended && bytes.Contains(said, []byte("Refused")); {
	case err != nil && !ended:
		return fmt.Errorf("%s: can't run it: %w", preCommit, err)
	case c.refuse && !refused:
		return fmt.Errorf("%s: let %s into a commit", preCommit, c.what)
	case !c.refuse && refused:
		return fmt.Errorf("%s: refused %s", preCommit, c.what)
	}
	return nil
}

// scratch makes a repository of its own with one file staged in it.
func scratch(ctx context.Context, file, text string) (string, error) {
	dir, err := os.MkdirTemp("", "istack-doctor-")
	if err != nil {
		return "", err
	}
	err = os.WriteFile(filepath.Join(dir, file), []byte(text+"\n"), 0o600)
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "--force", file}} {
		if err == nil {
			_, err = git.Output(ctx, dir, args...)
		}
	}
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}
	return dir, nil
}

// runPreCommit runs the project's pre-commit hook in the repository at dir.
func runPreCommit(ctx context.Context, root, dir string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, filepath.Join(root, filepath.FromSlash(preCommit)))
	cmd.Dir = dir
	// A trial is no use of anything.
	cmd.Env = append(git.Environ(), "ISTACK_EVENTS="+os.DevNull)
	return cmd.CombinedOutput()
}

// formats tries that the pre-commit hook formats: a formatter that rewrites the staged file has
// to show up in what is staged.
func formats(ctx context.Context, root string) error {
	dir, err := scratch(ctx, "file.txt", "as written")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	checks := filepath.Join(dir, filepath.FromSlash(config.Path))
	if err := os.MkdirAll(filepath.Dir(checks), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(checks, []byte("istack: 1\nformat: echo formatted >\n"), 0o600); err != nil {
		return err
	}
	_, err = runPreCommit(ctx, root, dir)
	if err != nil && HookFormats(root) {
		// A step the project added failed for want of the project's files, before the formatting.
		return nil
	}
	if staged, _ := git.Output(ctx, dir, "show", ":file.txt"); staged != "formatted" {
		return fmt.Errorf(`%s: doesn't format what is staged. It has to run "istack format-staged", and the istack on the PATH has to know that command`, preCommit)
	}
	return nil
}

// HookFormats reports whether the project's pre-commit hook asks for formatting. An older hook
// doesn't.
func HookFormats(root string) bool {
	hook, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(preCommit)))
	return err == nil && bytes.Contains(hook, []byte("istack format-staged"))
}

// HooksOn fails when git doesn't run the project's hooks in the checkout at root.
func HooksOn(ctx context.Context, root string) error {
	if path, _ := git.Output(ctx, root, "config", "--get", "core.hooksPath"); path != hooksPath {
		return fmt.Errorf("git doesn't run the hooks in %s here. Run: git config core.hooksPath %s", hooksPath, hooksPath)
	}
	return nil
}

// settingsGuards tries the guards in the Claude Code settings: one result for each. Settings
// that can't be read are one failed guard.
func settingsGuards(root string, level int, rules []denial) []error {
	s, err := settings.Load(root)
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		return []error{fmt.Errorf("%s: can't read it, so the deny list is off", settings.Path)}
	}
	if err != nil {
		return []error{fmt.Errorf("%s: %w", settings.Path, err)}
	}
	tried := []error{nil}
	if len(s.Matchers("SessionStart", "core.hooksPath "+hooksPath)) == 0 {
		tried[0] = fmt.Errorf("%s: no SessionStart hook sets core.hooksPath to %s, so a new clone has no pre-push hook", settings.Path, hooksPath)
	}
	for _, d := range rules {
		var problem error
		if !slices.Contains(s.Permissions.Deny, d.rule) {
			problem = fmt.Errorf("%s: the deny list lacks %q, so nothing stops %s", settings.Path, d.rule, d.stops)
		}
		tried = append(tried, problem)
	}
	if level >= 3 {
		var problem error
		if missing := s.Uncounted(); len(missing) > 0 {
			problem = fmt.Errorf(`%s: no "istack skill-used" hook on %s, so "istack parts" can't count the skills used`, settings.Path, strings.Join(missing, " and "))
		}
		tried = append(tried, problem)
	}
	if level >= 5 {
		var problem error
		if len(s.Matchers("UserPromptSubmit", "istack one-task")) == 0 {
			problem = fmt.Errorf(`%s: no "istack one-task" hook on UserPromptSubmit, so Claude isn't told when a new task needs a fresh session`, settings.Path)
		}
		tried = append(tried, problem)
	}
	return tried
}

// hidden names the project's skills that Claude Code doesn't use on this machine, because the
// person's own folder has a different skill of the same name. It is no problem of the project, so
// it fails nothing.
func hidden(root string) []string {
	own := os.Getenv("CLAUDE_CONFIG_DIR")
	if own == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		own = filepath.Join(home, ".claude")
	}
	folder := filepath.Join(root, filepath.FromSlash(config.Skills))
	entries, _ := os.ReadDir(folder) // A project may have none.
	var names []string
	for _, e := range entries {
		theirs, err := os.ReadFile(filepath.Join(own, "skills", e.Name(), "SKILL.md")) //nolint:gosec // G703: the person's own settings say where their skills are, and the text is only compared.
		if err != nil {
			continue
		}
		if ours, err := os.ReadFile(filepath.Join(folder, e.Name(), "SKILL.md")); err == nil && !bytes.Equal(ours, theirs) {
			names = append(names, e.Name())
		}
	}
	return names
}
