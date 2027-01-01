// Package cli is the istack command line: it reads the arguments, runs one command and turns
// the result into an exit code.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	checks "github.com/irakli941/istack-cli/internal/check"
	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/docs"
	"github.com/irakli941/istack-cli/internal/doctor"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/format"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/merge"
	"github.com/irakli941/istack-cli/internal/parts"
	"github.com/irakli941/istack-cli/internal/prove"
	"github.com/irakli941/istack-cli/internal/session"
	"github.com/irakli941/istack-cli/internal/shell"
	"github.com/irakli941/istack-cli/internal/unsaved"
	"github.com/irakli941/istack-cli/internal/update"
)

// Exit codes.
const (
	OK          = 0
	Failed      = 1 // a check failed, or docs or doctor found a problem
	Error       = 2 // istack could not do its job: a wrong command, a wrong harness/checks, a tool that failed
	Interrupted = 130
)

const usage = `Usage: istack <command>

  check [--pr <number>]   Run every check a merge needs, and hold the pull request to its rules.
  merge <number> [...]    Merge a pull request: only the files that passed every check, on the newest main.
                          Several are joined in one branch, checked together once and merged at once.
  prove <command>         Show that a bug fix's test passes with the fix and fails on its own check without it.
  docs                    Find broken links, orphan pages, stale pages and status contradictions in docs/.
  doctor                  Prove this project's guards still work: the git hooks and the deny list.
  format-staged           Format the files a commit is about to hold. For the pre-commit hook.
  format-edited           Format the file Claude Code just wrote. For its PostToolUse hook.
  parts                   Show which parts and skills are on, and when each was last used.
  skill-used              Record the skill Claude Code just used. For its hooks.
  unsaved                 Tell Claude which of its work is only on this machine. For its hooks.
  one-task                Tell Claude when its session already finished a task. For its hook.
  update                  Bring istack to its latest release: the program, and this project's files on a branch.
  record <check> <reason> Log something a hook refused. For the pre-push hook.
  version                 Print the version.

The checks are listed in harness/checks. https://github.com/irakli941/istack-cli
`

// Process is what a run of istack gets from the system.
type Process struct {
	Args    []string // without the program's name
	Dir     string
	Project string // where Claude Code was started; empty outside its hooks
	Session string // the Claude Code session this runs in; empty outside one
	Version string
	Events  events.Log
	Program string // the file that is running, empty when the system doesn't say
	// Exec replaces this process with another program. It returns only when it can't.
	Exec     func(path string, args, env []string) error
	Template update.Template
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
}

type command func(ctx context.Context, p Process, args []string) int

var commands = map[string]command{
	"check":         check,
	"merge":         mergeRequest,
	"prove":         proveFix,
	"docs":          noArguments("docs", lintDocs),
	"doctor":        noArguments("doctor", tryGuards),
	"format-edited": noArguments("format-edited", formatEdited),
	"format-staged": formatStaged,
	"skill-used":    skillUsed,
	"unsaved":       remindToSave,
	"one-task":      noArguments("one-task", remindOneTask),
	"parts":         noArguments("parts", showParts),
	"update":        noArguments("update", bringUp),
	"record":        record,
	"version":       noArguments("version", printVersion),
	"--version":     noArguments("--version", printVersion),
	"help":          noArguments("help", printUsage),
	"--help":        noArguments("--help", printUsage),
	"-h":            noArguments("-h", printUsage),
}

// Run runs one command and returns the exit code.
func Run(ctx context.Context, p Process) int {
	if len(p.Args) == 0 {
		fmt.Fprint(p.Stderr, usage)
		return Error
	}
	run, known := commands[p.Args[0]]
	if !known {
		return p.fail(fmt.Errorf("unknown command %q", p.Args[0]))
	}
	// Only the first word: what follows may be a command with a --help of its own.
	if len(p.Args) > 1 && (p.Args[1] == "--help" || p.Args[1] == "-h") {
		if _, known := takes[p.Args[0]]; known {
			fmt.Fprintln(p.Stdout, howTo(p.Args[0]))
			return OK
		}
		return printUsage(ctx, p)
	}
	return run(ctx, p, p.Args[1:])
}

// takes is what a command needs after its name, for those that need something.
var takes = map[string]string{
	"check":  "[--pr <number>]",
	"merge":  "<number> [<number> ...]",
	"prove":  "[--base <branch>] [--since <commit>] [--failure <text>] [--helper <new file>] <command that runs the test>",
	"record": "<check> <reason>",
}

func howTo(name string) error { return fmt.Errorf("usage: istack %s %s", name, takes[name]) }

func noArguments(name string, run func(ctx context.Context, p Process) int) command {
	return func(ctx context.Context, p Process, args []string) int {
		if len(args) > 0 {
			return p.fail(fmt.Errorf("%s takes no arguments", name))
		}
		return run(ctx, p)
	}
}

func check(ctx context.Context, p Process, args []string) int {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	pr := flags.Int("pr", 0, "")
	err := flags.Parse(args)
	named := false
	flags.Visit(func(*flag.Flag) { named = true })
	if err != nil || flags.NArg() > 0 || (named && *pr < 1) {
		return p.fail(howTo("check"))
	}
	return p.inProject(ctx, func(root string, cfg config.Config) (bool, error) {
		p.used(ctx, root, parts.Check)
		o := checks.Options{Root: root, PR: *pr, Stdin: p.Stdin, Stdout: p.Stdout, Stderr: p.Stderr, Events: p.Events, Session: p.Session}
		checks.SendFull(ctx, o)
		return checks.Run(ctx, cfg, o)
	})
}

func mergeRequest(ctx context.Context, p Process, args []string) int {
	var numbers []int
	for _, arg := range args {
		number, err := strconv.Atoi(arg)
		if err != nil || number < 1 || slices.Contains(numbers, number) {
			return p.fail(howTo("merge"))
		}
		numbers = append(numbers, number)
	}
	if len(numbers) == 0 {
		return p.fail(howTo("merge"))
	}
	return p.inProject(ctx, func(root string, _ config.Config) (bool, error) {
		p.used(ctx, root, parts.Merge)
		result := events.Event{Project: root, Command: "merge", Check: "merge", Result: events.Pass}
		o := checks.Options{Root: root, PR: numbers[0], Stdin: p.Stdin, Stdout: p.Stdout, Stderr: p.Stderr, Events: p.Events, Session: p.Session}
		var err error
		if len(numbers) == 1 {
			err = merge.Run(ctx, o)
		} else {
			err = merge.Together(ctx, o, numbers)
		}
		if refused, ok := errors.AsType[merge.RefusedError](err); ok {
			result.Result, result.Reason = events.Fail, refused.Why
			fmt.Fprintf(p.Stdout, "\nNot merged: %s\n", refused.Why)
			err = nil
		}
		if err == nil {
			p.Events.Record(result)
		}
		return result.Result == events.Pass, err
	})
}

func proveFix(ctx context.Context, p Process, args []string) int {
	trial := prove.Trial{Base: "main"}
	options := map[string]*string{"--base": &trial.Base, "--since": &trial.Since, "--failure": &trial.Failure, "--helper": &trial.Helper}
	for len(args) > 1 && options[args[0]] != nil {
		*options[args[0]], args = args[1], args[2:]
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	command := strings.Join(args, " ")
	if len(args) > 1 {
		// The shell that called istack took the quotes off. Put them back for the next one.
		quoted := make([]string, len(args))
		for i, arg := range args {
			quoted[i] = arg
			if arg == "" || strings.ContainsFunc(arg, needsQuotes) {
				quoted[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
			}
		}
		command = strings.Join(quoted, " ")
	}
	if strings.TrimSpace(command) == "" {
		return p.fail(howTo("prove"))
	}
	return p.inProject(ctx, func(root string, cfg config.Config) (bool, error) {
		p.used(ctx, root, parts.Prove)
		trial.Command = command
		return prove.Run(ctx, root, cfg, trial, p.Stdout)
	})
}

func needsQuotes(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./:=@,+", r)
}

func lintDocs(ctx context.Context, p Process) int {
	return p.inProject(ctx, func(root string, _ config.Config) (bool, error) {
		return docs.Run(ctx, root, p.Stdout, p.Events)
	})
}

func tryGuards(ctx context.Context, p Process) int {
	return p.inProject(ctx, func(root string, cfg config.Config) (bool, error) {
		return doctor.Run(ctx, root, cfg, p.Stdout, p.Events), nil
	})
}

func showParts(ctx context.Context, p Process) int {
	return p.inProject(ctx, func(root string, cfg config.Config) (bool, error) {
		return true, parts.Show(ctx, root, cfg, p.Events, p.Stdout)
	})
}

func formatEdited(ctx context.Context, p Process) int {
	format.Edited(ctx, p.startedIn(), p.Stdin)
	return OK
}

// formatStaged always exits 0: it must never fail a commit.
func formatStaged(ctx context.Context, p Process, _ []string) int {
	if format.Staged(ctx, p.Dir, p.Stdout) {
		p.used(ctx, p.Dir, parts.Formatter)
	}
	return OK
}

// startedIn is the folder Claude Code was started in, wherever its hook runs.
func (p Process) startedIn() string {
	if p.Project != "" {
		return p.Project
	}
	return p.Dir
}

// skillUsed records the skill a Claude Code hook tells of. It ignores what it can't use and
// always exits 0: an exit code of 2 would block the command a person typed.
func skillUsed(ctx context.Context, p Process, _ []string) int {
	skill, asked := usedSkill(p.Stdin)
	if skill == "" {
		return OK
	}
	var specs map[string][]string
	if grills(skill) {
		home, _ := git.Main(ctx, p.startedIn()) // Outside a repository there is none.
		specs = grilled(ctx, p.startedIn(), home, asked)
	}
	for project, named := range specs {
		p.Events.Used(project, skill, named...)
	}
	if len(specs) == 0 {
		p.used(ctx, p.startedIn(), skill)
	}
	return OK
}

// usedSkill reads the skill, and what it was asked, from what Claude Code sends a hook: Claude
// ran it with the Skill tool, or a person typed it as a slash command.
func usedSkill(hook io.Reader) (skill, asked string) {
	var event struct {
		Name      string `json:"hook_event_name"`
		Tool      string `json:"tool_name"`
		Expansion string `json:"expansion_type"`
		Command   string `json:"command_name"`
		Typed     string `json:"command_args"`
		Input     struct {
			Skill string `json:"skill"`
			Args  any    `json:"args"` // Any other shape than text must not lose the skill.
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(hook).Decode(&event); err != nil {
		return "", ""
	}
	switch {
	case event.Name == "PostToolUse" && event.Tool == "Skill":
		asked, _ = event.Input.Args.(string)
		return event.Input.Skill, asked
	case event.Name == "UserPromptExpansion" && event.Expansion == "slash_command":
		return event.Command, event.Typed
	}
	return "", ""
}

// remindToSave answers the Claude Code hooks for the start of a session and for each time Claude
// stops. It always exits 0 and is silent about its own problems: an exit code of 2 would keep
// Claude from stopping.
func remindToSave(ctx context.Context, p Process, _ []string) int {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var hook unsaved.Hook
	if err := json.NewDecoder(p.Stdin).Decode(&hook); err != nil {
		return OK
	}
	text, err := unsaved.Remind(ctx, p.startedIn(), hook)
	if err != nil || text == "" {
		return OK
	}
	p.used(ctx, p.startedIn(), parts.Reminder)
	_ = json.NewEncoder(p.Stdout).Encode(map[string]any{
		"hookSpecificOutput": map[string]string{"hookEventName": hook.Event, "additionalContext": text},
	})
	return OK
}

// remindOneTask answers the hook for what a person writes. Like the save reminder it exits 0 and is
// silent about its own problems: an exit code of 2 would throw away what the person wrote.
func remindOneTask(ctx context.Context, p Process) int {
	var hook struct {
		Event   string `json:"hook_event_name"`
		Session string `json:"session_id"`
	}
	if err := json.NewDecoder(p.Stdin).Decode(&hook); err != nil || hook.Event != "UserPromptSubmit" {
		return OK
	}
	text, err := session.Remind(ctx, p.startedIn(), hook.Session)
	if err != nil || text == "" {
		return OK
	}
	_ = json.NewEncoder(p.Stdout).Encode(map[string]any{
		"hookSpecificOutput": map[string]string{"hookEventName": hook.Event, "additionalContext": text},
	})
	return OK
}

// used records that the project of dir used part. Outside a repository there is no project.
func (p Process) used(ctx context.Context, dir, part string) {
	if project, err := git.Main(ctx, dir); err == nil {
		p.Events.Used(project, part)
	}
}

// bringUp updates the program, then the project. A new program does the second part itself,
// because it carries the new files. It reads no harness/checks first: a project written for a
// newer istack is a reason to update.
func bringUp(ctx context.Context, p Process) int {
	program := update.Program{Version: p.Version, Path: p.Program}
	updated, err := program.Newest(ctx, p.Stdout)
	if err == nil && updated {
		err = p.Exec(p.Program, []string{"istack", "update"}, os.Environ())
	}
	if err != nil {
		return p.end(ctx, false, err)
	}
	root, err := git.Toplevel(ctx, p.Dir)
	if err == nil {
		_, err = os.Stat(filepath.Join(root, filepath.FromSlash(config.Path)))
	}
	if err != nil {
		fmt.Fprintf(p.Stdout, "istack is %s. To update a project's files too, run this in the project\n", p.Version)
		return OK
	}
	settled, err := update.Files(ctx, root, p.Version, p.Template, p.Stdout)
	return p.end(ctx, settled, err)
}

// record logs a refusal for a hook. It needs no harness/checks, so a hook can call it in any
// state of the project.
func record(ctx context.Context, p Process, args []string) int {
	if len(args) != 2 {
		return p.fail(howTo("record"))
	}
	project, err := git.Toplevel(ctx, p.Dir)
	if err != nil {
		project = p.Dir
	}
	p.Events.Record(events.Event{Project: project, Command: "record", Check: args[0], Result: events.Fail, Reason: args[1]})
	return OK
}

func printVersion(_ context.Context, p Process) int {
	fmt.Fprintln(p.Stdout, p.Version)
	return OK
}

func printUsage(_ context.Context, p Process) int {
	fmt.Fprint(p.Stdout, usage)
	return OK
}

// inProject runs a command that reports whether the project passed. A project written for a
// newer istack stops here, before any command runs.
func (p Process) inProject(ctx context.Context, run func(root string, cfg config.Config) (bool, error)) int {
	root, err := git.Toplevel(ctx, p.Dir)
	if err != nil {
		return p.fail(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		return p.fail(err)
	}
	passed, err := run(root, cfg)
	return p.end(ctx, passed, err)
}

// end turns how a command ended into an exit code.
func (p Process) end(ctx context.Context, passed bool, err error) int {
	switch {
	case ctx.Err() != nil || errors.Is(err, shell.ErrInterrupted):
		return Interrupted
	case err != nil:
		return p.fail(err)
	case !passed:
		return Failed
	}
	return OK
}

func (p Process) fail(err error) int {
	fmt.Fprintf(p.Stderr, "istack: %v\n", err)
	return Error
}
