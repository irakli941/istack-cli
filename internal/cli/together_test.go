package cli_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/ledger"
)

// elsewhere returns the pull request's branch as another machine has it.
func (p *request) elsewhere() *repo {
	p.t.Helper()
	dir := filepath.Join(p.t.TempDir(), "elsewhere")
	p.git("clone", "--quiet", "--branch", "work", filepath.Join(p.gitHub, "remote.git"), dir)
	return &repo{p.t, dir, events.Log{Path: filepath.Join(p.t.TempDir(), "events.jsonl"), Run: "run-2"}}
}

// counted makes the test note each of its runs, and returns a function that counts them.
func (p *request) counted() func() int {
	p.t.Helper()
	runs := filepath.Join(p.t.TempDir(), "runs")
	p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: echo x >> "+runs, 1))
	p.set("body", ready+"\nGuards changed: the test counts its runs\n")
	p.push("count the runs")
	return func() int {
		got, _ := os.ReadFile(runs)
		return bytes.Count(got, []byte("x"))
	}
}

func TestOtherMachines(t *testing.T) {
	t.Run("a merge takes the checks that passed on the same files on another machine", func(t *testing.T) {
		p := newRequest(t)
		runs := p.counted()
		code, out := p.elsewhere().istack("check")
		expect(t, code, out, cli.OK)
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Every check already passed on exactly these files\nEvery check passed on these files on a", "Merged PR 7")
		if runs() != 1 {
			t.Errorf("the test ran %d times, want once", runs())
		}
	})
	t.Run("not when main moved since", func(t *testing.T) {
		p := newRequest(t)
		runs := p.counted()
		p.elsewhere().istack("check")
		p.mainMoves("other.txt", "new\n")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		if runs() != 2 {
			t.Errorf("the test ran %d times, want twice", runs())
		}
	})
	t.Run("not when a check could not run there", func(t *testing.T) {
		p := newRequest(t)
		marker := filepath.Join(t.TempDir(), "has-a-browser")
		p.write("harness/checks", level2+"check pages: test -e "+marker+" || { echo no browser; exit 77; }\n")
		p.set("body", ready+"\nGuards changed: a new check\n")
		p.push("a check that needs a browser")
		p.elsewhere().istack("check")
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "- pass pages")
	})
	t.Run("a failed run is told to nobody", func(t *testing.T) {
		p := newRequest(t)
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: false", 1))
		p.push("a test that fails")
		p.elsewhere().istack("check")
		if there := p.git("ls-remote", "origin", ledger.Branch); there != "" {
			t.Errorf("the ledger is there: %s", there)
		}
	})
	t.Run("a merge has the turn among all machines and gives it back", func(t *testing.T) {
		p := newRequest(t)
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK)
		p.git("fetch", "--quiet", "origin", ledger.Branch)
		if said := p.git("log", "--format=%s", "FETCH_HEAD"); !strings.HasPrefix(said, "Done: PR 7 on a ") || !strings.Contains(said, "\nTurn: PR 7 on a ") {
			t.Errorf("the ledger says\n%s", said)
		}
		if files := p.git("ls-tree", "--name-only", "FETCH_HEAD"); strings.Contains(files, "turn") {
			t.Errorf("the turn is still taken:\n%s", files)
		}
	})
	t.Run("the ledger says how a merge that did not go through ended", func(t *testing.T) {
		for name, c := range map[string]struct {
			before func(p *request)
			code   int
			want   string
		}{
			"a check failed": {func(p *request) {
				p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: false", 1))
				p.set("body", ready+"\nGuards changed: a test that fails\n")
				p.push("a test that fails")
			}, cli.Failed, "Not merged: PR 7 on a machine: a check failed"},
			"main moved after GitHub merged": {func(p *request) {
				p.write("late.txt", "late\n")
				p.commit("late")
				p.git("push", "--quiet", "origin", "HEAD:refs/heads/late")
				p.set("fakeOthersFile", p.git("rev-parse", "HEAD"))
				p.git("reset", "--quiet", "--hard", "HEAD~1")
			}, cli.Error, "Ended: PR 7 on a machine: a fault came after GitHub was asked to merge. The pull request says whether it is merged"},
			"a fault before the merge": {func(p *request) {
				p.mainMoves("harness/checks", "nonsense\n")
			}, cli.Error, "Not merged: PR 7 on a machine: a fault stopped it. The run on that machine names it"},
		} {
			t.Run(name, func(t *testing.T) {
				p := newRequest(t)
				c.before(p)
				code, out := p.istack("merge", "7")
				expect(t, code, out, c.code)
				p.git("fetch", "--quiet", "origin", ledger.Branch)
				want := strings.Replace(c.want, "a machine", ledger.Here(), 1)
				if said := p.git("log", "-1", "--format=%s", "FETCH_HEAD"); said != want {
					t.Errorf("the ledger says %q, want %q\n%s", said, want, out)
				}
				if files := p.git("ls-tree", "--name-only", "FETCH_HEAD"); strings.Contains(files, "turn") {
					t.Errorf("the turn is still taken:\n%s", files)
				}
			})
		}
	})
	t.Run("a refused merge takes no turn", func(t *testing.T) {
		p := newRequest(t)
		p.set("body", "")
		p.istack("merge", "7")
		if there := p.git("ls-remote", "origin", ledger.Branch); there != "" {
			t.Errorf("the ledger is there: %s", there)
		}
	})
	t.Run("says so when what is on main is not what was checked", func(t *testing.T) {
		p := newRequest(t)
		// GitHub's merge commit holds a file that came in the last second.
		p.write("late.txt", "late\n")
		p.commit("late")
		p.git("push", "--quiet", "origin", "HEAD:refs/heads/late")
		p.set("fakeOthersFile", p.git("rev-parse", "HEAD"))
		p.git("reset", "--quiet", "--hard", "HEAD~1")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Error, "PR 7 is merged, but main moved in the last second", "late.txt")
	})
	t.Run("a second pull request from another machine needs no reason", func(t *testing.T) {
		p := newRequest(t)
		p.write("harness/checks", strings.Replace(level2, "istack: 2", "istack: 5", 1))
		p.set("body", ready+"\nGuards changed: level 5\nKind: other\nDocs unchanged: a test\nDecided in chat: nothing\n")
		p.push("level 5")
		p.git("push", "--quiet", "origin", "work:main")
		there := p.elsewhere()
		there.write("src/code.txt", "bug\nnew\nnewer\n")
		there.commit("made elsewhere")
		there.git("push", "--quiet", "origin", "work")
		merged := `{"merged":[3]}`
		for dir, want := range map[string]int{p.dir: cli.OK, there.dir: cli.Failed} {
			folder := filepath.Join(dir, ".git", "istack", "tasks")
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "one.json"), []byte(merged), 0o600); err != nil {
				t.Fatal(err)
			}
			git := repo{t, dir, p.log}
			if dir == there.dir {
				// Made here under another name, which the log of the branch itself doesn't show.
				git.git("switch", "--quiet", "--create", "again")
				git.git("branch", "--quiet", "-D", "work")
				git.git("switch", "--quiet", "--create", "work")
			}
			if dir == p.dir {
				git.git("switch", "--quiet", "main")
				git.git("branch", "--quiet", "-D", "work")
				git.git("fetch", "--quiet", "origin")
				git.git("switch", "--quiet", "work")
			}
			var out bytes.Buffer
			code := cli.Run(t.Context(), cli.Process{Args: []string{"check", "--pr", "7"}, Dir: dir, Events: p.log, Session: "one", Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out})
			expect(t, code, out.String(), want, "session: ")
		}
	})
}

// another opens a pull request beside number 7, from main, with one file of its own.
func (p *request) another(number int, file, text string) {
	p.t.Helper()
	branch := "work-" + strconv.Itoa(number)
	p.git("fetch", "--quiet", "origin", "main")
	p.git("switch", "--quiet", "--create", branch, "FETCH_HEAD")
	p.write(file, text)
	p.commit("work of " + branch)
	p.git("push", "--quiet", "origin", branch)
	p.git("switch", "--quiet", "work")
	fields := maps.Clone(p.fields)
	fields["number"], fields["headRefName"], fields["title"], fields["body"] = number, branch, "Work "+strconv.Itoa(number), ready
	p.saveOther(number, fields)
}

func (p *request) saveOther(number int, fields map[string]any) {
	p.t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.gitHub, "pr-"+strconv.Itoa(number)+".json"), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *request) other(number int) map[string]any {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.gitHub, "pr-"+strconv.Itoa(number)+".json"))
	if err != nil {
		p.t.Fatal(err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal(data, &fields); err != nil {
		p.t.Fatal(err)
	}
	return fields
}

func TestMergeTogether(t *testing.T) {
	t.Run("joins several, checks them once and merges them all", func(t *testing.T) {
		p := newRequest(t)
		runs := p.counted()
		p.another(8, "src/eight.txt", "8\n")
		p.another(9, "src/nine.txt", "9\n")
		p.mainMoves("other.txt", "new\n")
		code, out := p.istack("merge", "8", "7", "9")
		expect(t, code, out, cli.OK, "Joining PR 8: Work 8\n", "Merged PR 100 into main\n", "GitHub shows PRs 8, 7, 9 as merged\n", "PR 9, Work 9\n- pass screens")
		if runs() != 1 {
			t.Errorf("the test ran %d times, want once", runs())
		}
		files := p.git("-C", filepath.Join(p.gitHub, "remote.git"), "ls-tree", "-r", "--name-only", "main")
		for _, file := range []string{"src/eight.txt", "src/nine.txt", "other.txt"} {
			if !strings.Contains(files, file) {
				t.Errorf("main has no %s", file)
			}
		}
		if on := p.git("branch", "--show-current"); on != "work" {
			t.Errorf("left the checkout on %s", on)
		}
		joined := p.other(100)
		if body := joined["body"].(string); joined["headRefName"] != "together-7-8-9" || joined["title"] != "Merge #8, #7, #9 together" || !strings.Contains(body, "- #9 Work 9\n") || !strings.Contains(body, "Checked by `istack merge` on") {
			t.Errorf("its pull request is %v", joined)
		}
		if trees := p.git("worktree", "list"); strings.Contains(trees, "\n") {
			t.Errorf("left a worktree behind:\n%s", trees)
		}
	})
	t.Run("names the pull request that clashes, and goes on once that is settled", func(t *testing.T) {
		p := newRequest(t)
		p.another(8, "src/code.txt", "bug\neight\n")
		before := p.mainOnGitHub()
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "PR 8 changes the same lines as main or as one before it. On this branch, run: git merge ", "src/code.txt", "To go back: git switch work")
		if p.mainOnGitHub() != before || p.git("branch", "--show-current") != "together-7-8" {
			t.Fatal("main moved, or this is not the joined branch")
		}
		p.clash("refs/heads/work-8")
		p.write("src/code.txt", "bug\nnew\neight\n")
		p.commit("settle 7 and 8")
		code, out = p.istack("merge", "7", "8")
		expect(t, code, out, cli.OK, "GitHub shows PRs 7, 8 as merged")
		if p.git("-C", filepath.Join(p.gitHub, "remote.git"), "show", "main:src/code.txt") != "bug\nnew\neight" {
			t.Error("main has something else than what was settled")
		}
	})
	t.Run("merges nothing when they fail together and pass alone", func(t *testing.T) {
		p := newRequest(t)
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: test ! -e src/a.txt -o ! -e src/b.txt", 1))
		p.set("body", ready+"\nGuards changed: a test that sees both\n")
		p.write("src/a.txt", "a\n")
		p.push("a")
		p.another(8, "src/b.txt", "b\n")
		before := p.mainOnGitHub()
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "Not merged: a check failed. Each pull request may pass by itself")
		if p.mainOnGitHub() != before {
			t.Error("main changed")
		}
		p.git("switch", "--quiet", "work")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
	})
	t.Run("refuses code that is in none of them", func(t *testing.T) {
		p := newRequest(t)
		p.another(8, "src/eight.txt", "8\n")
		p.git("switch", "--quiet", "--create", "together-7-8")
		p.write("src/glue.txt", "not reviewed\n")
		p.commit("glue")
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "holds something that is in none of the pull requests", "glue", "delete the branch together-7-8 here")
	})
	t.Run("refuses code that hides in the merge that settles a clash", func(t *testing.T) {
		p := newRequest(t)
		p.another(8, "src/code.txt", "bug\neight\n")
		p.istack("merge", "7", "8")
		p.clash("refs/heads/work-8")
		p.write("src/code.txt", "bug\nnew\neight\n")
		p.write("src/glue.txt", "not reviewed\n")
		p.commit("settle 7 and 8")
		before := p.mainOnGitHub()
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "a merge that also changes src/glue.txt")
		if strings.Contains(out, "src/code.txt") || p.mainOnGitHub() != before {
			t.Errorf("blamed the clash too, or main moved:\n%s", out)
		}
	})
	t.Run("goes on from what another machine joined", func(t *testing.T) {
		p := newRequest(t)
		p.another(8, "src/code.txt", "bug\neight\n")
		p.istack("merge", "7", "8") // Leaves a joined branch without the clash settled.
		there := p.elsewhere()
		there.git("switch", "--quiet", "--create", "together-7-8", "origin/work")
		there.clash("origin/work-8")
		there.write("src/code.txt", "bug\nnew\neight\n")
		there.commit("settled there")
		there.git("push", "--quiet", "origin", "together-7-8")
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.OK, "GitHub shows PRs 7, 8 as merged")
	})
	t.Run("takes conflict marks that one of them explains", func(t *testing.T) {
		p := newRequest(t)
		p.write("src/code.txt", "<<<<<<< HEAD\n")
		p.push("an example")
		p.set("body", ready+"Conflict marks kept: a test reads them\n")
		p.another(8, "src/eight.txt", "8\n")
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.OK, "GitHub shows PRs 7, 8 as merged")
	})
	t.Run("waits for GitHub's checks on the joined branch", func(t *testing.T) {
		p := newRequest(t)
		p.set("statusCheckRollup", []any{map[string]any{"name": "build", "conclusion": "SUCCESS"}})
		p.another(8, "src/eight.txt", "8\n")
		// GitHub starts them a moment after it has the branch, and they fail.
		p.set("fakeJoinedCheck", map[string]any{"name": "build", "conclusion": "FAILURE"})
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "GitHub's own checks failed: build")
	})
	t.Run("holds each to the rules by itself and names it", func(t *testing.T) {
		p := newRequest(t)
		p.another(8, "src/eight.txt", "8\n")
		fields := p.other(8)
		fields["body"] = "## Why\nx"
		p.saveOther(8, fields)
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "PR 8: the pull request is not ready\n- review: run /code-review")
		if strings.Contains(out, "PR 7: the") || strings.Contains(out, "> test") {
			t.Errorf("blamed PR 7, or ran the checks first:\n%s", out)
		}
	})
	t.Run("refuses a draft before it touches the checkout", func(t *testing.T) {
		p := newRequest(t)
		p.another(8, "src/eight.txt", "8\n")
		fields := p.other(8)
		fields["isDraft"] = true
		p.saveOther(8, fields)
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "PR 8 is a draft")
		if on := p.git("branch", "--show-current"); on != "work" {
			t.Errorf("the checkout is on %s", on)
		}
	})
	t.Run("starts over when one gets a new commit while the checks run", func(t *testing.T) {
		p := newRequest(t)
		p.another(8, "src/eight.txt", "8\n")
		late := p.elsewhere()
		once := filepath.Join(t.TempDir(), "once")
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: test -e "+once+" || { touch "+once+"; git -C "+late.dir+" push --quiet origin late:work-8; }", 1))
		p.set("body", ready+"\nGuards changed: the test pushes\n")
		p.push("a test that pushes")
		late.git("switch", "--quiet", "--create", "late", "origin/work-8")
		late.write("src/late.txt", "late\n")
		late.commit("late")
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.OK, "PR 8 got new commits while the checks ran\n", "GitHub shows PRs 7, 8 as merged")
		if !strings.Contains(p.git("-C", filepath.Join(p.gitHub, "remote.git"), "ls-tree", "-r", "--name-only", "main"), "src/late.txt") {
			t.Error("the late commit was left behind")
		}
	})
}
