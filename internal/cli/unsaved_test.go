package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/cli"
)

// session is a Claude Code session in a project that has a remote.
type session struct {
	*repo
	id         string
	transcript string
}

func newSession(t *testing.T) *session {
	t.Helper()
	r := newRepo(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	r.git("init", "--quiet", "--bare", origin)
	r.git("remote", "add", "origin", origin)
	r.git("push", "--quiet", "origin", "main")
	return &session{r, "session-1", filepath.Join(t.TempDir(), "session-1.jsonl")}
}

// hook sends one event the way Claude Code does and returns what Claude is told. more is JSON
// that goes into the event, such as `"stop_hook_active":true`.
func (s *session) hook(event string, more ...string) string {
	s.t.Helper()
	fields := append([]string{fmt.Sprintf(`"hook_event_name":%q,"session_id":%q,"transcript_path":%q,"cwd":%q`, event, s.id, s.transcript, s.dir)}, more...)
	return s.send("{" + strings.Join(fields, ",") + "}")
}

func (s *session) send(stdin string) string {
	s.t.Helper()
	var out, problems strings.Builder
	code := cli.Run(s.t.Context(), cli.Process{
		Args: []string{"unsaved"}, Dir: s.t.TempDir(), Project: s.dir, Events: s.log,
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &problems,
	})
	if code != cli.OK || problems.Len() > 0 {
		s.t.Errorf("exit code %d, stderr %q", code, problems.String())
	}
	if out.Len() == 0 {
		return ""
	}
	var answer struct {
		Specific struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out.String()), &answer); err != nil || answer.Specific.Event != "Stop" {
		s.t.Fatalf("not an answer to a Stop hook: %s", out.String())
	}
	return answer.Specific.Context
}

func (s *session) start() { s.silent("SessionStart", `"source":"startup"`) }

func (s *session) silent(event string, more ...string) {
	s.t.Helper()
	if told := s.hook(event, more...); told != "" {
		s.t.Errorf("%s says:\n%s", event, told)
	}
}

// told checks that Claude is told each piece when it stops.
func (s *session) told(pieces ...string) string {
	s.t.Helper()
	text := s.hook("Stop")
	for _, piece := range pieces {
		if !strings.Contains(text, piece) {
			s.t.Errorf("no %q in:\n%s", piece, text)
		}
	}
	return text
}

// runs adds a command Claude ran to the transcript.
func (s *session) runs(command string) {
	s.t.Helper()
	s.runsIn(s.dir, command)
}

func (s *session) runsIn(folder, command string) {
	s.t.Helper()
	s.record("assistant", folder, map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]string{"command": command}})
}

// uses adds a file tool Claude used to the transcript.
func (s *session) uses(tool, file string) {
	s.t.Helper()
	s.record("assistant", s.dir, map[string]any{"type": "tool_use", "name": tool, "input": map[string]string{"file_path": file}})
}

func (s *session) record(kind, folder string, content any) {
	s.t.Helper()
	line, err := json.Marshal(map[string]any{"type": kind, "cwd": folder, "message": map[string]any{"content": []any{content}}})
	if err != nil {
		s.t.Fatal(err)
	}
	file, err := os.OpenFile(s.transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(append(line, '\n')); err != nil {
		s.t.Fatal(err)
	}
}

// worktree adds a worktree beside the project, on a new branch of the same name.
func (s *session) worktree(name string) *session {
	s.t.Helper()
	path := filepath.Join(filepath.Dir(s.dir), "app-worktrees", name)
	s.git("worktree", "add", "--quiet", path, "-b", name)
	return &session{&repo{s.t, path, s.log}, s.id, s.transcript}
}

func TestUnsaved(t *testing.T) {
	t.Run("tells Claude about new, changed and deleted files, and commits", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.silent("Stop")
		s.git("switch", "--quiet", "-c", "work")
		s.write("notes/a page.md", "x")
		s.commit("a page")
		s.write("new.txt", "x")
		s.write("CLAUDE.md", "changed")
		s.remove("docs/hot.md")
		s.told("- Not committed in "+s.dir+", on work: CLAUDE.md, docs/hot.md, new.txt\n", "- Not pushed: 1 new commit on work\n")
		if got := s.repo.uses(); len(got) != 1 || got[0] != s.dir+" save reminder" {
			t.Errorf("uses %q", got)
		}
	})
	t.Run("is silent about what is pushed or ignored", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.git("switch", "--quiet", "-c", "work")
		s.write(".gitignore", ".env\n")
		s.write(".env", "KEY=1")
		s.commit("x")
		s.git("push", "--quiet", "origin", "work")
		s.silent("Stop")
	})
	t.Run("leaves out what was there before the session, until it changes", func(t *testing.T) {
		s := newSession(t)
		s.write("old.txt", "x")
		s.write("older.txt", "x")
		s.git("commit", "--quiet", "--allow-empty", "-m", "old")
		s.start()
		s.silent("Stop")
		s.write("old.txt", "changed")
		if text := s.told("on main: old.txt\n"); strings.Contains(text, "Not pushed") {
			t.Error(text)
		}
	})
	t.Run("tells once, and again when saved work changes again", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.git("switch", "--quiet", "-c", "work")
		s.write("a.txt", "1")
		s.told("a.txt")
		s.silent("Stop", `"stop_hook_active":true`)
		s.write("a.txt", "2")
		s.silent("Stop")
		s.write("b.txt", "1")
		if text := s.told("on work: b.txt\n"); strings.Contains(text, "a.txt") {
			t.Error(text)
		}
		s.commit("both")
		s.git("push", "--quiet", "origin", "work")
		s.silent("Stop", `"stop_hook_active":true`)
		s.write("a.txt", "3")
		s.told("on work: a.txt\n")
	})
	t.Run("tells once about a commit, and then only about newer ones", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.git("switch", "--quiet", "-c", "work")
		s.git("commit", "--quiet", "--allow-empty", "-m", "1")
		s.told("1 new commit on work\n")
		s.silent("Stop")
		s.git("commit", "--quiet", "--allow-empty", "-m", "2")
		s.told("1 new commit on work\n")
	})
	t.Run("never holds Claude back twice in a row, and tells the rest the next time", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.write("a.txt", "1")
		s.told("a.txt")
		s.git("switch", "--quiet", "-c", "work")
		s.commit("not pushed")
		s.silent("Stop", `"stop_hook_active":true`)
		s.told("1 new commit on work")
	})
	t.Run("a session that is resumed goes on from what it knew", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.write("a.txt", "1")
		s.silent("SessionStart", `"source":"resume"`)
		s.told("a.txt")
	})
	t.Run("hooks that arrive in the middle of a session start from there", func(t *testing.T) {
		s := newSession(t)
		s.write("a.txt", "1")
		s.silent("Stop")
		s.write("b.txt", "1")
		s.told("on main: b.txt\n")
	})
	t.Run("finds commits on a branch the session left, and on no branch", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.git("switch", "--quiet", "-c", "left")
		s.git("commit", "--quiet", "--allow-empty", "-m", "1")
		s.git("switch", "--quiet", "--detach", "main")
		s.git("commit", "--quiet", "--allow-empty", "-m", "2")
		s.git("commit", "--quiet", "--allow-empty", "-m", "3")
		s.told("1 new commit on left\n", "2 new commits on no branch, in "+s.dir+"\n")
	})
	t.Run("names ten files and counts the rest", func(t *testing.T) {
		s := newSession(t)
		s.start()
		for i := range 12 {
			s.write(fmt.Sprintf("new/%02d.txt", i), "x")
		}
		s.told("new/00.txt, ", "new/09.txt and 2 more\n")
	})

	for name, more := range map[string]string{
		"in plan mode":              `"permission_mode":"plan"`,
		"while a subagent works":    `"background_tasks":[{"type":"subagent"}]`,
		"while istack merge works":  `"background_tasks":[{"type":"shell","command":"cd ../app && istack merge 7"}]`,
		"while it is held back now": `"stop_hook_active":true`,
	} {
		t.Run("is silent "+name+", and tells afterwards", func(t *testing.T) {
			s := newSession(t)
			s.start()
			s.write("a.txt", "x")
			s.silent("Stop", more)
			s.told("a.txt")
		})
	}
	t.Run("a dev server in the background doesn't keep it silent", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.write("a.txt", "x")
		if s.hook("Stop", `"background_tasks":[{"type":"shell","command":"cd ~/my-istack merge; npm run dev"}]`) == "" {
			t.Error("silent")
		}
	})
	t.Run("starts over when what it knew is broken", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.write(".git/istack/sessions/session-1.json", "{")
		s.silent("Stop")
		s.write("a.txt", "x")
		s.told("a.txt")
	})
	t.Run("waits while a rebase has conflicts to settle", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.git("switch", "--quiet", "-c", "work")
		s.git("commit", "--quiet", "--allow-empty", "-m", "first")
		s.write("CLAUDE.md", "mine")
		s.commit("mine")
		s.git("switch", "--quiet", "main")
		s.write("CLAUDE.md", "theirs")
		s.commit("theirs")
		s.git("push", "--quiet", "origin", "main")
		rebase := exec.Command("git", "rebase", "--no-ff", "main", "work")
		rebase.Dir = s.dir
		if err := rebase.Run(); err == nil {
			t.Fatal("no conflict")
		}
		s.silent("Stop")
		s.git("checkout", "--quiet", "--theirs", "CLAUDE.md")
		s.git("add", "CLAUDE.md")
		s.git("-c", "core.editor=true", "rebase", "--continue")
		s.told("2 new commits on work\n")
	})
	t.Run("waits while a merge has conflicts to settle", func(t *testing.T) {
		s := newSession(t)
		s.git("switch", "--quiet", "-c", "work")
		s.write("CLAUDE.md", "mine")
		s.commit("mine")
		s.git("push", "--quiet", "origin", "work")
		s.git("switch", "--quiet", "-c", "theirs", "main")
		s.write("CLAUDE.md", "theirs")
		s.commit("theirs")
		s.git("push", "--quiet", "origin", "theirs")
		s.start()
		s.write("told.txt", "x")
		s.told("told.txt")
		merge := exec.Command("git", "merge", "work")
		merge.Dir = s.dir
		if err := merge.Run(); err == nil {
			t.Fatal("no conflict")
		}
		s.write("later.txt", "x")
		s.silent("Stop")
		// A session that starts now doesn't take these files for its own.
		second := &session{s.repo, "session-2", s.transcript}
		second.start()
		s.write("CLAUDE.md", "both")
		s.git("commit", "--quiet", "-m", "settled", "CLAUDE.md", "-i")
		if text := s.told("on theirs: later.txt\n", "1 new commit on theirs"); strings.Contains(text, "told.txt") {
			t.Error(text)
		}
		if text := second.told("1 new commit on theirs"); strings.Contains(text, ".txt") {
			t.Error(text)
		}
	})

	t.Run("leaves a worktree alone that someone else works in", func(t *testing.T) {
		s := newSession(t)
		s.start()
		other := s.worktree("other")
		other.write("half.txt", "x")
		other.commit("half")
		other.write("quarter.txt", "x")
		s.record("user", s.dir, map[string]any{"type": "tool_result", "content": "cd " + other.dir})
		s.uses("Read", other.dir+"/half.txt")
		s.runs("cat " + other.dir + "/half.txt; cd " + other.dir + "-2")
		for _, look := range []string{
			"git -C %s status", "cd %s && git log --oneline | head -3", "D=%s; diff a.txt $D/half.txt 2>/dev/null",
			"cd %s\ngit --no-pager diff && ls", "(cd %s && git fetch -q)", "git -c color.ui=never -C %s show",
		} {
			s.runs(strings.ReplaceAll(look, "%s", other.dir))
		}
		s.silent("Stop")
	})
	t.Run("leaves the commits of another session alone, wherever it goes next", func(t *testing.T) {
		s := newSession(t)
		s.start()
		other := s.worktree("first")
		other.git("commit", "--quiet", "--allow-empty", "-m", "1")
		other.git("switch", "--quiet", "-c", "second")
		s.silent("Stop")
		other.git("commit", "--quiet", "--allow-empty", "-m", "2")
		s.git("worktree", "remove", other.dir)
		s.silent("Stop")
	})
	t.Run("doesn't bring back branches that were pushed and then deleted on GitHub", func(t *testing.T) {
		s := newSession(t)
		push := func(branch string) {
			s.git("switch", "--quiet", "-c", branch, "main")
			s.git("commit", "--quiet", "--allow-empty", "-m", branch)
			s.git("push", "--quiet", "origin", branch)
		}
		push("before")
		s.start()
		push("during")
		s.silent("Stop")
		s.git("update-ref", "-d", "refs/remotes/origin/before")
		s.git("update-ref", "-d", "refs/remotes/origin/during")
		s.silent("Stop")
		s.git("commit", "--quiet", "--allow-empty", "-m", "new")
		s.told("1 new commit on during\n")
	})
	for name, path := range map[string]func(dir string) string{
		"cd":                   func(dir string) string { return "cd " + dir + " && make" },
		"cd to a folder in it": func(dir string) string { return "cd " + dir + "/sub && make" },
		"cd from beside":       func(string) string { return "ls; cd ../app-worktrees/mine; git add ." },
		"two steps":            func(string) string { return "cd ../app-worktrees\ncd mine\nmake" },
		"quotes":               func(dir string) string { return `cd "` + dir + `" && make` },
		"git -C":               func(dir string) string { return "git -C " + dir + " commit -m x" },
		"a file written there": func(dir string) string { return "echo x > " + dir + "/a.txt" },
		"a variable":           func(dir string) string { return "W=" + dir + "; sed -i s/a/b/ $W/a.txt" },
		"after another cd":     func(string) string { return "(cd .. && make); (cd ../app-worktrees/mine && make)" },
		"what a look found":    func(dir string) string { return "git log > " + dir + "/log.txt" },
		"making it after cd":   func(dir string) string { return "cd " + filepath.Dir(dir) + " && git worktree add mine" },
		"making it":            func(string) string { return "git worktree add -b mine ../app-worktrees/mine main" },
	} {
		t.Run("finds a worktree Claude worked in: "+name, func(t *testing.T) {
			s := newSession(t)
			s.start()
			mine := s.worktree("mine")
			s.runs(path(mine.dir))
			mine.write("a.txt", "x")
			mine.commit("a")
			mine.write("b.txt", "x")
			s.told("- Not committed in "+mine.dir+", on mine: b.txt\n", "1 new commit on mine\n")
			mine.write("c.txt", "x")
			s.told("on mine: c.txt\n")
		})
	}
	t.Run("finds a worktree Claude edited a file in, right beside the project", func(t *testing.T) {
		s := newSession(t)
		s.start()
		path := filepath.Join(filepath.Dir(s.dir), "cart")
		s.git("worktree", "add", "--quiet", path, "-b", "cart")
		cart := &repo{t, path, s.log}
		cart.write("a.txt", "x")
		s.silent("Stop")
		s.uses("Edit", path+"/a.txt")
		s.told("on cart: a.txt\n")
	})
	t.Run("finds a worktree right beside the project by a short path", func(t *testing.T) {
		s := newSession(t)
		s.start()
		path := filepath.Join(filepath.Dir(s.dir), "cart")
		s.git("worktree", "add", "--quiet", path, "-b", "cart")
		(&repo{t, path, s.log}).git("commit", "--quiet", "--allow-empty", "-m", "x")
		s.runs("git -C ../cart add .")
		s.told("1 new commit on cart\n")
	})
	t.Run("finds a worktree a command ran in, without its path", func(t *testing.T) {
		s := newSession(t)
		s.start()
		mine := s.worktree("mine")
		mine.write("a.txt", "x")
		for _, command := range []string{"ls", "make"} {
			s.silent("Stop")
			s.runsIn(mine.dir, command)
		}
		s.told("on mine: a.txt\n")
	})
	t.Run("finds a worktree a subagent worked in", func(t *testing.T) {
		s := newSession(t)
		s.start()
		mine := s.worktree("mine")
		folder := filepath.Join(strings.TrimSuffix(s.transcript, ".jsonl"), "subagents")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		(&session{s.repo, s.id, filepath.Join(folder, "agent-1.jsonl")}).runs("cd " + mine.dir + " && make")
		mine.write("a.txt", "x")
		s.told("on mine: a.txt\n")
	})
	t.Run("a session in a worktree inside the project leaves the project alone", func(t *testing.T) {
		s := newSession(t)
		inside := filepath.Join(s.dir, ".claude", "worktrees", "mine")
		s.git("worktree", "add", "--quiet", inside, "-b", "mine")
		mine := &session{&repo{t, inside, s.log}, s.id, s.transcript}
		mine.start()
		s.write("theirs.txt", "x")
		mine.write("a.txt", "x")
		mine.runs("cat " + inside + "/a.txt ~/" + filepath.Base(filepath.Dir(s.dir)) + "/" + filepath.Base(s.dir) + "/.claude/worktrees/mine/a.txt")
		if text := mine.told("on mine: a.txt\n"); strings.Contains(text, "theirs.txt") {
			t.Error(text)
		}
	})
	t.Run("a worktree inside the project is no folder to commit", func(t *testing.T) {
		s := newSession(t)
		s.start()
		s.git("worktree", "add", "--quiet", filepath.Join(s.dir, ".claude", "worktrees", "other"), "-b", "other")
		s.silent("Stop")
	})
	t.Run("a worktree that git can't read hides nothing", func(t *testing.T) {
		s := newSession(t)
		broken := s.worktree("broken")
		broken.write(".git", "gitdir: /nowhere\n")
		s.start()
		s.write("a.txt", "x")
		s.told("on main: a.txt\n")
	})
	t.Run("a worktree that Claude made and removed leaves its commits", func(t *testing.T) {
		s := newSession(t)
		s.start()
		done := s.worktree("done")
		done.git("commit", "--quiet", "--allow-empty", "-m", "x")
		s.git("worktree", "remove", done.dir)
		s.runs("git worktree add " + done.dir + " -b done && git -C " + done.dir + " commit -m x && git worktree remove " + done.dir)
		s.told("1 new commit on done\n")
	})
	t.Run("a worktree that was deleted leaves its commits", func(t *testing.T) {
		s := newSession(t)
		s.start()
		gone := s.worktree("gone")
		gone.git("commit", "--quiet", "--allow-empty", "-m", "x")
		s.runs("cd " + gone.dir + " && make")
		if err := os.RemoveAll(gone.dir); err != nil {
			t.Fatal(err)
		}
		s.write("a.txt", "x")
		s.told("on main: a.txt\n", "1 new commit on gone\n")
	})

	t.Run("is silent in a project without a remote", func(t *testing.T) {
		s := newSession(t)
		s.git("remote", "remove", "origin")
		s.start()
		s.write("a.txt", "x")
		s.silent("Stop")
	})
	t.Run("is silent outside a repository", func(t *testing.T) {
		s := newSession(t)
		s.dir = t.TempDir()
		s.silent("SessionStart")
		s.silent("Stop")
	})
	t.Run("works before the first commit", func(t *testing.T) {
		s := newSession(t)
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s.dir = dir
		s.git("init", "--quiet", "--initial-branch=main")
		s.git("remote", "add", "origin", "https://example.com/x.git")
		s.start()
		s.write("a.txt", "x")
		s.told("on main: a.txt\n")
	})
	for name, stdin := range map[string]string{
		"nothing":              "",
		"another event":        `{"hook_event_name":"SubagentStop","session_id":"session-1"}`,
		"a session with no id": `{"hook_event_name":"Stop"}`,
		"an id that is a path": `{"hook_event_name":"Stop","session_id":"../../x"}`,
	} {
		t.Run("is silent about "+name, func(t *testing.T) {
			s := newSession(t)
			s.start()
			s.write("a.txt", "x")
			if text := s.send(stdin); text != "" {
				t.Error(text)
			}
		})
	}
	t.Run("forgets sessions of long ago", func(t *testing.T) {
		s := newSession(t)
		s.start()
		folder := s.path(".git/istack/sessions")
		old := time.Now().Add(-31 * 24 * time.Hour)
		if err := os.Chtimes(filepath.Join(folder, "session-1.json"), old, old); err != nil {
			t.Fatal(err)
		}
		s.id = "session-2"
		s.start()
		left, err := os.ReadDir(folder)
		if err != nil || len(left) != 1 || left[0].Name() != "session-2.json" {
			t.Errorf("left %v, %v", left, err)
		}
	})
}

// An istack that is missing, or too old to know the command, must not keep Claude from stopping.
func TestUnsavedHookWithoutIstack(t *testing.T) {
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string }
		}
	}
	if err := json.Unmarshal([]byte(fixture(t, "settings.json")), &settings); err != nil {
		t.Fatal(err)
	}
	old := t.TempDir()
	if err := os.WriteFile(filepath.Join(old, "istack"), []byte("#!/bin/sh\necho 'istack: unknown command' >&2\nexit 2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"SessionStart", "Stop"} {
		groups := settings.Hooks[event]
		if len(groups) == 0 {
			t.Fatalf("no hook on %s", event)
		}
		hooks := groups[0].Hooks
		for name, path := range map[string]string{"missing": "/usr/bin:/bin", "old": old + ":/usr/bin:/bin"} {
			cmd := exec.Command("/bin/sh", "-c", hooks[len(hooks)-1].Command)
			cmd.Env = []string{"PATH=" + path}
			if out, err := cmd.Output(); err != nil || len(out) > 0 {
				t.Errorf("%s with istack %s: %v, %q", event, name, err, out)
			}
		}
	}
}
