package cli_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/irakli941/istack-cli/internal/cli"
)

const level5 = "istack: 5\ncheck lint: true\ncheck test: true\ntests: tests\nguards: lint.config\nscreens: words\nlight: words\nlight: ui/colours.css\n"

// atLevel5 is a pull request of code in a project whose main is at level 5.
func atLevel5(t *testing.T) *request {
	t.Helper()
	p := newRequest(t)
	p.git("checkout", "--quiet", "main")
	p.write("harness/checks", level5)
	p.write("words/en.txt", "Bokings\n")
	p.write("docs/product.md", "# Product\n")
	p.write("docs/README.md", p.read("docs/README.md")+"[p](product.md)\n")
	p.commit("level 5")
	p.git("push", "--quiet", "origin", "main")
	p.git("checkout", "--quiet", "-B", "work")
	return p
}

// in runs istack inside a Claude Code session.
func (p *request) in(session string, args ...string) (int, string) {
	p.t.Helper()
	var out bytes.Buffer
	code := cli.Run(p.t.Context(), cli.Process{
		Args: args, Dir: p.dir, Session: session, Version: "v0.0.0-test", Events: p.log,
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out,
	})
	return code, out.String()
}

func (p *request) force(message string) {
	p.t.Helper()
	p.commit(message)
	p.git("push", "--quiet", "--force", "origin", "work")
}

func TestLightChanges(t *testing.T) {
	const lightNote = "a light change: only words, ui/colours.css changed"
	t.Run("needs no review, kind, proof or docs, and still runs the checks", func(t *testing.T) {
		p := atLevel5(t)
		p.write("words/en.txt", "Bookings\n")
		p.write("ui/colours.css", "blue\n")
		p.write("docs/hot.md", p.read("docs/hot.md")+"a word\n")
		p.force("fix a word")
		p.set("title", "fix: a word")
		p.set("body", "No screenshots: one letter\n")
		code, out := p.in("s1", "merge", "7")
		expect(t, code, out, cli.OK, "- pass review: "+lightNote, "- pass kind: ", "- pass fix: ", "- pass docs: ", "- pass session: ", "- pass guards: no check", "- pass lint", "- pass test", "Merged PR 7")
		if strings.Contains(out, "This session's task is merged") {
			t.Error("a light change ended the session's task")
		}
	})
	t.Run("still shows what people see", func(t *testing.T) {
		p := atLevel5(t)
		p.write("words/en.txt", "Bookings\n")
		p.force("a word")
		p.set("body", "")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL screens: ", "- pass review: "+lightNote)
	})
	for name, change := range map[string]func(p *request){
		"code beside it":          func(p *request) { p.write("src/code.txt", "bug\nnew\n") },
		"code moved into it":      func(p *request) { p.git("mv", "src/code.txt", "words/code.txt") },
		"code that is deleted":    func(p *request) { p.remove("src/code.txt") },
		"a test":                  func(p *request) { p.write("tests/old.txt", "less\n") },
		"a guard":                 func(p *request) { p.write("lint.config", "loose\n") },
		"a light path of its own": func(p *request) { p.write("harness/checks", level5+"light: src\n"); p.write("src/code.txt", "x\n") },
	} {
		t.Run("is not light with "+name, func(t *testing.T) {
			p := atLevel5(t)
			p.write("words/en.txt", "Bookings\n")
			change(p)
			p.force("more than a word")
			p.set("body", "No screenshots: one letter\nGuards changed: x\n")
			code, out := p.istack("check", "--pr", "7")
			expect(t, code, out, cli.Failed, "- FAIL review: ", "- FAIL kind: ")
		})
	}
	t.Run("a light path can't free a test or a guard", func(t *testing.T) {
		p := atLevel5(t)
		p.git("checkout", "--quiet", "main")
		p.write("harness/checks", level5+"light: .\n")
		p.commit("everything is light")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "-B", "work")
		p.write("tests/old.txt", "less\n")
		p.force("a weaker test")
		p.set("body", "")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL review: ")
	})
}

func TestDocsRule(t *testing.T) {
	const review = "## Review\nNo findings\n"
	newWork := func(t *testing.T, pages ...string) *request {
		t.Helper()
		p := atLevel5(t)
		p.write("src/code.txt", "bug\nnew\n")
		for _, page := range pages {
			before := "# A page\n"
			if page == "docs/hot.md" || page == "docs/product.md" {
				before = p.read(page)
			}
			p.write(page, before+"more\n")
		}
		p.force("the work")
		return p
	}
	cases := map[string]struct {
		pages []string
		body  string
		want  string
	}{
		"all of it":                   {[]string{"docs/hot.md"}, "Kind: other\nDecided in chat: nothing\n", "- pass docs: up to date"},
		"hot.md left behind":          {nil, "Kind: other\nDecided in chat: nothing\n", "- FAIL docs: bring docs/hot.md up to date"},
		"hot.md left behind, and why": {nil, "Kind: other\nDocs unchanged: a rename inside\nDecided in chat: nothing\n", "- pass docs"},
		"no word about the chat":      {[]string{"docs/hot.md"}, "Kind: other\n", "- FAIL docs: think back over what the person decided in chat"},
		"the hint pasted":             {[]string{"docs/hot.md"}, "Kind: other\nDecided in chat: <what>\n", "- FAIL docs: think back"},
		"a decision in no page":       {[]string{"docs/hot.md"}, "Kind: other\nDecided in chat: no loyalty points\n", "- FAIL docs: the PR body names a decision from chat"},
		"a decision that starts so":   {[]string{"docs/hot.md"}, "Kind: other\nDecided in chat: nothing is refundable after 24 hours\n", "- FAIL docs: the PR body names a decision"},
		"a decision in a page":        {[]string{"docs/hot.md", "docs/product.md"}, "Kind: other\nDecided in chat: no loyalty points, docs/product.md\n", "- pass docs"},
		"a feature nobody marked":     {[]string{"docs/hot.md"}, "Kind: feature\nNo test: x\nTried: x\nDecided in chat: nothing\n", "- FAIL docs: say in docs/product.md or the spec how far"},
		"a feature in product.md":     {[]string{"docs/hot.md", "docs/product.md"}, "Kind: feature\nNo test: x\nTried: x\nDecided in chat: nothing\n", "- pass docs"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := newWork(t, c.pages...)
			p.set("body", review+c.body)
			code, out := p.istack("check", "--pr", "7")
			wantCode := cli.OK
			if strings.HasPrefix(c.want, "- FAIL") {
				wantCode = cli.Failed
			}
			expect(t, code, out, wantCode, c.want)
		})
	}
	t.Run("level 4 asks for none of it", func(t *testing.T) {
		p := newRequest(t)
		p.write("harness/checks", level4)
		p.push("level 4")
		p.set("body", review+"Kind: other\nGuards changed: the level\n")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass kind")
		if strings.Contains(out, " docs:") || strings.Contains(out, " session:") {
			t.Errorf("level 4 holds a rule of level 5:\n%s", out)
		}
	})
}

func TestOneTaskPerSession(t *testing.T) {
	const body = "## Review\nNo findings\nKind: other\nDocs unchanged: a test\nDecided in chat: nothing\n"
	// says sends the hook for what a person writes and returns what Claude is told.
	says := func(t *testing.T, p *request, stdin string) string {
		t.Helper()
		var out, problems strings.Builder
		code := cli.Run(t.Context(), cli.Process{
			Args: []string{"one-task"}, Dir: t.TempDir(), Project: p.dir,
			Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &problems,
		})
		if code != cli.OK || problems.Len() > 0 {
			t.Errorf("exit code %d, stderr %q", code, problems.String())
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
		if err := json.Unmarshal([]byte(out.String()), &answer); err != nil || answer.Specific.Event != "UserPromptSubmit" {
			t.Fatalf("not an answer to the hook: %s", out.String())
		}
		return answer.Specific.Context
	}
	prompt := func(session string) string {
		return `{"hook_event_name":"UserPromptSubmit","session_id":"` + session + `","prompt":"next"}`
	}

	p := atLevel5(t)
	p.write("src/code.txt", "bug\nnew\n")
	p.force("the work")
	p.set("body", body)
	if told := says(t, p, prompt("s1")); told != "" {
		t.Errorf("told before any merge: %s", told)
	}
	code, out := p.in("s1", "merge", "7")
	expect(t, code, out, cli.OK, "- pass session: the first task of this session", "This session's task is merged")

	told := says(t, p, prompt("s1"))
	for _, piece := range []string{"already finished a task: PR 7", "Same session: <why>"} {
		if !strings.Contains(told, piece) {
			t.Errorf("no %q in %q", piece, told)
		}
	}
	for name, stdin := range map[string]string{
		"a second time": prompt("s1"), "another session": prompt("s2"), "no session": prompt(""), "a path": prompt("../s1"),
		"another event": strings.Replace(prompt("s1"), "UserPromptSubmit", "Stop", 1), "no JSON": "x",
	} {
		if told := says(t, p, stdin); told != "" {
			t.Errorf("%s is told: %s", name, told)
		}
	}

	// The next pull request.
	p.git("fetch", "--quiet", "origin")
	p.git("reset", "--quiet", "--hard", "origin/main")
	p.write("src/code.txt", "bug\nnew\nnewer\n")
	p.force("the next work")
	p.set("number", 8)
	p.set("state", "OPEN")
	p.set("body", body)
	code, out = p.in("s1", "check", "--pr", "8")
	expect(t, code, out, cli.Failed, "- FAIL session: this session already merged PR 7.")
	code, out = p.in("s2", "check", "--pr", "8")
	expect(t, code, out, cli.OK, "- pass session: the first task")
	code, out = p.istack("check", "--pr", "8")
	expect(t, code, out, cli.OK, "- pass session: not in a Claude Code session")
	p.set("body", body+"Same session: the person asked for it here\n")
	code, out = p.in("s1", "check", "--pr", "8")
	expect(t, code, out, cli.OK, "- pass session: a further task after PR 7, explained")
}

func TestDoctorLevel5(t *testing.T) {
	p := atLevel5(t)
	p.git("config", "core.hooksPath", ".githooks")
	code, out := p.istack("doctor")
	expect(t, code, out, cli.OK, "0 problems")
	p.write(".claude/settings.json", strings.Replace(p.read(".claude/settings.json"), "istack one-task", "true", 1))
	code, out = p.istack("doctor")
	expect(t, code, out, cli.Failed, `no "istack one-task" hook on UserPromptSubmit`)
}
