// Package unsaved finds the work of a Claude Code session that is only on this machine: files
// nobody committed and commits nobody pushed. A hook asks it each time Claude stops, and Claude is
// told once about each file and commit.
package unsaved

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/git"
)

// Hook is what Claude Code sends when a session starts and each time Claude stops.
type Hook struct {
	Event      string `json:"hook_event_name"`
	Session    string `json:"session_id"`
	Transcript string `json:"transcript_path"`
	Folder     string `json:"cwd"`
	Mode       string `json:"permission_mode"`
	Continuing bool   `json:"stop_hook_active"` // Claude is stopping again after a hook held it back
	Tasks      []struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	} `json:"background_tasks"`
}

// memory is what istack keeps of one session between two hooks.
type memory struct {
	// What was unsaved before the session did anything: the state of each file by path, and each
	// commit with an empty state.
	Before map[string]string `json:"before"`
	// What Claude was told about and hasn't saved since.
	Told map[string]bool `json:"told"`
	// The checkouts Claude worked in, and how far each transcript is read to find them.
	Checkouts []string         `json:"checkouts"`
	Read      map[string]int64 `json:"read"`
}

// Sessions are forgotten after this long without a change.
const forget = 30 * 24 * time.Hour

var sessionID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Remind returns what to tell Claude, or "" when there is nothing to say. project is the folder
// the session was started in.
func Remind(ctx context.Context, project string, hook Hook) (string, error) {
	if !sessionID.MatchString(hook.Session) || hook.Event != "SessionStart" && hook.Event != "Stop" {
		return "", nil
	}
	// Without a remote there is nowhere to save to, and making one is the owner's choice.
	if remotes, err := git.Output(ctx, project, "remote"); err != nil || remotes == "" {
		return "", err
	}
	all, err := checkouts(ctx, project)
	if err != nil {
		return "", err
	}
	folder, err := git.Keep(ctx, project, "sessions")
	if err != nil {
		return "", err
	}
	path := filepath.Join(folder, hook.Session+".json")
	known, err := load(path)
	if errors.Is(err, fs.ErrNotExist) {
		// The session starts here, or its hooks arrived in the middle of it. What is unsaved now
		// is not its own, as far as anyone can tell.
		clean(folder)
		now, err := look(ctx, project, all, nil)
		if err != nil {
			return "", err
		}
		return "", memory{Before: now.states()}.save(path)
	}
	// A session that is resumed goes on from what it knew.
	if err != nil || hook.Event == "SessionStart" || hook.Mode == "plan" || hook.busy() {
		return "", err
	}

	known.follow(hook, all)
	own, others := known.split(ctx, all, project, hook.Folder)
	now, err := look(ctx, project, own, others)
	if err != nil {
		return "", err
	}
	states := now.states()
	// What was saved since can be told again when it changes again.
	maps.DeleteFunc(known.Told, func(key string, _ bool) bool { _, still := states[key]; return !still })
	fresh := map[string]bool{}
	for key, state := range states {
		if before, was := known.Before[key]; !known.Told[key] && (!was || before != state) {
			fresh[key] = true
		}
	}
	// One reminder at a time: Claude has just had one.
	if hook.Continuing || len(fresh) == 0 {
		return "", known.save(path)
	}
	text, err := now.message(ctx, project, fresh)
	if err != nil {
		return "", err
	}
	maps.Copy(known.Told, fresh)
	return text, known.save(path)
}

// busy reports whether Claude only waits for something it started and goes on afterwards. A shell
// command alone doesn't tell, because a dev server runs until the session ends. But "istack merge"
// pushes by itself, and "istack prove" puts files aside for a moment.
func (h Hook) busy() bool {
	for _, task := range h.Tasks {
		if task.Type != "shell" && task.Type != "monitor" || strings.Contains(task.Command, "istack ") {
			return true
		}
	}
	return false
}

func load(path string) (memory, error) {
	var m memory
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if m.Told == nil {
		m.Told = map[string]bool{}
	}
	if m.Read == nil {
		m.Read = map[string]int64{}
	}
	return m, err
}

func (m memory) save(path string) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	// Written beside it first, so a stopped run leaves the old one whole.
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// clean deletes what sessions of long ago left in folder.
func clean(folder string) {
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > forget {
			_ = os.Remove(filepath.Join(folder, e.Name()))
		}
	}
}

// split tells the session's own checkouts from those of others, who may be at work in them right
// now: its own are the ones it was started in, is in, or worked in.
func (m memory) split(ctx context.Context, all []checkout, folders ...string) (own, others []checkout) {
	mine := slices.Clone(m.Checkouts)
	for _, folder := range folders {
		if root, err := git.Toplevel(ctx, folder); err == nil {
			mine = append(mine, root)
		}
	}
	for _, c := range all {
		if slices.Contains(mine, c.path) {
			own = append(own, c)
		} else {
			others = append(others, c)
		}
	}
	return own, others
}

// message says what is unsaved and how to save it.
func (f found) message(ctx context.Context, dir string, fresh map[string]bool) (string, error) {
	var b strings.Builder
	b.WriteString("Some work of this session is only on this machine, and is lost if the machine breaks:\n")
	for _, c := range f.own {
		var names []string
		for _, file := range f.files[c.path] {
			if fresh[file.path] {
				names = append(names, file.name)
			}
		}
		if len(names) > 0 {
			fmt.Fprintf(&b, "- Not committed in %s, on %s: %s\n", c.path, c.on(), some(names))
		}
	}
	for _, ref := range f.refs {
		commits, err := unpushed(ctx, dir, ref.commit)
		if err != nil {
			return "", err
		}
		if n := len(slices.DeleteFunc(commits, func(c string) bool { return !fresh[c] })); n > 0 {
			fmt.Fprintf(&b, "- Not pushed: %d new %s on %s\n", n, plural(n, "commit"), ref.name)
		}
	}
	b.WriteString(`
Save it now, finished or not. It needs no pull request yet.
- Commit it to a branch and push that branch. Never push to main: when the work is on main, make a branch for it first.
- Leave out a file that isn't from your work in this session, and never commit a key or a password. A file that must stay on this machine goes in .gitignore.
- When git refuses the push because the branch on GitHub has moved on, push to a new branch name. Never force it.
If the person asked you not to commit or push, leave it as it is and say so in one line.
Then give your answer again in short, because your last message may be the only one that is read.`)
	return b.String(), nil
}

// some lists the first names and counts the rest.
func some(names []string) string {
	const most = 10
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
