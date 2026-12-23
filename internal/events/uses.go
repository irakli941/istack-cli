package events

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Use is one time a part of istack was used. Uses have a file of their own: checks fill the
// event log in a few days, and then "last used" would be lost.
type Use struct {
	Time    time.Time `json:"time"`
	Project string    `json:"project"`         // the main checkout, so worktrees count for it
	Part    string    `json:"part"`            // a skill's name, or one such as "istack check"
	Specs   []string  `json:"specs,omitempty"` // the specs a grilling was asked about
}

// specsIn returns the specs a text names, each once, as paths from the project's root.
func specsIn(text string) []string {
	var specs []string
	apart := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("\"'`()[]<>,;:#", r) }
	for _, word := range strings.FieldsFunc(text, apart) {
		_, name, found := strings.Cut(word, "docs/specs/")
		name = strings.TrimRight(name, ".!?*")
		if spec := "docs/specs/" + name; found && strings.HasSuffix(name, ".md") && !slices.Contains(specs, spec) {
			specs = append(specs, spec)
		}
	}
	return specs
}

// grills reports whether part is a skill that argues with a plan, a plugin's own included.
func grills(part string) bool {
	return slices.Contains([]string{"grilling", "grill-me"}, part[strings.LastIndex(part, ":")+1:])
}

// LastGrilling returns when a grilling in project last named one of paths.
func LastGrilling(uses []Use, project string, paths ...string) (last time.Time, found bool) {
	for _, u := range uses {
		if u.Project == project && slices.ContainsFunc(u.Specs, func(spec string) bool { return slices.Contains(paths, spec) }) && !u.Time.Before(last) {
			last, found = u.Time, true
		}
	}
	return last, found
}

// usesPath is the file beside the event log, or "" when nothing is logged.
func (l Log) usesPath() string {
	if l.Path == "" || l.Path == os.DevNull {
		return ""
	}
	return filepath.Join(filepath.Dir(l.Path), "uses.jsonl")
}

// Used records that project used part. Like Record, it reports nothing. Of what a skill was
// asked it keeps only the specs a grilling names.
func (l Log) Used(project, part, asked string) {
	path := l.usesPath()
	if path == "" {
		return
	}
	u := Use{Time: now(), Project: project, Part: part}
	if grills(part) {
		u.Specs = specsIn(asked)
	}
	appendLine(path, u)
}

// Uses returns every use the machine still has, of every project, oldest file first. A line
// that can't be read is left out.
func (l Log) Uses() ([]Use, error) {
	path := l.usesPath()
	if path == "" {
		return nil, nil
	}
	var uses []Use
	for _, file := range []string{path + ".1", path} {
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for line := range bytes.Lines(data) {
			var u Use
			if json.Unmarshal(line, &u) == nil && u.Part != "" {
				uses = append(uses, u)
			}
		}
	}
	return uses, nil
}
