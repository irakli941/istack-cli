// Package ledger keeps what every machine that works on a repository has to know, in a branch of
// its own on GitHub: whose turn it is to merge, and which files passed every check. The branch
// shares no history with the code. It only ever grows by one commit at a time, so when two
// machines write at once GitHub takes one and refuses the other, which then looks again. No lock
// of GitHub's own is needed, and no right to force a push or delete a branch.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/git"
)

// Branch is where the ledger lives on origin.
const Branch = "istack-ledger"

const (
	ref = "refs/heads/" + Branch
	// Each lost race means that another machine got its line in, so this many in a row is a fault.
	maxRaces = 20
	// A refusal without a race is a fault too, when it comes this many times.
	maxRefusals = 5
	day         = "20060102"
	// How long a kept line stays. Each reader has a shorter limit of its own where it needs one.
	keepDays = 30
)

// Patience is how long each try to reach GitHub may take. The first is short, because a connection
// that gets no answer never does. Only tests change it.
var Patience = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute}

// The last try to fetch the ledger may take this long, because on a slow line its whole history
// does. GitHub has just answered then, so this is no wait for silence.
const fetchPatience = 3 * time.Minute

// ask runs a git command that reads from GitHub, and again when there was no answer.
func ask(ctx context.Context, root string, tries []time.Duration, args ...string) (out string, err error) {
	for _, patience := range tries {
		out, err = git.Contact(ctx, root, patience, args...)
		if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			break
		}
	}
	return out, err
}

// Page is the ledger as it was at one moment.
type Page struct {
	root, commit string
	files        map[string]string // a file's name and its blob
}

// Open reads the ledger. It is empty when origin has none yet, or there is no origin.
func Open(ctx context.Context, root string) (Page, error) {
	page := Page{root: root, files: map[string]string{}}
	if !hasOrigin(ctx, root) {
		return page, nil
	}
	listed, err := ask(ctx, root, Patience, "ls-remote", "origin", ref)
	if err != nil {
		return page, err
	}
	page.commit, _, _ = strings.Cut(listed, "\t")
	if page.commit == "" {
		return page, nil
	}
	if _, err := git.Output(ctx, root, "cat-file", "-e", page.commit+"^{commit}"); err != nil {
		// Without FETCH_HEAD, because a merge that is going on here reads it.
		tries := append(slices.Clone(Patience[:len(Patience)-1]), fetchPatience)
		if _, err := ask(ctx, root, tries, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", ref); err != nil {
			return page, err
		}
	}
	tree, err := git.Output(ctx, root, "ls-tree", "-z", page.commit)
	if err != nil {
		return page, err
	}
	for _, entry := range git.Paths(tree) {
		about, name, _ := strings.Cut(entry, "\t")
		if words := strings.Fields(about); len(words) == 3 && words[1] == "blob" {
			page.files[name] = words[2]
		}
	}
	return page, nil
}

func hasOrigin(ctx context.Context, root string) bool {
	_, err := git.Output(ctx, root, "remote", "get-url", "origin")
	return err == nil
}

// Read returns a file of the page, "" when there is none.
func (p Page) Read(ctx context.Context, name string) (string, error) {
	blob, found := p.files[name]
	if !found {
		return "", nil
	}
	return git.Output(ctx, p.root, "cat-file", "blob", blob)
}

// Find returns the newest line that was kept under this kind and key within the last days, "" when
// there is none.
func (p Page) Find(ctx context.Context, kind, key string, days int) (string, error) {
	oldest := time.Now().UTC().AddDate(0, 0, -days).Format(day)
	newest := ""
	for name := range p.files {
		k, date, of, ok := parts(name)
		if ok && k == kind && of == key && date >= oldest && name > newest {
			newest = name
		}
	}
	if newest == "" {
		return "", nil
	}
	return p.Read(ctx, newest)
}

// All returns every line that was kept under this kind within the last days.
func (p Page) All(ctx context.Context, kind string, days int) ([]string, error) {
	oldest := time.Now().UTC().AddDate(0, 0, -days).Format(day)
	var lines []string
	for name := range p.files {
		if k, date, _, ok := parts(name); !ok || k != kind || date < oldest {
			continue
		}
		line, err := p.Read(ctx, name)
		if err != nil {
			return nil, err
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// A kept line's file is named <kind>-<day>-<key>.
func parts(name string) (kind, date, key string, ok bool) {
	kind, rest, found := strings.Cut(name, "-")
	date, key, more := strings.Cut(rest, "-")
	return kind, date, key, found && more && len(date) == len(day)
}

// Keep writes a line that every machine can find for some days. Without an origin nobody else
// could read it, so it does nothing.
func Keep(ctx context.Context, root, kind, key, text string) error {
	return Tell(ctx, root, kind, key, func(string) (string, error) { return text, nil })
}

// errNothing ends a write that has nothing to say.
var errNothing = errors.New("nothing to write")

// Tell is Keep for a line that depends on the one that is there. news gets that one, "" for none,
// and returns what to keep, "" for nothing. It is asked again when another machine was quicker.
func Tell(ctx context.Context, root, kind, key string, news func(known string) (string, error)) error {
	if !hasOrigin(ctx, root) {
		return nil
	}
	now := time.Now().UTC()
	oldest := now.AddDate(0, 0, -keepDays).Format(day)
	err := write(ctx, root, "Keep "+kind+" "+key, func(p Page) (map[string]string, error) {
		known, err := p.Find(ctx, kind, key, keepDays)
		if err != nil {
			return nil, err
		}
		text, err := news(known)
		if err != nil {
			return nil, err
		}
		if text == "" {
			return nil, errNothing
		}
		change := map[string]string{kind + "-" + now.Format(day) + "-" + key: text}
		for name := range p.files {
			if _, date, _, ok := parts(name); ok && date < oldest {
				change[name] = ""
			}
		}
		return change, nil
	})
	if errors.Is(err, errNothing) {
		return nil
	}
	return err
}

// write adds one commit to the ledger. change says what each file holds from now on, "" for one
// that goes. It is asked again with the newest page each time another machine was quicker.
func write(ctx context.Context, root, why string, change func(Page) (map[string]string, error)) error {
	page, err := Open(ctx, root)
	if err != nil {
		return err
	}
	refusals := 0
	for range maxRaces {
		wanted, err := change(page)
		if err != nil {
			return err
		}
		commit, err := page.with(ctx, wanted, why)
		if err != nil {
			return err
		}
		patience := Patience[min(refusals, len(Patience)-1)]
		_, refused := git.Contact(ctx, root, patience, "push", "--quiet", "origin", commit+":"+ref)
		if refused == nil {
			return nil
		}
		before := page.commit
		if page, err = Open(ctx, root); err != nil {
			return errors.Join(refused, err)
		}
		switch page.commit {
		case commit:
			return nil // It got there, and only the answer was lost.
		case before:
			// The machine that was quicker may still be writing, or the connection dropped.
			if refusals++; refusals == maxRefusals {
				return fmt.Errorf("can't write to the branch %s on GitHub: %w", Branch, refused)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(refusals) * 300 * time.Millisecond):
			}
		}
	}
	return fmt.Errorf("the branch %s changed %d times in a row while this was being written to it", Branch, maxRaces)
}

func (p Page) with(ctx context.Context, wanted map[string]string, why string) (commit string, err error) {
	files := maps.Clone(p.files)
	for name, text := range wanted {
		if text == "" {
			delete(files, name)
			continue
		}
		if files[name], err = git.Input(ctx, p.root, text, "hash-object", "-w", "--stdin"); err != nil {
			return "", err
		}
	}
	var list strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&list, "100644 blob %s\t%s\n", files[name], name)
	}
	tree, err := git.Input(ctx, p.root, list.String(), "mktree")
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree, "-m", why}
	if p.commit != "" {
		args = append(args, "-p", p.commit)
	}
	return git.Output(ctx, p.root, args...)
}

// Here names this machine for a person, without its own name.
func Here() string {
	if os.Getenv("CLAUDE_CODE_REMOTE") == "true" {
		return "a cloud machine"
	}
	switch runtime.GOOS {
	case "darwin":
		return "a Mac"
	case "linux":
		return "a Linux machine"
	}
	return "a machine"
}
