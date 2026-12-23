package format

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
)

// How many formatters run at once.
const atOnce = 4

// Staged runs the project's "format:" command on the files a commit is about to hold, and adds
// what it changed, so it sees every file whoever wrote it. It is for git's pre-commit hook and
// never fails: the format check is the gate. It reports whether the formatter ran.
func Staged(ctx context.Context, dir string, out io.Writer) bool {
	// git tells a hook which index the commit is made from, so these calls must keep that.
	root, err := git.InHook(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(config.Path))); err != nil {
		return false
	}
	cfg, err := config.Load(root)
	if err != nil {
		fmt.Fprintf(out, "istack: nothing was formatted: %v\n", err)
		return false
	}
	if cfg.Format == "" || len(config.Blanks(cfg.Format)) > 0 {
		return false
	}
	// "git commit <file>" commits from a second index, and keeps the first one as it was. A file
	// added here would look changed after the commit.
	if strings.HasPrefix(filepath.Base(os.Getenv("GIT_INDEX_FILE")), "next-index-") {
		fmt.Fprintln(out, `istack: nothing was formatted, because this commit names its files. Stage them with "git add" and commit without names to have them formatted`)
		return false
	}
	files, unstaged, err := staged(ctx, root)
	if err != nil {
		fmt.Fprintf(out, "istack: nothing was formatted: %v\n", err)
		return false
	}
	if len(unstaged) > 0 {
		fmt.Fprintf(out, "istack: not formatted, because they have changes that aren't staged: %s\n", strings.Join(unstaged, ", "))
	}
	changed := run(ctx, root, cfg.Format, files, out)
	if len(changed) > 0 && ctx.Err() == nil {
		add := append([]string{"--literal-pathspecs", "add", "--force", "--"}, changed...)
		if _, err := git.InHook(ctx, root, add...); err != nil {
			fmt.Fprintf(out, "istack: formatted, but not staged: %v\n", err)
		} else {
			fmt.Fprintf(out, "istack: formatted and staged: %s\n", strings.Join(changed, ", "))
		}
	}
	return len(files) > 0
}

// staged lists the files to format, and the ones left alone because formatting them would
// commit changes that aren't staged.
func staged(ctx context.Context, root string) (files, unstaged []string, err error) {
	names := func(args ...string) ([]string, error) {
		listed, err := git.InHook(ctx, root, append([]string{"diff", "--no-renames", "-z"}, args...)...)
		return git.Paths(listed), err
	}
	// Each file is two fields: ":<old mode> <new mode> <old> <new> <status>" and its name.
	raw, err := names("--cached", "--raw", "--diff-filter=AMT")
	if err != nil {
		return nil, nil, err
	}
	for i := 0; i+1 < len(raw); i += 2 {
		// No symlink and no submodule.
		if about := strings.Fields(raw[i]); len(about) > 1 && strings.HasPrefix(about[1], "100") {
			files = append(files, raw[i+1])
		}
	}
	// A merge brings files that others wrote. Only what differs from every side is new here.
	heads, err := mergeHeads(ctx, root)
	if err != nil {
		return nil, nil, err
	}
	for _, head := range heads {
		differ, err := names("--cached", "--name-only", head)
		if err != nil {
			return nil, nil, err
		}
		files = slices.DeleteFunc(files, func(file string) bool { return !slices.Contains(differ, file) })
	}
	dirty, err := names("--name-only")
	if err != nil {
		return nil, nil, err
	}
	files = slices.DeleteFunc(files, func(file string) bool {
		if !slices.Contains(dirty, file) {
			return false
		}
		unstaged = append(unstaged, file)
		return true
	})
	return files, unstaged, nil
}

// mergeHeads returns the commits being merged in, none when this commit concludes no merge.
func mergeHeads(ctx context.Context, root string) ([]string, error) {
	path, err := git.InHook(ctx, root, "rev-parse", "--git-path", "MERGE_HEAD")
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return strings.Fields(string(data)), err
}

// run formats each file on its own, with its path as the last argument, and returns the files
// that changed.
func run(ctx context.Context, root, command string, files []string, out io.Writer) []string {
	changed := make([]bool, len(files))
	problems := make([]string, len(files))
	free := make(chan struct{}, atOnce)
	var running sync.WaitGroup
	for i, file := range files {
		free <- struct{}{}
		running.Go(func() {
			defer func() { <-free }()
			changed[i], problems[i] = one(ctx, root, command, file)
		})
	}
	running.Wait()

	var formatted, failed []string
	why := ""
	for i, file := range files {
		switch {
		case problems[i] != "":
			failed = append(failed, file)
			why = cmp.Or(why, problems[i])
		case changed[i]:
			formatted = append(formatted, file)
		}
	}
	// One line however many: many formatters refuse each file of a language they don't know.
	if len(failed) > 0 {
		fmt.Fprintf(out, "istack: the formatter failed, so nothing was staged of: %s (%s)\n", strings.Join(failed, ", "), why)
	}
	return formatted
}

// one formats one file. problem is why the formatter failed, "" when it didn't.
func one(ctx context.Context, root, command, file string) (changed bool, problem string) {
	path := filepath.Join(root, filepath.FromSlash(file))
	before, err := os.ReadFile(path)
	if err != nil {
		return false, err.Error()
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command+` "$1"`, "format", path)
	cmd.Dir = root
	cmd.Env = git.Environ()
	// A formatter can leave a helper running that holds on to its output. The commit doesn't wait
	// for that one.
	cmd.WaitDelay = time.Second
	if said, err := cmd.CombinedOutput(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return false, lastLine(string(said), err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		return false, err.Error()
	}
	return !bytes.Equal(before, after), ""
}

// lastLine is where a program that failed usually says why.
func lastLine(said string, err error) string {
	lines := strings.Split(strings.TrimSpace(said), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if last == "" {
		return err.Error()
	}
	if len(last) > 200 {
		last = strings.ToValidUTF8(last[:200], "") + "…"
	}
	return last
}
