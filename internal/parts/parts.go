// Package parts shows which parts of istack and which skills a project has, and when each was
// last used, so that one nobody uses can be seen.
package parts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/doctor"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/settings"
)

const date = "2 Jan 2006"

// The parts of istack that record their own use, in the order of the table.
const (
	Check     = "istack check"
	Merge     = "istack merge"
	Prove     = "istack prove"
	Formatter = "formatter"
	Reminder  = "save reminder"
)

// Claude Code has these without a plugin or a file.
var builtIn = []string{"code-review", "security-review"}

type tally struct {
	last  time.Time
	times int
}

func (t tally) plus(other tally) tally {
	if other.last.After(t.last) {
		t.last = other.last
	}
	t.times += other.times
	return t
}

// table is the rows as they are written, and the uses no row has shown yet.
type table struct {
	out   io.Writer
	uses  map[string]tally
	specs map[string]map[string]tally // the specs each grilling skill was asked about
}

func (t table) row(name, state string, used tally) {
	last := "never"
	if used.times > 0 {
		last = used.last.Local().Format(date)
	}
	fmt.Fprintf(t.out, "%s\t%s\t%s\t%d\n", name, state, last, used.times)
	specs := t.specs[strings.TrimSpace(name)]
	for _, spec := range slices.Sorted(maps.Keys(specs)) {
		t.row("  "+spec, "", specs[spec])
	}
}

// take returns the uses of one part and leaves them out of what comes after.
func (t table) take(part string) tally {
	used := t.uses[part]
	delete(t.uses, part)
	return used
}

// Show prints the table for the project at root.
func Show(ctx context.Context, root string, cfg config.Config, log events.Log, out io.Writer) error {
	project, err := git.Main(ctx, root)
	if err != nil {
		return err
	}
	// A project without settings has no plugins and no hooks.
	s, err := settings.Load(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", settings.Path, err)
	}
	recorded, err := log.Uses()
	if err != nil {
		return err
	}
	// istack's own are set aside first, so none of them is listed as a skill.
	own := []string{Check, Merge, Prove, Formatter, Reminder}
	var since, firstSkill time.Time
	uses, specs := map[string]tally{}, map[string]map[string]tally{}
	for _, u := range recorded {
		if since.IsZero() || u.Time.Before(since) {
			since = u.Time
		}
		if u.Project != project {
			continue
		}
		uses[u.Part] = uses[u.Part].plus(tally{u.Time, 1})
		for _, spec := range u.Specs {
			if specs[u.Part] == nil {
				specs[u.Part] = map[string]tally{}
			}
			specs[u.Part][spec] = specs[u.Part][spec].plus(tally{u.Time, 1})
		}
		if !slices.Contains(own, u.Part) && (firstSkill.IsZero() || u.Time.Before(firstSkill)) {
			firstSkill = u.Time
		}
	}

	columns := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	t := table{columns, uses, specs}
	fmt.Fprintln(columns, "PART\tSTATE\tLAST USED\tTIMES")
	ownUses := make([]tally, len(own))
	for i, part := range own {
		ownUses[i] = t.take(part)
	}
	t.plugins(ctx, s, root, project)
	t.skills(root)
	for _, part := range slices.Sorted(maps.Keys(t.uses)) {
		t.row(part, "", t.take(part))
	}
	for i, part := range own {
		state := "on"
		switch part {
		case Formatter:
			state = formatter(ctx, root, cfg)
		case Reminder:
			if missing := s.Forgetful(); len(missing) > 0 {
				state = fmt.Sprintf("off: %s has no \"istack unsaved\" hook on %s", settings.Path, strings.Join(missing, " and "))
			}
		}
		t.row(part, state, ownUses[i])
	}
	if err := columns.Flush(); err != nil {
		return err
	}

	if missing := s.Uncounted(); len(missing) > 0 {
		fmt.Fprintf(out, "\nNot every skill is counted: %s has no \"istack skill-used\" hook on %s.\n", settings.Path, strings.Join(missing, " and "))
	}
	if since.IsZero() {
		fmt.Fprintln(out, "\nNothing is counted on this machine yet.")
		return nil
	}
	fmt.Fprintf(out, "\nCounted on this machine since %s.\n", since.Local().Format(date))
	// A project gets the hooks later than the program, often in the middle of a session, so a
	// skill can have run and still say "never".
	if firstSkill.IsZero() {
		fmt.Fprintln(out, "No skill is counted in this project yet. Any used before its hooks were there are not in the table.")
	} else {
		fmt.Fprintf(out, "The first skill counted in this project ran on %s. Any before that are not in the table.\n", firstSkill.Local().Format(date+" at 15:04"))
	}
	fmt.Fprintln(out, "A skill counts when Claude calls it or you type it, not when Claude opens its file or runs its script.")
	return nil
}

// plugins writes a row for each plugin the settings switch on, and under it the skills of that
// plugin that were used.
func (t table) plugins(ctx context.Context, s settings.Settings, root, project string) {
	var ids []string
	for id, on := range s.Plugins {
		if on == true {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	slices.Sort(ids)
	installed, known := installedPlugins(ctx, root)
	for _, id := range ids {
		here := slices.DeleteFunc(slices.Clone(installed), func(p plugin) bool {
			return p.ID != id || p.ProjectPath != "" && !sameFolder(p.ProjectPath, root) && !sameFolder(p.ProjectPath, project)
		})
		name := pluginName(id, here)
		var skills []string
		var all tally
		for _, part := range slices.Sorted(maps.Keys(t.uses)) {
			if strings.HasPrefix(part, name+":") {
				skills = append(skills, part)
				all = all.plus(t.uses[part])
			}
		}
		state := "on, version unknown"
		if known {
			state = pluginState(here)
		}
		t.row(name, state, all.plus(t.take(name)))
		for _, part := range skills {
			t.row("  "+part, "", t.take(part))
		}
	}
}

type plugin struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	ProjectPath string `json:"projectPath"` // empty when it is installed for every project
	InstallPath string `json:"installPath"`
	Enabled     bool   `json:"enabled"`
}

// installedPlugins asks Claude Code what this machine has. It reports false when it can't tell.
func installedPlugins(ctx context.Context, root string) ([]plugin, bool) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", "plugin", "list", "--json")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, false
	}
	var plugins []plugin
	return plugins, json.Unmarshal(out, &plugins) == nil
}

// pluginName is what Claude Code puts before the names of a plugin's skills. The plugin says it
// itself, and it can differ from the name a marketplace lists it under.
func pluginName(id string, installed []plugin) string {
	for _, p := range installed {
		var manifest struct {
			Name string `json:"name"`
		}
		data, err := os.ReadFile(filepath.Join(p.InstallPath, ".claude-plugin", "plugin.json"))
		if err == nil && json.Unmarshal(data, &manifest) == nil && manifest.Name != "" {
			return manifest.Name
		}
	}
	name, _, _ := strings.Cut(id, "@")
	return name
}

// pluginState tells whether a plugin is on, from where it is installed for this project.
func pluginState(installed []plugin) string {
	var versions []string
	for _, p := range installed {
		if p.Enabled {
			versions = append(versions, p.Version)
		}
	}
	slices.Sort(versions)
	versions = slices.Compact(versions)
	switch {
	case len(installed) == 0:
		return "off: not installed on this machine"
	case len(versions) == 0:
		return "off: disabled"
	case len(versions) == 1:
		return "on, version " + versions[0]
	}
	// Which one a session loads is not certain.
	return "on, versions " + strings.Join(versions, " and ")
}

func sameFolder(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// skills writes a row for each skill the project carries and each one Claude Code builds in.
func (t table) skills(root string) {
	folder := filepath.Join(root, ".claude", "skills")
	entries, _ := os.ReadDir(folder) // A project may have none.
	var own []string
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(folder, e.Name(), "SKILL.md")); err == nil {
			own = append(own, e.Name())
			t.row(e.Name(), "on", t.take(e.Name()))
		}
	}
	for _, name := range builtIn {
		if !slices.Contains(own, name) {
			t.row("/"+name, "on", t.take(name))
		}
	}
}

func formatter(ctx context.Context, root string, cfg config.Config) string {
	switch {
	case cfg.Format == "":
		return "off: no format: line in " + config.Path
	case len(config.Blanks(cfg.Format)) > 0:
		return "off: the format: line is still a blank"
	case doctor.HooksOn(ctx, root) != nil:
		return "off: git doesn't run the hooks in .githooks here"
	case !doctor.HookFormats(root):
		return "off: .githooks/pre-commit doesn't run \"istack format-staged\""
	}
	return "on"
}
