// Package doctor proves that the guards a project carries still work, so an edit can't switch
// one off unnoticed. The guards live in the project's own files: the git hooks, the Claude Code
// deny list, and the hook that switches the git hooks on.
package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
)

const (
	hooksPath    = ".githooks"
	prePush      = ".githooks/pre-push"
	preCommit    = ".githooks/pre-commit"
	settingsFile = ".claude/settings.json"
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

type settings struct {
	Permissions struct {
		Deny []string `json:"deny"`
	} `json:"permissions"`
	Hooks map[string][]struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	} `json:"hooks"`
}

// Run tries each guard of the project at root, prints what it found and logs each problem. It
// reports whether every guard works.
func Run(ctx context.Context, root string, level int, out io.Writer, log events.Log) bool {
	rules := denied
	var tried []error
	for _, p := range pushes {
		tried = append(tried, p.try(ctx, root))
	}
	if level >= 2 {
		rules = slices.Concat(denied, deniedSince2)
		for _, c := range commits {
			tried = append(tried, c.try(ctx, root))
		}
	}
	tried = append(tried, hooksOn(ctx, root))
	tried = append(tried, settingsGuards(root, rules)...)
	// A guard that was stopped has not failed.
	if ctx.Err() != nil {
		return false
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
	dir, err := os.MkdirTemp("", "istack-doctor-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.WriteFile(filepath.Join(dir, c.file), []byte(c.text+"\n"), 0o600); err != nil {
		return err
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "--force", c.file}} {
		if _, err := git.Output(ctx, dir, args...); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, filepath.Join(root, filepath.FromSlash(preCommit)))
	cmd.Dir = dir
	cmd.Env = git.Environ()
	said, err := cmd.CombinedOutput()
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

func hooksOn(ctx context.Context, root string) error {
	if path, _ := git.Output(ctx, root, "config", "--get", "core.hooksPath"); path != hooksPath {
		return fmt.Errorf("git doesn't run the hooks in %s here. Run: git config core.hooksPath %s", hooksPath, hooksPath)
	}
	return nil
}

// settingsGuards tries the guards in the Claude Code settings: one result for each. Settings
// that can't be read are one failed guard.
func settingsGuards(root string, rules []denial) []error {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(settingsFile)))
	if err != nil {
		return []error{fmt.Errorf("%s: can't read it, so the deny list is off", settingsFile)}
	}
	var s settings
	if err := json.Unmarshal(data, &s); err != nil {
		return []error{fmt.Errorf("%s: %w", settingsFile, err)}
	}
	tried := []error{nil}
	if !s.sessionSwitchesHooksOn() {
		tried[0] = fmt.Errorf("%s: no SessionStart hook sets core.hooksPath to %s, so a new clone has no pre-push hook", settingsFile, hooksPath)
	}
	for _, d := range rules {
		var problem error
		if !slices.Contains(s.Permissions.Deny, d.rule) {
			problem = fmt.Errorf("%s: the deny list lacks %q, so nothing stops %s", settingsFile, d.rule, d.stops)
		}
		tried = append(tried, problem)
	}
	return tried
}

func (s settings) sessionSwitchesHooksOn() bool {
	for _, group := range s.Hooks["SessionStart"] {
		for _, hook := range group.Hooks {
			if strings.Contains(hook.Command, "core.hooksPath "+hooksPath) {
				return true
			}
		}
	}
	return false
}
