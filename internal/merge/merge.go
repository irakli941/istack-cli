// Package merge is the one way a pull request reaches main. It merges exactly the files that
// passed every check, on top of the newest main, and writes the proof into the pull request.
package merge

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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/irakli941/istack-cli/internal/check"
	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/pull"
)

const (
	// main can move while the checks run, when another machine merges. Past this many times
	// something is wrong.
	maxTries = 3
	// How long GitHub gets to see a push and work out whether it can merge.
	patience = time.Minute
)

// RefusedError says why a pull request may not be merged yet.
type RefusedError struct{ Why string }

func (r RefusedError) Error() string { return r.Why }

func refuse(format string, args ...any) error { return RefusedError{fmt.Sprintf(format, args...)} }

// Run merges pull request o.PR. It returns a RefusedError when the pull request is not ready.
func Run(ctx context.Context, cfg config.Config, o check.Options) error {
	// Two merges at once would each check a main the other is about to change.
	turn, err := takeTurn(ctx, o.Root, o.Stdout)
	if err != nil {
		return err
	}
	defer turn.Close()

	request, err := ready(ctx, o)
	if err != nil {
		return err
	}
	verdicts, err := pull.Rules(ctx, o.Root, cfg, request)
	if err != nil {
		return err
	}
	if err := broken(verdicts); err != nil {
		return err
	}

	for range maxTries {
		summary, err := checked(ctx, cfg, o, request.Base)
		if err != nil {
			return err
		}
		newest, err := git.Fetch(ctx, o.Root, request.Base)
		if err != nil {
			return err
		}
		if onTop, err := git.Contains(ctx, o.Root, "HEAD", newest); err != nil {
			return err
		} else if onTop {
			lines := []string{summary}
			for _, v := range verdicts {
				lines = append(lines, fmt.Sprintf("- pass %s: %s", v.Rule, v.Note))
			}
			return land(ctx, o, request, strings.Join(lines, "\n"))
		}
	}
	return refuse("%s changed %d times while the checks ran. Try again when it is quiet", request.Base, maxTries)
}

// ready reads the pull request and checks that this checkout is its branch, with nothing beside
// the commits.
func ready(ctx context.Context, o check.Options) (pull.Request, error) {
	if err := git.Clean(ctx, o.Root); err != nil {
		return pull.Request{}, RefusedError{err.Error()}
	}
	request, err := pull.View(ctx, o.Root, o.PR, o.Stderr)
	if err != nil {
		return pull.Request{}, err
	}
	branch, err := git.Output(ctx, o.Root, "rev-parse", "--abbrev-ref", "HEAD")
	switch {
	case err != nil:
		return pull.Request{}, err
	case request.State != "OPEN":
		return pull.Request{}, refuse("PR %d is %s", o.PR, strings.ToLower(request.State))
	case request.Draft:
		return pull.Request{}, refuse("PR %d is a draft. When it is done: gh pr ready %d", o.PR, o.PR)
	case request.Fork:
		return pull.Request{}, refuse("PR %d comes from a fork, so someone else's code would run here. Read it and merge it on GitHub", o.PR)
	case request.Branch != branch:
		return pull.Request{}, refuse("PR %d is the branch %s and this checkout is on %s. Go to its checkout first", o.PR, request.Branch, branch)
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

// checked brings the newest base into the branch and makes sure every check passed on the result.
func checked(ctx context.Context, cfg config.Config, o check.Options, base string) (summary string, err error) {
	newest, err := git.Fetch(ctx, o.Root, base)
	if err != nil {
		return "", err
	}
	onTop, err := git.Contains(ctx, o.Root, "HEAD", newest)
	if err != nil {
		return "", err
	}
	if !onTop {
		fmt.Fprintf(o.Stdout, "Bringing the newest %s into this branch\n", base)
		if _, err := git.Output(ctx, o.Root, "merge", "--no-edit", newest); err != nil {
			_, _ = git.Output(context.WithoutCancel(ctx), o.Root, "merge", "--abort")
			return "", refuse("%s and this branch change the same lines. Run: git merge origin/%s, settle them, commit, then try again", base, base)
		}
	}
	if summary, err = check.Passed(ctx, o.Root); err != nil {
		return "", err
	}
	if summary != "" {
		fmt.Fprintln(o.Stdout, "Every check already passed on exactly these files")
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
		return "", refuse("the checks passed but changed files in the checkout, so what passed is not what would be merged. See: git status")
	}
	return summary, nil
}

// land pushes the checked commit, waits until GitHub has it, writes the summary into the pull
// request and merges that commit and no other.
func land(ctx context.Context, o check.Options, request pull.Request, summary string) error {
	head, err := git.Output(ctx, o.Root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if request.Head != head {
		if _, err := git.Output(ctx, o.Root, "push", "origin", "HEAD:refs/heads/"+request.Branch); err != nil {
			return err
		}
	}
	// A repository whose GitHub checks ran before will run them on this commit too.
	seen, err := settled(ctx, o, head, len(request.Checks) > 0)
	if err != nil {
		return err
	}
	failed, running := seen.Unfinished()
	switch {
	case seen.Mergeable == "CONFLICTING":
		return refuse("GitHub sees a conflict in PR %d", o.PR)
	case len(failed) > 0:
		return refuse("GitHub's own checks failed: %s", strings.Join(failed, ", "))
	case len(running) > 0:
		return refuse("GitHub's own checks are still running. Wait with: gh pr checks %d --watch, then try again. The checks here won't run twice", o.PR)
	}

	proof := fmt.Sprintf("Checked by `istack merge` on %s, %s\n%s", head[:9], time.Now().UTC().Format("2006-01-02 15:04 UTC"), summary)
	if err := gh(ctx, o, withProof(seen.Body, proof), "pr", "edit", strconv.Itoa(o.PR), "--body-file", "-"); err != nil {
		return err
	}
	if err := gh(ctx, o, "", "pr", "merge", strconv.Itoa(o.PR), "--merge", "--match-head-commit", head); err != nil {
		return err
	}
	fmt.Fprintf(o.Stdout, "\nMerged PR %d into %s\n%s\n", o.PR, request.Base, proof)
	return nil
}

// settled waits until GitHub knows the pushed commit and whether it can be merged.
func settled(ctx context.Context, o check.Options, head string, hasChecks bool) (pull.Request, error) {
	deadline := time.Now().Add(patience)
	for {
		seen, err := pull.View(ctx, o.Root, o.PR, o.Stderr)
		if err != nil {
			return pull.Request{}, err
		}
		if seen.Head == head && seen.Mergeable != "UNKNOWN" && (len(seen.Checks) > 0 || !hasChecks) {
			return seen, nil
		}
		if time.Now().After(deadline) {
			return pull.Request{}, refuse("GitHub has not caught up with the push after %s. Try again: the checks here won't run twice", patience)
		}
		select {
		case <-ctx.Done():
			return pull.Request{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func gh(ctx context.Context, o check.Options, stdin string, args ...string) error {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = o.Root
	cmd.Stdin = strings.NewReader(stdin)
	var said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &said, &said
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh %s: %w: %s", strings.Join(args[:2], " "), err, strings.TrimSpace(said.String()))
	}
	return nil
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

// takeTurn waits until no other merge of this repository is going on. The system lets go of the
// lock when the process ends, however it ends.
func takeTurn(ctx context.Context, root string, out io.Writer) (io.Closer, error) {
	folder, err := git.Keep(ctx, root)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(folder, "merge.lock"), os.O_CREATE|os.O_RDWR, 0o600)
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
