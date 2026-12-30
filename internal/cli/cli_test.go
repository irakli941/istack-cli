package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/events"
)

// The tests stand in for the GitHub CLI by putting this test program on PATH under its name.
func TestMain(m *testing.M) {
	// A project's hooks run istack and istack asks Claude Code: neither is the machine's own.
	switch filepath.Base(os.Args[0]) {
	case "istack":
		os.Exit(installedIstack())
	case "claude":
		os.Exit(fakeClaude())
	case "vitest":
		os.Exit(fakeVitest(os.Args[1:]))
	}
	if filepath.Base(os.Args[0]) == "gh" {
		if dir := os.Getenv("FAKE_RELEASE_DIR"); dir != "" {
			os.Exit(fakeRelease(dir, os.Args[1:]))
		}
		if dir := os.Getenv("FAKE_GH_DIR"); dir != "" {
			os.Exit(fakeGitHub(dir, os.Args[1:]))
		}
		fmt.Print(os.Getenv("FAKE_GH_ANSWER"))
		if os.Getenv("FAKE_GH_ANSWER") == "" {
			os.Exit(1)
		}
		os.Exit(0)
	}
	// With -race every program that ends sleeps a second first, for other threads to report. The
	// stand-ins have none, and a merge asks the GitHub CLI many times.
	if err := os.Setenv("GORACE", "atexit_sleep_ms=0"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// installedIstack is this build, as a hook finds it on the PATH.
func installedIstack() int {
	dir, err := os.Getwd()
	if err != nil {
		return cli.Error
	}
	return cli.Run(context.Background(), cli.Process{
		Args:    os.Args[1:],
		Dir:     dir,
		Version: "v0.0.0-test",
		Events:  events.Default(),
		Stdin:   os.Stdin,
		Stdout:  os.Stdout,
		Stderr:  os.Stderr,
	})
}

// fakeClaude answers "claude plugin list --json" with what the test says is installed.
func fakeClaude() int {
	answer := os.Getenv("FAKE_CLAUDE_ANSWER")
	if answer == "" {
		return 1
	}
	fmt.Print(answer)
	return 0
}

// onPath puts this test program on the PATH under other names.
func onPath(t *testing.T, names ...string) {
	t.Helper()
	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

const (
	passing    = "istack: 1\ncheck lint: true\ncheck test: true\n"
	dateLayout = "2 Jan 2006"
)

// repo is a small, correct project in a git repository of its own.
type repo struct {
	t   *testing.T
	dir string
	log events.Log
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	// A developer's own git settings must not reach the tests.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, name := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(name, "test")
	}
	for _, name := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(name, "test@example.com")
	}
	// A place of the test's own, so it never waits for a real run on this machine.
	t.Setenv("ISTACK_PLACES", strconv.Itoa(freePort(t)))

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &repo{t, dir, events.Log{Path: filepath.Join(t.TempDir(), "events.jsonl"), Run: "run-1"}}
	onPath(t, "istack", "claude")
	t.Setenv("ISTACK_EVENTS", r.log.Path)
	r.git("init", "--quiet", "--initial-branch=main")
	r.write("harness/checks", passing)
	r.write(".githooks/pre-push", fixture(t, "pre-push"))
	r.write(".claude/settings.json", fixture(t, "settings.json"))
	r.write("CLAUDE.md", "@docs/hot.md\n")
	r.write("docs/README.md", "# Index\n[now](hot.md)\n")
	r.write("docs/hot.md", "# Now\nUpdated: "+time.Now().UTC().Format(dateLayout)+"\n")
	r.chmod(".githooks/pre-push", 0o755)
	r.commit("start")
	return r
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func (r *repo) path(file string) string {
	return filepath.Join(r.dir, filepath.FromSlash(file))
}

func (r *repo) write(file, text string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.path(file)), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.path(file), []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) remove(file string) {
	r.t.Helper()
	if err := os.Remove(r.path(file)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) chmod(file string, mode os.FileMode) {
	r.t.Helper()
	if err := os.Chmod(r.path(file), mode); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) read(file string) string {
	r.t.Helper()
	data, err := os.ReadFile(r.path(file))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *repo) commit(message string) {
	r.t.Helper()
	r.git("add", "--all")
	r.git("commit", "--quiet", "--message", message)
}

func (r *repo) istack(args ...string) (int, string) {
	r.t.Helper()
	var out bytes.Buffer
	code := cli.Run(r.t.Context(), cli.Process{
		Args:    args,
		Dir:     r.dir,
		Version: "v0.0.0-test",
		Events:  r.log,
		Stdin:   strings.NewReader(""),
		Stdout:  &out,
		Stderr:  &out,
	})
	return code, out.String()
}

// logged returns the events the repository's runs wrote, without their times.
func (r *repo) logged() []events.Event {
	r.t.Helper()
	data, err := os.ReadFile(r.log.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var logged []events.Event
	for line := range strings.Lines(string(data)) {
		var e events.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			r.t.Fatalf("the log has a line that is not an event: %s", line)
		}
		if e.Time.IsZero() || e.Time.Location() != time.UTC || e.Project != r.dir {
			r.t.Errorf("an event with time %v and project %q", e.Time, e.Project)
		}
		if e.Run != r.log.Run {
			r.t.Errorf("an event of run %q, want %q", e.Run, r.log.Run)
		}
		e.Time, e.Project, e.Run = time.Time{}, "", ""
		logged = append(logged, e)
	}
	return logged
}

func run(ctx context.Context, dir, stdin string, args ...string) (int, string) {
	var out bytes.Buffer
	code := cli.Run(ctx, cli.Process{
		Args:    args,
		Dir:     dir,
		Version: "v0.0.0-test",
		Stdin:   strings.NewReader(stdin),
		Stdout:  &out,
		Stderr:  &out,
	})
	return code, out.String()
}

func expect(t *testing.T, code int, out string, wantCode int, pieces ...string) {
	t.Helper()
	if code != wantCode {
		t.Errorf("exit code %d, want %d\n%s", code, wantCode, out)
	}
	for _, piece := range pieces {
		if !strings.Contains(out, piece) {
			t.Errorf("output has no %q:\n%s", piece, out)
		}
	}
}

func TestCheck(t *testing.T) {
	t.Run("runs each check and prints the summary for the pull request", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: echo linting\ncheck test: true\nformat: gofmt -w\n")
		r.commit("checks")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "\n> lint: echo linting\nlinting\n", "- pass lint: 0s\n- pass test: 0s\n")
		header := regexp.MustCompile(`(?m)^## Local checks \([0-9a-f]{7,}, \d{4}-\d\d-\d\d \d\d:\d\d UTC\)$`)
		if !header.MatchString(out) {
			t.Errorf("no summary heading with the commit and the time:\n%s", out)
		}
	})
	t.Run("says when the work is not committed", func(t *testing.T) {
		r := newRepo(t)
		r.write("new.txt", "x")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, ", with uncommitted changes, ")
	})
	t.Run("names the commit it started on, not one made meanwhile", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: true\ncheck test: git commit --quiet --allow-empty -m meanwhile\n")
		r.commit("a check that commits")
		started := r.git("rev-parse", "--short", "HEAD")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "## Local checks ("+started+", ")
	})
	t.Run("says how much of a page that is too long was on main already", func(t *testing.T) {
		r := newRepo(t)
		r.write("CLAUDE.md", "@docs/hot.md\n"+strings.Repeat("x", 9_000)+"\n")
		r.commit("a long page")
		remote := filepath.Join(t.TempDir(), "remote.git")
		r.git("clone", "--quiet", "--bare", ".", remote)
		r.git("remote", "add", "origin", remote)
		r.git("fetch", "--quiet", "origin")
		r.write("CLAUDE.md", r.read("CLAUDE.md")+strings.Repeat("y", 2_000)+"\n")
		code, out := r.istack("docs")
		expect(t, code, out, cli.Failed, "over 10000", "CLAUDE.md has 9013 characters on origin/main already, so this branch only brings 2002.")
	})
	t.Run("runs the checks at the root of the project", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: test -f CLAUDE.md\ncheck test: true\n")
		code, out := run(t.Context(), r.path("docs"), "", "check")
		expect(t, code, out, cli.OK, "- pass lint")
	})
	t.Run("skips a check that setup has not filled in", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: true\ncheck test: {{TEST_COMMAND}}\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "- skip test: not chosen yet")
	})
	t.Run("switches the git hooks on", func(t *testing.T) {
		r := newRepo(t)
		r.istack("check")
		if got := r.git("config", "core.hooksPath"); got != ".githooks" {
			t.Errorf("core.hooksPath is %q, want .githooks", got)
		}
	})
	t.Run("a failing check fails the run and stops it", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: true\ncheck two: exit 3\ncheck test: true\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "- pass lint: 0s\n- FAIL two: 0s\n- pass test: 0s\n")
	})
	t.Run("refuses a project without a linter", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck test: true\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Error, `harness/checks has no "check lint: <command>"`)
	})
	t.Run("refuses a project without tests", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: true\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Error, `harness/checks has no "check test: <command>"`)
	})
	t.Run("refuses a wrong line in harness/checks", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", passing+"nonsense\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Error, "harness/checks line 4: expected")
	})
	for _, args := range [][]string{{"check", "--pr", "x"}, {"check", "--pr"}, {"check", "12"}, {"check", "--pr", "-1"}, {"check", "--pr", "0"}, {"check", "--all"}} {
		t.Run("refuses "+strings.Join(args, " "), func(t *testing.T) {
			code, out := newRepo(t).istack(args...)
			expect(t, code, out, cli.Error, "usage: istack check [--pr <number>]")
		})
	}
	t.Run("refuses a place that is not a port", func(t *testing.T) {
		r := newRepo(t)
		t.Setenv("ISTACK_PLACES", "24391,many")
		code, out := r.istack("check")
		expect(t, code, out, cli.Error, `"many" is not a port`)
	})
	t.Run("waits while another run holds the only place", func(t *testing.T) {
		r := newRepo(t)
		other, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("ISTACK_PLACES"))
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(300*time.Millisecond, func() { _ = other.Close() })
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "Other istack runs are testing on this machine. Waiting for a place...\nThe checks run in this folder now. Run and change nothing else in it until they are done\n", "- pass test")
	})
	t.Run("says what else was busy when a check fails", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: true\ncheck test: false\n")
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\necho '99999.0 /usr/bin/node'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "cores busy right after it: node. If a time limit ran out", "- FAIL test")
	})
	t.Run("stops on Ctrl-C", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: exec sleep 30\ncheck test: true\n")
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(300*time.Millisecond, cancel)
		started := time.Now()
		code, out := run(ctx, r.dir, "", "check")
		expect(t, code, out, cli.Interrupted)
		if strings.Contains(out, "## Local checks") {
			t.Errorf("an interrupted run printed a summary:\n%s", out)
		}
		if took := time.Since(started); took > 10*time.Second {
			t.Errorf("took %s to stop", took)
		}
	})
}

func pullRequest(t *testing.T, body string) *repo {
	t.Helper()
	r := newRepo(t)
	r.write("harness/checks", passing+"screens: ui\n")
	r.write("ui/page.txt", "before\n")
	r.write("src/code.txt", "before\n")
	r.commit("a page")
	remote := filepath.Join(t.TempDir(), "remote.git")
	r.git("clone", "--quiet", "--bare", ".", remote)
	r.git("remote", "add", "origin", remote)
	r.git("checkout", "--quiet", "-b", "work")

	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "gh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if body != "" {
		t.Setenv("FAKE_GH_ANSWER", fmt.Sprintf(`{"base":{"ref":"main"},"body":%q}`, body))
	}
	return r
}

func TestCheckScreens(t *testing.T) {
	t.Run("fails a pull request that changes a screen without showing it", func(t *testing.T) {
		r := pullRequest(t, "## Why\nA new page.")
		r.write("ui/page.txt", "after\n")
		r.commit("change the page")
		code, out := r.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, `- FAIL screens: add screenshots or "No screenshots: <why>" for ui/page.txt`)
	})
	for name, body := range map[string]string{
		"a picture":            "## Screenshots\n![the page](https://example.com/page.png)",
		"an image tag":         `<img src="https://example.com/page.png" width="400">`,
		"a line that says why": "## Screenshots\nNo screenshots: the page is not reachable yet",
	} {
		t.Run("passes with "+name, func(t *testing.T) {
			r := pullRequest(t, body)
			r.write("ui/page.txt", "after\n")
			r.commit("change the page")
			code, out := r.istack("check", "--pr", "7")
			expect(t, code, out, cli.OK, "- pass screens: shown or explained in the PR body")
		})
	}
	for name, body := range map[string]string{
		"an empty reason":                     "No screenshots:   \nmore text",
		"the hint pasted as the reason":       "No screenshots: <why>",
		"a reason inside a comment left open": "<!-- hint\nNo screenshots: copy only",
		"a picture only inside a comment":     "## Screenshots\n<!-- Add <img src=\"...\"> or ![a screen](url),\nor write\nNo screenshots: and why. -->",
	} {
		t.Run("fails with "+name, func(t *testing.T) {
			r := pullRequest(t, body)
			r.write("ui/page.txt", "after\n")
			r.commit("change the page")
			code, out := r.istack("check", "--pr", "7")
			expect(t, code, out, cli.Failed, "- FAIL screens")
		})
	}
	t.Run("passes when no screen changed", func(t *testing.T) {
		r := pullRequest(t, "## Why")
		r.write("src/code.txt", "after\n")
		r.commit("change the code")
		code, out := r.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass screens: nothing people see changed")
	})
	t.Run("passes when only a test beside a screen changed", func(t *testing.T) {
		r := pullRequest(t, "## Why")
		r.write("harness/checks", passing+"screens: ui\ntests: *.test.txt\n")
		r.write("ui/page.test.txt", "a test\n")
		r.commit("a test")
		code, out := r.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass screens: nothing people see changed")
	})
	t.Run("passes when the project lists no screens", func(t *testing.T) {
		r := pullRequest(t, "## Why")
		r.write("harness/checks", passing)
		r.commit("no screens")
		code, out := r.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass screens: no screens listed in harness/checks")
	})
	t.Run("fails with conflict marks, also without screens", func(t *testing.T) {
		r := pullRequest(t, "## Why")
		r.write("harness/checks", passing)
		r.write("src/code.txt", "<<<<<<< HEAD\nours\n")
		r.commit("settle main")
		code, out := r.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL conflicts: git's conflict marks")
	})
	t.Run("fails when GitHub can't be read", func(t *testing.T) {
		r := pullRequest(t, "")
		code, out := r.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL screens: could not read PR 7")
	})
	t.Run("leaves screens alone without --pr", func(t *testing.T) {
		r := pullRequest(t, "")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK)
		if strings.Contains(out, "screens") {
			t.Errorf("a run without --pr looked at screens:\n%s", out)
		}
	})
	t.Run("does not look at screens after a failed check", func(t *testing.T) {
		r := pullRequest(t, "## Why")
		r.write("harness/checks", "istack: 1\ncheck lint: false\ncheck test: true\nscreens: ui\n")
		code, out := r.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL lint")
		if strings.Contains(out, "screens") {
			t.Errorf("looked at screens after a failed check:\n%s", out)
		}
	})
}

// edited is what Claude Code sends the hook after it writes a file.
func edited(file string) string {
	return fmt.Sprintf(`{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":%q}}`, file)
}

const formatter = "format: cp formatted.txt\n"

func TestFormatEdited(t *testing.T) {
	formatting := func(t *testing.T) *repo {
		t.Helper()
		r := newRepo(t)
		r.write("harness/checks", passing+formatter)
		r.write("formatted.txt", "good\n")
		return r
	}
	t.Run("formats the file Claude Code wrote", func(t *testing.T) {
		r := formatting(t)
		r.write("src/x.txt", "bad\n")
		code, out := run(t.Context(), r.dir, edited(r.path("src/x.txt")), "format-edited")
		expect(t, code, out, cli.OK)
		if got := r.read("src/x.txt"); got != "good\n" {
			t.Errorf("the file holds %q, want it formatted", got)
		}
	})
	t.Run("formats a file in a worktree of the project, with the worktree's own formatter", func(t *testing.T) {
		r := formatting(t)
		r.commit("a formatter")
		worktree := filepath.Join(t.TempDir(), "worktree")
		r.git("worktree", "add", "--quiet", worktree, "-b", "work")
		file := filepath.Join(worktree, "x.txt")
		for name, text := range map[string]string{"x.txt": "bad\n", "formatted.txt": "from the worktree\n"} {
			if err := os.WriteFile(filepath.Join(worktree, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		run(t.Context(), r.dir, edited(file), "format-edited")
		if got, _ := os.ReadFile(file); string(got) != "from the worktree\n" {
			t.Errorf("the file holds %q, want it formatted", got)
		}
	})
	t.Run("formats for the project Claude Code was started in, wherever the hook runs", func(t *testing.T) {
		r := formatting(t)
		r.write("x.txt", "bad\n")
		cli.Run(t.Context(), cli.Process{
			Args:    []string{"format-edited"},
			Dir:     t.TempDir(),
			Project: r.dir,
			Stdin:   strings.NewReader(edited(r.path("x.txt"))),
			Stdout:  io.Discard,
			Stderr:  io.Discard,
		})
		if got := r.read("x.txt"); got != "good\n" {
			t.Errorf("the file holds %q, want it formatted", got)
		}
	})
	t.Run("formats when the project folder is given through a link", func(t *testing.T) {
		r := formatting(t)
		r.write("x.txt", "bad\n")
		linked := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(r.dir, linked); err != nil {
			t.Fatal(err)
		}
		run(t.Context(), linked, edited(r.path("x.txt")), "format-edited")
		if got := r.read("x.txt"); got != "good\n" {
			t.Errorf("the file holds %q, want it formatted", got)
		}
	})
	t.Run("never runs the formatter of another repository, even when GIT_DIR names the project", func(t *testing.T) {
		project, other := formatting(t), formatting(t)
		other.write("x.txt", "bad\n")
		t.Setenv("GIT_DIR", project.path(".git"))
		run(t.Context(), project.dir, edited(other.path("x.txt")), "format-edited")
		if got := other.read("x.txt"); got != "bad\n" {
			t.Errorf("the file holds %q, want it left alone", got)
		}
	})
	t.Run("never runs the formatter of another repository", func(t *testing.T) {
		project, other := formatting(t), formatting(t)
		other.write("x.txt", "bad\n")
		code, out := run(t.Context(), project.dir, edited(other.path("x.txt")), "format-edited")
		if code != cli.OK || out != "" || other.read("x.txt") != "bad\n" {
			t.Errorf("exit code %d, output %q, file %q", code, out, other.read("x.txt"))
		}
	})
	t.Run("runs no part of a format line that is still a blank", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", passing+"format: touch ran; {{FORMAT_COMMAND}}\n")
		r.write("x.txt", "bad\n")
		run(t.Context(), r.dir, edited(r.path("x.txt")), "format-edited")
		if _, err := os.Stat(r.path("ran")); err == nil {
			t.Error("the format line ran")
		}
	})
	t.Run("formats a path with an accent and a space", func(t *testing.T) {
		r := formatting(t)
		r.write("ü ber/x y.txt", "bad\n")
		run(t.Context(), r.dir, edited(r.path("ü ber/x y.txt")), "format-edited")
		if got := r.read("ü ber/x y.txt"); got != "good\n" {
			t.Errorf("the file holds %q, want it formatted", got)
		}
	})
	t.Run("formats a file reached through a linked folder", func(t *testing.T) {
		r := formatting(t)
		r.write("x.txt", "bad\n")
		linked := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(r.dir, linked); err != nil {
			t.Fatal(err)
		}
		run(t.Context(), r.dir, edited(filepath.Join(linked, "x.txt")), "format-edited")
		if got := r.read("x.txt"); got != "good\n" {
			t.Errorf("the file holds %q, want it formatted", got)
		}
	})
	t.Run("a format line does not stop the checks", func(t *testing.T) {
		code, out := formatting(t).istack("check")
		expect(t, code, out, cli.OK, "- pass lint")
	})
	quiet := map[string]func(t *testing.T) *repo{
		"a project with no formatter yet": func(t *testing.T) *repo {
			r := newRepo(t)
			r.write("harness/checks", passing+"format: {{FORMAT_COMMAND}}\n")
			return r
		},
		"a project with no format line": newRepo,
		"a formatter that fails": func(t *testing.T) *repo {
			r := newRepo(t)
			r.write("harness/checks", passing+"format: exit 3\n")
			return r
		},
		"a harness/checks that is wrong": func(t *testing.T) *repo {
			r := formatting(t)
			r.write("harness/checks", "nonsense\n"+formatter)
			return r
		},
	}
	for name, setup := range quiet {
		t.Run("leaves the file alone and stays silent in "+name, func(t *testing.T) {
			r := setup(t)
			r.write("x.txt", "bad\n")
			code, out := run(t.Context(), r.dir, edited(r.path("x.txt")), "format-edited")
			if code != cli.OK || out != "" || r.read("x.txt") != "bad\n" {
				t.Errorf("exit code %d, output %q, file %q", code, out, r.read("x.txt"))
			}
		})
	}
	t.Run("leaves a file outside any project alone", func(t *testing.T) {
		r := formatting(t)
		outside := filepath.Join(t.TempDir(), "x.txt")
		if err := os.WriteFile(outside, []byte("bad\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out := run(t.Context(), r.dir, edited(outside), "format-edited")
		data, _ := os.ReadFile(outside)
		if code != cli.OK || out != "" || string(data) != "bad\n" {
			t.Errorf("exit code %d, output %q, file %q", code, out, data)
		}
	})
	for name, stdin := range map[string]string{
		"nothing":                 "",
		"text that is not JSON":   "hello",
		"an event with no file":   `{"tool_input":{"command":"ls"}}`,
		"a file that is gone":     edited("/nonexistent/x.txt"),
		"a path that is a folder": edited(os.TempDir()),
		"a path from nowhere":     edited("x.txt"),
	} {
		t.Run("stays silent on "+name, func(t *testing.T) {
			code, out := run(t.Context(), formatting(t).dir, stdin, "format-edited")
			if code != cli.OK || out != "" {
				t.Errorf("exit code %d, output %q", code, out)
			}
		})
	}
}

func TestDoctor(t *testing.T) {
	healthy := func(t *testing.T) *repo {
		t.Helper()
		r := newRepo(t)
		r.git("config", "core.hooksPath", ".githooks")
		return r
	}
	t.Run("passes a project whose guards all work", func(t *testing.T) {
		code, out := healthy(t).istack("doctor")
		if code != cli.OK || out != "15 guards tried, 0 problems\n" {
			t.Errorf("exit code %d, output %q", code, out)
		}
	})
	t.Run("warns of a skill that the person's own one hides, and fails nothing", func(t *testing.T) {
		r, home := healthy(t), t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", home)
		for name, theirs := range map[string]string{"older": "v1", "same": "v2", "only-here": ""} {
			r.write(".claude/skills/"+name+"/SKILL.md", "v2")
			if theirs == "" {
				continue
			}
			folder := filepath.Join(home, "skills", name)
			if err := os.MkdirAll(folder, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte(theirs), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		code, out := r.istack("doctor")
		expect(t, code, out, cli.OK, "warning  .claude/skills/older: this machine has another version", "15 guards tried, 0 problems\n")
		if strings.Count(out, "warning") != 1 {
			t.Errorf("not one warning:\n%s", out)
		}
	})
	cases := []struct {
		name   string
		damage func(r *repo)
		want   string
	}{
		{
			"a hook that lets main through", func(r *repo) { r.write(".githooks/pre-push", "#!/bin/sh\nexit 0\n") },
			"problem  .githooks/pre-push: let a push to main through\nproblem  .githooks/pre-push: let a push that deletes main through\n15 guards tried, 2 problems\n",
		},
		{
			"a hook that refuses every push", func(r *repo) { r.write(".githooks/pre-push", "#!/bin/sh\nexit 1\n") },
			"problem  .githooks/pre-push: refused a push to a branch whose name starts with main\n15 guards tried, 1 problems\n",
		},
		{
			"a hook that is gone", func(r *repo) { r.remove(".githooks/pre-push") },
			"problem  .githooks/pre-push: can't run it",
		},
		{
			"a hook that may not be run", func(r *repo) { r.chmod(".githooks/pre-push", 0o644) },
			"problem  .githooks/pre-push: can't run it",
		},
		{
			"hooks that git doesn't run", func(r *repo) { r.git("config", "--unset", "core.hooksPath") },
			"problem  git doesn't run the hooks in .githooks here. Run: git config core.hooksPath .githooks\n15 guards tried, 1 problems\n",
		},
		{"a deny list without the force push rules", func(r *repo) {
			r.write(".claude/settings.json", strings.ReplaceAll(r.read(".claude/settings.json"), "--force", "--farce"))
		}, `problem  .claude/settings.json: the deny list lacks "Bash(git push --force*)", so nothing stops a force push` + "\n" +
			`problem  .claude/settings.json: the deny list lacks "Bash(git push * --force*)", so nothing stops a force push` + "\n15 guards tried, 2 problems\n"},
		{"a deny rule that only mentions main", func(r *repo) {
			r.write(".claude/settings.json", strings.ReplaceAll(r.read(".claude/settings.json"), `"Bash(git push * main)"`, `"Bash(git checkout main)"`))
		}, `problem  .claude/settings.json: the deny list lacks "Bash(git push * main)", so nothing stops a push to main` + "\n15 guards tried, 1 problems\n"},
		{"no hook that switches the git hooks on", func(r *repo) {
			r.write(".claude/settings.json", strings.ReplaceAll(r.read(".claude/settings.json"), "core.hooksPath", "core.editor"))
		}, "problem  .claude/settings.json: no SessionStart hook sets core.hooksPath to .githooks, so a new clone has no pre-push hook\n15 guards tried, 1 problems\n"},
		{
			"settings that are gone", func(r *repo) { r.remove(".claude/settings.json") },
			"problem  .claude/settings.json: can't read it, so the deny list is off\n5 guards tried, 1 problems\n",
		},
		{
			"settings that are not JSON", func(r *repo) { r.write(".claude/settings.json", "{") },
			"problem  .claude/settings.json: ",
		},
	}
	for _, c := range cases {
		t.Run("fails on "+c.name, func(t *testing.T) {
			r := healthy(t)
			c.damage(r)
			code, out := r.istack("doctor")
			expect(t, code, out, cli.Failed, c.want)
		})
	}
}

func TestEvents(t *testing.T) {
	t.Run("check logs each check, then a line without a check that closes the run", func(t *testing.T) {
		r := newRepo(t)
		r.istack("check")
		want := []events.Event{
			{Command: "check", Check: "lint", Result: events.Pass},
			{Command: "check", Check: "test", Result: events.Pass},
			{Command: "check", Result: events.Pass},
		}
		if got := r.logged(); !slices.Equal(got, want) {
			t.Errorf("logged %+v, want %+v", got, want)
		}
	})
	t.Run("a run that Ctrl-C stopped is never closed", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: true\ncheck test: kill -INT $$\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Interrupted)
		want := []events.Event{{Command: "check", Check: "lint", Result: events.Pass}}
		if got := r.logged(); !slices.Equal(got, want) {
			t.Errorf("logged %+v, want %+v", got, want)
		}
	})
	t.Run("check logs every check but those not chosen yet, also after a failure", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck later: {{LATER}}\ncheck lint: true\ncheck two: exit 2\ncheck test: true\n")
		r.istack("check")
		want := []events.Event{
			{Command: "check", Check: "lint", Result: events.Pass},
			{Command: "check", Check: "two", Result: events.Fail, Reason: "exit status 2"},
			{Command: "check", Check: "test", Result: events.Pass},
			{Command: "check", Result: events.Fail, Reason: "two failed"},
		}
		if got := r.logged(); !slices.Equal(got, want) {
			t.Errorf("logged %+v, want %+v", got, want)
		}
	})
	t.Run("check logs the screens rule and why it failed", func(t *testing.T) {
		r := pullRequest(t, "## Why")
		r.write("ui/page.txt", "after\n")
		r.commit("change the page")
		r.istack("check", "--pr", "7")
		want := events.Event{Command: "check", Check: "screens", Result: events.Fail, Reason: `add screenshots or "No screenshots: <why>" for ui/page.txt. A screenshot is ![what it shows](link) or <img src="link">, and not only a file name`}
		closing := events.Event{Command: "check", Result: events.Fail, Reason: "screens failed"}
		if got := r.logged(); len(got) != 4 || got[2] != want || got[3] != closing {
			t.Errorf("logged %+v, want two checks, %+v and %+v", got, want, closing)
		}
	})
	t.Run("check hands its run to the commands it starts", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: test \"$ISTACK_RUN\" = run-1\ncheck test: true\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "- pass lint")
	})
	t.Run("docs logs one pass for clean docs, then each problem", func(t *testing.T) {
		r := newRepo(t)
		r.istack("docs")
		r.write("docs/README.md", "# Index\n[now](hot.md) [gone](gone.md) [lost](lost.md)\n")
		r.istack("docs")
		want := []events.Event{
			{Command: "docs", Check: "docs", Result: events.Pass},
			{Command: "docs", Check: "docs", Result: events.Fail, Reason: "docs/README.md: links to gone.md, which doesn't exist. Fix the link, or bring the page back"},
			{Command: "docs", Check: "docs", Result: events.Fail, Reason: "docs/README.md: links to lost.md, which doesn't exist. Fix the link, or bring the page back"},
		}
		if got := r.logged(); !slices.Equal(got, want) {
			t.Errorf("logged %+v, want %+v", got, want)
		}
	})
	t.Run("doctor logs each guard that failed, then one pass when all work", func(t *testing.T) {
		r := newRepo(t)
		r.istack("doctor")
		r.git("config", "core.hooksPath", ".githooks")
		r.istack("doctor")
		want := []events.Event{
			{Command: "doctor", Check: "doctor", Result: events.Fail, Reason: "git doesn't run the hooks in .githooks here. Run: git config core.hooksPath .githooks"},
			{Command: "doctor", Check: "doctor", Result: events.Pass},
		}
		if got := r.logged(); !slices.Equal(got, want) {
			t.Errorf("logged %+v, want %+v", got, want)
		}
	})
	t.Run("doctor's trial pushes can't reach the log through the hook", func(t *testing.T) {
		r := newRepo(t)
		r.git("config", "core.hooksPath", ".githooks")
		seen := filepath.Join(t.TempDir(), "seen")
		r.write(".githooks/pre-push", "#!/bin/sh\necho \"$ISTACK_EVENTS\" > "+seen+"\n"+fixture(t, "pre-push"))
		t.Setenv("ISTACK_EVENTS", r.log.Path)
		r.istack("doctor")
		if got, _ := os.ReadFile(seen); string(got) != os.DevNull+"\n" {
			t.Errorf("the hook was given the log %q", got)
		}
	})
	t.Run("record logs what a hook refused", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "nonsense\n")
		code, out := r.istack("record", "push", "push to main")
		expect(t, code, out, cli.OK)
		want := []events.Event{{Command: "record", Check: "push", Result: events.Fail, Reason: "push to main"}}
		if got := r.logged(); !slices.Equal(got, want) {
			t.Errorf("logged %+v, want %+v", got, want)
		}
	})
	t.Run("record needs a check and a reason", func(t *testing.T) {
		r := newRepo(t)
		code, out := r.istack("record", "push")
		expect(t, code, out, cli.Error, "usage: istack record <check> <reason>")
		if got := r.logged(); got != nil {
			t.Errorf("logged %+v", got)
		}
	})
	t.Run("a run that could not start logs nothing", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", "istack: 1\ncheck lint: true\n")
		r.istack("check")
		if got := r.logged(); got != nil {
			t.Errorf("logged %+v", got)
		}
	})
}

// The hook the template ships, run the way git runs it for a push to main.
func pushToMain(t *testing.T, path string) (refused bool, took time.Duration) {
	t.Helper()
	r := newRepo(t)
	cmd := exec.Command(r.path(".githooks/pre-push"), "origin", "https://example.com/repo.git")
	cmd.Dir = r.dir
	cmd.Stdin = strings.NewReader("refs/heads/work 1111 refs/heads/main 2222\n")
	cmd.Env = []string{"PATH=" + path, "ISTACK_EVENTS=" + os.DevNull}
	started := time.Now()
	err := cmd.Run()
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1, time.Since(started)
}

func TestPrePushHook(t *testing.T) {
	t.Run("refuses a push to main on a machine with no istack and no other program", func(t *testing.T) {
		if refused, _ := pushToMain(t, t.TempDir()); !refused {
			t.Error("the push went through")
		}
	})
	for name, program := range map[string]string{
		"fails": "#!/bin/sh\nexit 3\n",
		"hangs": "#!/bin/sh\nexec sleep 30\n",
	} {
		t.Run("refuses a push to main at once when istack "+name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "istack"), []byte(program), 0o755); err != nil {
				t.Fatal(err)
			}
			refused, took := pushToMain(t, bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
			if !refused || took > 5*time.Second {
				t.Errorf("refused: %v, after %s", refused, took)
			}
		})
	}
	t.Run("asks istack to log the push it refused", func(t *testing.T) {
		bin, asked := t.TempDir(), filepath.Join(t.TempDir(), "asked")
		program := "#!/bin/sh\necho \"$*\" > " + asked + "\n"
		if err := os.WriteFile(filepath.Join(bin, "istack"), []byte(program), 0o755); err != nil {
			t.Fatal(err)
		}
		pushToMain(t, bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
		for range 50 {
			if got, _ := os.ReadFile(asked); string(got) == "record push push to main\n" {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Error("istack was not asked to record the push")
	})
}

func TestDocs(t *testing.T) {
	t.Run("passes correct docs", func(t *testing.T) {
		code, out := newRepo(t).istack("docs")
		if code != cli.OK || out != "3 pages, 0 problems, 0 warnings\n" {
			t.Errorf("exit code %d, output %q", code, out)
		}
	})
	t.Run("reads pages that are not committed yet, and not ignored or deleted ones", func(t *testing.T) {
		r := newRepo(t)
		r.write("docs/deleted.md", "[x](gone.md)\n")
		r.write(".gitignore", "docs/ignored.md\n")
		r.commit("a page to delete")
		r.remove("docs/deleted.md")
		r.write("docs/ignored.md", "[x](gone.md)\n")
		r.write("docs/new.md", "[x](gone.md)\n")
		code, out := r.istack("docs")
		expect(t, code, out, cli.Failed,
			"problem  docs/new.md: links to gone.md, which doesn't exist",
			"problem  docs/new.md: is an orphan",
			"4 pages, 2 problems, 0 warnings\n")
	})
	t.Run("leaves the links of a copied skill alone, and no others", func(t *testing.T) {
		r := newRepo(t)
		r.write(".claude/skills/theirs/SKILL.md", "[x](gone.md)\n")
		r.write(".claude/skills/theirs-not/SKILL.md", "[x](gone.md)\n")
		r.write("harness/checks", r.read("harness/checks")+"\ncopied: .claude/skills/theirs/\n")
		code, out := r.istack("docs")
		expect(t, code, out, cli.Failed, "problem  .claude/skills/theirs-not/SKILL.md: links to gone.md", "5 pages, 1 problems, 0 warnings\n")
	})
	t.Run("a page that is no skill can't be called copied", func(t *testing.T) {
		for _, folder := range []string{"docs", ".claude/skills", ".claude/skills/../../docs"} {
			r := newRepo(t)
			r.write("harness/checks", r.read("harness/checks")+"\ncopied: "+folder+"\n")
			code, out := r.istack("docs")
			expect(t, code, out, cli.Error, "is not the folder of a skill")
		}
	})
	t.Run("fails a hot.md the commits have left behind", func(t *testing.T) {
		r := newRepo(t)
		r.write("docs/hot.md", "# Now\nUpdated: 2 Jan 2020\n")
		r.commit("old news")
		code, out := r.istack("docs")
		expect(t, code, out, cli.Failed, "problem  docs/hot.md: was updated 2 Jan 2020 and work has gone on since")
	})
	t.Run("a link that differs from the file only in letter case is broken", func(t *testing.T) {
		r := newRepo(t)
		r.write("docs/README.md", "# Index\n[now](Hot.md) [now](hot.md)\n")
		code, out := r.istack("docs")
		expect(t, code, out, cli.Failed, "problem  docs/README.md: links to Hot.md, which doesn't exist")
	})
}

func TestCommandLine(t *testing.T) {
	t.Run("version", func(t *testing.T) {
		code, out := run(t.Context(), t.TempDir(), "", "version")
		if code != cli.OK || out != "v0.0.0-test\n" {
			t.Errorf("exit code %d, output %q", code, out)
		}
	})
	t.Run("help", func(t *testing.T) {
		code, out := run(t.Context(), t.TempDir(), "", "help")
		expect(t, code, out, cli.OK, "Usage: istack <command>")
	})
	t.Run("help for one command", func(t *testing.T) {
		for name, want := range map[string]string{"prove": "usage: istack prove [--base <branch>] [--since <commit>]", "merge": "usage: istack merge <number>", "docs": "Usage: istack <command>"} {
			code, out := run(t.Context(), t.TempDir(), "", name, "--help")
			expect(t, code, out, cli.OK, want)
		}
	})
	t.Run("no command", func(t *testing.T) {
		code, out := run(t.Context(), t.TempDir(), "")
		expect(t, code, out, cli.Error, "Usage: istack <command>")
	})
	t.Run("an unknown command", func(t *testing.T) {
		code, out := run(t.Context(), t.TempDir(), "", "selftest", "--all")
		expect(t, code, out, cli.Error, `istack: unknown command "selftest"`)
	})
	for _, command := range []string{"docs", "doctor", "format-edited", "update", "version"} {
		t.Run(command+" with an argument", func(t *testing.T) {
			code, out := newRepo(t).istack(command, "--fix")
			expect(t, code, out, cli.Error, "istack: "+command+" takes no arguments")
		})
	}
	for _, command := range []string{"check", "docs", "doctor"} {
		t.Run(command+" outside a git repository", func(t *testing.T) {
			code, out := run(t.Context(), t.TempDir(), "", command)
			expect(t, code, out, cli.Error, "istack: not in a git repository")
		})
		t.Run(command+" in a project written for a newer istack", func(t *testing.T) {
			r := newRepo(t)
			r.write("harness/checks", "istack: 6\ncheck lint: true\ncheck test: true\n")
			code, out := r.istack(command)
			expect(t, code, out, cli.Error, "needs istack level 6 and this istack knows up to 5. Run: istack update")
		})
		t.Run(command+" in a project without harness/checks", func(t *testing.T) {
			r := newRepo(t)
			r.remove("harness/checks")
			code, out := r.istack(command)
			expect(t, code, out, cli.Error, "istack: harness/checks is missing")
		})
	}
}

// clash runs a git merge that stops on a clash, which the test then settles.
func (r *repo) clash(branch string) {
	r.t.Helper()
	cmd := exec.Command("git", "merge", branch)
	cmd.Dir = r.dir
	if out, err := cmd.CombinedOutput(); err == nil {
		r.t.Fatalf("nothing clashed:\n%s", out)
	}
}
