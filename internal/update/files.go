package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/shell"
)

// Template is one commit of the istack template: the files that belong to a release.
type Template struct{ URL, Commit string }

// templateCommit is the commit of the template this release brings into a project. Its hash is
// the proof that what git fetches is what the release meant.
const templateCommit = "6e856f5efd12b1a03b07e980d9a93f11705e81bc"

// Released is the template of this release.
var Released = Template{"https://github.com/irakli941/istack", templateCommit}

// recordPath says which version of the template a project has. The next update starts from it.
const recordPath = "harness/version"

const settingsPath = ".claude/settings.json"

var recorded = regexp.MustCompile(`\b[0-9a-f]{40}\b`)

// What an update leaves alone: istack's own pages, and the forms a project fills in once. The
// rest of the template is brought in.
var skipped = []string{
	"README.md",
	"LICENSE",
	"assets/",
	".github/workflows/",
	".claude/skills/start-project/",
	"docs/decisions.md",
	"docs/decisions/",
	"docs/hot.md",
	"docs/owner-todo.md",
	"docs/product.md",
	"docs/roadmap.md",
}

type entry struct{ mode, blob string }

// files is what an update looks at in one commit, by path.
type files map[string]entry

// Files brings the template's newest files into the project at root. They land in a worktree of
// their own, on a new branch that starts from the newest main, so the checkout someone is working
// in is never touched. It commits nothing. It reports false when something is left to settle,
// because the project and istack changed the same lines.
//
// git does the merge, from three versions of each file: the template's that the project started
// from, the template's newest, and the project's own. So what the project changed stays.
func Files(ctx context.Context, root, version string, t Template, out io.Writer) (settled bool, err error) {
	main, err := git.Fetch(ctx, root, "main")
	if err != nil {
		return false, err
	}
	if _, err := git.Output(ctx, root, "fetch", "--quiet", "--no-tags", t.URL, t.Commit); err != nil {
		return false, err
	}
	u := updater{ctx, root}
	v, err := u.versions(main, t.Commit)
	if err != nil {
		return false, err
	}
	if maps.Equal(v.base, v.next) {
		fmt.Fprintf(out, "This project has every file of istack %s\n", version)
		t.skipped(v, out)
		return true, nil
	}
	if err := u.record(v, main, version, t.Commit); err != nil {
		return false, err
	}
	change, err := u.commits(v, "istack "+version)
	if err != nil {
		return false, err
	}

	branch := "istack-" + version
	if _, released := number(version); !released {
		branch = "istack-" + t.Commit[:9]
	}
	place, err := u.worktree(branch, main)
	if err != nil {
		return false, err
	}
	there := updater{ctx, place}
	open, err := there.put(change)
	if err == nil {
		err = there.report(open, branch, version, change, out)
	}
	if err != nil {
		return false, errors.Join(err, u.remove(place, branch))
	}
	t.skipped(v, out)
	return len(open) == 0, nil
}

// versions are the two sides of an update: the template's files as the project started from
// them, and as they are now.
type versions struct {
	base, next files
	// What istack changed in files the project deleted or moved, and the commit it changed from.
	gone []string
	from string
}

type updater struct {
	ctx  context.Context
	root string
}

func (u updater) versions(main, newest string) (v versions, err error) {
	history, err := git.Output(u.ctx, u.root, "rev-list", "--first-parent", newest)
	if err != nil {
		return v, err
	}
	commits := strings.Fields(history)
	mine, err := u.files(main)
	if err != nil {
		return v, err
	}
	if v.next, err = u.files(newest); err != nil {
		return v, err
	}

	// A project without a record can have parts from several versions, so each file starts from
	// the version it is closest to.
	_, known := mine[recordPath]
	if known {
		text, err := git.Output(u.ctx, u.root, "show", main+":"+recordPath)
		if err != nil {
			return v, err
		}
		v.from = recorded.FindString(text)
		if !slices.Contains(commits, v.from) {
			return v, fmt.Errorf("%s names a version this istack doesn't know. If a newer istack wrote it, install that one: %s. Otherwise delete the file, commit, and try again", recordPath, install)
		}
		commits = []string{v.from}
	}
	older := make([]files, len(commits))
	for i, commit := range commits {
		if older[i], err = u.files(commit); err != nil {
			return v, err
		}
	}

	v.base = files{}
	for path, my := range mine {
		start, found, err := u.closest(path, my, older)
		if err != nil {
			return v, err
		}
		_, kept := v.next[path]
		// A file istack no longer has goes away, unless the project made it its own.
		if found && (kept || start == my) {
			v.base[path] = start
		}
	}
	if known {
		for path, old := range older[0] {
			// The project deleted it, so it stays deleted.
			if _, has := mine[path]; has {
				continue
			}
			if now, kept := v.next[path]; kept && now != old {
				v.gone = append(v.gone, path)
			}
			delete(v.next, path)
		}
		slices.Sort(v.gone)
	}
	return v, nil
}

// files lists what an update looks at in a commit.
func (u updater) files(commit string) (files, error) {
	listed, err := git.Output(u.ctx, u.root, "ls-tree", "-r", "-z", commit)
	if err != nil {
		return nil, err
	}
	found := files{}
	for _, line := range git.Paths(listed) {
		about, path, _ := strings.Cut(line, "\t")
		fields := strings.Fields(about) // mode, type, blob
		if len(fields) == 3 && !slices.ContainsFunc(skipped, func(s string) bool {
			return path == s || strings.HasSuffix(s, "/") && strings.HasPrefix(path, s)
		}) {
			found[path] = entry{fields[0], fields[2]}
		}
	}
	return found, nil
}

// closest returns the version of a file with the fewest lines different from the project's. On a
// tie it is the oldest: a line that the project and istack both changed is as far from the old
// version as from the new one, and only from the old one does git see that there is something to
// settle. Versions come newest first.
func (u updater) closest(path string, my entry, older []files) (best entry, found bool, err error) {
	seen := map[string]bool{}
	fewest := 0
	for _, version := range older {
		old, has := version[path]
		if !has || seen[old.blob] {
			continue
		}
		seen[old.blob] = true
		if old.blob == my.blob {
			return old, true, nil
		}
		if len(older) == 1 {
			return old, true, nil
		}
		different, err := u.different(old.blob, my.blob)
		if err != nil {
			return entry{}, false, err
		}
		if !found || different <= fewest {
			best, found, fewest = old, true, different
		}
	}
	return best, found, nil
}

// different counts the lines that only one of two blobs has. How often it has one doesn't count: a
// hook the project added to its settings repeats the braces and keys of every other hook, and would
// look like the hook a newer version adds.
func (u updater) different(a, b string) (int, error) {
	has := map[string]int{}
	for blob, side := range map[string]int{a: 1, b: 2} {
		text, err := git.Output(u.ctx, u.root, "cat-file", "blob", blob)
		if err != nil {
			return 0, err
		}
		for line := range strings.Lines(text) {
			has[strings.TrimRight(line, "\r\n")] |= side
		}
	}
	total := 0
	for _, sides := range has {
		if sides != 1|2 {
			total++
		}
	}
	return total, nil
}

// record adds the file that names the version to the update itself.
func (u updater) record(v versions, main, version, commit string) error {
	text := fmt.Sprintf("# `istack update` writes this file and starts from it the next time.\nistack %s, files of %s\n", version, commit)
	blob, err := u.git("", text, "hash-object", "-w", "--stdin")
	if err != nil {
		return err
	}
	if old, err := git.Output(u.ctx, u.root, "rev-parse", "--verify", "--quiet", main+":"+recordPath); err == nil {
		v.base[recordPath] = entry{"100644", old}
	}
	v.next[recordPath] = entry{"100644", blob}
	return nil
}

// commits writes both versions as commits that no branch holds, and returns the second: its
// change is the update.
func (u updater) commits(v versions, message string) (string, error) {
	folder, err := os.MkdirTemp("", "istack-update-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(folder) }()
	commit := ""
	for i, version := range []files{v.base, v.next} {
		index := filepath.Join(folder, fmt.Sprintf("index-%d", i))
		var list strings.Builder
		for path, e := range version {
			fmt.Fprintf(&list, "%s %s\t%s\x00", e.mode, e.blob, path)
		}
		if _, err := u.git(index, list.String(), "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
		tree, err := u.git(index, "", "write-tree")
		if err != nil {
			return "", err
		}
		args := []string{"-c", "user.name=istack", "-c", "user.email=istack@localhost", "commit-tree", tree, "-m", message}
		if commit != "" {
			args = append(args, "-p", commit)
		}
		if commit, err = u.git("", "", args...); err != nil {
			return "", err
		}
	}
	return commit, nil
}

// worktree makes the branch in a folder beside the project, where the template's CLAUDE.md
// keeps worktrees.
func (u updater) worktree(branch, main string) (place string, err error) {
	listed, err := git.Output(u.ctx, u.root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "", err
	}
	// The first is the project's own folder, also when this runs in another worktree.
	project := strings.TrimPrefix(git.Paths(listed)[0], "worktree ")
	place = filepath.Join(filepath.Dir(project), filepath.Base(project)+"-worktrees", branch)
	if _, err := git.Output(u.ctx, u.root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return "", fmt.Errorf("the branch %s is there already, from an earlier update. Finish it in %s. Or delete both and try again: git worktree remove --force %s && git branch -D %s", branch, place, place, branch)
	}
	if _, err := os.Lstat(place); err == nil {
		return "", fmt.Errorf("%s is there already. Move it away and try again", place)
	}
	// Without the project's own hook, which could fail after the branch is there.
	if _, err := git.Output(u.ctx, u.root, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "--quiet", "--no-track", "-b", branch, place, main); err != nil {
		return "", errors.Join(err, u.remove(place, branch))
	}
	return place, nil
}

// remove takes back what worktree made. A step that finds nothing to take back is no problem.
func (u updater) remove(place, branch string) error {
	back := context.WithoutCancel(u.ctx)
	_, _ = git.Output(back, u.root, "worktree", "remove", "--force", place)
	_, _ = git.Output(back, u.root, "branch", "--quiet", "-D", branch)
	_ = os.Remove(filepath.Dir(place)) // Only when it is empty.
	if _, err := os.Lstat(place); err == nil {
		return fmt.Errorf("%s is left over. Delete it with: git worktree remove --force %s", place, place)
	}
	return nil
}

// put merges the change into the worktree, staged, and returns the files left to settle. git
// marks the lines both sides changed and refuses to commit until someone settled them.
func (u updater) put(change string) (open []string, err error) {
	// Without renames, because a new page that looks like one the project deleted is not that page.
	// Without the answers git remembers from earlier conflicts, because nobody would see them.
	_, problem := git.Output(u.ctx, u.root, "-c", "rerere.enabled=false", "cherry-pick", "--no-commit", "--strategy-option=no-renames", change)
	if u.ctx.Err() != nil {
		return nil, problem
	}
	marked, err := git.Output(u.ctx, u.root, "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		return nil, err
	}
	open = slices.Compact(git.Paths(marked))
	if problem != nil && len(open) == 0 {
		return nil, problem
	}

	// Settings that Claude Code can't read, or that name a key twice, would switch the deny list
	// or a hook off. Then the project's own stay in place until someone settles them.
	changed, err := git.Output(u.ctx, u.root, "diff", "--name-only", "HEAD", "--", settingsPath)
	if err != nil || changed == "" {
		return open, err
	}
	merged, err := os.ReadFile(filepath.Join(u.root, filepath.FromSlash(settingsPath)))
	if errors.Is(err, os.ErrNotExist) || err == nil && sound(merged) {
		return open, nil
	}
	if err != nil {
		return nil, err
	}
	if slices.Contains(open, settingsPath) {
		_, err = git.Output(u.ctx, u.root, "checkout", "--quiet", "--ours", "--", settingsPath)
	} else {
		open = append(open, settingsPath)
		_, err = git.Output(u.ctx, u.root, "checkout", "--quiet", "HEAD", "--", settingsPath)
	}
	return open, err
}

// sound reports whether data is JSON in which no object has a key twice. A reader keeps only
// the last of the two.
func sound(data []byte) bool {
	type object struct {
		keys    map[string]bool // nil in an array
		waiting bool            // for the value of a key
	}
	var open []object
	tokens := json.NewDecoder(bytes.NewReader(data))
	for {
		token, err := tokens.Token()
		if err != nil {
			return errors.Is(err, io.EOF) && json.Valid(data)
		}
		if token == json.Delim('}') || token == json.Delim(']') {
			open = open[:len(open)-1]
			continue
		}
		if len(open) > 0 {
			if in := &open[len(open)-1]; in.keys != nil {
				if key, isKey := token.(string); isKey && !in.waiting {
					if in.keys[key] {
						return false
					}
					in.keys[key], in.waiting = true, true
					continue
				}
				in.waiting = false
			}
		}
		switch token {
		case json.Delim('{'):
			open = append(open, object{keys: map[string]bool{}})
		case json.Delim('['):
			open = append(open, object{})
		}
	}
}

func (u updater) report(open []string, branch, version, change string, out io.Writer) error {
	listed, err := git.Output(u.ctx, u.root, "diff", "--cached", "--name-status", "--no-renames", "-z")
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\nThe files of istack %s are in a worktree of their own, on the branch %s:\n%s\nNothing is committed yet, and this checkout is as it was.\n\n", version, branch, u.root)
	words := map[string]string{"A": "new", "M": "changed", "D": "removed"}
	fields := git.Paths(listed)
	for i := 0; i+1 < len(fields); i += 2 {
		if word, plain := words[fields[i]]; plain {
			printAll(out, word, fields[i+1:i+2])
		}
	}
	printAll(out, "settle", open)
	if len(open) > 0 {
		fmt.Fprintln(out, "\nsettle: this project and istack changed the same lines. Both are in the file, between <<<<<<< and >>>>>>>. Keep what this project added, and never drop a guard. Then: git add <file>")
	}
	if slices.Contains(open, settingsPath) {
		fmt.Fprintf(out, "%s has only this project's lines, so the deny list stays on. Add what is new in istack's: git diff %s^ %s -- %s\n", settingsPath, change[:9], change[:9], settingsPath)
	}
	fmt.Fprintf(out, "\nIn that folder, read the whole change with: git diff HEAD. A new file this project has no use for can go: it won't come back. Then commit, open a pull request, and merge it with istack merge. When it is merged: git worktree remove %s\n", u.root)
	return nil
}

// skipped names what istack changed in files the project no longer has under that name.
func (t Template) skipped(v versions, out io.Writer) {
	if len(v.gone) == 0 {
		return
	}
	fmt.Fprintln(out, "\nistack changed these too, and this project deleted or moved them:")
	printAll(out, "skipped", v.gone)
	fmt.Fprintf(out, "If one lives on under another name, bring the change there: %s/compare/%s...%s\n", t.URL, v.from[:9], t.Commit[:9])
}

func printAll(out io.Writer, word string, paths []string) {
	for _, path := range paths {
		fmt.Fprintf(out, "  %-9s %s\n", word, path)
	}
}

// git runs git with an index of its own and with input, which the shared helper has no use for.
func (u updater) git(index, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(u.ctx, "git", args...)
	cmd.Dir = u.root
	cmd.Env = git.Environ()
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	git.Gently(cmd)
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if u.ctx.Err() != nil {
		return "", errors.Join(shell.ErrInterrupted, err)
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
