package unsaved

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Where a shell command goes or writes: "cd <path>", "-C <path>", "> <path>" and "name=<path>".
var goes = regexp.MustCompile(`(\bcd\s+|\s-C\s+|>\s*|\b\w+=)(?:"([^"]+)"|'([^']+)'|([^\s"'` + "`" + `;&|()<>]+))`)

var makesWorktree = regexp.MustCompile(`\bworktree\s+add\s+([^;&|\n]+)`)

// The branch that "git worktree add -b <branch>" makes.
var makesBranch = regexp.MustCompile(`(?:^|\s)-[bB]\s+["']?([^\s"']+)`)

// The name of each program in a command, and for git what it is asked to do.
var program = regexp.MustCompile(`(?:^|[;&|\n(])\s*(?:\w+=\S*\s+)*(?:git(?:\s+-[Cc]\s+(?:"[^"]*"|'[^']*'|\S+)|\s+--?[\w-]+(?:=\S+)?)*\s+([\w-]+)|([^\s;&|()]+))`)

// Programs and git commands that leave no work behind where they run.
var looks = strings.Fields("cd ls cat head tail grep rg find wc pwd echo test diff du stat file tree gh sort uniq true " +
	"status log show fetch pull branch blame ls-files rev-parse rev-list remote worktree reflog cat-file for-each-ref merge-base describe config")

// follow finds the checkouts Claude worked in, from the commands and edits that came into the
// transcripts since the last time: a hook hears only where the session was started. The form of
// a transcript can change with Claude Code. Then only the other checkouts are missed.
func (m *memory) follow(ctx context.Context, hook Hook, all []checkout) {
	agents, _ := filepath.Glob(filepath.Join(strings.TrimSuffix(hook.Transcript, ".jsonl"), "subagents", "*.jsonl"))
	for _, transcript := range append(agents, hook.Transcript) {
		m.Read[transcript] = eachLine(ctx, transcript, m.Read[transcript], func(line []byte) {
			paths, made := worked(line, cmp.Or(hook.Folder, all[0].path))
			m.Made = append(m.Made, made...)
			for _, path := range paths {
				if c := holder(path, all); c != "" && !slices.Contains(m.Checkouts, c) {
					m.Checkouts = append(m.Checkouts, c)
				}
			}
		})
	}
}

// holder returns the checkout that holds path. A worktree can be inside the project, so it is
// the longest one.
func holder(path string, all []checkout) string {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	longest := ""
	for _, c := range all {
		if (path == c.path || strings.HasPrefix(path, c.path+string(filepath.Separator))) && len(c.path) > len(longest) {
			longest = c.path
		}
	}
	return longest
}

// worked returns the paths that one line of a transcript works at, and the branches it makes with
// a worktree.
func worked(line []byte, folder string) (paths, made []string) {
	// Most of a transcript is something else, and a line can be megabytes long.
	if !bytes.Contains(line, []byte(`"tool_use"`)) || !bytes.Contains(line, []byte(`"assistant"`)) {
		return nil, nil
	}
	var entry struct {
		Type    string `json:"type"`
		Folder  string `json:"cwd"`
		Message struct {
			Content json.RawMessage `json:"content"` // a list, or the text of a message
		} `json:"message"`
	}
	var calls []struct {
		Tool  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(line, &entry) != nil || entry.Type != "assistant" || json.Unmarshal(entry.Message.Content, &calls) != nil {
		return nil, nil
	}
	for _, call := range calls {
		var input struct {
			Command  string `json:"command"`
			File     string `json:"file_path"`
			Notebook string `json:"notebook_path"`
		}
		if json.Unmarshal(call.Input, &input) != nil {
			continue
		}
		switch call.Tool {
		case "Bash":
			paths = append(paths, visited(input.Command, cmp.Or(entry.Folder, folder))...)
			for _, add := range makesWorktree.FindAllStringSubmatch(input.Command, -1) {
				if branch := makesBranch.FindStringSubmatch(add[1]); branch != nil {
					made = append(made, branch[1])
				}
			}
		case "Write", "Edit", "MultiEdit", "NotebookEdit":
			paths = append(paths, cmp.Or(input.File, input.Notebook))
		}
	}
	return paths, made
}

// visited returns the paths a shell command that starts in folder works at. A command that only
// looks works nowhere, except where it writes what it found.
func visited(command, folder string) []string {
	working := slices.ContainsFunc(program.FindAllStringSubmatch(command, -1), func(run []string) bool {
		name := run[1] + run[2]
		return !slices.Contains(looks, name) && !strings.Contains(name, "=")
	})
	var paths []string
	if working {
		paths = append(paths, folder)
	}
	now := folder
	folders := []string{folder}
	for _, step := range goes.FindAllStringSubmatch(command, -1) {
		path := step[2] + step[3] + step[4]
		if working || step[1][0] == '>' {
			// A "cd" between brackets ends there, so the next path can start from either.
			paths = append(paths, resolve(path, folder), resolve(path, now))
		}
		if strings.HasPrefix(step[1], "cd") {
			now = resolve(path, now)
			folders = append(folders, now)
		}
	}
	for _, made := range makesWorktree.FindAllStringSubmatch(command, -1) {
		// Its other words are options and the names of branches, which lead nowhere.
		for word := range strings.FieldsSeq(made[1]) {
			for _, from := range folders {
				paths = append(paths, resolve(strings.Trim(word, `"'`), from))
			}
		}
	}
	return paths
}

func resolve(path, folder string) string {
	home, _ := os.UserHomeDir()
	for _, short := range []string{"~", "$HOME"} {
		if rest, found := strings.CutPrefix(path, short); found && (rest == "" || rest[0] == '/') {
			path = home + rest
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(folder, path)
	}
	return filepath.Clean(path)
}

// eachLine calls do with each whole line of a file after offset, and returns where the next one
// starts. A transcript can grow past 200 MB, so only what is new is read.
func eachLine(ctx context.Context, path string, offset int64, do func(line []byte)) int64 {
	file, err := os.Open(path)
	if err != nil {
		return offset
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return offset
	}
	lines := bufio.NewReaderSize(file, 1<<20)
	for ctx.Err() == nil {
		line, err := lines.ReadBytes('\n')
		if err != nil { // The last line is still being written.
			break
		}
		offset += int64(len(line))
		do(line)
	}
	return offset
}
