// Package unsaved finds the work of a Claude Code session that is only on this machine: files
// nobody committed and commits nobody pushed. A hook asks it each time Claude stops, and Claude is
// told once about each file and commit.
package unsaved

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	// The files that were not committed before the session did anything, and the state of each.
	Before map[string]string `json:"before"`
	// The files Claude was told about and hasn't saved since.
	Told map[string]bool `json:"told"`
	// Commits there is nothing to say about, nor about any before them: from before the session,
	// pushed, or told.
	Seen []string `json:"seen"`
	// The checkouts Claude worked in, and how far each transcript is read to find them.
	Checkouts []string         `json:"checkouts"`
	Read      map[string]int64 `json:"read"`
	// The branches Claude made with a worktree. They stay when the worktree is removed.
	Made []string `json:"made"`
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
	known, there := load(path)
	if !there {
		// The session starts here, or its hooks arrived in the middle of it. What is unsaved now
		// is not its own, as far as anyone can tell.
		clean(folder)
		known.Before = states(ctx, all)
		if known.Seen, err = tips(ctx, project, all); err != nil {
			return "", err
		}
		return "", known.save(ctx, path)
	}
	// A session that is resumed goes on from what it knew.
	if hook.Event == "SessionStart" || hook.Mode == "plan" || hook.busy() {
		return "", nil
	}

	known.follow(ctx, hook, all)
	own := known.own(ctx, all, project, hook.Folder)
	files := known.newFiles(ctx, own)
	commits, err := known.newCommits(ctx, project, own)
	if err != nil {
		return "", err
	}
	// One reminder at a time: Claude has just had one.
	if hook.Continuing || len(files)+len(commits) == 0 {
		return "", known.save(ctx, path)
	}
	for _, f := range files {
		known.Told[f.path] = true
	}
	for _, r := range commits {
		known.Seen = append(known.Seen, r.commit)
	}
	return message(own, files, commits), known.save(ctx, path)
}

var ownPush = regexp.MustCompile(`(?:^|[\s;&|(/])istack (?:merge|prove)\b`)

// busy reports whether Claude only waits for something it started and goes on afterwards. A shell
// command alone doesn't tell, because a dev server runs until the session ends. But "istack merge"
// pushes by itself, and "istack prove" puts files aside for a moment.
func (h Hook) busy() bool {
	for _, task := range h.Tasks {
		if task.Type != "shell" && task.Type != "monitor" || ownPush.MatchString(task.Command) {
			return true
		}
	}
	return false
}

// load reads what is known of a session. It reports false when there is nothing to read.
func load(path string) (m memory, there bool) {
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &m) != nil {
		m = memory{}
	}
	there = m.Before != nil
	if m.Told == nil {
		m.Told = map[string]bool{}
	}
	if m.Read == nil {
		m.Read = map[string]int64{}
	}
	return m, there
}

func (m memory) save(ctx context.Context, path string) error {
	// git may have answered only half of the questions.
	if ctx.Err() != nil {
		return ctx.Err()
	}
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

// message says what is unsaved and how to save it.
func message(own []checkout, files []file, commits []ref) string {
	var b strings.Builder
	b.WriteString("Some work of this session is only on this machine, and is lost if the machine breaks:\n")
	for _, c := range own {
		var names []string
		for _, f := range files {
			if f.root == c.path {
				names = append(names, f.name)
			}
		}
		if len(names) > 0 {
			fmt.Fprintf(&b, "- Not committed in %s, on %s: %s\n", c.path, cmp.Or(c.branch, "no branch"), some(names))
		}
	}
	for _, r := range commits {
		fmt.Fprintf(&b, "- Not pushed: %d new %s on %s\n", r.fresh, plural(r.fresh, "commit"), r.name)
	}
	b.WriteString(`
Save it now, finished or not. It needs no pull request yet.
- Commit it to a branch and push that branch. Never push to main: when the work is on main, make a branch for it first.
- Leave out files and commits that aren't from your work in this session, and never commit a key or a password. A file that must stay on this machine goes in .gitignore.
- When git refuses the push because the branch on GitHub has moved on, push to a new branch name. Never force it.
- Commits that were merged already need nothing, also when GitHub has deleted their branch.
If the person asked you not to commit or push, leave it as it is and say so in one line.
Then give your answer again in short, because your last message may be the only one that is read.`)
	return b.String()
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
