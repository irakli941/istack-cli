package cli_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/irakli941/istack-cli/internal/cli"
)

// fakeVitest runs every tests/*.test.ts, or with "related" the ones that are named or that import a
// named file. A test that says FAIL fails, one that says STRAY fails outside any test, and one that says LEAK does too but is named, in
// the words of Vitest 5. It notes
// what ran in FAKE_VITEST_LOG, a line for each run.
func fakeVitest(args []string) int {
	report, related := "", []string{}
	for _, arg := range args[1:] {
		if file, ok := strings.CutPrefix(arg, "--outputFile.json="); ok {
			report = file
		} else if !strings.HasPrefix(arg, "-") {
			related = append(related, filepath.Clean(arg))
		}
	}
	type result struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	results, ran, leaks, code := []result{}, []string{}, []string{}, 0
	strays := 0
	root, _ := os.Getwd()
	tests, _ := filepath.Glob("tests/*.test.ts")
	for _, test := range tests {
		text, _ := os.ReadFile(test)
		touched := slices.ContainsFunc(related, func(file string) bool {
			return file == test || strings.Contains(string(text), "import "+file)
		})
		if args[0] == "related" && !touched {
			continue
		}
		ran = append(ran, strings.TrimSuffix(filepath.Base(test), ".test.ts"))
		status := "passed"
		if strings.Contains(string(text), "FAIL") || ran[len(ran)-1] == os.Getenv("FAKE_VITEST_FAILS") {
			status, code = "failed", 1
		}
		if strings.Contains(string(text), "LEAK") {
			leaks = append(leaks, test)
		}
		if strings.Contains(string(text), "STRAY") {
			code = 1
			strays++
			fmt.Println("Unhandled Errors\nUnhandled Error: stray")
		}
		results = append(results, result{filepath.Join(root, test), status})
	}
	if len(leaks) > 0 {
		code = 1
		fmt.Printf("\x1b[31m⎯⎯ Unhandled Errors ⎯⎯\x1b[39m\n\nVitest caught %d unhandled errors during the test run.\n", len(leaks)+strays)
		for _, test := range leaks {
			fmt.Printf("⎯⎯ Unhandled Rejection ⎯⎯\nError: closed\n\x1b[31mThis error originated in \"\x1b[1m%s\x1b[22m\" test file. It doesn't mean the error was thrown inside the file itself, but while it was running.\x1b[39m\n", test)
		}
	}
	if report != "" && os.Getenv("FAKE_VITEST_SILENT") != args[0] {
		data, _ := json.Marshal(map[string]any{"testResults": results})
		_ = os.WriteFile(report, data, 0o600)
	}
	log, err := os.OpenFile(os.Getenv("FAKE_VITEST_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 2
	}
	defer log.Close()
	fmt.Fprintf(log, "%s: %s\n", args[0], strings.Join(ran, " "))
	return code
}

// repairing is a pull request whose tests vitest runs. runs returns what each run of it ran since
// the last call.
type repairing struct {
	*request
	runs func() string
}

func newRepairing(t *testing.T) *repairing {
	t.Helper()
	p := newRequest(t)
	onPath(t, "vitest")
	log := filepath.Join(t.TempDir(), "runs")
	t.Setenv("FAKE_VITEST_LOG", log)
	p.set("body", ready+"\nGuards changed: the tests\nTests deleted: old\nNo screenshots: a word\n")
	p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: vitest run", 1)+"light: texts\n")
	p.write("src/cart.ts", "cart\n")
	p.write("src/pay.ts", "pay\n")
	p.write("ui/page.tsx", "page\n")
	p.write("tests/cart.test.ts", "import src/cart.ts\n")
	p.write("tests/pay.test.ts", "import src/pay.ts\n")
	p.write("tests/clock.test.ts", "FAIL at midnight\n")
	p.write("tests/words.test.ts", "reads docs/words.md\n")
	p.push("the tests")
	return &repairing{p, func() string {
		said, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return strings.TrimSpace(string(said))
	}}
}

const everyTest = "run: cart clock pay words"

// failsOnce is a merge whose full run fails in the clock test.
func (p *repairing) failsOnce() {
	p.t.Helper()
	code, out := p.istack("merge", "7")
	expect(p.t, code, out, cli.Failed, "Not merged: a check failed")
	p.ran(everyTest)
}

func (p *repairing) ran(want string) {
	p.t.Helper()
	if got := p.runs(); got != want {
		p.t.Errorf("ran\n%s\nwant\n%s", got, want)
	}
}

func TestMergeAfterARepair(t *testing.T) {
	t.Run("runs what failed and what the repair touches, and says so", func(t *testing.T) {
		p := newRepairing(t)
		p.failsOnce()
		p.write("tests/clock.test.ts", "fine\n")
		p.write("src/cart.ts", "cart, repaired\n")
		p.write("ui/page.tsx", "page, repaired\n")
		p.push("repair")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Not every test runs. Run fully on ", "4 test files, and 1 test file failed: tests/clock.test.ts",
			"Only run again: what failed and the tests touched by the 3 files changed since",
			"No test is known to open these changed screens: ui/page.tsx", "2 test files ran now", "Merged PR 7")
		p.ran("related: cart clock")
		if _, body := p.saved(); !strings.Contains(body, "Only run again: what failed") {
			t.Errorf("the pull request doesn't say that only some tests ran:\n%s", body)
		}
	})
	t.Run("runs only what failed when nothing changed", func(t *testing.T) {
		p := newRepairing(t)
		p.failsOnce()
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not merged: a check failed")
		p.ran("related: clock")
	})
	t.Run("merges nothing while a test fails, and keeps in mind what failed on the way", func(t *testing.T) {
		p := newRepairing(t)
		p.failsOnce()
		p.write("tests/clock.test.ts", "fine\n")
		p.write("tests/cart.test.ts", "FAIL\n")
		p.push("a repair that breaks another test")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not merged: a check failed")
		p.ran("related: cart clock")
		p.write("tests/cart.test.ts", "import src/cart.ts\n") // As it was, so no longer a change.
		p.push("take that back")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.ran("related: cart clock")
	})
	t.Run("a full run that passed counts too, and pages run only the tests that name them", func(t *testing.T) {
		p := newRepairing(t)
		p.write("tests/clock.test.ts", "fine\n")
		p.push("no fault")
		code, out := p.istack("check")
		expect(t, code, out, cli.OK)
		p.ran(everyTest)
		p.write("docs/words.md", "# Words\n")
		p.push("a page")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "no test file failed", "Merged PR 7")
		p.ran("related: words")
	})
	t.Run("only pages changed that no test names", func(t *testing.T) {
		p := newRepairing(t)
		p.write("tests/clock.test.ts", "fine\n")
		p.push("no fault")
		p.istack("check")
		p.runs()
		p.write("docs/more.md", "# More\n")
		p.push("a page")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Only run again: nothing, because only pages changed since", "Merged PR 7")
		p.ran("")
	})
	t.Run("several pull requests at once", func(t *testing.T) {
		p := newRepairing(t)
		p.another(8, "other.txt", "other\n")
		code, out := p.istack("merge", "7", "8")
		expect(t, code, out, cli.Failed, "a check failed")
		p.ran(everyTest)
		p.git("switch", "--quiet", "work")
		p.write("tests/clock.test.ts", "fine\n")
		p.push("repair")
		code, out = p.istack("merge", "7", "8")
		expect(t, code, out, cli.OK, "Only run again: what failed", "Merged PR 100")
		p.ran("related: clock")
	})

	for name, c := range map[string]struct {
		change func(p *repairing)
		why    string
	}{
		"a repair of more than 50 lines": {func(p *repairing) {
			p.write("src/cart.ts", strings.Repeat("line\n", 50))
		}, "51 lines in 1 files of the program changed since the full run"},
		"a repair in more than 5 files": {func(p *repairing) {
			for i := range 6 {
				p.write(fmt.Sprintf("src/new%d.ts", i), "new\n")
			}
		}, "6 lines in 6 files of the program changed since the full run"},
		"a file no test can be traced from": {func(p *repairing) {
			p.write("db/0001.sql", "drop table bookings;\n")
		}, "db/0001.sql changed since the full run, and nothing tells which tests use it"},
		"a file that holds a rule": {func(p *repairing) {
			p.write("lint.config", "loose\n")
		}, "lint.config changed since the full run, and it holds the rules"},
		"the test that failed is gone": {func(p *repairing) {
			p.remove("tests/clock.test.ts")
		}, "tests/clock.test.ts failed in the full run and is gone now"},
		"much came in from main": {func(p *repairing) {
			p.mainMoves("others.ts", strings.Repeat("line\n", 60))
		}, "60 lines in 1 files of the program changed since the full run"},
	} {
		t.Run("every test runs after "+name, func(t *testing.T) {
			p := newRepairing(t)
			p.failsOnce()
			p.write("tests/clock.test.ts", "fine\n")
			c.change(p)
			p.push("repair")
			code, out := p.istack("merge", "7")
			expect(t, code, out, cli.OK, "Every test runs: "+c.why, "Merged PR 7")
			if ran := p.runs(); !strings.HasPrefix(ran, "run: ") {
				t.Errorf("ran %s, want every test", ran)
			}
		})
	}
	t.Run("texts have no limit", func(t *testing.T) {
		p := newRepairing(t)
		p.failsOnce()
		p.write("tests/clock.test.ts", "fine\n")
		p.write("texts/ka.json", strings.Repeat("line\n", 200))
		p.push("repair")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.ran("related: clock")
	})

	t.Run("every test runs when too many failed", func(t *testing.T) {
		p := newRepairing(t)
		for i := range 10 {
			p.write(fmt.Sprintf("tests/more%d.test.ts", i), "FAIL\n")
		}
		p.push("more faults")
		p.istack("merge", "7")
		p.runs()
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Every test runs: 11 test files failed since the full run")
	})
	t.Run("every test runs when something failed outside the tests", func(t *testing.T) {
		p := newRepairing(t)
		p.write("tests/pay.test.ts", "STRAY\n")
		p.push("a stray error")
		p.failsOnce()
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Every test runs: the last full run also failed outside its tests")
		p.ran(everyTest)
	})
	t.Run("every test runs when a run of some tests leaves no report", func(t *testing.T) {
		p := newRepairing(t)
		p.failsOnce()
		p.write("tests/clock.test.ts", "fine\n")
		p.push("repair")
		t.Setenv("FAKE_VITEST_SILENT", "related")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Every test runs: running only some tests did not work", "Merged PR 7")
		p.ran("related: clock\n" + everyTest)
	})
	t.Run("a full run that is in main already doesn't count for the next pull request", func(t *testing.T) {
		p := newRepairing(t)
		p.write("tests/clock.test.ts", "fine\n")
		p.push("no fault")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.runs()
		p.another(8, "src/more.ts", "more\n")
		p.git("fetch", "--quiet", "origin")
		p.git("switch", "--quiet", "work-8")
		code, out = p.istack("merge", "8")
		expect(t, code, out, cli.OK, "Merged PR 8")
		p.ran(everyTest)
	})
	t.Run("another machine goes on from the full run, and both know what failed since", func(t *testing.T) {
		p := newRepairing(t)
		p.failsOnce()
		p.write("tests/clock.test.ts", "fine\n")
		p.write("tests/cart.test.ts", "FAIL\n")
		p.push("a repair that breaks another test")
		other := p.elsewhere()
		code, out := other.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not every test runs", "Not merged: a check failed")
		p.ran("related: cart clock")
		p.write("tests/cart.test.ts", "import src/cart.ts\n")
		p.push("take that back")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.ran("related: cart clock")
	})
	t.Run("a file that an error outside the tests came from counts as failed", func(t *testing.T) {
		p := newRepairing(t)
		p.write("tests/clock.test.ts", "fine\n")
		p.write("tests/words.test.ts", "LEAK\n")
		p.push("a stray error")
		p.failsOnce()
		p.write("src/cart.ts", "cart, unrelated\n")
		p.push("not the repair")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "1 test file failed: tests/words.test.ts. An error outside the tests came from tests/words.test.ts", "Not merged: a check failed")
		p.ran("related: cart words")
		p.write("tests/words.test.ts", "fine\n")
		p.push("the repair")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		p.ran("related: cart words")
	})
	t.Run("one stray error without a file is enough to run every test", func(t *testing.T) {
		p := newRepairing(t)
		p.write("tests/clock.test.ts", "LEAK\n")
		p.write("tests/words.test.ts", "STRAY\n")
		p.push("two stray errors")
		p.failsOnce()
		p.write("tests/clock.test.ts", "fine\n")
		p.write("tests/words.test.ts", "fine\n")
		p.push("repair")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Every test runs: the last full run also failed outside its tests", "Merged PR 7")
		p.ran(everyTest)
	})
	t.Run("istack check always runs every test", func(t *testing.T) {
		p := newRepairing(t)
		p.failsOnce()
		p.istack("check")
		p.ran(everyTest)
	})
}
