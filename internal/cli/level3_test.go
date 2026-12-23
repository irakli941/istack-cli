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
		r.log.Used(other.dir, "elsewhere", "")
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
	t.Run("says since when this project's skills are counted, and what counts", func(t *testing.T) {
		r := newRepo(t)
		at := func(clock, project, part string) string {
			return `{"time":"2026-01-02T` + clock + `:00Z","project":"` + project + `","part":"` + part + `"}` + "\n"
		}
		log := at("08:00", "/elsewhere", "deslop") + at("09:00", r.dir, "istack check") + at("10:00", r.dir, "code-review") + at("11:00", r.dir, "deslop")
		if err := os.WriteFile(filepath.Join(filepath.Dir(r.log.Path), "uses.jsonl"), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		first := time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC).Local().Format("2 Jan 2006 at 15:04")
		code, out := r.istack("parts")
		expect(t, code, out, cli.OK,
			"The first skill counted in this project ran on "+first+". Any before that are not in the table.\n",
			"A skill counts when Claude calls it or you type it, not when Claude opens its file or runs its script.\n")
	})
	t.Run("says when no skill of this project is counted yet", func(t *testing.T) {
		r := newRepo(t)
		r.istack("check")
		code, out := r.istack("parts")
		expect(t, code, out, cli.OK, "No skill is counted in this project yet. Any used before its hooks were there are not in the table.\n")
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
	t.Run("finds a plugin's skills by the name the plugin gives itself", func(t *testing.T) {
		r := newRepo(t)
		r.write("plugin/.claude-plugin/plugin.json", `{"name":"poteto"}`)
		t.Setenv("FAKE_CLAUDE_ANSWER", here(r, `[{"id":"pstack@pstack-claude","version":"1.0.0","enabled":true,"installPath":"HERE/plugin"}]`))
		r.hook(r.dir, ran("poteto:deslop"))
		_, out := r.istack("parts")
		rows(t, out, map[string]string{"poteto": "on, version 1.0.0 " + today + " 1"})
	})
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
		line, hooks, preCommit, state string
	}{
		"ready":                      {"format: true", ".githooks", fixture(t, "pre-commit"), "on"},
		"not chosen":                 {"format: {{FORMAT}}", ".githooks", fixture(t, "pre-commit"), "off: the format: line is still a blank"},
		"in hooks git never runs":    {"format: true", "elsewhere", fixture(t, "pre-commit"), "off: git doesn't run the hooks in .githooks here"},
		"an older hook doesn't know": {"format: true", ".githooks", "#!/bin/sh\n", `off: .githooks/pre-commit doesn't run "istack format-staged"`},
	}
	for name, c := range formatters {
		t.Run("tells the state of a formatter "+name, func(t *testing.T) {
			r := newRepo(t)
			r.write("harness/checks", passing+c.line+"\n")
			r.write(".githooks/pre-commit", c.preCommit)
			r.git("config", "core.hooksPath", c.hooks)
			_, out := r.istack("parts")
			rows(t, out, map[string]string{"formatter": c.state + " never 0"})
		})
	}
	t.Run("tells whether Claude is reminded to save its work", func(t *testing.T) {
		r := newRepo(t)
		_, out := r.istack("parts")
		rows(t, out, map[string]string{"save reminder": "on never 0"})
		r.write(".claude/settings.json", strings.Replace(r.read(".claude/settings.json"), "istack unsaved", "true", 1))
		_, out = r.istack("parts")
		rows(t, out, map[string]string{"save reminder": `off: .claude/settings.json has no "istack unsaved" hook on SessionStart never 0`})
	})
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
		"an empty line":         {[]string{"Kind: "}, "- FAIL kind: say what this is"},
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

	// The kind decides which of the fix and feature rules hold, and the title still does too.
	for _, c := range []struct {
		kind, title      string
		isFix, isFeature bool
	}{
		{"feature", "New work", false, true},
		{"fix", "New work", true, false},
		{"feature, fix", "New work", true, true},
		{"other", "New work", false, false},
		{"other", "Fixes x", true, false},
		{"other", "feat(cart): x", false, true},
		{"other", "Feature: x", false, true},
		{"other", "features page", false, false},
		{"feature", "fix: x", true, true},
	} {
		t.Run("kind "+c.kind+" titled "+c.title, func(t *testing.T) {
			p := newProject(t)
			p.set("title", c.title)
			say(p, "Kind: "+c.kind)
			wantCode, want := cli.OK, []string{"- pass fix: not a bug fix", "- pass feature: not a feature"}
			if c.isFix {
				wantCode, want[0] = cli.Failed, "- FAIL fix: show that the test catches the bug"
			}
			if c.isFeature {
				wantCode, want[1] = cli.Failed, "- FAIL feature: add a test"
			}
			code, out := p.istack("check", "--pr", "7")
			expect(t, code, out, wantCode, want...)
		})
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

// The formatter of these tests appends a line that says it ran, and fails on a file that asks
// for it.
const tidy = `#!/bin/sh
grep -q break "$1" && { echo "cannot read this" >&2; exit 1; }
grep -q halfway "$1" && { echo tidied >> "$1"; echo "gave up" >&2; exit 1; }
grep -q tidied "$1" || echo tidied >> "$1"
`

// formatting is a project whose hooks run, with a formatter.
func formatting(t *testing.T) *repo {
	t.Helper()
	r := newRepo(t)
	r.write("harness/checks", passing+"format: sh tidy.sh\n")
	r.write("tidy.sh", tidy)
	r.write(".githooks/pre-commit", fixture(t, "pre-commit"))
	r.chmod(".githooks/pre-commit", 0o755)
	r.write("old.txt", "old\n")
	r.commit("a formatter")
	r.git("config", "core.hooksPath", ".githooks")
	return r
}

// say runs git with the hooks and returns what it and they printed.
func (r *repo) say(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// committed is a file as the newest commit holds it.
func (r *repo) committed(file string) string {
	r.t.Helper()
	return r.git("show", "HEAD:"+file)
}

func TestFormatStaged(t *testing.T) {
	clean := func(t *testing.T, r *repo) {
		t.Helper()
		if left := r.git("status", "--porcelain"); left != "" {
			t.Errorf("left after the commit:\n%s", left)
		}
	}
	t.Run("formats what is committed and names it", func(t *testing.T) {
		r := formatting(t)
		r.write("a.txt", "a\n")
		r.write("src/café menu [1].txt", "b\n")
		r.git("add", "--all")
		said := r.say(r.dir, "commit", "--quiet", "--message", "x")
		if !strings.Contains(said, "istack: formatted and staged: ") || !strings.Contains(said, "a.txt") || !strings.Contains(said, "menu [1].txt") {
			t.Errorf("said %s", said)
		}
		for _, file := range []string{"a.txt", "src/café menu [1].txt"} {
			if got := r.committed(file); !strings.HasSuffix(got, "tidied") {
				t.Errorf("%s was committed as %q", file, got)
			}
		}
		clean(t, r)
		if got := r.uses(); !slices.Equal(got, []string{r.dir + " formatter"}) {
			t.Errorf("uses %q", got)
		}
	})
	t.Run("formats what commit -a stages", func(t *testing.T) {
		r := formatting(t)
		r.write("old.txt", "new\n")
		r.say(r.dir, "commit", "--quiet", "--all", "--message", "x")
		if got := r.committed("old.txt"); got != "new\ntidied" {
			t.Errorf("committed %q", got)
		}
		clean(t, r)
	})
	t.Run("does nothing for a commit that names its files, and says so", func(t *testing.T) {
		r := formatting(t)
		r.write("old.txt", "new\n")
		said := r.say(r.dir, "commit", "--quiet", "--message", "x", "--", "old.txt")
		if !strings.Contains(said, "nothing was formatted, because this commit names its files") {
			t.Errorf("said %s", said)
		}
		if got := r.committed("old.txt"); got != "new" {
			t.Errorf("committed %q", got)
		}
		clean(t, r)
	})
	t.Run("formats in a worktree, with commit and commit -a", func(t *testing.T) {
		r := formatting(t)
		worktree := filepath.Join(t.TempDir(), "work tree")
		r.git("worktree", "add", "--quiet", worktree, "-b", "work")
		for _, args := range [][]string{{"commit", "--quiet", "--message", "x"}, {"commit", "--quiet", "--all", "--message", "y"}} {
			if err := os.WriteFile(filepath.Join(worktree, "old.txt"), []byte(args[len(args)-1]+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(args, "--all") {
				r.git("-C", worktree, "add", "old.txt")
			}
			r.say(worktree, args...)
			if got := r.git("-C", worktree, "show", "HEAD:old.txt"); got != args[len(args)-1]+"\ntidied" {
				t.Errorf("committed %q", got)
			}
			if left := r.git("-C", worktree, "status", "--porcelain"); left != "" {
				t.Errorf("left after the commit:\n%s", left)
			}
		}
		if got := r.uses(); !slices.Equal(got, []string{r.dir + " formatter", r.dir + " formatter"}) {
			t.Errorf("uses %q", got)
		}
		if left := r.git("status", "--porcelain"); left != "" {
			t.Errorf("the main checkout changed:\n%s", left)
		}
	})
	t.Run("leaves a partly staged file alone and names it", func(t *testing.T) {
		r := formatting(t)
		r.write("old.txt", "staged\n")
		r.git("add", "old.txt")
		r.write("old.txt", "staged\nnot yet\n")
		said := r.say(r.dir, "commit", "--quiet", "--message", "x")
		if !strings.Contains(said, "they have changes that aren't staged: old.txt") {
			t.Errorf("said %s", said)
		}
		if got, here := r.committed("old.txt"), r.read("old.txt"); got != "staged" || here != "staged\nnot yet\n" {
			t.Errorf("committed %q, the checkout has %q", got, here)
		}
	})
	t.Run("leaves a symlink and what it points to alone", func(t *testing.T) {
		r := formatting(t)
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.WriteFile(outside, []byte("outside\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, r.path("link")); err != nil {
			t.Fatal(err)
		}
		r.git("add", "link")
		r.say(r.dir, "commit", "--quiet", "--message", "x")
		if got, _ := os.ReadFile(outside); string(got) != "outside\n" {
			t.Errorf("the target holds %q", got)
		}
	})
	t.Run("a formatter that fails never stops the commit, and nothing of that file is staged", func(t *testing.T) {
		r := formatting(t)
		r.write("broken.txt", "break\n")
		r.write("half.txt", "halfway\n")
		r.write("fine.txt", "fine\n")
		r.git("add", "--all")
		said := r.say(r.dir, "commit", "--quiet", "--message", "x")
		for _, piece := range []string{
			"the formatter failed, so nothing was staged of: broken.txt, half.txt (cannot read this)",
			"formatted and staged: fine.txt",
		} {
			if !strings.Contains(said, piece) {
				t.Errorf("no %q in %s", piece, said)
			}
		}
		if got := r.committed("half.txt"); got != "halfway" {
			t.Errorf("committed %q", got)
		}
	})
	t.Run("says when harness/checks can't be read", func(t *testing.T) {
		r := formatting(t)
		r.write("harness/checks", "istack: 99\n")
		r.git("add", "--all")
		if said := r.say(r.dir, "commit", "--quiet", "--message", "x"); !strings.Contains(said, "nothing was formatted: ") {
			t.Errorf("said %s", said)
		}
	})
	t.Run("the formatter gets the locale the person has, not the hook's own", func(t *testing.T) {
		for _, locale := range []string{"", "en_US.UTF-8"} {
			t.Setenv("LC_ALL", locale)
			r := formatting(t)
			r.write("tidy.sh", `echo "locale:$LC_ALL" > "$1"`)
			r.write("a.txt", "a\n")
			r.git("add", "a.txt")
			r.say(r.dir, "commit", "--quiet", "--message", "x")
			if got := r.committed("a.txt"); got != "locale:"+locale {
				t.Errorf("the formatter saw %q", got)
			}
		}
	})
	t.Run("doesn't wait for a helper the formatter leaves running", func(t *testing.T) {
		r := formatting(t)
		r.write("tidy.sh", "sleep 20 &\necho tidied >> \"$1\"\n")
		r.write("a.txt", "a\n")
		r.git("add", "a.txt")
		start := time.Now()
		r.say(r.dir, "commit", "--quiet", "--message", "x")
		if took := time.Since(start); took > 15*time.Second {
			t.Errorf("the commit took %v", took)
		}
		if got := r.committed("a.txt"); got != "a\ntidied" {
			t.Errorf("committed %q", got)
		}
	})
	for name, checks := range map[string]string{
		"no format line":      passing,
		"a blank format line": passing + "format: {{FORMAT_COMMAND}}\n",
	} {
		t.Run("does nothing with "+name, func(t *testing.T) {
			r := formatting(t)
			r.write("harness/checks", checks)
			r.write("a.txt", "a\n")
			r.git("add", "--all")
			if said := r.say(r.dir, "commit", "--quiet", "--message", "x"); said != "" {
				t.Errorf("said %s", said)
			}
			if got := r.committed("a.txt"); got != "a" || r.uses() != nil {
				t.Errorf("committed %q, uses %q", got, r.uses())
			}
		})
	}
	t.Run("concluding a merge formats only what differs from both sides", func(t *testing.T) {
		r := formatting(t)
		r.git("config", "core.hooksPath", "none")
		r.git("checkout", "--quiet", "-b", "other")
		r.write("old.txt", "theirs\n")
		r.write("theirs.txt", "theirs\n")
		r.commit("theirs")
		r.git("checkout", "--quiet", "main")
		r.write("old.txt", "ours\n")
		r.commit("ours")
		cmd := exec.Command("git", "merge", "--quiet", "other")
		cmd.Dir = r.dir
		if err := cmd.Run(); err == nil {
			t.Fatal("no conflict to settle")
		}
		r.git("config", "core.hooksPath", ".githooks")
		r.write("old.txt", "both\n")
		r.git("add", "old.txt")
		r.say(r.dir, "commit", "--quiet", "--no-edit")
		if got := r.committed("old.txt"); got != "both\ntidied" {
			t.Errorf("the settled file was committed as %q", got)
		}
		if got := r.committed("theirs.txt"); got != "theirs" {
			t.Errorf("their file was committed as %q", got)
		}
		clean(t, r)
	})
	t.Run("the hook says when istack is not there, and the commit goes through", func(t *testing.T) {
		r := formatting(t)
		r.write("a.txt", "a\n")
		r.git("add", "a.txt")
		path := "/usr/bin" + string(os.PathListSeparator) + "/bin"
		t.Setenv("PATH", path)
		said := r.say(r.dir, "commit", "--quiet", "--message", "x")
		if !strings.Contains(said, "istack is not on the PATH, so nothing was formatted.") {
			t.Errorf("said %s", said)
		}
		if got := r.committed("a.txt"); got != "a" {
			t.Errorf("committed %q", got)
		}
	})
	t.Run("an istack that doesn't know the command doesn't stop a commit", func(t *testing.T) {
		r := formatting(t)
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "istack"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		r.write("a.txt", "a\n")
		r.git("add", "a.txt")
		r.say(r.dir, "commit", "--quiet", "--message", "x")
	})
}

func TestDoctorLevel3(t *testing.T) {
	healthy := func(t *testing.T, format string) *request {
		t.Helper()
		p := newRequest(t)
		p.write("harness/checks", level3+format)
		p.git("config", "core.hooksPath", ".githooks")
		return p
	}
	const format = "format: gofmt -w\n"
	t.Run("passes a project whose guards all work, and counts no use", func(t *testing.T) {
		p := healthy(t, format)
		code, out := p.istack("doctor")
		expect(t, code, out, cli.OK, "23 guards tried, 0 problems\n")
		if got := p.uses(); got != nil {
			t.Errorf("uses %q", got)
		}
	})
	edit := func(p *request, file, from, to string) {
		p.t.Helper()
		text := p.read(file)
		if !strings.Contains(text, from) {
			p.t.Fatalf("%s has no %q", file, from)
		}
		p.write(file, strings.Replace(text, from, to, 1))
	}
	t.Run("passes a hook whose own step fails before the formatting", func(t *testing.T) {
		p := healthy(t, format)
		edit(p, ".githooks/pre-commit", "# What is committed", "test -f package.json || exit 1\n# What is committed")
		code, out := p.istack("doctor")
		expect(t, code, out, cli.OK, "23 guards tried, 0 problems\n")
	})
	for _, matcher := range []string{".*", "^Skill$", "Edit|Skill"} {
		t.Run("takes the matcher "+matcher, func(t *testing.T) {
			p := healthy(t, format)
			edit(p, ".claude/settings.json", `"matcher": "Skill"`, `"matcher": "`+matcher+`"`)
			code, out := p.istack("doctor")
			expect(t, code, out, cli.OK, "0 problems")
		})
	}
	for name, line := range map[string]string{"no format line": "", "a blank one": "format: {{FORMAT_COMMAND}}\n"} {
		t.Run("tries no formatter with "+name, func(t *testing.T) {
			code, out := healthy(t, line).istack("doctor")
			expect(t, code, out, cli.OK, "22 guards tried, 0 problems\n")
		})
	}
	cases := map[string]struct {
		damage func(p *request)
		want   string
	}{
		"a hook that doesn't format": {
			func(p *request) { edit(p, ".githooks/pre-commit", "istack format-staged ||", "true ||") },
			"problem  .githooks/pre-commit: doesn't format what is staged",
		},
		"no hook for the skills Claude runs": {
			func(p *request) { edit(p, ".claude/settings.json", `"matcher": "Skill"`, `"matcher": "Bash"`) },
			`no "istack skill-used" hook on PostToolUse (matcher Skill), so`,
		},
		"no hook for typed commands": {
			func(p *request) { edit(p, ".claude/settings.json", "istack skill-used || true", "true") },
			`no "istack skill-used" hook on UserPromptExpansion, so`,
		},
		"a hook for only some typed commands": {
			func(p *request) {
				edit(p, ".claude/settings.json", `"UserPromptExpansion": [
      {`, `"UserPromptExpansion": [
      { "matcher": "ship",`)
			},
			`hook on UserPromptExpansion, so`,
		},
	}
	for name, c := range cases {
		t.Run("fails on "+name, func(t *testing.T) {
			p := healthy(t, format)
			c.damage(p)
			code, out := p.istack("doctor")
			expect(t, code, out, cli.Failed, c.want, "23 guards tried, 1 problems\n")
		})
	}
	t.Run("level 2 tries neither", func(t *testing.T) {
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		p.write(".claude/settings.json", strings.ReplaceAll(p.read(".claude/settings.json"), "skill-used", "version"))
		p.write("harness/checks", level2+format)
		code, out := p.istack("doctor")
		expect(t, code, out, cli.OK, "21 guards tried, 0 problems\n")
	})
}
