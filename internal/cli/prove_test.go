package cli_test

import (
	"os"
	"strings"
	"testing"

	"github.com/irakli941/istack-cli/internal/cli"
)

// goFix is a branch that fixes Total in a Go module and tests it.
func goFix(t *testing.T, test string) *request {
	t.Helper()
	t.Setenv("GOFLAGS", "")
	p := newRequest(t)
	p.git("checkout", "--quiet", "main")
	p.write("harness/checks", strings.Replace(level2, "tests: tests", "tests: *_test.go", 1))
	p.write("go.mod", "module cart\n\ngo 1.26\n")
	p.write("cart.go", "package cart\n\n// Total is wrong.\nfunc Total() int { return 1 }\n")
	p.write("cart_test.go", "package cart\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {}\n")
	p.commit("a cart")
	p.git("push", "--quiet", "origin", "main")
	p.git("checkout", "--quiet", "-B", "work")
	p.write("cart.go", "package cart\n\n// Total is right.\nfunc Total() int { return 2 }\n\n// New comes with the fix.\nfunc New() int { return 2 }\n")
	p.write("cart_test.go", "package cart\n\nimport (\n\t\"os/exec\"\n\t\"testing\"\n)\n\nvar _ = exec.Command\n\n"+test+"\n")
	p.commit("fix the total")
	p.git("push", "--quiet", "--force", "origin", "work")
	p.set("title", "fix: the total")
	return p
}

func TestProveReadsGo(t *testing.T) {
	const own = `func TestTotal(t *testing.T) { t.Run("of one", func(t *testing.T) { if Total() != 2 { t.Fatal("wrong total") } }) }`
	cases := map[string]struct {
		test, command string
		more          []string
		code          int
		want          string
	}{
		"a test that fails on its own check": {own, "go test -run TestTotal .", nil, cli.OK, `proved: it passes with the fix, and without it "TestTotal/of_one" fails on: `},
		"a call after another command":       {own, "cd . && go test ./...", nil, cli.OK, "proved: "},
		"a test that can't compile":          {`func TestTotal(t *testing.T) { if New() != 2 { t.Fatal("wrong") } }`, "go test .", nil, cli.Failed, "not proved: without the fix the test never ran, because the code broke first"},
		"a name that matches nothing":        {own, "go test -run TestTotl .", nil, cli.Failed, "not proved: no test ran, with the fix in place. Is its name right?"},
		"a test that passes both ways":       {`func TestTotal(t *testing.T) { Total() }`, "go test .", nil, cli.Failed, "not proved: the test passes without the fix"},
		"a skipped test":                     {`func TestTotal(t *testing.T) { t.Skip() }`, "go test .", nil, cli.Failed, "not proved: no test ran"},
		"a crash":                            {`func TestTotal(t *testing.T) { _ = []int{1, 2}[:Total()][1] }`, "go test .", nil, cli.Failed, `not proved: without the fix "TestTotal" stops on an error before its own check: panic: `},
		"a crash that is the bug":            {`func TestTotal(t *testing.T) { _ = []int{1, 2}[:Total()][1] }`, "go test .", []string{"--failure", "index out of range"}, cli.OK, "proved: "},
		"another failure than the named one": {own, "go test .", []string{"--failure", "wrong name"}, cli.Failed, `fails, but doesn't say "wrong name"`},
		"a missing file": {
			`func TestTotal(t *testing.T) { if Total() != 2 { t.Fatal("open rates.json: no such file or directory") } }`, "go test .", nil, cli.Failed,
			"fails because something is missing: ",
		},
		"a parent that talks, over a missing file": {
			`func TestTotal(t *testing.T) { t.Log("loading"); t.Run("one", func(t *testing.T) { if Total() != 2 { t.Fatal("open rates.json: no such file or directory") } }) }`, "go test .", nil, cli.Failed,
			`"TestTotal/one" fails because something is missing`,
		},
		"a log about a missing file on the way": {
			`func TestTotal(t *testing.T) { t.Log("config.json: no such file or directory, using defaults"); if Total() != 2 { t.Fatal("wrong total") } }`, "go test .", nil, cli.OK,
			"wrong total",
		},
		"a missing thing that is named": {
			`func TestTotal(t *testing.T) { if Total() != 2 { t.Fatal("open rates.json: no such file or directory") } }`, "go test .",
			[]string{"--failure", "rates.json"},
			cli.Failed,
			`write "No failing test: <why>"`,
		},
		"a test that runs go itself": {
			"func TestTotal(t *testing.T) { out, _ := exec.Command(\"go\", \"list\", \".\").Output(); if string(out) != \"cart\\n\" { t.Fatalf(\"go list says %s\", out) }; if Total() != 2 { t.Fatal(\"wrong total\") } }", "go test .", nil, cli.OK,
			"wrong total",
		},
		"no report, and no text":  {own, "go test . > /dev/null", nil, cli.Error, "go test passed but left no report."},
		"no report, but the text": {own, "go test . > out.txt; ended=$?; sed s/^{// out.txt; rm out.txt; exit $ended", []string{"--failure", "wrong total"}, cli.OK, "proved: it passes with the fix, and without it it prints: "},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := goFix(t, c.test)
			code, out := p.istack(append(append([]string{"prove"}, c.more...), c.command)...)
			expect(t, code, out, c.code, c.want)
			wantRule := "- FAIL fix"
			if c.code == cli.OK {
				wantRule = "- pass fix"
			}
			_, out = p.istack("check", "--pr", "7")
			expect(t, 0, out, 0, wantRule)
		})
	}
	t.Run("the code it fixes is new on the branch", func(t *testing.T) {
		p := goFix(t, own)
		p.write("tax.go", "package cart\n\n// Tax is wrong.\nfunc Tax() int { return 1 }\n")
		p.commit("a new part, with a bug")
		feature := p.git("rev-parse", "HEAD")
		p.write("tax.go", "package cart\n\n// Tax is right.\nfunc Tax() int { return 3 }\n")
		p.write("tax_test.go", "package cart\n\nimport \"testing\"\n\nfunc TestTax(t *testing.T) { if Tax() != 3 { t.Fatal(\"wrong tax\") } }\n")
		p.push("fix the new part")
		code, out := p.istack("prove", "go test -run TestTax .")
		expect(t, code, out, cli.Failed, "the code broke first", "istack prove --since <the commit before the fix>")
		code, out = p.istack("prove", "--since", feature, "go test -run TestTax .")
		expect(t, code, out, cli.OK, `"TestTax" fails on: `)
		// istack merge brings main in before it asks for the proof.
		p.mainMoves("other.go", "package cart\n")
		p.git("pull", "--quiet", "--no-rebase", "origin", "main")
		code, out = p.istack("prove", "--since", feature, "go test -run TestTax .")
		expect(t, code, out, cli.OK, `"TestTax" fails on: `)
		p.git("push", "--quiet", "origin", "work")
		if p.git("status", "--porcelain") != "" || !strings.Contains(p.read("tax.go"), "return 3") {
			t.Error("the fix is not back")
		}
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass fix")
		for since, want := range map[string]string{"nothing": "is no commit here", "main~1": "is not a commit of this branch"} {
			code, out = p.istack("prove", "--since", since, "go test .")
			expect(t, code, out, cli.Error, want)
		}
	})
	t.Run("a helper is no test", func(t *testing.T) {
		p := goFix(t, own)
		p.git("checkout", "--quiet", "origin/main", "--", "cart_test.go")
		p.write("helper.go", "package cart\n")
		p.push("no test")
		code, out := p.istack("prove", "--helper", "helper.go", "go test .")
		expect(t, code, out, cli.Error, "this branch has 0 changed tests")
	})
	t.Run("a proof made on another machine counts", func(t *testing.T) {
		p := goFix(t, own)
		code, out := p.elsewhere().istack("prove", "go test .")
		expect(t, code, out, cli.OK, "proved: ")
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass fix: without the fix, `go test .` fails")
	})
	t.Run("the test uses a helper that is new on the branch", func(t *testing.T) {
		p := goFix(t, `func TestTotal(t *testing.T) { if Total() != want() { t.Fatal("wrong total") } }`)
		p.write("helper.go", "package cart\n\nfunc want() int { return 2 }\n")
		p.push("a helper")
		code, out := p.istack("prove", "go test .")
		expect(t, code, out, cli.Failed, "the code broke first", "--helper <its path>")
		code, out = p.istack("prove", "--helper", "helper.go", "go test .")
		expect(t, code, out, cli.OK, `"TestTotal" fails on: `)
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass fix")
		// The proof goes when the helper changes.
		p.write("helper.go", "package cart\n\nfunc want() int { return 1 + 1 }\n")
		p.push("another helper")
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
		for helper, want := range map[string]string{"cart.go": "was there before the fix", "none.go": "is not a file this branch changes"} {
			code, out = p.istack("prove", "--helper", helper, "go test .")
			expect(t, code, out, cli.Error, want)
		}
	})
}

func TestProveOtherCommands(t *testing.T) {
	fixed := func(t *testing.T, test string) *request {
		t.Helper()
		p := newRequest(t)
		p.write("src/code.txt", "good\n")
		p.write("tests/bug.sh", test)
		p.push("fix the bug")
		p.set("title", "fix: the bug")
		return p
	}
	const test = "grep good src/code.txt || { echo 'the bug is back'; exit 1; }\n"
	t.Run("needs the text the test prints", func(t *testing.T) {
		code, out := fixed(t, test).istack("prove", "sh tests/bug.sh")
		expect(t, code, out, cli.Error, "istack can't read which test ran in this command", "--failure '<text>'")
	})
	t.Run("needs a text from the test itself", func(t *testing.T) {
		code, out := fixed(t, test).istack("prove", "--failure", "No such file", "sh tests/bug.sh")
		expect(t, code, out, cli.Error, `--failure "No such file" is in none of the tests this branch changes`)
	})
	t.Run("refuses a failure for another reason", func(t *testing.T) {
		p := fixed(t, "test -e src/new.txt || exit 3\n"+test)
		p.write("src/new.txt", "x\n")
		p.push("more")
		code, out := p.istack("prove", "--failure", "the bug is back", "sh tests/bug.sh")
		expect(t, code, out, cli.Failed, `never printed "the bug is back"`)
	})
	t.Run("refuses a text it prints either way", func(t *testing.T) {
		p := fixed(t, "echo looking for the bug\n"+test)
		code, out := p.istack("prove", "--failure", "looking for the bug", "sh tests/bug.sh")
		expect(t, code, out, cli.Failed, "with the fix too")
	})
	t.Run("a proof from an older istack counts no more", func(t *testing.T) {
		p := fixed(t, test)
		code, out := p.istack("prove", "--failure", "the bug is back", "sh tests/bug.sh")
		expect(t, code, out, cli.OK, "proved: ")
		file := ".git/istack/proofs/" + p.git("rev-parse", "HEAD")
		before, _, _ := strings.Cut(p.read(file), `,"Saw"`)
		if err := os.WriteFile(p.path(file), []byte(before+"}"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
	})
}
