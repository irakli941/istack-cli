package cli_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/events"
)

// uses returns "project part" for each use the machine has recorded.
func (r *repo) uses() []string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(r.log.Path), "uses.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var uses []string
	for line := range strings.Lines(string(data)) {
		var u events.Use
		if err := json.Unmarshal([]byte(line), &u); err != nil || u.Time.IsZero() {
			r.t.Fatalf("not a use: %s", line)
		}
		uses = append(uses, u.Project+" "+u.Part)
	}
	return uses
}

// hook runs "istack skill-used" the way Claude Code does, from the folder dir.
func (r *repo) hook(dir, stdin string) {
	r.t.Helper()
	var out strings.Builder
	code := cli.Run(r.t.Context(), cli.Process{
		Args:    []string{"skill-used"},
		Dir:     r.t.TempDir(),
		Project: dir,
		Events:  r.log,
		Stdin:   strings.NewReader(stdin),
		Stdout:  &out,
		Stderr:  &out,
	})
	if code != cli.OK || out.Len() > 0 {
		r.t.Errorf("exit code %d, output %q", code, out.String())
	}
}

func ran(skill string) string {
	return `{"hook_event_name":"PostToolUse","tool_name":"Skill","tool_input":{"skill":"` + skill + `"}}`
}

func typed(command string) string {
	return `{"hook_event_name":"UserPromptExpansion","expansion_type":"slash_command","command_name":"` + command + `"}`
}

func TestSkillUsed(t *testing.T) {
	t.Run("records a skill Claude ran and a command a person typed", func(t *testing.T) {
		r := newRepo(t)
		r.hook(r.dir, ran("pstack:poteto-mode"))
		r.hook(r.path("docs"), typed("security-review"))
		want := []string{r.dir + " pstack:poteto-mode", r.dir + " security-review"}
		if got := r.uses(); !slices.Equal(got, want) {
			t.Errorf("uses %q, want %q", got, want)
		}
	})
	t.Run("counts a worktree for its project, also after the worktree is deleted", func(t *testing.T) {
		r := newRepo(t)
		worktree := filepath.Join(t.TempDir(), "worktree")
		r.git("worktree", "add", "--quiet", worktree, "-b", "work")
		r.hook(worktree, ran("deslop"))
		r.git("worktree", "remove", worktree)
		if got := r.uses(); !slices.Equal(got, []string{r.dir + " deslop"}) {
			t.Errorf("uses %q", got)
		}
	})
	for name, stdin := range map[string]string{
		"nothing":               "",
		"text that is not JSON": "hello",
		"another tool":          `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"skill":"x"}}`,
		"an MCP prompt":         `{"hook_event_name":"UserPromptExpansion","expansion_type":"mcp_prompt","command_name":"x"}`,
		"a skill with no name":  ran(""),
	} {
		t.Run("records nothing for "+name, func(t *testing.T) {
			r := newRepo(t)
			r.hook(r.dir, stdin)
			if got := r.uses(); got != nil {
				t.Errorf("uses %q", got)
			}
		})
	}
	t.Run("stays quiet outside a repository", func(t *testing.T) {
		r := newRepo(t)
		r.hook(t.TempDir(), ran("x"))
		if got := r.uses(); got != nil {
			t.Errorf("uses %q", got)
		}
	})
	t.Run("check, merge and prove count themselves", func(t *testing.T) {
		r := newRepo(t)
		r.istack("check")
		r.istack("merge", "7")
		r.istack("prove", "true")
		want := []string{r.dir + " istack check", r.dir + " istack merge", r.dir + " istack prove"}
		if got := r.uses(); !slices.Equal(got, want) {
			t.Errorf("uses %q, want %q", got, want)
		}
	})
}

// row returns the row of the parts table for one part, with its columns one space apart.
func row(t *testing.T, out, part string) string {
	t.Helper()
	for line := range strings.Lines(out) {
		if fields := strings.Join(strings.Fields(line), " "); strings.HasPrefix(fields+" ", part+" ") {
			return fields
		}
	}
	t.Errorf("no row for %q:\n%s", part, out)
	return ""
}

func TestParts(t *testing.T) {
	today := time.Now().Format(dateLayout)
	const pstack = `[{"id":"pstack@pstack-claude","version":"1.0.0","scope":"user","enabled":true}]`
	rows := func(t *testing.T, out string, want map[string]string) {
		t.Helper()
		for part, rest := range want {
			if got := row(t, out, part); got != part+" "+rest {
				t.Errorf("row %q, want %q", got, part+" "+rest)
			}
		}
	}
	t.Run("lists each part with when it was last used and how often", func(t *testing.T) {
		r := newRepo(t)
		t.Setenv("FAKE_CLAUDE_ANSWER", pstack)
		r.write(".claude/skills/ship/SKILL.md", "x")
		r.write(".claude/skills/notes/readme.md", "not a skill")
		for _, skill := range []string{"pstack:deslop", "pstack:deslop", "pstack:tdd", "ship", "my-own-skill"} {
			r.hook(r.dir, ran(skill))
		}
		r.hook(r.dir, typed("security-review"))
		r.istack("check")
		code, out := r.istack("parts")
		expect(t, code, out, cli.OK, "Counted on this machine since "+today+".\n")
		rows(t, out, map[string]string{
			"pstack":           "on, version 1.0.0 " + today + " 3",
			"pstack:deslop":    today + " 2",
			"pstack:tdd":       today + " 1",
			"ship":             "on " + today + " 1",
			"/code-review":     "on never 0",
			"/security-review": "on " + today + " 1",
			"my-own-skill":     today + " 1",
			"istack check":     "on " + today + " 1",
			"istack merge":     "on never 0",
			"istack prove":     "on never 0",
			"formatter":        "off: no format: line in harness/checks never 0",
		})
		if !strings.Contains(out, "\n  pstack:deslop") {
			t.Errorf("the plugin's skills are not indented:\n%s", out)
		}
		for _, unwanted := range []string{"notes", "Not every skill", "\nsecurity-review"} {
			if strings.Contains(out, unwanted) {
				t.Errorf("output has %q:\n%s", unwanted, out)
			}
		}
	})
	t.Run("leaves out what other projects used", func(t *testing.T) {
		r := newRepo(t)
		other := newRepo(t)
		r.log.Used(other.dir, "elsewhere")
		code, out := r.istack("parts")
		expect(t, code, out, cli.OK)
		if strings.Contains(out, "elsewhere") {
			t.Errorf("another project's use:\n%s", out)
		}
	})
	t.Run("keeps counting uses in a worktree that is gone", func(t *testing.T) {
		r := newRepo(t)
		worktree := filepath.Join(t.TempDir(), "worktree")
		r.git("worktree", "add", "--quiet", worktree, "-b", "work")
		r.hook(worktree, ran("deslop"))
		r.git("worktree", "remove", worktree)
		_, out := r.istack("parts")
		rows(t, out, map[string]string{"deslop": today + " 1"})
	})
	t.Run("reads the log that was rotated too", func(t *testing.T) {
		r := newRepo(t)
		old := filepath.Join(filepath.Dir(r.log.Path), "uses.jsonl.1")
		if err := os.WriteFile(old, []byte(`{"time":"2026-01-02T12:00:00Z","project":"`+r.dir+`","part":"deslop"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out := r.istack("parts")
		expect(t, code, out, cli.OK, "since 2 Jan 2026.")
		rows(t, out, map[string]string{"deslop": "2 Jan 2026 1"})
	})
	t.Run("says nothing is counted yet", func(t *testing.T) {
		code, out := newRepo(t).istack("parts")
		expect(t, code, out, cli.OK, "Nothing is counted on this machine yet.")
	})
	t.Run("says when no hook counts skills", func(t *testing.T) {
		r := newRepo(t)
		r.write(".claude/settings.json", "{}")
		code, out := r.istack("parts")
		expect(t, code, out, cli.OK, `has no "istack skill-used" hook on PostToolUse (matcher Skill) and UserPromptExpansion.`)
	})
	here := func(r *repo, entries string) string {
		return strings.ReplaceAll(entries, "HERE", r.dir)
	}
	states := map[string]struct{ installed, state string }{
		"no claude to ask":                 {"", "on, version unknown"},
		"an answer it can't read":          {`{"plugins":[]}`, "on, version unknown"},
		"a plugin nobody installed":        {"[]", "off: not installed on this machine"},
		"one installed for another folder": {`[{"id":"pstack@pstack-claude","version":"1.0.0","enabled":true,"projectPath":"/elsewhere"}]`, "off: not installed on this machine"},
		"a disabled plugin":                {`[{"id":"pstack@pstack-claude","version":"1.0.0","enabled":false}]`, "off: disabled"},
		"two versions": {`[{"id":"pstack@pstack-claude","version":"1.0.0","enabled":true},
			{"id":"pstack@pstack-claude","version":"0.9.0","enabled":true,"projectPath":"HERE"}]`, "on, versions 0.9.0 and 1.0.0"},
	}
	for name, c := range states {
		t.Run("tells the state of "+name, func(t *testing.T) {
			r := newRepo(t)
			t.Setenv("FAKE_CLAUDE_ANSWER", here(r, c.installed))
			code, out := r.istack("parts")
			expect(t, code, out, cli.OK)
			rows(t, out, map[string]string{"pstack": c.state + " never 0"})
		})
	}
	t.Run("works on a machine without claude", func(t *testing.T) {
		r := newRepo(t)
		git, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		code, out := r.istack("parts")
		expect(t, code, out, cli.OK)
		rows(t, out, map[string]string{"pstack": "on, version unknown never 0"})
	})
	formatters := map[string]struct {
		line, hooks, state string
	}{
		"ready":                   {"format: true", ".githooks", "on"},
		"not chosen":              {"format: {{FORMAT}}", ".githooks", "off: the format: line is still a blank"},
		"in hooks git never runs": {"format: true", "elsewhere", "off: git doesn't run the hooks in .githooks here"},
	}
	for name, c := range formatters {
		t.Run("tells the state of a formatter "+name, func(t *testing.T) {
			r := newRepo(t)
			r.write("harness/checks", passing+c.line+"\n")
			r.git("config", "core.hooksPath", c.hooks)
			_, out := r.istack("parts")
			rows(t, out, map[string]string{"formatter": c.state + " never 0"})
		})
	}
	t.Run("can't do its job with settings that are not JSON", func(t *testing.T) {
		r := newRepo(t)
		r.write(".claude/settings.json", "{")
		code, out := r.istack("parts")
		expect(t, code, out, cli.Error, "istack: .claude/settings.json: ")
	})
	t.Run("takes no arguments", func(t *testing.T) {
		code, out := newRepo(t).istack("parts", "--all")
		expect(t, code, out, cli.Error, "istack: parts takes no arguments")
	})
}

const level3 = "istack: 3\ncheck lint: true\ncheck test: true\ntests: tests\n"

func TestLevel3Rules(t *testing.T) {
	const review = "## Review\nNo findings\n"
	newProject := func(t *testing.T) *request {
		t.Helper()
		p := newRequest(t)
		p.write("harness/checks", level3)
		p.push("level 3")
		p.set("body", review+"Guards changed: the new level\n")
		return p
	}
	say := func(p *request, lines ...string) {
		p.set("body", review+"Guards changed: the new level\n"+strings.Join(lines, "\n"))
	}
	pass := func(t *testing.T, p *request, pieces ...string) {
		t.Helper()
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, pieces...)
	}
	fail := func(t *testing.T, p *request, pieces ...string) {
		t.Helper()
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, pieces...)
	}
	kinds := map[string]struct {
		lines []string
		want  string
	}{
		"other":                 {[]string{"Kind: other"}, "- pass kind: other"},
		"two kinds":             {[]string{"Kind: other, fix", "No failing test: x"}, "- pass kind: fix, other"},
		"capitals":              {[]string{"Kind: Other"}, "- pass kind: other"},
		"no line":               {nil, `- FAIL kind: say what this is in the PR body: "Kind: feature" (people can do something new), "Kind: fix" (something worked wrong) or "Kind: other" (the rest).`},
		"a line in a comment":   {[]string{"<!-- Kind: other -->"}, "- FAIL kind: say what this is"},
		"a word of its own":     {[]string{"Kind: chore"}, `- FAIL kind: "Kind: chore" is not a kind.`},
		"the hint pasted as is": {[]string{"Kind: <feature, fix or other>"}, "is not a kind"},
		"an empty line":         {[]string{"Kind:"}, `"Kind:" is not a kind`},
	}
	for name, c := range kinds {
		t.Run("kind: "+name, func(t *testing.T) {
			p := newProject(t)
			say(p, c.lines...)
			if strings.HasPrefix(c.want, "- pass") {
				pass(t, p, c.want)
			} else {
				fail(t, p, c.want)
			}
		})
	}

	// Which of the fix and feature rules hold, for each kind and title.
	for _, kind := range []string{"feature", "fix", "other", "feature, fix"} {
		for _, title := range []string{"New work", "fix: x", "Fixes x", "feat(cart): x", "Feature: x", "features page"} {
			t.Run("kind "+kind+" titled "+title, func(t *testing.T) {
				p := newProject(t)
				p.set("title", title)
				say(p, "Kind: "+kind)
				isFix := strings.Contains(kind, "fix") || strings.HasPrefix(strings.ToLower(title), "fix")
				isFeature := strings.Contains(kind, "feature") || title == "feat(cart): x" || title == "Feature: x"
				want := []string{"- pass fix: not a bug fix", "- pass feature: not a feature"}
				if isFix {
					want[0] = "- FAIL fix: show that the test catches the bug"
				}
				if isFeature {
					want[1] = "- FAIL feature: add a test"
				}
				code, out := p.istack("check", "--pr", "7")
				wantCode := cli.OK
				if isFix || isFeature {
					wantCode = cli.Failed
				}
				expect(t, code, out, wantCode, want...)
			})
		}
	}

	t.Run("a feature names each thing that is missing", func(t *testing.T) {
		p := newProject(t)
		say(p, "Kind: feature", "Tried: <what you did>", "No test: <why>")
		fail(t, p, `- FAIL feature: add a test, or write "No test: <why>" in the PR body. Also use it in the running app`)
	})
	for name, lines := range map[string][]string{
		"tried": {"Tried: opened the page and saw the list", "No test: a colour"},
		"not":   {"Not tried: no device here", "No test: a colour"},
	} {
		t.Run("a feature explained: "+name, func(t *testing.T) {
			p := newProject(t)
			say(p, append(lines, "Kind: feature")...)
			pass(t, p, "- pass feature: tested and tried")
		})
	}
	t.Run("a feature with a test still has to be tried", func(t *testing.T) {
		p := newProject(t)
		p.write("tests/new.txt", "a new test\n")
		p.push("a test")
		say(p, "Kind: feature")
		fail(t, p, "- FAIL feature: use it in the running app")
		say(p, "Kind: feature", "Tried: used it")
		pass(t, p, "- pass feature")
	})
	t.Run("a changed test counts", func(t *testing.T) {
		p := newProject(t)
		p.write("tests/old.txt", "a better test\n")
		p.push("a test")
		say(p, "Kind: feature", "Tried: used it")
		pass(t, p, "- pass feature")
	})
	for name, change := range map[string]func(p *request){
		"a deleted test": func(p *request) { p.remove("tests/old.txt") },
		"a moved test":   func(p *request) { p.git("mv", "tests/old.txt", "tests/moved.txt") },
	} {
		t.Run("a feature is not tested by "+name, func(t *testing.T) {
			p := newProject(t)
			change(p)
			p.push("x")
			say(p, "Kind: feature", "Tried: used it")
			fail(t, p, "- FAIL feature: add a test")
		})
	}
	t.Run("a change to docs/ alone needs no kind, test or try", func(t *testing.T) {
		p := newRequest(t)
		p.git("checkout", "--quiet", "main")
		p.write("harness/checks", level3)
		p.commit("level 3")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "work")
		p.git("merge", "--quiet", "main")
		p.write("src/code.txt", "bug\n") // as on main, so only docs/ differs
		p.write("docs/hot.md", p.read("docs/hot.md")+"more\n")
		p.push("docs")
		p.set("title", "feat: a page")
		p.set("body", "")
		pass(t, p, "- pass kind: only docs/ changed", "- pass feature: only docs/ changed")
	})
	t.Run("merge holds the pull request to them", func(t *testing.T) {
		p := newProject(t)
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not merged:", "- kind: say what this is")
		say(p, "Kind: other")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7 into main")
	})
	t.Run("level 2 asks for none of it", func(t *testing.T) {
		p := newRequest(t)
		p.set("title", "feat: a button")
		p.set("body", ready+"Kind: fix\n")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass fix: not a bug fix")
		for _, unwanted := range []string{" kind:", " feature:"} {
			if strings.Contains(out, unwanted) {
				t.Errorf("level 2 holds %q:\n%s", unwanted, out)
			}
		}
	})
}
