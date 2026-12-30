package cli_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/events"
)

const level4 = "istack: 4\ncheck lint: true\ncheck test: true\ntests: tests\n"

// grilling is what Claude Code tells the hook when Claude ran a skill with arguments.
func grilling(skill, args string) string {
	event, _ := json.Marshal(map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Skill",
		"tool_input": map[string]string{"skill": skill, "args": args},
	})
	return string(event)
}

func spec(status string) string { return "# Cart\nStatus: " + status + "\n\nA cart.\n" }

func TestSpecRule(t *testing.T) {
	const cart = "docs/specs/cart.md"
	const never = "- FAIL spec: " + cart + ": no run of the grilling skill on this machine named it."
	// A level 4 project whose main already has a draft and a built spec. The pull request
	// changes only docs/ until a test does more.
	newProject := func(t *testing.T) *request {
		t.Helper()
		p := newRequest(t)
		p.git("checkout", "--quiet", "main")
		p.write("harness/checks", level4)
		p.write("docs/specs/idea.md", spec("draft"))
		p.write("docs/specs/old.md", spec("built"))
		p.write("docs/specs/approved.md", spec("approved by the owner"))
		p.commit("level 4")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "-B", "work")
		p.set("body", "")
		return p
	}
	check := func(t *testing.T, p *request, wantCode int, pieces ...string) string {
		t.Helper()
		p.git("push", "--quiet", "--force", "origin", "work")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, wantCode, pieces...)
		return out
	}

	for _, status := range []string{"grilled", "built", "a word of its own"} {
		t.Run("a new spec has to be grilled: "+status, func(t *testing.T) {
			p := newProject(t)
			p.write(cart, spec(status))
			p.commit("spec")
			check(t, p, cli.Failed, never)
			p.hook(p.dir, grilling("grilling", "Grill "+cart+", both sides"))
			check(t, p, cli.OK, "- pass spec: grilled: "+cart+" on "+time.Now().Format(dateLayout))
		})
	}
	t.Run("a run a person typed counts", func(t *testing.T) {
		p := newProject(t)
		p.write(cart, spec("grilled"))
		p.commit("spec")
		p.hook(p.dir, `{"hook_event_name":"UserPromptExpansion","expansion_type":"slash_command","command_name":"grill-me","command_args":"@`+cart+`"}`)
		check(t, p, cli.OK, "- pass spec: grilled: "+cart)
	})
	t.Run("a run that named no spec, or in a shape nobody knows, is counted but proves nothing", func(t *testing.T) {
		p := newProject(t)
		p.write(cart, spec("grilled"))
		p.commit("spec")
		p.hook(p.dir, ran("grilling"))
		p.hook(p.dir, `{"hook_event_name":"PostToolUse","tool_name":"Skill","tool_input":{"skill":"grilling","args":["`+cart+`"]}}`)
		if got := len(p.uses()); got != 2 {
			t.Errorf("%d uses, want 2", got)
		}
		check(t, p, cli.Failed, never)
	})
	t.Run("a run in another project doesn't count", func(t *testing.T) {
		p := newProject(t)
		p.write(cart, spec("grilled"))
		p.commit("spec")
		other := t.TempDir()
		p.git("clone", "--quiet", ".", other)
		p.hook(other, grilling("grilling", cart))
		check(t, p, cli.Failed, never)
	})

	t.Run("a draft may wait, alone in docs/", func(t *testing.T) {
		p := newProject(t)
		p.write(cart, spec("draft"))
		p.commit("spec")
		check(t, p, cli.OK, "- pass spec: no spec to grill yet")
	})
	for _, file := range []string{cart, "docs/specs/idea.md"} {
		t.Run("a draft that comes with code has to be grilled: "+file, func(t *testing.T) {
			p := newProject(t)
			p.write(file, spec("draft")+"More.\n")
			p.write("src/code.txt", "cart\n")
			p.commit("spec and code")
			p.set("body", "Kind: other\n## Review\nNo findings\n")
			check(t, p, cli.Failed, "- FAIL spec: "+file+": no run")
			p.hook(p.dir, grilling("grilling", file))
			check(t, p, cli.OK, "- pass spec: grilled: "+file)
		})
	}
	t.Run("a draft on main has to be grilled when it stops being one", func(t *testing.T) {
		p := newProject(t)
		p.write("docs/specs/idea.md", spec("grilled"))
		p.commit("spec")
		check(t, p, cli.Failed, "- FAIL spec: docs/specs/idea.md: no run")
	})
	for _, file := range []string{"docs/specs/old.md", "docs/specs/approved.md"} {
		t.Run("a spec that was past draft on main is left alone: "+file, func(t *testing.T) {
			p := newProject(t)
			p.write(file, spec("tested live (1 Jan 2026)")+"More.\n")
			p.write("src/code.txt", "old\n")
			p.commit("work")
			p.set("body", "Kind: other\n## Review\nNo findings\n")
			check(t, p, cli.OK, "- pass spec: settled on main before this change: docs/specs/")
		})
	}
	t.Run("a spec that only moved is left alone, and one that was a draft keeps its run", func(t *testing.T) {
		p := newProject(t)
		p.git("mv", "docs/specs/old.md", "docs/specs/older.md")
		p.commit("move")
		check(t, p, cli.OK, "- pass spec: settled on main before this change: docs/specs/older.md")
		p.git("mv", "docs/specs/idea.md", cart)
		p.write(cart, spec("grilled"))
		p.commit("move and grill")
		check(t, p, cli.Failed, never)
		p.hook(p.dir, grilling("grilling", "docs/specs/idea.md"))
		check(t, p, cli.OK, "- pass spec: grilled: "+cart)
	})
	t.Run("a new spec that looks like the one it replaces is new", func(t *testing.T) {
		p := newProject(t)
		p.git("checkout", "--quiet", "main")
		p.write("docs/specs/old.md", spec("built")+strings.Repeat("The same rule.\n", 20)+strings.Repeat("The old way.\n", 9))
		p.commit("long")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "-B", "work")
		p.remove("docs/specs/old.md")
		p.write(cart, spec("grilled")+strings.Repeat("The same rule.\n", 20)+strings.Repeat("A new way.\n", 9))
		p.commit("replace")
		p.hook(p.dir, grilling("grilling", "docs/specs/old.md"))
		check(t, p, cli.Failed, never)
	})
	t.Run("a settled spec that moves and gets a new status is left alone", func(t *testing.T) {
		p := newProject(t)
		p.git("checkout", "--quiet", "main")
		p.write("docs/specs/old.md", spec("built")+strings.Repeat("The same rule.\n", 8))
		p.commit("long")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "-B", "work")
		p.git("mv", "docs/specs/old.md", cart)
		p.write(cart, spec("tested live (1 Jan 2027)")+strings.Repeat("The same rule.\n", 8))
		p.commit("move")
		check(t, p, cli.OK, "- pass spec: settled on main before this change: "+cart)
	})
	t.Run("a draft can't leave the folder to be built on", func(t *testing.T) {
		p := newProject(t)
		p.write("docs/research/README.md", "# Research\n")
		p.git("mv", "docs/specs/idea.md", "docs/research/idea.md")
		p.commit("move")
		check(t, p, cli.Failed, `- FAIL spec: docs/research/idea.md: has a spec's "Status:" line`)
	})
	t.Run("a deleted spec and the folder's README ask for nothing", func(t *testing.T) {
		p := newProject(t)
		p.remove("docs/specs/old.md")
		p.write("docs/specs/README.md", spec("draft"))
		p.commit("x")
		check(t, p, cli.OK, "- pass spec: no spec to grill yet")
	})

	for _, status := range []string{"**draft, not ready for approval.** More to come", "building"} {
		t.Run("a spec can't live elsewhere in docs/: "+status, func(t *testing.T) {
			p := newProject(t)
			p.write("docs/research/06-plan.md", "# Plan\n\nChecked: 1 Jan 2026\n\nStatus: "+status+"\n")
			p.commit("research")
			check(t, p, cli.Failed, `- FAIL spec: docs/research/06-plan.md: has a spec's "Status:" line but isn't in docs/specs/. Move it there`)
		})
	}
	t.Run("a runbook that was tried is no spec", func(t *testing.T) {
		p := newProject(t)
		p.write("docs/runbooks/x.md", "# Run\nStatus: tested live (1 Jan 2026)\n")
		p.commit("page")
		check(t, p, cli.OK, "- pass spec: no spec to grill yet")
	})
	t.Run("a page that was like that on main is left alone", func(t *testing.T) {
		p := newProject(t)
		p.git("checkout", "--quiet", "main")
		p.write("docs/research/plan.md", spec("draft"))
		p.commit("plan")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "-B", "work")
		p.write("docs/research/plan.md", spec("draft")+"More.\n")
		p.commit("more")
		check(t, p, cli.OK, "- pass spec: no spec to grill yet")
	})
	t.Run("moved into docs/specs/, a research page is a new spec", func(t *testing.T) {
		p := newProject(t)
		p.git("checkout", "--quiet", "main")
		p.write("docs/research/plan.md", spec("grilled"))
		p.commit("plan")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "-B", "work")
		p.git("mv", "docs/research/plan.md", cart)
		p.commit("move")
		check(t, p, cli.Failed, never)
	})

	t.Run("a reason in the pull request is the one way out, and it names what it excuses", func(t *testing.T) {
		p := newProject(t)
		p.write(cart, spec("grilled"))
		p.write("docs/specs/shop.md", spec("built"))
		p.commit("specs")
		p.set("body", "No grilling run: <where it ran, or why not>\n")
		check(t, p, cli.Failed, never, "docs/specs/shop.md: no run")
		p.hook(p.dir, grilling("grilling", cart))
		p.set("body", "No grilling run: it ran in a cloud session on 1 Jan\n")
		out := check(t, p, cli.OK, "- pass spec: grilled: "+cart, "; explained in the PR body: docs/specs/shop.md\n")
		if strings.Contains(out, "PR body: "+cart) {
			t.Errorf("the grilled spec is excused too:\n%s", out)
		}
	})
	t.Run("merge holds the pull request to it", func(t *testing.T) {
		p := newProject(t)
		p.write(cart, spec("grilled"))
		p.commit("spec")
		p.git("push", "--quiet", "--force", "origin", "work")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "Not merged:", "- spec: "+cart)
		p.hook(p.dir, grilling("grilling", cart))
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7 into main")
		if _, body := p.saved(); !strings.Contains(body, "- pass spec: grilled: "+cart) {
			t.Errorf("the pull request doesn't say when:\n%s", body)
		}
	})
	t.Run("level 3 asks for none of it", func(t *testing.T) {
		p := newProject(t)
		p.git("checkout", "--quiet", "main")
		p.write("harness/checks", level3)
		p.commit("level 3")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "-B", "work")
		p.write(cart, spec("grilled"))
		p.commit("spec")
		if out := check(t, p, cli.OK); strings.Contains(out, " spec:") {
			t.Errorf("level 3 holds the spec rule:\n%s", out)
		}
	})
}

func TestPartsNamesGrilledSpecs(t *testing.T) {
	r := newRepo(t)
	today := time.Now().Format(dateLayout)
	r.write(".claude/skills/grilling/SKILL.md", "x")
	r.hook(r.dir, grilling("grilling", "docs/specs/shop.md docs/specs/cart.md docs/specs/cart.md"))
	r.hook(r.dir, grilling("grilling", "docs/specs/cart.md"))
	r.hook(r.dir, grilling("grilling", "the roadmap"))
	r.hook(r.dir, grilling("grill-me", "docs/specs/cart.md"))
	_, out := r.istack("parts")
	want := "grilling " + "on " + today + " 3\ndocs/specs/cart.md " + today + " 2\ndocs/specs/shop.md " + today + " 1\n"
	var lines []string
	for line := range strings.Lines(out) {
		lines = append(lines, strings.Join(strings.Fields(line), " "))
	}
	if got := strings.Join(lines, "\n"); !strings.Contains(got, want) {
		t.Errorf("no rows\n%s\nin\n%s", want, out)
	}
	if !strings.Contains(out, "\ngrill-me") {
		t.Errorf("no row for grill-me:\n%s", out)
	}
}

func TestGrillingCountsForTheSpecItNamed(t *testing.T) {
	const cart = "docs/specs/cart.md"
	app, other := newRepo(t), newRepo(t)
	t.Setenv("HOME", filepath.Dir(other.dir))
	spaced := filepath.Join(filepath.Dir(app.dir), "my app")
	if err := os.Rename(app.dir, spaced); err != nil {
		t.Fatal(err)
	}
	app.dir = spaced
	app.write("apps/web/docs/specs/cart.md", "x")
	app.commit("app")
	worktree := filepath.Join(t.TempDir(), "work")
	app.git("worktree", "add", "--quiet", worktree, "-b", "work")
	mine := func(specs ...string) map[string][]string { return map[string][]string{app.dir: specs} }
	for _, c := range []struct {
		skill, asked string
		want         map[string][]string
	}{
		{"grilling", cart, mine(cart)},
		{"grill-me", "@" + cart, mine(cart)},
		{"skills:grilling", "./" + cart, mine(cart)},
		{"grilling", "Grill " + app.dir + "/" + cart + ", both sides", mine(cart)},
		{"grilling", "Grill " + worktree + "/" + cart, mine(cart)},
		{"grilling", "~/" + filepath.Base(other.dir) + "/" + cart, map[string][]string{other.dir: {cart}}},
		{"grilling", "/Users/me/deleted/" + cart, mine()},
		{"grilling", "https://github.com/me/other/blob/main/" + cart, mine()},
		{"grilling", "the spec `" + cart + "`.", mine(cart)},
		{"grilling", "Is it in **" + cart + "**?", mine(cart)},
		{"grilling", "(" + cart + "#edge-cases)", mine(cart)},
		{"grilling", "docs/specs/shop.md\n" + cart + " docs/specs/shop.md", mine("docs/specs/shop.md", cart)},
		{"grilling", "docs/specs/კალათა.md", mine("docs/specs/კალათა.md")},
		{"grilling", other.dir + "/" + cart, map[string][]string{other.dir: {cart}}},
		{"grilling", other.dir + "/" + cart + " and docs/specs/shop.md", map[string][]string{other.dir: {cart}, app.dir: {"docs/specs/shop.md"}}},
		{"grilling", "apps/web/" + cart, mine()},
		{"grilling", "all of docs/specs/ and docs/research/cart.md", mine()},
		{"grilling", "apps/mobile/" + cart, mine()},
		{"grilling", "", mine()},
		{"code-review", cart, mine()},
		{"my-grilling", cart, mine()},
	} {
		app.log = events.Log{Path: filepath.Join(t.TempDir(), "events.jsonl")}
		app.hook(app.dir, grilling(c.skill, c.asked))
		uses, err := app.log.Uses()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]string{}
		for _, u := range uses {
			if u.Part != c.skill {
				t.Errorf("%q counted as %q", c.skill, u.Part)
			}
			got[u.Project] = append(got[u.Project], u.Specs...)
		}
		if !maps.EqualFunc(got, c.want, slices.Equal) || len(uses) != len(c.want) {
			t.Errorf("%s %q counted for %q, want %q", c.skill, c.asked, got, c.want)
		}
	}
}

func TestGrillingFromASubfolder(t *testing.T) {
	r := newRepo(t)
	r.write("apps/web/x", "x")
	r.hook(filepath.Join(r.dir, "apps/web"), grilling("grilling", "docs/specs/cart.md"))
	uses, err := r.log.Uses()
	if err != nil || len(uses) != 1 || uses[0].Project != r.dir || !slices.Equal(uses[0].Specs, []string{"docs/specs/cart.md"}) {
		t.Errorf("%v, %v", uses, err)
	}
}
