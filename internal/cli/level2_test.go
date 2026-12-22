package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/events"
)

// fakeGitHub is the GitHub CLI over a bare repository and one pull request kept in a file. It
// answers "pr view", "pr edit" and "pr merge" the way gh does.
func fakeGitHub(dir string, args []string) int {
	file := filepath.Join(dir, "pr.json")
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	pr := map[string]any{}
	if err := json.Unmarshal(data, &pr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	remote := func(args ...string) string {
		out, _ := exec.Command("git", append([]string{"-C", filepath.Join(dir, "remote.git")}, args...)...).Output()
		return strings.TrimSpace(string(out))
	}
	head := remote("rev-parse", "refs/heads/"+pr["headRefName"].(string))
	switch args[1] {
	case "view":
		pr["headRefOid"] = head
		if late, ok := pr["fakeLateCheck"]; ok && strings.Contains(args[4], "statusCheckRollup") {
			if _, seen := pr["fakeSeen"]; seen {
				pr["statusCheckRollup"] = []any{late}
			}
			pr["fakeSeen"] = true
			break
		}
		_ = json.NewEncoder(os.Stdout).Encode(pr)
		return 0
	case "edit":
		body, _ := io.ReadAll(os.Stdin)
		pr["body"] = string(body)
		if _, ok := pr["fakeMovesMainOnEdit"]; ok {
			delete(pr, "fakeMovesMainOnEdit")
			remote("update-ref", "refs/heads/main", remote("-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", "main", "-m", "moved", "main^{tree}"))
		}
	case "merge":
		if !slices.Equal(args[3:], []string{"--merge", "--match-head-commit", head}) {
			fmt.Fprintln(os.Stderr, "head branch was modified:", args)
			return 1
		}
		if _, ok := pr["fakeQueue"]; ok {
			return 0
		}
		pr["state"] = "MERGED"
		remote("update-ref", "refs/heads/main", head)
	default:
		return 1
	}
	if args[1] == "view" {
		_ = json.NewEncoder(os.Stdout).Encode(pr)
	}
	data, _ = json.Marshal(pr)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		return 1
	}
	return 0
}

// request is a pull request that is ready to merge: a level 2 project on the branch "work".
type request struct {
	*repo
	gitHub string
	fields map[string]any
}

const (
	level2 = "istack: 2\ncheck lint: true\ncheck test: true\ntests: tests\nscreens: ui\nguards: lint.config\n"
	ready  = "## Why\nTo test it.\n\n## Review\nNo findings\n\n## Local checks\n<!-- hint -->\n\nFooter\n"
)

func newRequest(t *testing.T) *request {
	t.Helper()
	r := newRepo(t)
	r.write("harness/checks", level2)
	r.write(".githooks/pre-commit", fixture(t, "pre-commit"))
	r.chmod(".githooks/pre-commit", 0o755)
	r.write("src/code.txt", "bug\n")
	r.write("tests/old.txt", "a test\n")
	r.write("lint.config", "strict\n")
	r.commit("a level 2 project")

	dir := t.TempDir()
	r.git("clone", "--quiet", "--bare", ".", filepath.Join(dir, "remote.git"))
	r.git("remote", "add", "origin", filepath.Join(dir, "remote.git"))
	r.git("checkout", "--quiet", "-b", "work")
	r.write("src/code.txt", "bug\nnew\n")
	r.commit("the work")
	r.git("push", "--quiet", "origin", "work")

	bin := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "gh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_GH_DIR", dir)
	p := &request{r, dir, map[string]any{
		"number": 7, "title": "New work", "body": ready, "state": "OPEN",
		"isDraft": false, "isCrossRepository": false, "baseRefName": "main", "headRefName": "work",
		"mergeable": "MERGEABLE", "statusCheckRollup": []any{},
	}}
	p.save()
	return p
}

func (p *request) save() {
	p.t.Helper()
	data, err := json.Marshal(p.fields)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.gitHub, "pr.json"), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *request) set(field string, value any) {
	p.t.Helper()
	p.fields[field] = value
	p.save()
}

func (p *request) saved() (state, body string) {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.gitHub, "pr.json"))
	if err != nil {
		p.t.Fatal(err)
	}
	var pr struct{ State, Body string }
	if err := json.Unmarshal(data, &pr); err != nil {
		p.t.Fatal(err)
	}
	return pr.State, pr.Body
}

// push commits everything and pushes the branch.
func (p *request) push(message string) {
	p.t.Helper()
	p.commit(message)
	p.git("push", "--quiet", "origin", "work")
}

// mainMoves commits a file to main on GitHub, as another machine would.
func (p *request) mainMoves(file, text string) {
	p.t.Helper()
	other := filepath.Join(p.t.TempDir(), "other")
	p.git("clone", "--quiet", "--branch", "main", filepath.Join(p.gitHub, "remote.git"), other)
	if err := os.WriteFile(filepath.Join(other, file), []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
	p.git("-C", other, "add", "--all")
	p.git("-C", other, "commit", "--quiet", "--message", "someone else's work")
	p.git("-C", other, "push", "--quiet", "origin", "main")
}

func (p *request) mainOnGitHub() string {
	return p.git("-C", filepath.Join(p.gitHub, "remote.git"), "rev-parse", "main")
}

func TestMerge(t *testing.T) {
	t.Run("merges the commit that passed and writes the proof into the pull request", func(t *testing.T) {
		p := newRequest(t)
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7 into main\n")
		state, body := p.saved()
		if state != "MERGED" || p.mainOnGitHub() != p.git("rev-parse", "HEAD") {
			t.Errorf("state %s, main at %s", state, p.mainOnGitHub())
		}
		for _, piece := range []string{
			"## Local checks\n<!-- istack merge -->\nChecked by `istack merge` on " + p.git("rev-parse", "HEAD")[:9],
			"- pass lint: 0s\n- pass test: 0s\n", "- pass review: every finding is answered", "<!-- /istack merge -->\n<!-- hint -->\n\nFooter\n",
		} {
			if !strings.Contains(body, piece) {
				t.Errorf("the body has no %q:\n%s", piece, body)
			}
		}
		if got := p.logged(); got[len(got)-1] != (events.Event{Command: "merge", Check: "merge", Result: events.Pass}) {
			t.Errorf("logged %+v", got)
		}
	})
	t.Run("does not run the checks again on files that passed", func(t *testing.T) {
		p := newRequest(t)
		runs := filepath.Join(t.TempDir(), "runs")
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: echo x >> "+runs, 1))
		p.set("body", ready+"\nGuards changed: the test counts its runs\n")
		p.push("count the runs")
		p.istack("check", "--pr", "7")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Every check already passed on exactly these files\n", "- pass test: 0s")
		if got, _ := os.ReadFile(runs); string(got) != "x\n" {
			t.Errorf("the test ran %d times, want once", strings.Count(string(got), "x"))
		}
	})
	t.Run("brings the newest main in, checks the result and merges that", func(t *testing.T) {
		p := newRequest(t)
		p.istack("check")
		p.mainMoves("other.txt", "new\n")
		moved := p.mainOnGitHub()
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main into this branch\n", "> test: true")
		if p.read("other.txt") != "new\n" || p.mainOnGitHub() != p.git("rev-parse", "HEAD") {
			t.Error("what was merged is not what was checked")
		}
		p.git("merge-base", "--is-ancestor", moved, "HEAD")
	})
	t.Run("starts over when main moves while the checks run", func(t *testing.T) {
		p := newRequest(t)
		// The first run of the test moves main, as a merge on another machine would.
		once := filepath.Join(t.TempDir(), "once")
		remote := filepath.Join(p.gitHub, "remote.git")
		script := fmt.Sprintf(`test -e %[1]s || { touch %[1]s; git -C %[2]s update-ref refs/heads/main $(git -C %[2]s commit-tree -p main -m moved main^{tree}); }`, once, remote)
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: "+script, 1))
		p.set("body", ready+"\nGuards changed: the test moves main\n")
		p.push("a test that moves main")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main into this branch\n", "Merged PR 7")
	})
	t.Run("starts over when main moves while GitHub catches up", func(t *testing.T) {
		p := newRequest(t)
		p.set("fakeMovesMainOnEdit", true)
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main into this branch\n", "Merged PR 7")
	})
	t.Run("runs a check that main has just added", func(t *testing.T) {
		p := newRequest(t)
		p.mainMoves("harness/checks", level2+"check types: exit 1\n")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "> types: exit 1", "Not merged: a check failed")
	})
	builds := func(one, two map[string]any) []any {
		one["startedAt"], two["startedAt"] = "2027-01-10T10:00:00Z", "2027-01-10T10:05:00Z"
		for _, c := range []map[string]any{one, two} {
			c["name"], c["workflowName"] = "build", "ci"
		}
		return []any{two, one}
	}
	for _, c := range []struct {
		name   string
		checks []any
		code   int
		want   string
	}{
		{"a cancelled check that ran again passes", builds(map[string]any{"conclusion": "CANCELLED"}, map[string]any{"conclusion": "SUCCESS"}), cli.OK, "Merged PR 7"},
		{"a failed check that was started again passes", builds(
			map[string]any{"conclusion": "FAILURE", "detailsUrl": "https://github.com/o/r/actions/runs/5/job/1"},
			map[string]any{"conclusion": "SUCCESS", "detailsUrl": "https://github.com/o/r/actions/runs/5/job/2"}), cli.OK, "Merged PR 7"},
		{"a check that failed for the push and passed for the pull request fails", builds(
			map[string]any{"conclusion": "FAILURE", "detailsUrl": "https://github.com/o/r/actions/runs/5/job/1"},
			map[string]any{"conclusion": "SUCCESS", "detailsUrl": "https://github.com/o/r/actions/runs/6/job/2"}), cli.Failed, "GitHub's own checks failed: build"},
		{"a second run in the queue is waited for", []any{
			map[string]any{"name": "build", "conclusion": "SUCCESS", "startedAt": "2027-01-10T10:00:00Z"},
			map[string]any{"name": "build", "conclusion": "", "startedAt": "0001-01-01T00:00:00Z"},
		}, cli.Failed, "still running"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newRequest(t)
			p.set("statusCheckRollup", c.checks)
			code, out := p.istack("merge", "7")
			expect(t, code, out, c.code, c.want)
		})
	}
	t.Run("waits for GitHub's checks to start", func(t *testing.T) {
		p := newRequest(t)
		p.write(".github/workflows/ci.yml", "on: pull_request\n")
		p.push("a workflow")
		p.set("fakeLateCheck", map[string]any{"name": "build", "conclusion": "FAILURE"})
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "GitHub's own checks failed: build")
	})
	t.Run("works with a tag named like the branch and a user's own git settings", func(t *testing.T) {
		p := newRequest(t)
		p.git("tag", "work")
		p.git("config", "merge.ff", "only")
		p.mainMoves("other.txt", "new\n")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
	})
	t.Run("pushes commits the pull request doesn't have yet", func(t *testing.T) {
		p := newRequest(t)
		p.write("src/code.txt", "bug\nnewer\n")
		p.commit("not pushed")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		if p.mainOnGitHub() != p.git("rev-parse", "HEAD") {
			t.Error("merged an older commit")
		}
	})
	t.Run("replaces the proof of an earlier try", func(t *testing.T) {
		p := newRequest(t)
		p.set("body", "## Review\nNo findings\n<!-- istack merge -->\nold proof\n<!-- /istack merge -->\nFooter")
		p.istack("merge", "7")
		if _, body := p.saved(); strings.Contains(body, "old proof") || strings.Count(body, "<!-- istack merge -->") != 1 || !strings.HasSuffix(body, "Footer") {
			t.Errorf("the body is\n%s", body)
		}
	})
	t.Run("waits for another merge of the same repository", func(t *testing.T) {
		p := newRequest(t)
		if err := os.MkdirAll(p.path(".git/istack"), 0o700); err != nil {
			t.Fatal(err)
		}
		lock, err := os.Create(p.path(".git/istack/merge.lock"))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(300*time.Millisecond, func() { _ = lock.Close() })
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Another merge of this repository is going on. Waiting for my turn...\n", "Merged PR 7")
	})

	refusals := []struct {
		name   string
		damage func(p *request)
		want   string
	}{
		{"work that is not committed", func(p *request) { p.write("new.txt", "x") }, "these files are not committed. Commit them, or add them to .gitignore:\n?? new.txt"},
		{"a check that fails", func(p *request) {
			p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: false", 1))
			p.set("body", ready+"Guards changed: to test it\n")
			p.push("break the test")
		}, "Not merged: a check failed"},
		{"checks that change the files", func(p *request) {
			p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: echo x > made.txt", 1))
			p.set("body", ready+"Guards changed: to test it\n")
			p.push("a test that writes")
		}, "the checks passed but changed files in the checkout"},
		{"a new file that git is told to hide", func(p *request) {
			p.git("config", "status.showUntrackedFiles", "no")
			p.write("new.txt", "x")
		}, "these files are not committed"},
		{"a merge that GitHub only queued", func(p *request) { p.set("fakeQueue", true) }, "GitHub put PR 7 in its merge queue"},
		{"a pull request without a review", func(p *request) { p.set("body", "## Why\nx") }, "- review: run /code-review, then answer each finding"},
		{"a pull request that is merged", func(p *request) { p.set("state", "MERGED") }, "PR 7 is merged"},
		{"a draft", func(p *request) { p.set("isDraft", true) }, "PR 7 is a draft"},
		{"a pull request from a fork", func(p *request) { p.set("isCrossRepository", true) }, "comes from a fork"},
		{"a pull request on top of another", func(p *request) { p.set("baseRefName", "parent") }, "PR 7 would go into parent and never reach main. Merge that one first, then: gh pr edit 7 --base main"},
		{"the checkout of another branch", func(p *request) { p.git("checkout", "--quiet", "-b", "elsewhere") }, "PR 7 is the branch work and this checkout is on elsewhere"},
		{"a branch someone else pushed to", func(p *request) {
			p.write("src/code.txt", "theirs\n")
			p.push("theirs")
			p.git("reset", "--quiet", "--hard", "HEAD~1")
		}, "PR 7 has commits this checkout doesn't"},
		{"a conflict with main", func(p *request) {
			p.mainMoves("clash.txt", "theirs\n")
			p.write("clash.txt", "ours\n")
			p.push("clash")
		}, "main and this branch change the same lines. Run: git merge origin/main"},
		{"a check that failed on GitHub", func(p *request) {
			p.set("statusCheckRollup", []any{map[string]any{"name": "build", "status": "COMPLETED", "conclusion": "FAILURE"}, map[string]any{"context": "deploy", "state": "SUCCESS"}})
		}, "GitHub's own checks failed: build"},
		{"a check that still runs on GitHub", func(p *request) {
			p.set("statusCheckRollup", []any{map[string]any{"name": "build", "status": "IN_PROGRESS", "conclusion": ""}})
		}, "GitHub's own checks are still running"},
	}
	for _, c := range refusals {
		t.Run("refuses "+c.name, func(t *testing.T) {
			p := newRequest(t)
			c.damage(p)
			before := p.mainOnGitHub()
			code, out := p.istack("merge", "7")
			expect(t, code, out, cli.Failed, c.want)
			if p.mainOnGitHub() != before {
				t.Error("main changed")
			}
			if last := p.logged(); last[len(last)-1].Command != "merge" || last[len(last)-1].Result != events.Fail {
				t.Errorf("logged %+v", last)
			}
			if _, err := os.Stat(p.path(".git/MERGE_HEAD")); err == nil {
				t.Error("left a merge half done")
			}
		})
	}
	for _, args := range [][]string{{"merge"}, {"merge", "x"}, {"merge", "0"}, {"merge", "7", "8"}} {
		t.Run("refuses "+strings.Join(args, " "), func(t *testing.T) {
			code, out := newRepo(t).istack(args...)
			expect(t, code, out, cli.Error, "usage: istack merge <number>")
		})
	}
}

func TestPullRequestRules(t *testing.T) {
	cases := []struct {
		name   string
		change func(p *request)
		want   string // starts with "- pass" or "- FAIL"
	}{
		{"no findings", func(*request) {}, "- pass review: every finding"},
		{"findings that all have an answer", func(p *request) {
			p.set("body", "## Review\n- fixed: a crash\n- later: a long name, in docs/hot.md\n- dismissed: a race, one writer only\n## Next")
		}, "- pass review"},
		{"a finding that is still open", func(p *request) { p.set("body", "## Review\n- fixed: a\n- open: a crash\n") }, `- FAIL review: a finding has no answer yet. Start it with "fixed:", "later:" or "dismissed:": - open: a crash`},
		{"a finding without an answer among others", func(p *request) { p.set("body", "## Review\n- fixed: a typo\n- crash when the cart is empty\n") }, `- FAIL review: a finding has no answer yet. Start it with "fixed:", "later:" or "dismissed:": - crash when`},
		{"a numbered finding without an answer", func(p *request) { p.set("body", "## Review\nNo findings\n1. a crash\n") }, "- FAIL review: a finding has no answer yet"},
		{"no findings yet", func(p *request) { p.set("body", "## Review\nNo findings yet, still to run\n") }, "- FAIL review: run /code-review"},
		{"no findings, with a word about it", func(p *request) { p.set("body", "## Review\n- No findings: two passes.\n") }, "- pass review"},
		{"an empty review", func(p *request) { p.set("body", "## Review\n\n## Next\n- fixed: x") }, "- FAIL review: run /code-review"},
		{"a review only in the template's comment", func(p *request) { p.set("body", "## Review\n<!--\n- fixed: x\nNo findings -->\n") }, "- FAIL review"},
		{"the hint pasted as the answer", func(p *request) { p.set("body", "## Review\n- fixed: <what>\n") }, "- FAIL review"},
		{"a body with Windows line ends", func(p *request) { p.set("body", "## Review\r\n- fixed: a crash\r\n") }, "- pass review"},
		{"no review of a change to docs/ alone", func(p *request) {
			p.git("reset", "--quiet", "--hard", "main")
			p.write("docs/hot.md", p.read("docs/hot.md")+"more\n")
			p.commit("docs")
			p.set("body", "")
		}, "- pass review: only docs/ changed"},

		{"a title that is no bug fix", func(p *request) { p.set("title", "Prefix every name") }, "- pass fix: not a bug fix"},
		{"a bug fix without proof", func(p *request) { p.set("title", "fix(cart): the total") }, "- FAIL fix: show that the test catches the bug: istack prove"},
		{"a bug fix that says why no test can fail", func(p *request) {
			p.set("title", "Fix a typo")
			p.set("body", ready+"No failing test: a word on a page\n")
		}, "- pass fix: no failing test, explained"},

		{"code that loosens nothing", func(*request) {}, "- pass guards: no check was loosened"},
		{"a change to the linter's settings", func(p *request) { p.write("lint.config", "loose\n"); p.commit("x") }, `- FAIL guards: write "Guards changed: <why>" in the PR body for lint.config`},
		{"a change to the deny list", func(p *request) { p.write(".claude/settings.json", "{}"); p.commit("x") }, "- FAIL guards: "},
		{"a deleted test", func(p *request) { p.remove("tests/old.txt"); p.commit("x") }, "for tests/old.txt (deleted)"},
		{"a renamed test", func(p *request) { p.git("mv", "tests/old.txt", "tests/new.txt"); p.commit("x") }, "- pass guards"},
		{"a deleted test beside a new one that looks like it", func(p *request) {
			same := strings.Repeat("the same setup in both\n", 12)
			p.git("checkout", "--quiet", "main")
			p.write("tests/cart.txt", same+"cart one\ncart two\ncart three\n")
			p.commit("a cart test")
			p.git("push", "--quiet", "origin", "main")
			p.git("checkout", "--quiet", "work")
			p.git("merge", "--quiet", "main")
			p.remove("tests/cart.txt")
			p.write("tests/order.txt", same+"order one\norder two\norder three\norder four\n")
			p.commit("x")
		}, "for tests/cart.txt (deleted)"},
		{"fewer tests in a file that stays", func(p *request) {
			p.git("checkout", "--quiet", "main")
			p.write("tests/a.js", "it('adds', f)\nit('removes', f)\ntest('total', f)\n")
			p.commit("three tests")
			p.git("push", "--quiet", "origin", "main")
			p.git("checkout", "--quiet", "work")
			p.git("merge", "--quiet", "main")
			p.write("tests/a.js", "it('adds one', f)\nif (/x/.test(y)) f()\n")
			p.commit("x")
		}, "for 2 fewer tests"},
		{"one test fewer", func(p *request) {
			p.git("checkout", "--quiet", "main")
			p.write("tests/a.js", "it('adds', f)\nit('removes', f)\n")
			p.commit("two tests")
			p.git("push", "--quiet", "origin", "main")
			p.git("checkout", "--quiet", "work")
			p.git("merge", "--quiet", "main")
			p.write("tests/a.js", "it('adds', f)\n")
			p.commit("x")
		}, "for 1 fewer test\n"},
		{"a skipped test", func(p *request) { p.write("tests/a.js", "it.skip('works')\n"); p.commit("x") }, `"it.skip" added 1×`},
		{"a silenced lint rule", func(p *request) { p.write("src/a.js", "// eslint-disable-next-line\n"); p.commit("x") }, `"eslint-disable" added 1×`},
		{"the same words in a page", func(p *request) { p.write("docs/a.md", "never write eslint-disable\n"); p.commit("x") }, "- pass guards"},
		{"a loosened guard with the reason", func(p *request) {
			p.write("lint.config", "loose\n")
			p.commit("x")
			p.set("body", ready+"Guards changed: the rule is wrong for tests\n")
		}, "- pass guards: explained in the PR body: lint.config"},

		{"a screen nobody shows", func(p *request) { p.write("ui/page.txt", "x"); p.commit("x") }, "- FAIL screens: add screenshots"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newRequest(t)
			c.change(p)
			code, out := p.istack("check", "--pr", "7")
			wantCode := cli.OK
			if !strings.HasPrefix(c.want, "- pass") {
				wantCode = cli.Failed
			}
			expect(t, code, out, wantCode, c.want)
		})
	}
	t.Run("moving a line that skips a test is no change", func(t *testing.T) {
		p := newRequest(t)
		p.git("checkout", "--quiet", "main")
		p.write("tests/a.js", "it.skip('works')\n")
		p.commit("a skipped test")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "work")
		p.git("merge", "--quiet", "main")
		p.write("tests/a.js", "\n\nit.skip('works well')\n")
		p.commit("move it")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass guards")
	})
	t.Run("names every broken rule at once and runs no slow check", func(t *testing.T) {
		p := newRequest(t)
		p.set("title", "fix it")
		p.set("body", "")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL review", "- FAIL fix", "- not run: lint\n- not run: test")
	})
	t.Run("stops when GitHub can't be read", func(t *testing.T) {
		p := newRequest(t)
		t.Setenv("FAKE_GH_DIR", t.TempDir())
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Error, "gh pr view 7")
	})
}

func TestProve(t *testing.T) {
	// The test greps for the bug, so it fails while the bug is there.
	const test = "sh tests/bug.sh"
	fixed := func(t *testing.T) *request {
		t.Helper()
		p := newRequest(t)
		p.write("src/code.txt", "good\n")
		p.write("src/new.txt", "part of the fix\n")
		p.remove("lint.config")
		p.write("tests/bug.sh", "if grep bug src/code.txt; then exit 1; fi\n")
		p.push("fix the bug")
		p.set("title", "fix: the bug")
		return p
	}
	t.Run("proves a test that fails without the fix, and the merge accepts it", func(t *testing.T) {
		p := fixed(t)
		head := p.git("rev-parse", "HEAD")
		code, out := p.istack("prove", test)
		expect(t, code, out, cli.OK, "> with the fix: "+test, "> without the fix: "+test+"\nbug\n", "proved: it fails without the fix and passes with it")
		if p.git("status", "--porcelain") != "" || p.git("rev-parse", "HEAD") != head || p.read("src/code.txt") != "good\n" {
			t.Error("the checkout is not as it was")
		}
		p.set("body", ready+"Guards changed: no linter in this one\n")
		p.write("src/more.txt", "x")
		p.push("a later commit")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "- pass fix: without the fix, `"+test+"` fails")
	})
	t.Run("asks again when the test changed after the proof", func(t *testing.T) {
		p := fixed(t)
		p.istack("prove", test)
		p.write("tests/bug.sh", "true\n")
		p.push("a test that catches nothing")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
	})
	t.Run("keeps the proof when main changes other lines of the same file", func(t *testing.T) {
		p := newRequest(t)
		long := "bug\n" + strings.Repeat("a line\n", 20)
		p.git("checkout", "--quiet", "main")
		p.write("src/long.txt", long)
		p.commit("a long file")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "work")
		p.git("merge", "--quiet", "main")
		p.write("src/long.txt", strings.Replace(long, "bug", "good", 1))
		p.write("tests/bug.sh", "if grep bug src/long.txt; then exit 1; fi\n")
		p.push("fix the bug")
		p.set("title", "fix: the bug")
		p.istack("prove", test)
		p.git("checkout", "--quiet", "main")
		p.write("src/long.txt", long+"the end\n")
		p.commit("another line")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "work")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main", "- pass fix: without the fix")
	})
	t.Run("compares with the branch the pull request is based on", func(t *testing.T) {
		p := newRequest(t)
		p.git("push", "--quiet", "origin", "work:parent")
		p.write("src/code.txt", "good\n")
		p.write("tests/bug.sh", "if grep new src/code.txt; then exit 1; fi\n")
		p.push("fix what the parent added")
		p.set("title", "fix: the bug")
		p.set("baseRefName", "parent")
		p.istack("prove", "! grep bug src/code.txt")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "istack prove --base parent <command that runs it>")
		code, out = p.istack("prove", "--base", "parent", test)
		expect(t, code, out, cli.OK, "proved")
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass fix")
	})
	t.Run("refuses a test that passes without the fix", func(t *testing.T) {
		p := fixed(t)
		code, out := p.istack("prove", "true")
		expect(t, code, out, cli.Failed, "not proved: the test passes without the fix")
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
	})
	t.Run("refuses a test that fails with the fix", func(t *testing.T) {
		code, out := fixed(t).istack("prove", "false")
		expect(t, code, out, cli.Failed, "not proved: the test fails with the fix too")
	})
	t.Run("keeps the quotes of a command given in words", func(t *testing.T) {
		p := fixed(t)
		p.write("tests/a b.sh", p.read("tests/bug.sh"))
		p.push("a name with a space")
		code, out := p.istack("prove", "--", "sh", "tests/a b.sh")
		expect(t, code, out, cli.OK, "> with the fix: sh 'tests/a b.sh'\n", "proved")
	})
	t.Run("puts the fix back after Ctrl-C", func(t *testing.T) {
		p := fixed(t)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			for data := []byte(nil); !strings.Contains(string(data), "bug"); time.Sleep(20 * time.Millisecond) {
				data, _ = os.ReadFile(p.path("src/code.txt"))
			}
			cancel()
		}()
		code, out := run(ctx, p.dir, "", "prove", "if grep bug src/code.txt; then exec sleep 30; fi")
		expect(t, code, out, cli.Interrupted)
		if p.git("status", "--porcelain") != "" || p.read("src/code.txt") != "good\n" {
			t.Error("the fix is not back")
		}
	})
	t.Run("needs a changed test", func(t *testing.T) {
		p := newRequest(t)
		code, out := p.istack("prove", "true")
		expect(t, code, out, cli.Error, "this branch has 0 changed tests and 1 other changed files")
	})
	t.Run("needs the work committed", func(t *testing.T) {
		p := fixed(t)
		p.write("src/code.txt", "half done\n")
		code, out := p.istack("prove", test)
		expect(t, code, out, cli.Error, "these files are not committed")
		if p.read("src/code.txt") != "half done\n" {
			t.Error("the work is gone")
		}
	})
	t.Run("needs a command", func(t *testing.T) {
		code, out := newRepo(t).istack("prove", "--")
		expect(t, code, out, cli.Error, "usage: istack prove [--base <branch>] <command that runs the test>")
	})
}

func TestQuietOutput(t *testing.T) {
	level2Repo := func(t *testing.T, checks string) *repo {
		t.Helper()
		r := newRepo(t)
		r.write("harness/checks", "istack: 2\ntests: tests\n"+checks)
		r.commit("level 2")
		return r
	}
	t.Run("says nothing of a check that passes but that it passed", func(t *testing.T) {
		r := level2Repo(t, "check lint: echo noise; echo more >&2\ncheck test: true\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "\n> lint: echo noise; echo more >&2\npass, 0s\n")
		if strings.Contains(out, "\nnoise") || strings.Contains(out, "\nmore") {
			t.Errorf("printed the output of a check that passed:\n%s", out)
		}
		if got := r.read(".git/istack-logs/lint.log"); got != "noise\nmore\n" {
			t.Errorf("the log holds %q", got)
		}
	})
	t.Run("counts the warnings of a check that passes and says where they are", func(t *testing.T) {
		r := level2Repo(t, "check lint: echo '3:1 warning x'; echo 'WARN y'; echo '0 errors, 2 warnings'\ncheck test: echo '4 pages, 0 problems, 0 warnings'; echo no warnings\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "\npass, 0s. 3 lines mention a warning: "+r.path(".git/istack-logs/lint.log")+"\n", "echo no warnings\npass, 0s\n")
	})
	t.Run("shows the end of a check that fails and where the rest is", func(t *testing.T) {
		r := level2Repo(t, "check lint: true\ncheck test: seq 1 300; exit 1\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "\n201\n", "\n300\nFAIL, 0s. The whole output: "+r.path(".git/istack-logs/test.log")+"\n")
		if strings.Contains(out, "\n200\n") {
			t.Error("showed more than the end")
		}
	})
	t.Run("cuts a line nobody can read", func(t *testing.T) {
		r := level2Repo(t, "check lint: printf 'é%.0s' $(seq 1 2000); exit 1\ncheck test: true\n")
		_, out := r.istack("check")
		if longest := slices.MaxFunc(strings.Split(out, "\n"), func(a, b string) int { return len(a) - len(b) }); len(longest) > 510 {
			t.Errorf("a line of %d bytes", len(longest))
		}
	})
	t.Run("a check that ends with 77 says that it did not run", func(t *testing.T) {
		r := level2Repo(t, "check lint: true\ncheck test: true\ncheck paid: echo start; echo no key on this machine; exit 77\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "- skip paid: no key on this machine")
	})
	t.Run("the tests can't skip themselves", func(t *testing.T) {
		r := level2Repo(t, "check lint: true\ncheck test: exit 77\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "- FAIL test")
	})
	t.Run("in level 1 a check that ends with 77 fails, as it always did", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", passing+"check paid: exit 77\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "- FAIL paid")
	})
}

func TestDoctorLevel2(t *testing.T) {
	healthy := func(t *testing.T) *request {
		t.Helper()
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		return p
	}
	t.Run("passes a hook with a step of the project's own", func(t *testing.T) {
		p := healthy(t)
		p.write(".githooks/pre-commit", p.read(".githooks/pre-commit")+"test -f harness/checks\n")
		code, out := p.istack("doctor")
		expect(t, code, out, cli.OK, "21 guards tried, 0 problems\n")
	})
	t.Run("passes a project whose guards all work", func(t *testing.T) {
		code, out := healthy(t).istack("doctor")
		expect(t, code, out, cli.OK, "21 guards tried, 0 problems\n")
	})
	cases := map[string]struct {
		damage func(p *request)
		want   string
	}{
		"a hook that lets secrets in":       {func(p *request) { p.write(".githooks/pre-commit", "#!/bin/sh\nexit 0\n") }, "let a secret key into a commit"},
		"a hook that refuses all":           {func(p *request) { p.write(".githooks/pre-commit", "#!/bin/sh\necho Refused: no; exit 1\n") }, "refused an ordinary line"},
		"a hook that fails before it looks": {func(p *request) { p.write(".githooks/pre-commit", "#!/bin/sh\nexit 1\n") }, "let a secret key into a commit"},
		"no hook for commits":               {func(p *request) { p.remove(".githooks/pre-commit") }, ".githooks/pre-commit: can't run it"},
		"a merge that skips istack": {func(p *request) {
			p.write(".claude/settings.json", strings.ReplaceAll(p.read(".claude/settings.json"), "gh pr merge", "gh pr mango"))
		}, `the deny list lacks "Bash(gh pr merge*)", so nothing stops a merge that skips the checks`},
	}
	for name, c := range cases {
		t.Run("fails on "+name, func(t *testing.T) {
			p := healthy(t)
			c.damage(p)
			code, out := p.istack("doctor")
			expect(t, code, out, cli.Failed, c.want)
		})
	}
}

// tryCommit commits what is staged, with the hooks, and returns what git said.
func (p *request) tryCommit() (string, error) {
	cmd := exec.Command("git", "commit", "--quiet", "--message", "x")
	cmd.Dir = p.dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestPreCommitHook(t *testing.T) {
	letters := strings.Repeat("aB3d", 30)
	hex := strings.Repeat("0123456789abcdef", 4)
	// Put together here, so this file holds nothing that looks like a key.
	secrets := map[string]string{
		"Anthropic": "sk-" + "ant-api03-" + letters[:40], "OpenAI": "sk-" + "proj-" + letters[:40],
		"an OpenAI service account": "sk-" + "svcacct-" + letters[:40], "an OpenAI admin": "sk-" + "admin-" + letters[:40],
		"a database": "postgresql" + "://app:" + letters[:12] + "@db.acme.io:5432/app",
		"Stripe":     "sk_" + "live_" + letters[:24], "a Stripe webhook": "whsec" + "_" + letters[:32],
		"GitHub": "gh" + "p_" + letters[:36], "a fine-grained GitHub token": "github" + "_pat_" + letters[:40],
		"AWS": "AK" + "IA" + "ABCDEFGH12345678", "Google": "AI" + "za" + letters[:35], "Slack": "xox" + "b-" + letters[:30],
		"Shopify": "shp" + "at_" + hex[:32], "Meta": "EA" + "A" + letters[:100], "npm": "npm" + "_" + letters[:36],
	}
	commit := func(t *testing.T, file, text string) (refused bool, said string) {
		t.Helper()
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		p.write(file, text+"\n")
		p.git("add", "--all", "--force")
		said, err := p.tryCommit()
		return err != nil, said
	}
	for name, secret := range secrets {
		t.Run("refuses a key of "+name+" and doesn't print it", func(t *testing.T) {
			refused, said := commit(t, "src/a b.txt", "key: "+secret)
			if !refused || !strings.Contains(said, "src/a b.txt") || strings.Contains(said, secret) {
				t.Errorf("refused %v, said\n%s", refused, said)
			}
		})
	}
	for file, refuse := range map[string]bool{
		".env": true, "app/.env.local": true, ".env.example": false, "café/.env": true, "café/.env.example": false, "src/.environment": false,
		".env-prod": true, ".env_prod": true, ".env-example": false, ".envrc": false, ".env.d/prod": true, ".env copy": true, ".env~": true, ".env1": true, "src/a.env.ts": false,
	} {
		t.Run(fmt.Sprintf("a file named %s, refused: %v", file, refuse), func(t *testing.T) {
			if refused, said := commit(t, file, "KEY=1"); refused != refuse {
				t.Errorf("refused %v, said\n%s", refused, said)
			}
		})
	}
	password := letters[:12]
	for _, line := range []string{
		"postgres" + "://app:P@ss" + password + "@db.acme.io/app", "postgres" + "://app:" + password + "@localhost.acme.io/app",
		"postgres" + "://app:" + password + "@example.com.acme.io/app", "mysql2" + "://app:" + password + "@db.acme.io/app",
		"sqlserver" + "://app:" + password + "@db.acme.io", "postgresql+asyncpg" + "://app:" + password + "@db.acme.io/app",
		"postgres" + "://app:" + password + "@[2001:db8::1]:5432/app",
		"postgres" + "://app:" + password + "@pg.prod.svc.cluster.local:5432/app", "postgres" + "://app:ab,cd{9@db.acme.io/x",
		"postgresql" + "://app:" + password + "@dpg-c1a2b3c4d5e6f7g8h9i0-a/app", "redis" + "://default:" + password + "@red-c1a2b3c4d5e6f7g8h9i0:6379",
		"postgres" + "://app:$ecret9Pw@db.acme.io/x", "mongodb" + "://app:" + password + "@a.acme.io:27017,b.acme.io:27017/x", "redis" + "://:" + password + "@cache.acme.io:6379",
	} {
		t.Run("refuses a database address: "+line, func(t *testing.T) {
			if refused, said := commit(t, "src/db.txt", line); !refused {
				t.Error("let it through: " + said)
			}
		})
	}
	for _, line := range []string{
		"postgres" + "://postgres:postgres@localhost:5432/app", "postgres" + "://postgres:postgres@127.0.0.1:5432/app",
		"postgres" + "://postgres:postgres@0.0.0.0:5432/app", "postgres" + "://postgres:postgres@[::1]:5432/app",
		"postgres" + "://postgres:postgres@pg.default.svc.cluster.local/app", "mysql" + "://root:rootroot@db:3306/app",
		"postgres" + "://user:password@db.example.com/app", "postgres" + "://user:password@db.example/app",
		"postgres" + "://app:${DB_PASSWORD}@db.acme.io/app", "postgres" + "://app:$DB_PASSWORD@db.acme.io/app",
		"postgres" + "://postgres:hunter2hunter@localhost/app.db", "mongodb" + "://app:hunter2hunter@db.example.com/app.users",
		"Use " + "postgres" + "://app:hunter2hunter@db.example.com.", "postgres" + "://app:hunter2hunter@localhost",
		"postgres" + "://app:%(password)s@db.acme.io/x", "postgres" + "://app:$(pw)@db.acme.io/x", "postgres" + "://app:$dbPass@db.acme.io/x",
		"postgres" + "://app:{{ .Values.pw }}@db.acme.io/x", "postgres" + "://app:{{pw}}@db.acme.io/x",
		"postgres" + "://%s:%s@db.acme.io/app", "postgres" + "://app:[YOUR-PASSWORD]@db.acme.io/app",
		"postgres" + "://app:****@db.acme.io/app", "postgres" + "://db.acme.io/app",
		`{"redis":"` + "redis" + `://localhost:6379","email":"ops@acme.io"}`, "redis" + "://cache:6379,ops@acme.io",
		".task-admin-permission-settings-page { color: red }",
		`const header = "-----BEGIN RSA ` + `PRIVATE KEY-----"`,
	} {
		t.Run("lets through: "+line, func(t *testing.T) {
			if refused, said := commit(t, "src/db.txt", line); refused {
				t.Error(said)
			}
		})
	}
	header := "-----BEGIN RSA " + "PRIVATE KEY-----"
	for name, text := range map[string]string{
		"on lines of its own": header + "\n" + letters[:64], "with Windows line ends": header + "\r\n" + letters[:64],
		"that is locked": header + "\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00\n\n" + letters[:64],
		"on one line":    `key = "` + header + `\n` + letters[:64] + `"`, "indented": "  key: |\n    " + header + "\n    " + letters[:64],
	} {
		t.Run("refuses a private key "+name, func(t *testing.T) {
			if refused, said := commit(t, "src/key.txt", text); !refused {
				t.Error("let it through: " + said)
			}
		})
	}
	t.Run("refuses a private key put where a stand-in was", func(t *testing.T) {
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		end := "-----END RSA " + "PRIVATE KEY-----"
		p.write("key.pem", header+"\nREPLACE_ME\n"+end+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err != nil {
			t.Fatal("refused the stand-in: " + out)
		}
		p.write("key.pem", header+"\n"+letters[:64]+"\n"+end+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err == nil {
			t.Error("let the key through: " + out)
		}
	})
	for name, text := range map[string]string{
		"a certificate after a made-up key": header + " not a secret\n" + "-----END RSA " + "PRIVATE KEY-----\n-----BEGIN CERTIFICATE-----\n" + letters[:64],
		"a line of slashes after a header":  `const h = "` + header + "\"\n" + strings.Repeat("/", 48),
	} {
		t.Run("lets through "+name, func(t *testing.T) {
			if refused, said := commit(t, "src/key.txt", text); refused {
				t.Error(said)
			}
		})
	}
	utf16 := strings.Join(strings.Split("name\n"+secrets["Stripe"]+"\n", ""), "\x00") + "\x00"
	for name, text := range map[string]string{"with a zero byte": "\x00\n" + secrets["Stripe"], "in UTF-16": "\xff\xfe" + utf16} {
		t.Run("finds a key in a file "+name, func(t *testing.T) {
			if refused, said := commit(t, "dump.txt", text); !refused {
				t.Error("let it through: " + said)
			}
		})
	}
	t.Run("finds a key in a file git is told not to compare", func(t *testing.T) {
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		p.write(".gitattributes", "*.lock -diff\n")
		p.write("a.lock", secrets["Stripe"]+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err == nil {
			t.Error("let it through: " + out)
		}
	})
	t.Run("finds a key and a .env in files that replace a link", func(t *testing.T) {
		for file, text := range map[string]string{"linked.txt": secrets["Stripe"], ".env": "A=1"} {
			p := newRequest(t)
			if err := os.Symlink("README.md", p.path(file)); err != nil {
				t.Fatal(err)
			}
			p.git("add", "--all", "--force")
			p.git("commit", "--quiet", "--message", "a link")
			p.git("config", "core.hooksPath", ".githooks")
			p.remove(file)
			p.write(file, text+"\n")
			p.git("add", "--all", "--force")
			if out, err := p.tryCommit(); err == nil {
				t.Errorf("let %s through: %s", file, out)
			}
		}
	})
	t.Run("finds a key after a line that isn't UTF-8", func(t *testing.T) {
		t.Setenv("LC_ALL", "en_US.UTF-8")
		if refused, said := commit(t, "src/latin.txt", "caf\xe9 line\n"+secrets["Stripe"]); !refused {
			t.Error("let it through: " + said)
		}
	})
	t.Run("finds a key beside a file git needs a missing converter to show", func(t *testing.T) {
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		p.git("config", "diff.pdf.textconv", "no-such-program")
		p.write(".gitattributes", "*.pdf diff=pdf\n")
		p.write("a.pdf", "x\n")
		p.write("z.txt", secrets["Stripe"]+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err == nil {
			t.Error("let it through: " + out)
		}
	})
	t.Run("lets a made-up key through when its line says so", func(t *testing.T) {
		if refused, said := commit(t, "tests/x.txt", secrets["Stripe"]+" // not a secret"); refused {
			t.Error(said)
		}
	})
}

// The place is free again after a run, so the next one doesn't wait.
func TestPlaceIsFreed(t *testing.T) {
	r := newRepo(t)
	r.istack("check")
	listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("ISTACK_PLACES"))
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
}
