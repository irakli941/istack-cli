// Package merge is the one way a pull request reaches main. It merges exactly the files that
// passed every check, on top of the newest main, and writes the proof into the pull request.
package merge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/irakli941/istack-cli/internal/check"
	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/ledger"
	"github.com/irakli941/istack-cli/internal/pull"
	"github.com/irakli941/istack-cli/internal/session"
	"github.com/irakli941/istack-cli/internal/shell"
)

const (
	// main can move while the checks run, when another machine merges. Past this many times
	// something is wrong.
	maxTries = 3
	// How long GitHub gets to see a push and work out whether it can merge.
	patience = time.Minute
	// How long GitHub gets to start its own checks on a commit.
	checksStart = 15 * time.Second
	// How many files a step to do by hand names. GitHub limits how long the body can be.
	namedFiles = 3
)

// RefusedError says why a pull request may not be merged yet.
type RefusedError struct{ Why string }

func (r RefusedError) Error() string { return r.Why }

func refuse(format string, args ...any) error { return RefusedError{fmt.Sprintf(format, args...)} }

// askedError is a fault that came once GitHub was asked to merge, so it may have merged.
type askedError struct{ error }

func (a askedError) Unwrap() error { return a.error }

// ending is what the ledger says about a merge that is over. A fault is not told there in its own
// words, because those can hold anything that a tool on this machine printed.
func ending(ctx context.Context, err error) (ended, why string) {
	if err == nil {
		return "Done", ""
	}
	if refused, ok := errors.AsType[RefusedError](err); ok {
		return "Not merged", refused.Why
	}
	if _, ok := errors.AsType[askedError](err); ok {
		return "Ended", "a fault came after GitHub was asked to merge. The pull request says whether it is merged"
	}
	if ctx.Err() != nil || errors.Is(err, shell.ErrInterrupted) {
		return "Not merged", "somebody stopped it"
	}
	return "Not merged", "a fault stopped it. The run on that machine names it"
}

// Run merges pull request o.PR. It returns a RefusedError when the pull request is not ready.
func Run(ctx context.Context, o check.Options) error {
	var request pull.Request
	look := func() (err error) {
		request, err = allowed(ctx, o)
		return err
	}
	return inTurn(ctx, o, fmt.Sprintf("PR %d", o.PR), look, func(turn *ledger.Turn) error {
		if turn.Waited { // The other merge moved the base, and the pull request may have changed.
			if err := look(); err != nil {
				return err
			}
		}
		return retry(request.Base, func() (bool, error) { return try(ctx, o, request, turn) })
	})
}

// inTurn calls run while no other merge of this repository goes on: not in this checkout, not on
// this machine and not on another one. Before it waits long it asks worthIt.
func inTurn(ctx context.Context, o check.Options, what string, worthIt func() error, run func(*ledger.Turn) error) (err error) {
	// Another merge in this very checkout changes the files and FETCH_HEAD, so nothing here can be
	// read until it is done.
	mine, err := git.Output(ctx, o.Root, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	here, err := takeTurn(ctx, filepath.Join(mine, "istack-merge.lock"), o.Stdout, func() error { return nil })
	if err != nil {
		return err
	}
	defer here.Close()
	// Two merges at once would each check a main the other is about to change.
	folder, err := git.Keep(ctx, o.Root)
	if err != nil {
		return err
	}
	machine, err := takeTurn(ctx, filepath.Join(folder, "merge.lock"), o.Stdout, worthIt)
	if err != nil {
		return err
	}
	defer machine.Close()
	// Asked again after a wait on this machine, and before the turn, so a merge that is refused takes
	// none from another machine.
	if err := worthIt(); err != nil {
		return err
	}
	check.SendFull(ctx, o)
	turn, err := ledger.Take(ctx, o.Root, what+" on "+ledger.Here(), ledger.Usual, o.Stdout, worthIt)
	if err != nil {
		return err
	}
	defer func() {
		ended, why := ending(ctx, err)
		if problem := turn.Release(ctx, ended, why); problem != nil {
			fmt.Fprintf(o.Stderr, "could not give the turn to merge back, so another machine waits up to %s for it: %v\n", ledger.Usual.Stale, problem)
		}
	}()
	return run(turn)
}

// retry merges until the base stood still for one whole try.
func retry(base string, once func() (merged bool, err error)) error {
	for range maxTries {
		merged, err := once()
		if merged || err != nil {
			return err
		}
	}
	return refuse("%s changed %d times while the checks ran. Try again when it is quiet", base, maxTries)
}

// try merges once. It reports false when the base moved on, so what was checked is not what
// would be merged.
func try(ctx context.Context, o check.Options, request pull.Request, turn *ledger.Turn) (merged bool, err error) {
	if err := bringIn(ctx, o, request.Base); err != nil {
		return false, err
	}
	// Read only now: the base can bring new checks and a new level.
	cfg, err := config.Load(o.Root)
	if err != nil {
		return false, err
	}
	verdicts, err := pull.Rules(ctx, o.Root, cfg, request, o.Events, o.Session)
	if err != nil {
		return false, err
	}
	if err := broken(verdicts); err != nil {
		return false, err
	}
	// Before the slow checks, because git refuses a path that can't be.
	steps, err := byHand(ctx, o.Root, cfg.After)
	if err != nil {
		return false, err
	}
	if o.Base, err = git.Output(ctx, o.Root, "rev-parse", "FETCH_HEAD"); err != nil {
		return false, err
	}
	summary, err := checked(ctx, cfg, o)
	if err != nil {
		return false, err
	}
	onTop, err := onNewest(ctx, o.Root, request.Base)
	if !onTop || err != nil {
		return false, err
	}
	finished, err := finishes(ctx, o, cfg)
	if err != nil {
		return false, err
	}
	// The steps go last, so they are also the last thing the merge prints.
	lines := slices.Concat([]string{summary}, passes(verdicts), steps)
	if merged, err = land(ctx, o, request, strings.Join(lines, "\n"), turn, false); !merged || err != nil || !finished {
		return merged, err
	}
	fmt.Fprintln(o.Stdout, "\nThis session's task is merged. Say so to the person, and leave the next task to a fresh session (one task per session). When the person gave this session more than one, go on, and write \"Same session: <why>\" in the next pull request")
	// The merge is done, whatever becomes of the note about it.
	if err := session.Record(ctx, o.Root, o.Session, o.PR); err != nil {
		fmt.Fprintf(o.Stderr, "could not note that this session finished a task: %v\n", err)
	}
	return true, nil
}

func passes(verdicts []pull.Verdict) []string {
	var lines []string
	for _, v := range verdicts {
		lines = append(lines, fmt.Sprintf("- pass %s: %s", v.Rule, v.Note))
	}
	return lines
}

// finishes reports whether merging this branch finishes the task of a Claude Code session. Pages
// and light changes are no task of their own.
func finishes(ctx context.Context, o check.Options, cfg config.Config) (bool, error) {
	if cfg.Level < 5 || o.Session == "" {
		return false, nil
	}
	light, err := pull.Light(ctx, o.Root, cfg, "FETCH_HEAD")
	if err != nil || light != "" {
		return false, err
	}
	outside, err := git.Output(ctx, o.Root, "diff", "--name-only", "FETCH_HEAD...HEAD", "--", ".", ":(exclude)docs")
	return outside != "", err
}

// byHand lists what is left to do by hand once this branch is merged into the base that was just
// fetched: each step once, with the files that ask for it.
func byHand(ctx context.Context, root string, after []config.After) ([]string, error) {
	var steps []string
	files := map[string][]string{}
	for _, a := range after {
		out, err := git.Output(ctx, root, "diff", "--name-only", "-z", "--no-renames", "FETCH_HEAD...HEAD", "--", a.Path)
		if err != nil {
			return nil, err
		}
		changed := git.Paths(out)
		if len(changed) > 0 && files[a.Step] == nil {
			steps = append(steps, a.Step)
		}
		files[a.Step] = append(files[a.Step], changed...)
	}
	for i, step := range steps {
		changed := slices.Compact(slices.Sorted(slices.Values(files[step])))
		more := ""
		if rest := len(changed) - namedFiles; rest > 0 {
			changed, more = changed[:namedFiles], fmt.Sprintf(" and %d more", rest)
		}
		steps[i] = fmt.Sprintf("- still to do by hand: %s (changed: %s%s)", step, strings.Join(changed, ", "), more)
	}
	return steps, nil
}

// onNewest reports whether this branch holds everything the base has on GitHub right now.
func onNewest(ctx context.Context, root, base string) (bool, error) {
	newest, err := git.Fetch(ctx, root, base)
	if err != nil {
		return false, err
	}
	return git.Contains(ctx, root, "HEAD", newest)
}

// ready reads the pull request and checks that this checkout is its branch, with nothing beside
// the commits.
func ready(ctx context.Context, o check.Options) (pull.Request, error) {
	if err := git.Clean(ctx, o.Root); err != nil {
		return pull.Request{}, RefusedError{err.Error()}
	}
	request, err := pull.ForMerge(ctx, o.Root, o.PR)
	if err != nil {
		return pull.Request{}, err
	}
	branch, err := git.Output(ctx, o.Root, "branch", "--show-current")
	if err != nil {
		return pull.Request{}, err
	}
	if err := open(request); err != nil {
		return pull.Request{}, err
	}
	if request.Branch != branch {
		return pull.Request{}, refuse("PR %d is the branch %s and this checkout is on %s. Go to its checkout first", o.PR, request.Branch, cmp.Or(branch, "no branch"))
	}
	if _, err := git.Fetch(ctx, o.Root, branch); err != nil {
		return pull.Request{}, err
	}
	pushed, err := git.Contains(ctx, o.Root, "HEAD", request.Head)
	if err != nil {
		return pull.Request{}, err
	}
	if !pushed {
		return pull.Request{}, refuse("PR %d has commits this checkout doesn't. Run: git pull --no-rebase origin %s", o.PR, branch)
	}
	return request, nil
}

// open refuses a pull request that can't go into main whatever it holds.
func open(request pull.Request) error {
	n := request.Number
	switch {
	case request.State == "MERGED":
		return refuse("PR %d is in %s already, so there is nothing left to merge. Commits made after that need a new pull request", n, request.Base)
	case request.State != "OPEN":
		return refuse("PR %d is %s", n, strings.ToLower(request.State))
	case request.Draft:
		return refuse("PR %d is a draft. When it is done, mark it ready for review on GitHub", n)
	case request.Fork:
		return refuse("PR %d comes from a fork, so someone else's code would run here. Read it and merge it on GitHub", n)
	case request.Base != "main":
		return refuse("PR %d would go into %s and never reach main. Merge that one first, then: gh api -X PATCH repos/{owner}/{repo}/pulls/%d -f base=main", n, request.Base, n)
	}
	return nil
}

// allowed reads the pull request and holds the branch to the rules as it is, before the base comes in. So a refusal leaves the
// branch untouched, and nobody settles a clash first to hear about a missing line afterwards.
func allowed(ctx context.Context, o check.Options) (pull.Request, error) {
	request, err := ready(ctx, o)
	if err != nil {
		return pull.Request{}, err
	}
	// A base with other rules is brought in first: a branch from before them would be held to the
	// old ones.
	newest, err := git.Fetch(ctx, o.Root, request.Base)
	if err != nil {
		return pull.Request{}, err
	}
	newRules, err := git.Output(ctx, o.Root, "diff", "--name-only", "HEAD..."+newest, "--", config.Path)
	if err != nil || newRules != "" {
		return request, err
	}
	cfg, err := config.Load(o.Root)
	if err != nil {
		return pull.Request{}, err
	}
	verdicts, err := pull.Rules(ctx, o.Root, cfg, request, o.Events, o.Session)
	if err != nil {
		return pull.Request{}, err
	}
	return request, broken(verdicts)
}

func broken(verdicts []pull.Verdict) error {
	var problems []string
	for _, v := range verdicts {
		if !v.Passed {
			problems = append(problems, fmt.Sprintf("- %s: %s", v.Rule, v.Note))
		}
	}
	if problems == nil {
		return nil
	}
	return refuse("the pull request is not ready\n%s", strings.Join(problems, "\n"))
}

// bringIn merges the newest base into the branch.
func bringIn(ctx context.Context, o check.Options, base string) error {
	onTop, err := onNewest(ctx, o.Root, base)
	if onTop || err != nil {
		return err
	}
	fmt.Fprintf(o.Stdout, "Bringing the newest %s into this branch\n", base)
	// --ff, because a user's own merge.ff=only would refuse.
	_, problem := git.Output(ctx, o.Root, "merge", "--ff", "--no-edit", "FETCH_HEAD")
	if problem == nil {
		return nil
	}
	clashes := undo(ctx, o.Root)
	if clashes == "" {
		return problem
	}
	return refuse("%s and this branch change the same lines. Run: git merge origin/%s, settle them, commit, then try again\n%s", base, base, clashes)
}

// undo takes a merge that stopped back, and names the files that clashed.
func undo(ctx context.Context, root string) (clashes string) {
	back := context.WithoutCancel(ctx)
	clashes, _ = git.Output(back, root, "diff", "--name-only", "--diff-filter=U")
	_, _ = git.Output(back, root, "merge", "--abort")
	return clashes
}

// checked makes sure every check passed on exactly the files of this commit.
func checked(ctx context.Context, cfg config.Config, o check.Options) (summary string, err error) {
	if summary, err = check.Passed(ctx, o.Root); err != nil {
		return "", err
	}
	counts := false
	if summary != "" {
		if counts, err = check.StillCounts(ctx, cfg, o, summary); err != nil {
			return "", err
		}
	}
	if counts {
		fmt.Fprintf(o.Stdout, "Every check already passed on exactly these files\n%s\n", summary)
		return summary, nil
	}
	o.PR = 0 // Its rules are held already.
	passed, err := check.Run(ctx, cfg, o)
	if err != nil {
		return "", err
	}
	if !passed {
		return "", refuse("a check failed")
	}
	if summary, err = check.Passed(ctx, o.Root); err != nil {
		return "", err
	}
	if summary == "" {
		return "", refuse("the checks passed but changed files in the checkout, so what passed is not what would be merged. See: git status. While a merge runs, work in another worktree")
	}
	return summary, nil
}

// land pushes the checked commit, waits until GitHub has it, writes the summary into the pull
// request and merges that commit and no other. fresh says that the commit was pushed a moment ago,
// so GitHub's checks on it may not have started. It reports false when the base moved on while
// GitHub was catching up.
func land(ctx context.Context, o check.Options, request pull.Request, summary string, turn *ledger.Turn, fresh bool) (merged bool, err error) {
	head, err := git.Output(ctx, o.Root, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	pushed := request.Head != head
	if pushed {
		if _, err := git.Output(ctx, o.Root, "push", "origin", "HEAD:refs/heads/"+request.Branch); err != nil {
			return false, err
		}
	}
	seen, err := settled(ctx, o, head, pushed || fresh, len(request.Checks) > 0)
	if err != nil {
		return false, err
	}
	failed, running := seen.Unfinished()
	switch {
	case seen.Mergeable == "CONFLICTING":
		return false, refuse("GitHub sees a conflict in PR %d", o.PR)
	case len(failed) > 0:
		return false, refuse("GitHub's own checks failed: %s", strings.Join(failed, ", "))
	case len(running) > 0:
		return false, refuse("GitHub's own checks are still running. Try again when they are done. The checks here won't run twice")
	}

	proof := fmt.Sprintf("Checked by `istack merge` on %s, %s\n%s", head[:9], time.Now().UTC().Format("2006-01-02 15:04 UTC"), summary)
	if err := pull.Rewrite(ctx, o.Root, o.PR, withProof(seen.Body, proof)); err != nil {
		return false, err
	}
	// The last looks before the merge, because GitHub only compares the branch and not the base:
	// this machine still has the turn, so no other merge can come between, and main stood still.
	if err := turn.Hold(ctx); err != nil {
		if errors.Is(err, ledger.ErrLost) {
			return false, RefusedError{err.Error()}
		}
		return false, err
	}
	if onTop, err := onNewest(ctx, o.Root, request.Base); !onTop || err != nil {
		return false, err
	}
	if err := pull.Merge(ctx, o.Root, o.PR, head); err != nil {
		return false, askedError{err}
	}
	if err := confirmed(ctx, o, request.Base, head); err != nil {
		return false, askedError{err}
	}
	fmt.Fprintf(o.Stdout, "\nMerged PR %d into %s\n%s\n", o.PR, request.Base, proof)
	return true, nil
}

// confirmed asks GitHub what became of the merge: the pull request is merged, the base has the
// commit, and the files there are the ones that were checked.
func confirmed(ctx context.Context, o check.Options, base, head string) error {
	var after pull.Request
	var err error
	for try := range 3 {
		if try > 0 { // GitHub's answers can lag a moment behind its own merge.
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if after, err = pull.View(ctx, o.Root, o.PR); err != nil {
			continue
		}
		if after.State != "MERGED" {
			// A repository with a merge queue takes the request and merges later, or never.
			err = refuse("GitHub put PR %d in its merge queue and has not merged it yet. Look at the pull request on GitHub", o.PR)
			continue
		}
		if err = holds(ctx, o.Root, base, head, after.MergeCommit); err == nil {
			break
		}
	}
	if _, refused := errors.AsType[RefusedError](err); refused {
		return err
	}
	if err != nil {
		return fmt.Errorf("GitHub took the merge of PR %d, but what became of it can't be read. Look at the pull request on GitHub (%w)", o.PR, err)
	}
	other, err := git.Output(ctx, o.Root, "diff", "--name-only", head, after.MergeCommit)
	if err != nil {
		return err
	}
	if other != "" {
		return fmt.Errorf("PR %d is merged, but %s moved in the last second, so together they were not checked. Run istack check on the newest %s now. Files that differ:\n%s", o.PR, base, base, other)
	}
	return nil
}

// holds makes sure that the base on GitHub has these commits.
func holds(ctx context.Context, root, base string, commits ...string) error {
	newest, err := git.Fetch(ctx, root, base)
	if err != nil {
		return err
	}
	for _, commit := range commits {
		in, err := git.Contains(ctx, root, newest, commit)
		if err != nil {
			return err
		}
		if !in {
			return fmt.Errorf("%s doesn't hold %s", base, commit)
		}
	}
	return nil
}

// settled waits until GitHub knows the pushed commit and whether it can be merged. A pull
// request that had checks before gets them again. After a push, and in a repository with
// workflows, GitHub's checks get a moment to start.
func settled(ctx context.Context, o check.Options, head string, pushed, hadChecks bool) (pull.Request, error) {
	started := time.Now()
	_, noWorkflows := os.Stat(filepath.Join(o.Root, ".github", "workflows"))
	for {
		seen, err := pull.ForMerge(ctx, o.Root, o.PR)
		if err != nil {
			return pull.Request{}, err
		}
		if seen.Head == head && seen.Mergeable != "UNKNOWN" {
			failed, running := seen.Unfinished()
			has := len(seen.Checks) > 0
			switch {
			case len(failed) > 0 || len(running) > 0,
				has && !pushed,
				!hadChecks && !has && noWorkflows != nil,
				(has || !hadChecks) && time.Since(started) > checksStart:
				return seen, nil
			}
		}
		if time.Since(started) > patience {
			return pull.Request{}, refuse("GitHub has not caught up with the push after %s. Try again: the checks here won't run twice", patience)
		}
		select {
		case <-ctx.Done():
			return pull.Request{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

const (
	proofStart = "<!-- istack merge -->"
	proofEnd   = "<!-- /istack merge -->"
)

var (
	oldProof = regexp.MustCompile(`(?s)` + proofStart + `.*?` + proofEnd)
	heading  = regexp.MustCompile(`(?m)^## Local checks[ \t]*\r?$`)
)

// withProof puts the proof in the pull request's body: over the one from an earlier try, else
// under the "## Local checks" heading, else at the end. Nothing else in the body changes.
func withProof(body, proof string) string {
	block := proofStart + "\n" + proof + "\n" + proofEnd
	if at := oldProof.FindStringIndex(body); at != nil {
		return body[:at[0]] + block + body[at[1]:]
	}
	if at := heading.FindStringIndex(body); at != nil {
		return body[:at[1]] + "\n" + block + body[at[1]:]
	}
	return strings.TrimRight(body, "\r\n") + "\n\n## Local checks\n" + block + "\n"
}

// takeTurn waits until no other merge holds the lock. The system lets go of the
// lock when the process ends, however it ends. Before it waits it asks worthIt, because a pull
// request that would be refused should hear so now and not minutes later.
func takeTurn(ctx context.Context, lock string, out io.Writer, worthIt func() error) (io.Closer, error) {
	file, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for told := false; ; told = true {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = file.Close()
			return nil, fmt.Errorf("can't lock %s: %w", file.Name(), err)
		}
		if !told {
			if err := worthIt(); err != nil {
				_ = file.Close()
				return nil, err
			}
			fmt.Fprintln(out, "Another merge of this repository is going on. Waiting for my turn...")
		}
		select {
		case <-ctx.Done():
			_ = file.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
