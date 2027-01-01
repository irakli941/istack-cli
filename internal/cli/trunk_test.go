package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/ledger"
)

// newTrunk is a project with a "trunk:" line. The clock and pay tests always run. Its pull request
// changes the page of the cart.
func newTrunk(t *testing.T) *repairing {
	t.Helper()
	p := newRepairing(t)
	p.git("switch", "--quiet", "main")
	p.git("merge", "--quiet", "work")
	p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: vitest run", 1)+
		"trunk: 12\nalways: tests/clock.test.ts\nalways: tests/pay.test.ts\nfull: packages.json\n")
	p.write("tests/clock.test.ts", "fine\n")
	p.commit("work from main")
	p.git("push", "--quiet", "origin", "main")
	p.git("switch", "--quiet", "work")
	p.git("merge", "--quiet", "main")
	p.write("ui/cart.tsx", "the cart\n")
	p.push("a page")
	return p
}

// onMain runs every check on the newest main, in a checkout of its own.
func (p *repairing) onMain() (int, string) {
	p.t.Helper()
	other := p.elsewhere()
	other.git("switch", "--quiet", "main")
	code, out := other.istack("check")
	p.ran(everyTest)
	return code, out
}

// brokenMain puts a failing test in main, as when two pull requests don't fit together.
func (p *repairing) brokenMain() {
	p.t.Helper()
	p.mainMoves("tests/words.test.ts", "FAIL\n")
	if code, _ := p.onMain(); code != cli.Failed {
		p.t.Fatalf("the full run on main ended with %d", code)
	}
}

func TestTrunk(t *testing.T) {
	t.Run("a full run that GitHub never heard of is sent with the next command, once", func(t *testing.T) {
		p := newTrunk(t)
		other := p.elsewhere()
		other.git("switch", "--quiet", "main")
		hook := filepath.Join(p.gitHub, "remote.git", "hooks", "pre-receive")
		if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if code, out := other.istack("check"); code != cli.OK {
			t.Fatalf("a check failed because GitHub was out of reach:\n%s", out)
		}
		if err := os.Remove(hook); err != nil {
			t.Fatal(err)
		}
		p.runs()
		first := other.git("rev-parse", "HEAD")
		for range 2 {
			// A check that ends before its tests, so that it keeps no full run of its own.
			other.write("harness/checks", "istack: 1\ncheck lint: false\ncheck test: true\n")
			other.istack("check")
			other.git("fetch", "--quiet", "origin", ledger.Branch)
			got := other.git("ls-tree", "--name-only", "FETCH_HEAD")
			if strings.Count(got, "fullruns-") != 1 || !strings.Contains(got, first) {
				t.Errorf("GitHub should have the full run of %s alone:\n%s", first, got)
			}
			if commits := other.git("rev-list", "--count", "FETCH_HEAD"); commits != "1" {
				t.Errorf("it was sent more than once: %s commits", commits)
			}
		}
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Not every test runs. Main's last full run was on ", "Merged PR 7")
	})
	t.Run("a merge runs the tests that always run and its own", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Not every test runs. Main's last full run was on ",
			"This merge runs 3 test files: the 2 that always run and the 1 that belong to this change", "3 test files ran now", "Merged PR 7")
		p.ran("related: cart clock pay")
		if _, body := p.saved(); !strings.Contains(body, "Main's last full run was on ") {
			t.Errorf("the pull request doesn't say that only some tests ran:\n%s", body)
		}
	})
	t.Run("the next pull request needs no full run either", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.istack("merge", "7")
		p.runs()
		p.another(8, "db/0001.sql", "create table more;\n")
		p.git("fetch", "--quiet", "origin")
		p.git("switch", "--quiet", "work-8")
		code, out := p.istack("merge", "8")
		expect(t, code, out, cli.OK, "Merged PR 8")
		p.ran("related: clock pay")
	})
	t.Run("a file that holds a rule needs a reason and no full run", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("lint.config", "stricter\n")
		p.push("a rule")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "pass guards: explained in the PR body", "Merged PR 7")
		p.ran("related: cart clock pay")
	})
	t.Run("a test that names a changed page runs", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("docs/words.md", "# Words\n")
		p.push("a page of the docs")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.ran("related: cart clock pay words")
	})
	t.Run("a failing test stops the merge and doesn't count against main", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("tests/cart.test.ts", "FAIL\n")
		p.push("a fault")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not merged: a check failed")
		p.ran("related: cart clock pay")
		p.another(8, "src/more.ts", "more\n")
		p.git("switch", "--quiet", "work-8")
		code, out = p.istack("merge", "8")
		expect(t, code, out, cli.OK, "Merged PR 8")
		p.ran("related: clock pay")
	})
	t.Run("a check of the pull request runs what its merge would, and the merge uses it", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "Not every test runs. Main's last full run was on ")
		p.ran("related: cart clock pay")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.runs()
	})
	t.Run("a pass still counts when a part of the branch got into main meanwhile", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("docs/words.md", "# Words\n")
		p.push("a page of the docs")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "4 test files ran now")
		p.ran("related: cart clock pay words")
		p.mainMoves("docs/words.md", "# Words\n")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Every check already passed on exactly these files", "Merged PR 7")
		p.runs()
	})
	t.Run("a pass from before main was found broken doesn't let the merge in", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.mainMoves("tests/words.test.ts", "FAIL\n")
		p.git("fetch", "--quiet", "origin")
		p.git("merge", "--quiet", "--no-edit", "origin/main")
		p.write("src/new.ts", "new\n")
		p.push("on the newest main")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK)
		p.ran("related: cart clock pay")
		if code, out := p.onMain(); code != cli.Failed {
			t.Fatal(out)
		}
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "tests/words.test.ts", "Not merged: a check failed")
	})
	t.Run("a check of a pull request onto another branch runs every test", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.git("push", "--quiet", "origin", "main:refs/heads/below")
		p.set("baseRefName", "below")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK)
		p.ran(everyTest)
	})
	t.Run("a check of a branch without the newest main runs every test and says why", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.mainMoves("more.ts", "more\n")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "this branch doesn't have the newest main")
		p.ran(everyTest)
	})
	t.Run("after a full run of its own a branch runs only what failed and what the repair touches", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("tests/words.test.ts", "FAIL\n")
		p.push("a large piece")
		if code, out := p.istack("check"); code != cli.Failed {
			t.Fatal(out)
		}
		p.runs()
		p.write("tests/words.test.ts", "fine\n")
		p.push("repair")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Only run again: what failed", "Merged PR 7")
		p.ran("related: words")
	})
	t.Run("a full run of its own doesn't spare a branch what failed in main", func(t *testing.T) {
		p := newTrunk(t)
		p.brokenMain()
		p.git("fetch", "--quiet", "origin")
		p.git("merge", "--quiet", "--no-edit", "origin/main")
		p.write("tests/words.test.ts", "fine\n")
		p.push("the newest main, repaired")
		if code, out := p.istack("check"); code != cli.OK {
			t.Fatal(out)
		}
		p.runs()
		p.write("tests/words.test.ts", "FAIL\n")
		p.push("broken again")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not merged: a check failed")
		p.ran("related: words")
	})
	t.Run("a full run of its own from before main moved on is no short way", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("src/new.ts", "new\n")
		p.push("more")
		p.istack("check")
		p.runs()
		p.mainMoves("others.ts", strings.Repeat("line\n", 60))
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "This merge runs ", "Merged PR 7")
		p.ran("related: cart clock pay")
	})
	t.Run("a full run of its own doesn't hide a later one that broke main", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("src/new.ts", "new\n")
		p.push("more")
		p.istack("check")
		p.runs()
		p.mainMoves("tests/words.test.ts", "FAIL\n")
		if code, out := p.onMain(); code != cli.Failed {
			t.Fatal(out)
		}
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not merged: a check failed")
		p.ran("related: words")
	})
	t.Run("after a full run of its own the hours for main still count", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("src/new.ts", "new\n")
		p.push("more")
		p.istack("check")
		p.runs()
		t.Setenv("GIT_COMMITTER_DATE", time.Now().Add(-13*time.Hour).Format(time.RFC3339))
		p.mainMoves("old.ts", "old\n")
		t.Setenv("GIT_COMMITTER_DATE", "")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "something in main has waited more than 12 hours", "Merged PR 7")
		p.ran(everyTest)
	})
	t.Run("after a full run of its own a file that can change any test still runs them all", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		checks := p.read("harness/checks")
		p.write("harness/checks", checks+"full: setup.ts\n")
		p.push("a setup")
		p.istack("check")
		p.runs()
		p.write("setup.ts", "slower\n")
		p.push("a small change")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "setup.ts changed, and it can change what any test does", "Merged PR 7")
		p.ran(everyTest)
	})
	t.Run("a short pass after a full run of its own ends when main is found broken", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.write("src/new.ts", "new\n")
		p.push("more")
		p.istack("check")
		p.mainMoves("src/other.ts", "other\n")
		p.git("fetch", "--quiet", "origin")
		p.git("merge", "--quiet", "--no-edit", "origin/main")
		p.git("push", "--quiet", "origin", "work")
		p.write("late.ts", "late\n")
		p.push("small")
		p.runs()
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "Only run again: ")
		p.runs()
		t.Setenv("FAKE_VITEST_FAILS", "words")
		if code, out := p.onMain(); code != cli.Failed {
			t.Fatal(out)
		}
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Failed in main's last full run, so it has to pass: tests/words.test.ts", "Not merged: a check failed")
		p.ran("related: words")
	})
	t.Run("while main is broken only its repair gets in", func(t *testing.T) {
		p := newTrunk(t)
		p.brokenMain()
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "what failed in the last full run, which has to pass before anything is merged: tests/words.test.ts", "Not merged: a check failed")
		p.ran("related: cart clock pay words")
		p.git("fetch", "--quiet", "origin")
		p.another(8, "tests/words.test.ts", "fine\n")
		p.git("switch", "--quiet", "work-8")
		code, out = p.istack("merge", "8")
		expect(t, code, out, cli.OK, "Merged PR 8")
		p.ran("related: clock pay words")
		p.git("switch", "--quiet", "work")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
	})
	t.Run("a full run that passed on a branch from before doesn't hide that main is broken", func(t *testing.T) {
		p := newTrunk(t)
		p.brokenMain()
		code, out := p.istack("check") // The branch doesn't have the fault yet.
		expect(t, code, out, cli.OK)
		p.runs()
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "tests/words.test.ts", "Not merged: a check failed")
	})
	t.Run("a later full run on main that passes settles it", func(t *testing.T) {
		p := newTrunk(t)
		p.brokenMain()
		p.mainMoves("tests/words.test.ts", "fine\n")
		if code, out := p.onMain(); code != cli.OK {
			t.Fatal(out)
		}
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.ran("related: cart clock pay")
	})

	for name, c := range map[string]struct {
		before func(p *repairing)
		why    string
	}{
		"main has no full run": {func(*repairing) {}, "main has no full run from the last 7 days"},
		"a file changed that can change any test": {func(p *repairing) {
			p.onMain()
			p.write("packages.json", "{}\n")
			p.push("a package")
		}, "packages.json changed, and it can change what any test does"},
		"something in main waited too long": {func(p *repairing) {
			p.onMain()
			t.Setenv("GIT_COMMITTER_DATE", time.Now().Add(-13*time.Hour).Format(time.RFC3339))
			p.mainMoves("old.ts", "old\n")
			t.Setenv("GIT_COMMITTER_DATE", "")
		}, "something in main has waited more than 12 hours for a full run"},
		"what failed in main is gone": {func(p *repairing) {
			p.brokenMain()
			p.git("fetch", "--quiet", "origin")
			p.git("merge", "--quiet", "--no-edit", "origin/main")
			p.remove("tests/words.test.ts")
			p.push("no such test")
		}, "tests/words.test.ts failed in the last full run and is gone now"},
		"main failed outside its tests": {func(p *repairing) {
			p.mainMoves("tests/words.test.ts", "STRAY\n")
			p.onMain()
			p.mainMoves("tests/words.test.ts", "fine\n")
		}, "the last full run also failed outside its tests"},
	} {
		t.Run("every test runs when "+name, func(t *testing.T) {
			p := newTrunk(t)
			c.before(p)
			p.runs()
			code, out := p.istack("merge", "7")
			expect(t, code, out, cli.OK, "Every test runs: "+c.why, "Merged PR 7")
			if ran := p.runs(); !strings.HasPrefix(ran, "run: ") {
				t.Errorf("ran %s, want every test", ran)
			}
		})
	}
	t.Run("the full run of one merge counts for the next", func(t *testing.T) {
		p := newTrunk(t)
		p.istack("merge", "7")
		p.ran(everyTest)
		p.another(8, "src/more.ts", "more\n")
		p.git("switch", "--quiet", "work-8")
		code, out := p.istack("merge", "8")
		expect(t, code, out, cli.OK, "Merged PR 8")
		p.ran("related: clock pay")
	})
	t.Run("every test runs when a run of some leaves no report", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		t.Setenv("FAKE_VITEST_SILENT", "related")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Every test runs: running only some tests did not work", "Merged PR 7")
		p.ran("related: cart clock pay\n" + everyTest)
	})
	t.Run("several at once", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.another(8, "src/more.ts", "more\n")
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.OK, "Merged PR 100")
		p.ran("related: cart clock pay")
	})
	t.Run("istack check runs every test", func(t *testing.T) {
		p := newTrunk(t)
		p.onMain()
		p.istack("check")
		p.ran(everyTest)
	})
}
