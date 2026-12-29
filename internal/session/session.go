// Package session knows which tasks a Claude Code session has finished. A long session reads its
// whole past again with every step, so each task gets a session of its own.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/git"
)

// Variable names the running session in the environment of what Claude Code runs.
const Variable = "CLAUDE_CODE_SESSION_ID"

// Sessions are forgotten after this long without a change.
const forget = 30 * 24 * time.Hour

var valid = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// tasks is what istack keeps of one session.
type tasks struct {
	Merged []int `json:"merged"` // pull requests
	Told   int   `json:"told"`   // how many of them Claude was reminded of
}

func path(ctx context.Context, dir, id string) (string, error) {
	folder, err := git.Keep(ctx, dir, "tasks")
	return filepath.Join(folder, id+".json"), err
}

func load(ctx context.Context, dir, id string) (t tasks, file string, err error) {
	if file, err = path(ctx, dir, id); err != nil {
		return t, "", err
	}
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return t, file, nil
	}
	if err != nil {
		return t, "", err
	}
	return t, file, json.Unmarshal(data, &t)
}

func (t tasks) save(file string) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o600)
}

// Merged returns the pull requests with a task that session id merged in the project of dir.
func Merged(ctx context.Context, dir, id string) ([]int, error) {
	if !valid.MatchString(id) {
		return nil, nil
	}
	t, _, err := load(ctx, dir, id)
	return t.Merged, err
}

// Record notes that session id merged a task.
func Record(ctx context.Context, dir, id string, pr int) error {
	if !valid.MatchString(id) {
		return nil
	}
	t, file, err := load(ctx, dir, id)
	if err != nil || slices.Contains(t.Merged, pr) {
		return err
	}
	clean(filepath.Dir(file))
	t.Merged = append(t.Merged, pr)
	return t.save(file)
}

// Remind returns what to tell Claude when the person writes after the session's task was merged,
// once for each merge, or "".
func Remind(ctx context.Context, dir, id string) (string, error) {
	if !valid.MatchString(id) {
		return "", nil
	}
	t, file, err := load(ctx, dir, id)
	if err != nil || len(t.Merged) <= t.Told {
		return "", err
	}
	t.Told = len(t.Merged)
	return fmt.Sprintf(`This session already finished a task: %s. One task per session, because a long session reads its whole past again with every step.
- A question, or something that belongs to that task: go on here.
- A new task: don't start it. Make docs/hot.md exact, push it, and tell the person in one line to give this task to a fresh session, with a sentence they can paste there.
- The person already said to do it here: do so, and write "Same session: <why>" in the pull request, because istack merge asks for it.`, Names(t.Merged)), t.save(file)
}

// Names lists pull requests in words.
func Names(prs []int) string {
	names := make([]string, len(prs))
	for i, pr := range prs {
		names[i] = fmt.Sprintf("PR %d", pr)
	}
	return strings.Join(names, ", ")
}

func clean(folder string) {
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > forget {
			_ = os.Remove(filepath.Join(folder, e.Name()))
		}
	}
}
