package events

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Use is one time a part of istack was used. Uses have a file of their own: checks fill the
// event log in a few days, and then "last used" would be lost.
type Use struct {
	Time    time.Time `json:"time"`
	Project string    `json:"project"` // the main checkout, so worktrees count for it
	Part    string    `json:"part"`    // a skill's name, or one such as "istack check"
}

// usesPath is the file beside the event log, or "" when nothing is logged.
func (l Log) usesPath() string {
	if l.Path == "" || l.Path == os.DevNull {
		return ""
	}
	return filepath.Join(filepath.Dir(l.Path), "uses.jsonl")
}

// Used records that project used part. Like Record, it reports nothing.
func (l Log) Used(project, part string) {
	if path := l.usesPath(); path != "" {
		appendLine(path, Use{now(), project, part})
	}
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
