package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
