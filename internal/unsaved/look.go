package unsaved

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/irakli941/istack-cli/internal/git"
)

// checkout is a folder with the project's files: the main one or a worktree.
type checkout struct {
	path   string
	branch string // empty when it is on no branch
	commit string
}

func (c checkout) on() string { return cmp.Or(c.branch, "no branch") }

// checkouts lists every checkout of the repository of dir that is there.
func checkouts(ctx context.Context, dir string) ([]checkout, error) {
	listed, err := git.Output(ctx, dir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var all []checkout
	for _, line := range git.Paths(listed) {
		key, value, _ := strings.Cut(line, " ")
		if key == "worktree" {
			all = append(all, checkout{path: value})
			continue
		}
		switch last := &all[len(all)-1]; key {
		case "HEAD":
			last.commit = value
		case "branch":
			last.branch = strings.TrimPrefix(value, "refs/heads/")
		}
	}
	return slices.DeleteFunc(all, func(c checkout) bool {
		_, err := os.Stat(c.path)
		return c.commit == "" || err != nil // A bare repository, or a worktree someone deleted.
	}), nil
}

// halfway reports whether git waits in the checkout for a merge or a rebase to be finished. What
// is there can't be committed as it is.
func (c checkout) halfway(ctx context.Context) (bool, error) {
	folder, err := git.Output(ctx, c.path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc([]string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"}, func(name string) bool {
		_, err := os.Stat(filepath.Join(folder, name))
		return err == nil
	}), nil
}

type file struct {
	path  string
	name  string // from the root of its checkout
	state string // changes when the file does
}

// uncommitted lists the files of the checkout that differ from its last commit.
func (c checkout) uncommitted(ctx context.Context) ([]file, error) {
	// Without the lock git takes to refresh its index, which could make a git command of someone
	// else in this checkout fail.
	listed, err := git.Output(ctx, c.path, "--no-optional-locks", "status", "--porcelain", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=dirty")
	if err != nil {
		return nil, err
	}
	var files []file
	for _, line := range git.Paths(listed) {
		name := line[3:] // after two letters and a space
		// A folder is another repository, such as a worktree inside the project.
		if strings.HasSuffix(name, "/") {
			continue
		}
		f := file{path: filepath.Join(c.path, name), name: name, state: "deleted"}
		if info, err := os.Lstat(f.path); err == nil {
			f.state = fmt.Sprintf("%d %d", info.Size(), info.ModTime().UnixNano())
		}
		files = append(files, f)
	}
	return files, nil
}

// ref is a branch, or the commit of a checkout that is on none.
type ref struct{ name, commit string }

// found is the unsaved work in some checkouts.
type found struct {
	own     []checkout
	files   map[string][]file // by checkout
	refs    []ref
	commits []string
}

func (f found) states() map[string]string {
	states := map[string]string{}
	for _, files := range f.files {
		for _, file := range files {
			states[file.path] = file.state
		}
	}
	for _, commit := range f.commits {
		states[commit] = ""
	}
	return states
}

// look finds what is unsaved in the session's own checkouts, and on every branch that isn't
// checked out by someone else.
func look(ctx context.Context, dir string, own, others []checkout) (found, error) {
	f := found{own: own, files: map[string][]file{}}
	for _, c := range own {
		halfway, err := c.halfway(ctx)
		if err != nil {
			return f, err
		}
		if halfway {
			continue
		}
		if f.files[c.path], err = c.uncommitted(ctx); err != nil {
			return f, err
		}
		// A repository without a commit has only zeros here.
		if c.branch == "" && strings.Trim(c.commit, "0") != "" {
			f.refs = append(f.refs, ref{"no branch, in " + c.path, c.commit})
		}
	}
	listed, err := git.Output(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname:lstrip=2)", "refs/heads")
	if err != nil {
		return f, err
	}
	for line := range strings.Lines(listed) {
		commit, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if !slices.ContainsFunc(others, func(c checkout) bool { return c.branch == name }) {
			f.refs = append(f.refs, ref{name, commit})
		}
	}
	var heads []string
	for _, r := range f.refs {
		heads = append(heads, r.commit)
	}
	if len(heads) > 0 {
		f.commits, err = unpushed(ctx, dir, heads...)
	}
	return f, err
}

// unpushed lists the commits that no branch of a remote had at the last fetch or push.
func unpushed(ctx context.Context, dir string, heads ...string) ([]string, error) {
	listed, err := git.Output(ctx, dir, append(append([]string{"rev-list"}, heads...), "--not", "--remotes")...)
	return strings.Fields(listed), err
}

// follow finds the checkouts Claude worked in, from the paths in the commands and edits that came
// into the transcripts since the last time: a hook hears only where the session was started. The
// form of a transcript can change with Claude Code. Then only the other checkouts are missed.
func (m *memory) follow(hook Hook, all []checkout) {
	// Longest first, so that a worktree inside the project isn't taken for the project.
	all = slices.SortedFunc(slices.Values(all), func(a, b checkout) int { return len(b.path) - len(a.path) })
	tails := make([][]byte, len(all))
	mentions := make([]*regexp.Regexp, len(all))
	for i, c := range all {
		// The last two folders find it behind "../" and "~/" too.
		tail := filepath.Join(filepath.Base(filepath.Dir(c.path)), filepath.Base(c.path))
		tails[i] = []byte(tail)
		mentions[i] = regexp.MustCompile("[^\\s\"'`=]*" + regexp.QuoteMeta(tail) + `(?:$|[^\w.-])`)
	}
	agents, _ := filepath.Glob(filepath.Join(strings.TrimSuffix(hook.Transcript, ".jsonl"), "subagents", "*.jsonl"))
	for _, transcript := range append(agents, hook.Transcript) {
		m.Read[transcript] = eachLine(transcript, m.Read[transcript], func(line []byte) {
			if !slices.ContainsFunc(tails, func(tail []byte) bool { return bytes.Contains(line, tail) }) {
				return
			}
			for _, input := range toolInputs(line) {
				for i, mention := range mentions {
					left := mention.ReplaceAll(input, nil)
					if len(left) < len(input) && !slices.Contains(m.Checkouts, all[i].path) {
						m.Checkouts = append(m.Checkouts, all[i].path)
					}
					input = left
				}
			}
		})
	}
}

// toolInputs returns what Claude gave its tools in one line of a transcript.
func toolInputs(line []byte) [][]byte {
	var entry struct {
		Message struct {
			Content json.RawMessage `json:"content"` // a list, or the text of a message
		} `json:"message"`
	}
	var parts []struct {
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(line, &entry) != nil || json.Unmarshal(entry.Message.Content, &parts) != nil {
		return nil
	}
	var inputs [][]byte
	for _, part := range parts {
		if part.Input != nil { // Only a call to a tool has it.
			inputs = append(inputs, part.Input)
		}
	}
	return inputs
}

// eachLine calls do with each whole line of a file after offset, and returns where the next one
// starts. A transcript can grow past 200 MB, so only what is new is read.
func eachLine(path string, offset int64, do func(line []byte)) int64 {
	file, err := os.Open(path)
	if err != nil {
		return offset
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return offset
	}
	lines := bufio.NewReaderSize(file, 1<<20)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil { // The last line is still being written.
			return offset
		}
		offset += int64(len(line))
		do(line)
	}
}
