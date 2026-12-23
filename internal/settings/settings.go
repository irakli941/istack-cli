// Package settings reads a project's Claude Code settings, for the parts of istack that live in
// them.
package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Path is where the file lives, from the root of the project.
const Path = ".claude/settings.json"

// Settings is what istack looks at in the file.
type Settings struct {
	// A value is true, false, or something newer than this istack.
	Plugins     map[string]any `json:"enabledPlugins"`
	Permissions struct {
		Deny []string `json:"deny"`
	} `json:"permissions"`
	Hooks map[string][]struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	} `json:"hooks"`
}

// Load reads the settings of the project at root. A file that can't be read is an
// *fs.PathError.
func Load(root string) (Settings, error) {
	var s Settings
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(Path)))
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(data, &s)
}

// Matchers returns the matcher of each hook on event that runs command.
func (s Settings) Matchers(event, command string) []string {
	var matchers []string
	for _, group := range s.Hooks[event] {
		for _, hook := range group.Hooks {
			if strings.Contains(hook.Command, command) {
				matchers = append(matchers, group.Matcher)
				break
			}
		}
	}
	return matchers
}

// Uncounted lists the hooks that are missing for every skill use to be counted: one for the
// skills Claude runs, one for the commands a person types.
func (s Settings) Uncounted() []string {
	const counts = "istack skill-used"
	everything := func(matcher string) bool { return slices.Contains([]string{"", "*", ".*"}, matcher) }
	skills := func(matcher string) bool {
		matches, _ := regexp.MatchString("^(?:"+matcher+")$", "Skill")
		return matches || everything(matcher)
	}
	var missing []string
	if !slices.ContainsFunc(s.Matchers("PostToolUse", counts), skills) {
		missing = append(missing, "PostToolUse (matcher Skill)")
	}
	if !slices.ContainsFunc(s.Matchers("UserPromptExpansion", counts), everything) {
		missing = append(missing, "UserPromptExpansion")
	}
	return missing
}

// Forgetful lists the hooks that are missing for Claude to be told about work it didn't save: one
// that sees what was there before the session, one for each time Claude stops.
func (s Settings) Forgetful() []string {
	var missing []string
	for _, event := range []string{"SessionStart", "Stop"} {
		if len(s.Matchers(event, "istack unsaved")) == 0 {
			missing = append(missing, event)
		}
	}
	return missing
}
