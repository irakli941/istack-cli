package unsaved

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

// checkouts lists every checkout of the repository of dir. The folder of one can be gone, while
// its branch still has commits.
func checkouts(ctx context.Context, dir string) ([]checkout, error) {
	listed, err := git.Output(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var all []checkout
	for line := range strings.Lines(listed) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if key == "worktree" {
			all = append(all, checkout{path: value})
			continue
		}
		switch last := &all[len(all)-1]; key {
		case "HEAD":
			// Only zeros before the first commit.
			last.commit = strings.TrimLeft(value, "0")
			if last.commit != "" {
				last.commit = value
			}
		case "branch":
			last.branch = strings.TrimPrefix(value, "refs/heads/")
		case "bare": // It has no files.
			last.path = ""
		}
	}
	return slices.DeleteFunc(all, func(c checkout) bool { return c.path == "" }), nil
}

// own picks the session's own checkouts: the ones it was started in, is in, or worked in.
// Another session may be at work in the others right now.
func (m memory) own(ctx context.Context, all []checkout, folders ...string) []checkout {
	mine := slices.Clone(m.Checkouts)
	for _, folder := range folders {
		if root, err := git.Toplevel(ctx, folder); err == nil {
			mine = append(mine, root)
		}
	}
	return slices.DeleteFunc(slices.Clone(all), func(c checkout) bool { return !slices.Contains(mine, c.path) })
}

// halfway reports whether git waits in the checkout for a merge or a rebase to be finished. What
// is there can't be committed as it is.
func (c checkout) halfway(ctx context.Context) bool {
	folder, err := git.Output(ctx, c.path, "rev-parse", "--absolute-git-dir")
	return err == nil && slices.ContainsFunc([]string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"}, func(name string) bool {
		_, err := os.Stat(filepath.Join(folder, name))
		return err == nil
	})
}

type file struct {
	root  string // its checkout
	name  string // from there
	path  string
	state string // changes when the file does
}

// uncommitted lists the files of the checkout that differ from its last commit. One that git
// can't read has none, so it doesn't hide what is in the others.
func (c checkout) uncommitted(ctx context.Context) []file {
	// Without the lock git takes to refresh its index, which could make a git command of someone
	// else in this checkout fail.
	listed, err := git.Output(ctx, c.path, "--no-optional-locks", "status", "--porcelain", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=dirty")
	if err != nil {
		return nil
	}
	var files []file
	for _, line := range git.Paths(listed) {
		name := line[3:] // after two letters and a space
		// A folder is another repository, such as a worktree inside the project.
		if strings.HasSuffix(name, "/") {
			continue
		}
		f := file{root: c.path, name: name, path: filepath.Join(c.path, name), state: "deleted"}
		if info, err := os.Lstat(f.path); err == nil {
			f.state = fmt.Sprintf("%d %d", info.Size(), info.ModTime().UnixNano())
		}
		files = append(files, f)
	}
	return files
}

func states(ctx context.Context, all []checkout) map[string]string {
	states := map[string]string{}
	for _, c := range all {
		for _, f := range c.uncommitted(ctx) {
			states[f.path] = f.state
		}
	}
	return states
}

// newFiles lists the files to tell Claude about.
func (m memory) newFiles(ctx context.Context, own []checkout) []file {
	var fresh []file
	unsaved := map[string]bool{}
	for _, c := range own {
		halfway := c.halfway(ctx)
		for _, f := range c.uncommitted(ctx) {
			unsaved[f.path] = true
			if before, was := m.Before[f.path]; !halfway && !m.Told[f.path] && (!was || before != f.state) {
				fresh = append(fresh, f)
			}
		}
	}
	// A file that was saved can be told again when it changes again.
	for path := range m.Told {
		if !unsaved[path] {
			delete(m.Told, path)
		}
	}
	return fresh
}

// ref is a branch, or the commit of a checkout that is on none.
type ref struct {
	name   string
	commit string
	fresh  int // how many of its commits Claude should hear of
}

func branches(ctx context.Context, dir string) ([]ref, error) {
	listed, err := git.Output(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname:lstrip=2)", "refs/heads")
	if err != nil {
		return nil, err
	}
	var refs []ref
	for line := range strings.Lines(listed) {
		commit, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		refs = append(refs, ref{name: name, commit: commit})
	}
	return refs, nil
}

// tips returns the newest commit of every branch and checkout. What leads to them was there
// before the session.
func tips(ctx context.Context, dir string, all []checkout) ([]string, error) {
	refs, err := branches(ctx, dir)
	if err != nil {
		return nil, err
	}
	var commits []string
	for _, r := range refs {
		commits = append(commits, r.commit)
	}
	for _, c := range all {
		if c.commit != "" {
			commits = append(commits, c.commit)
		}
	}
	slices.Sort(commits)
	return slices.Compact(commits), nil
}

// newCommits lists the branches with commits to tell Claude about: commits that no branch of a
// remote had at the last fetch or push. It looks only at branches that were made or moved in the
// session's own checkouts, which git writes down for each of them apart. A branch that another
// session works on isn't there, also when no checkout is on it at the moment.
func (m *memory) newCommits(ctx context.Context, dir string, own []checkout) ([]ref, error) {
	refs, err := branches(ctx, dir)
	if err != nil {
		return nil, err
	}
	// The commits of a rebase are about to be replaced, so nothing is told until it is done.
	if slices.ContainsFunc(own, func(c checkout) bool { return c.halfway(ctx) }) {
		return nil, nil
	}
	been := map[string]bool{}
	for _, c := range own {
		been[c.commit] = true
		moves, _ := git.Output(ctx, c.path, "log", "--walk-reflogs", "--format=%H", "HEAD") // None before the first commit.
		for commit := range strings.FieldsSeq(moves) {
			been[commit] = true
		}
		if c.branch == "" {
			refs = append(refs, ref{name: "no branch, in " + c.path, commit: c.commit})
		}
	}
	var fresh []ref
	for _, r := range refs {
		if !been[r.commit] && !slices.Contains(m.Made, r.name) || slices.Contains(m.Seen, r.commit) {
			continue
		}
		// A commit seen long ago can be gone by now.
		args := append([]string{"rev-list", "--count", "--ignore-missing", r.commit, "--not", "--remotes"}, m.Seen...)
		count, err := git.Output(ctx, dir, args...)
		if err != nil {
			return nil, err
		}
		if _, err := fmt.Sscan(count, &r.fresh); err != nil {
			return nil, err
		}
		if r.fresh > 0 {
			fresh = append(fresh, r)
		} else {
			// Pushed. It stays so when GitHub deletes the branch after a merge.
			m.Seen = append(m.Seen, r.commit)
		}
	}
	return fresh, nil
}
