package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
const templateCommit = "b95336d551a36ea036fa50481279aa3e084c4d16"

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

// Files brings the template's newest files into the project at root, on a branch of its own that
// starts from the newest main. It commits nothing. It reports false when the project and istack
// changed the same lines, so someone has to settle them.
//
// git does the merge, from three versions of each file: the template's that the project started
// from, the template's newest, and the project's own. So what the project changed stays.
func Files(ctx context.Context, root, version string, t Template, out io.Writer) (settled bool, err error) {
	if err := git.Clean(ctx, root); err != nil {
		return false, err
	}
	main, err := git.Fetch(ctx, root, "main")
	if err != nil {
		return false, err
	}
	if _, err := git.Output(ctx, root, "fetch", "--quiet", "--no-tags", t.URL, t.Commit); err != nil {
		return false, err
	}
	u := updater{ctx, root}
	base, next, err := u.versions(main, t.Commit)
	if err != nil {
		return false, err
	}
	if sameFiles(base, next) {
		fmt.Fprintf(out, "This project has every file of istack %s\n", version)
		return true, nil
	}
	if err := u.record(base, next, main, version, t.Commit); err != nil {
		return false, err
	}
	change, err := u.commits(base, next, "istack "+version)
	if err != nil {
		return false, err
	}

	branch := "istack-" + version
	if _, released := number(version); !released {
		branch = "istack-" + t.Commit[:9]
	}
	if _, err := git.Output(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return false, fmt.Errorf("the branch %s is there already, from an earlier update. Finish it, or delete it and try again: git branch -D %s", branch, branch)
	}
	if err := u.apply(branch, main, change); err != nil {
		return false, err
	}
	return u.report(branch, version, out)
}

type updater struct {
	ctx  context.Context
	root string
}

// versions returns the two sides of the update: the template's files as the project started
// from them, and as they are now.
func (u updater) versions(main, newest string) (base, next files, err error) {
	history, err := git.Output(u.ctx, u.root, "rev-list", "--first-parent", newest)
	if err != nil {
		return nil, nil, err
	}
	commits := strings.Fields(history)
	mine, err := u.files(main)
	if err != nil {
		return nil, nil, err
	}
	if next, err = u.files(newest); err != nil {
		return nil, nil, err
	}

	// A project without a record can have parts from several versions, so each file starts from
	// the version it is closest to.
	from := ""
	if _, has := mine[recordPath]; has {
		text, err := git.Output(u.ctx, u.root, "show", main+":"+recordPath)
		if err != nil {
			return nil, nil, err
		}
		from = recorded.FindString(text)
		if !slices.Contains(commits, from) {
			return nil, nil, fmt.Errorf("%s names a version this istack doesn't know. If a newer istack wrote it, install that one: %s. Otherwise delete the file, commit, and try again", recordPath, install)
		}
		commits = []string{from}
	}
	older := make([]files, len(commits))
	for i, commit := range commits {
		if older[i], err = u.files(commit); err != nil {
			return nil, nil, err
		}
	}

	base = files{}
	for path, my := range mine {
		start, found, err := u.closest(path, my, older)
		if err != nil {
			return nil, nil, err
		}
		_, kept := next[path]
		// A file istack no longer has goes away, unless the project made it its own.
		if found && (kept || start == my) {
			base[path] = start
		}
	}
	if from != "" {
		for path := range older[0] {
			// The project deleted it, so it stays deleted.
			if _, has := mine[path]; !has {
				delete(next, path)
			}
		}
	}
	return base, next, nil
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

// different counts the lines that only one of two blobs has.
func (u updater) different(a, b string) (int, error) {
	count := map[string]int{}
	for blob, step := range map[string]int{a: 1, b: -1} {
		text, err := git.Output(u.ctx, u.root, "cat-file", "blob", blob)
		if err != nil {
			return 0, err
		}
		for line := range strings.Lines(text) {
			count[strings.TrimRight(line, "\r\n")] += step
		}
	}
	total := 0
	for _, n := range count {
		total += max(n, -n)
	}
	return total, nil
}

func sameFiles(a, b files) bool {
	if len(a) != len(b) {
		return false
	}
	for path, e := range a {
		if b[path] != e {
			return false
		}
	}
	return true
}

// record adds the file that names the version to the update itself.
func (u updater) record(base, next files, main, version, commit string) error {
	text := fmt.Sprintf("# `istack update` writes this file and starts from it the next time.\nistack %s, files of %s\n", version, commit)
	blob, err := u.git("", text, "hash-object", "-w", "--stdin")
	if err != nil {
		return err
	}
	if old, err := git.Output(u.ctx, u.root, "rev-parse", "--verify", "--quiet", main+":"+recordPath); err == nil {
		base[recordPath] = entry{"100644", old}
	}
	next[recordPath] = entry{"100644", blob}
	return nil
}

// commits writes both versions as commits that no branch holds, and returns the second: its
// change is the update.
func (u updater) commits(base, next files, message string) (string, error) {
	folder, err := os.MkdirTemp("", "istack-update-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(folder) }()
	commit := ""
	for i, version := range []files{base, next} {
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

// apply starts the branch and puts the change in it, staged. When that fails, the checkout goes
// back to where it was.
func (u updater) apply(branch, main, change string) error {
	before, err := git.Output(u.ctx, u.root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if on, err := git.Output(u.ctx, u.root, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		before = on
	}
	// Without the project's own hook, which could fail after the branch is there. And git writes
	// over a file it ignores unless it is told not to.
	if _, err := git.Output(u.ctx, u.root, "-c", "core.hooksPath="+os.DevNull, "checkout", "--quiet", "--no-overwrite-ignore", "--no-track", "-b", branch, main); err != nil {
		return err
	}
	problem := u.put(change)
	if problem == nil {
		return nil
	}
	back := context.WithoutCancel(u.ctx)
	for _, step := range [][]string{{"reset", "--quiet", "--hard"}, {"-c", "core.hooksPath=" + os.DevNull, "checkout", "--quiet", before}, {"branch", "--quiet", "-D", branch}} {
		if _, err := git.Output(back, u.root, step...); err != nil {
			return errors.Join(problem, err)
		}
	}
	return problem
}

// put merges the change into the files of the checkout. Lines that both sides changed are no
// error: git marks them and refuses to commit until they are settled.
func (u updater) put(change string) error {
	added, err := git.Output(u.ctx, u.root, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", change+"^", change)
	if err != nil {
		return err
	}
	// A cherry-pick has no --no-overwrite-ignore.
	ignored, err := git.Output(u.ctx, u.root, append([]string{"ls-files", "--others", "-z", "--"}, literal(git.Paths(added))...)...)
	if err != nil {
		return err
	}
	if there := git.Paths(ignored); added != "" && len(there) > 0 {
		return fmt.Errorf("%s is on this machine but not in git, and istack has a file with that name. Move yours away or commit it, then try again", there[0])
	}
	// Without renames, because a new page that looks like one the project deleted is not that page.
	// Without the answers git remembers from earlier conflicts, because nobody would see them.
	_, problem := git.Output(u.ctx, u.root, "-c", "rerere.enabled=false", "cherry-pick", "--no-commit", "--strategy-option=no-renames", change)
	if problem == nil || u.ctx.Err() != nil {
		return problem
	}
	marked, err := u.unsettled()
	if err != nil || len(marked) == 0 {
		return problem
	}
	if slices.Contains(marked, settingsPath) {
		// With conflict marks in it the file is no JSON, and Claude Code would run without the deny
		// list. The project's own stays in place, and git still asks for it to be settled.
		_, err = git.Output(u.ctx, u.root, "checkout", "--quiet", "--ours", "--", settingsPath)
	}
	return err
}

func literal(paths []string) []string {
	specs := make([]string, len(paths))
	for i, path := range paths {
		specs[i] = ":(literal)" + path
	}
	return specs
}

func (u updater) unsettled() ([]string, error) {
	listed, err := git.Output(u.ctx, u.root, "diff", "--name-only", "--diff-filter=U", "-z")
	return slices.Compact(git.Paths(listed)), err
}

func (u updater) report(branch, version string, out io.Writer) (settled bool, err error) {
	marked, err := u.unsettled()
	if err != nil {
		return false, err
	}
	listed, err := git.Output(u.ctx, u.root, "diff", "--cached", "--name-status", "--no-renames", "-z")
	if err != nil {
		return false, err
	}
	fmt.Fprintf(out, "\nThe files of istack %s are on the branch %s. Nothing is committed yet.\n\n", version, branch)
	words := map[string]string{"A": "new", "M": "changed", "D": "removed"}
	fields := git.Paths(listed)
	for i := 0; i+1 < len(fields); i += 2 {
		if word, plain := words[fields[i]]; plain {
			fmt.Fprintf(out, "  %-9s %s\n", word, fields[i+1])
		}
	}
	for _, path := range marked {
		fmt.Fprintf(out, "  %-9s %s\n", "settle", path)
	}
	fmt.Fprintln(out)
	if len(marked) > 0 {
		fmt.Fprintln(out, `Under "settle", this project and istack changed the same lines. Both are in the file, between <<<<<<< and >>>>>>>. Keep what this project added, and never drop a guard. Then: git add <file>`)
		if slices.Contains(marked, settingsPath) {
			fmt.Fprintf(out, "%s has this project's version, so the deny list stays on. Add what is new in istack's: git show :3:%s\n", settingsPath, settingsPath)
		}
	}
	fmt.Fprintln(out, "Read the whole change with: git diff HEAD. A new file this project has no use for can go: it won't come back. Then commit, open a pull request and merge it with istack merge.")
	return len(marked) == 0, nil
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
