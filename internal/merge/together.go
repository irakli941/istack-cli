package merge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/check"
	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/ledger"
	"github.com/irakli941/istack-cli/internal/pull"
)

// Together joins several pull requests in one branch on top of the newest base, checks them there
// once, and merges that branch through a pull request of its own. GitHub then marks each of them
// as merged, because the base holds their commits.
func Together(ctx context.Context, o check.Options, numbers []int) error {
	worthIt := func() error {
		if err := git.Clean(ctx, o.Root); err != nil {
			return RefusedError{err.Error()}
		}
		_, err := each(ctx, o, numbers)
		return err
	}
	what := "PRs " + list(numbers)
	return inTurn(ctx, o, what, worthIt, func(turn *ledger.Turn) error {
		if err := git.Clean(ctx, o.Root); err != nil {
			return RefusedError{err.Error()}
		}
		back, err := git.Output(ctx, o.Root, "branch", "--show-current")
		if err != nil {
			return err
		}
		joined := "together-" + strings.ReplaceAll(list(slices.Sorted(slices.Values(numbers))), ", ", "-")
		if err := enter(ctx, o.Root, joined); err != nil {
			return err
		}
		if err := retry("What is merged", func() (bool, error) { return tryTogether(ctx, o, numbers, joined, turn) }); err != nil {
			if back != "" && back != joined {
				fmt.Fprintf(o.Stdout, "\nThis checkout is on the branch %s now, where they are joined. To go back: git switch %s\n", joined, back)
			}
			return err
		}
		if back != "" && back != joined {
			if _, err := git.Output(ctx, o.Root, "switch", "--quiet", back); err != nil {
				fmt.Fprintf(o.Stderr, "could not go back to the branch %s: %v\n", back, err)
			}
		}
		return nil
	})
}

func list(numbers []int) string {
	words := make([]string, len(numbers))
	for i, n := range numbers {
		words[i] = strconv.Itoa(n)
	}
	return strings.Join(words, ", ")
}

// each reads the pull requests and refuses one that can't be merged whatever it holds.
func each(ctx context.Context, o check.Options, numbers []int) ([]pull.Request, error) {
	requests := make([]pull.Request, len(numbers))
	for i, n := range numbers {
		request, err := pull.ForMerge(ctx, o.Root, n)
		if err != nil {
			return nil, err
		}
		if err := open(request); err != nil {
			return nil, err
		}
		failed, running := request.Unfinished()
		if len(failed)+len(running) > 0 {
			return nil, refuse("GitHub's own checks of PR %d are not done or failed: %s", n, strings.Join(slices.Concat(failed, running), ", "))
		}
		requests[i] = request
	}
	return requests, nil
}

// enter goes to the branch that joins them. One from an earlier try goes on where it was, also
// one from another machine, because somebody may have settled a clash there.
func enter(ctx context.Context, root, joined string) error {
	there, err := git.Output(ctx, root, "ls-remote", "origin", "refs/heads/"+joined)
	if err != nil {
		return err
	}
	if _, err := git.Output(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/"+joined); err == nil {
		if _, err := git.Output(ctx, root, "switch", "--quiet", joined); err != nil || there == "" {
			return err
		}
		theirs, err := git.Fetch(ctx, root, joined)
		if err != nil {
			return err
		}
		if _, problem := git.Output(ctx, root, "merge", "--ff", "--no-edit", theirs); problem != nil {
			undo(ctx, root)
			return refuse("another machine joined these pull requests too, in a way that clashes with the branch %s here. To go on from the other one, delete this one: git switch main && git branch -D %s", joined, joined)
		}
		return nil
	}
	from := "main"
	if there != "" {
		from = joined
	}
	start, err := git.Fetch(ctx, root, from)
	if err != nil {
		return err
	}
	_, err = git.Output(ctx, root, "switch", "--quiet", "--no-track", "--create", joined, start)
	return err
}

// tryTogether joins, checks and merges once. It reports false when the base or one of the pull
// requests moved on, so what was checked is not what would be merged.
func tryTogether(ctx context.Context, o check.Options, numbers []int, joined string, turn *ledger.Turn) (merged bool, err error) {
	requests, err := each(ctx, o, numbers)
	if err != nil {
		return false, err
	}
	base := requests[0].Base
	if err := bringIn(ctx, o, base); err != nil {
		return false, err
	}
	main, err := git.Output(ctx, o.Root, "rev-parse", "FETCH_HEAD")
	if err != nil {
		return false, err
	}
	for _, r := range requests {
		if err := join(ctx, o, r); err != nil {
			return false, err
		}
	}
	if err := onlyTheirs(ctx, o.Root, joined, main, requests); err != nil {
		return false, err
	}
	cfg, err := config.Load(o.Root)
	if err != nil {
		return false, err
	}
	notes, err := held(ctx, o, cfg, main, requests)
	if err != nil {
		return false, err
	}
	if _, err := git.Fetch(ctx, o.Root, base); err != nil { // byHand reads FETCH_HEAD.
		return false, err
	}
	steps, err := byHand(ctx, o.Root, cfg.After)
	if err != nil {
		return false, err
	}
	o.Base = main
	summary, err := checked(ctx, cfg, o)
	if err != nil {
		if refused, ok := errors.AsType[RefusedError](err); ok {
			return false, refuse("%s. Each pull request may pass by itself. Leave out the one that breaks the others, and merge the rest", refused.Why)
		}
		return false, err
	}

	// Only what was joined is merged. A commit pushed since would be left behind.
	now, err := each(ctx, o, numbers)
	if err != nil {
		return false, err
	}
	for i := range now {
		if now[i].Head != requests[i].Head {
			fmt.Fprintf(o.Stdout, "PR %d got new commits while the checks ran\n", numbers[i])
			return false, nil
		}
	}
	if onTop, err := onNewest(ctx, o.Root, base); !onTop || err != nil {
		return false, err
	}
	request, fresh, err := publish(ctx, o, joined, requests)
	if err != nil {
		return false, err
	}
	o.PR = request.Number
	lines := slices.Concat([]string{summary}, notes, steps)
	if merged, err = land(ctx, o, request, strings.Join(lines, "\n"), turn, fresh); !merged || err != nil {
		return merged, err
	}
	if err := marked(ctx, o, numbers); err != nil {
		return true, askedError{err}
	}
	return true, nil
}

// join merges the newest commit of one pull request into the branch this checkout is on.
func join(ctx context.Context, o check.Options, r pull.Request) error {
	if _, err := git.Fetch(ctx, o.Root, r.Branch); err != nil {
		return err
	}
	in, err := git.Contains(ctx, o.Root, "HEAD", r.Head)
	if in || err != nil {
		return err
	}
	fmt.Fprintf(o.Stdout, "Joining PR %d: %s\n", r.Number, r.Title)
	_, problem := git.Output(ctx, o.Root, "merge", "--no-ff", "-m", fmt.Sprintf("Join PR %d: %s", r.Number, r.Title), r.Head)
	if problem == nil {
		return nil
	}
	clashes := undo(ctx, o.Root)
	if clashes == "" {
		return problem
	}
	return refuse("PR %d changes the same lines as main or as one before it. On this branch, run: git merge %s, settle them, commit, then the same istack merge again. Or leave PR %d out\n%s", r.Number, r.Head, r.Number, clashes)
}

// onlyTheirs makes sure that the joined branch adds nothing of its own: whatever needs code to work
// together belongs in one of the pull requests, where it is reviewed. Pages may be put in order,
// and a merge may change the files that clashed in it.
func onlyTheirs(ctx context.Context, root, joined, main string, requests []pull.Request) error {
	added := []string{"HEAD", "^" + main}
	for _, r := range requests {
		added = append(added, "^"+r.Head)
	}
	but := []string{"--", ".", ":(exclude)docs"}
	own, err := git.Output(ctx, root, slices.Concat([]string{"log", "--no-merges", "--format=%h %s"}, added, but)...)
	if err != nil {
		return err
	}
	var strays []string
	if own != "" {
		strays = strings.Split(own, "\n")
	}
	merges, err := git.Output(ctx, root, slices.Concat([]string{"rev-list", "--merges", "--parents"}, added)...)
	if err != nil {
		return err
	}
	for line := range strings.Lines(merges) {
		commits := strings.Fields(line)
		more, err := beyond(ctx, root, commits[0], commits[1:], but)
		if err != nil {
			return err
		}
		if len(more) > 0 {
			strays = append(strays, fmt.Sprintf("%s, a merge that also changes %s", commits[0][:9], strings.Join(more, ", ")))
		}
	}
	if strays == nil {
		return nil
	}
	return refuse("the joined branch holds something that is in none of the pull requests. Push it to the one it belongs to, so it is reviewed there. When it is what a pull request held before it was rebased, or to start afresh, delete the branch %s here, and on GitHub when it is there too\n%s", joined, strings.Join(strays, "\n"))
}

// beyond lists the files a merge commit changes that git would have merged by itself.
func beyond(ctx context.Context, root, merge string, parents, paths []string) ([]string, error) {
	if len(parents) != 2 {
		return []string{fmt.Sprintf("%d branches at once", len(parents))}, nil
	}
	out, err := git.Output(ctx, root, append([]string{"show", "--remerge-diff", "--no-renames", "--name-only", "-z", "--format=", merge}, paths...)...)
	changed := git.Paths(out)
	if err != nil || len(changed) == 0 {
		return nil, err
	}
	clashed, err := git.Clashes(ctx, root, parents[0], parents[1])
	return slices.DeleteFunc(changed, func(file string) bool { return slices.Contains(clashed, file) }), err
}

// held holds each pull request to the rules by itself, as if it were merged alone, and the joined
// branch to the ones about an unfinished merge. It returns what they said.
func held(ctx context.Context, o check.Options, cfg config.Config, main string, requests []pull.Request) (notes []string, err error) {
	scratch, err := os.MkdirTemp("", "istack-together-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	var problems []string
	for _, r := range requests {
		// The rules read the commit a checkout is on. This one has no files, which they don't read.
		place := filepath.Join(scratch, strconv.Itoa(r.Number))
		if _, err := git.Output(ctx, o.Root, "worktree", "add", "--quiet", "--detach", "--no-checkout", place, r.Head); err != nil {
			return nil, err
		}
		// No session: joining is one task, whoever did the ones in it.
		verdicts, err := pull.Rules(ctx, place, cfg, r, o.Events, "")
		_, gone := git.Output(context.WithoutCancel(ctx), o.Root, "worktree", "remove", "--force", place)
		if err != nil {
			return nil, err
		}
		if gone != nil {
			return nil, gone
		}
		if err := broken(verdicts); err != nil {
			problems = append(problems, fmt.Sprintf("PR %d: %v", r.Number, err))
		}
		notes = append(notes, fmt.Sprintf("\nPR %d, %s", r.Number, r.Title))
		notes = append(notes, passes(verdicts)...)
	}
	verdicts, err := pull.Unsettled(ctx, o.Root, main, requests)
	if err != nil {
		return nil, err
	}
	if err := broken(verdicts); err != nil {
		problems = append(problems, fmt.Sprintf("joined: %v", err))
	}
	if problems != nil {
		return nil, RefusedError{strings.Join(problems, "\n")}
	}
	return notes, nil
}

// publish pushes the joined branch and gives it a pull request, or finds the one it has. fresh says
// that GitHub had not seen the commit before.
func publish(ctx context.Context, o check.Options, joined string, requests []pull.Request) (request pull.Request, fresh bool, err error) {
	head, err := git.Output(ctx, o.Root, "rev-parse", "HEAD")
	if err != nil {
		return request, false, err
	}
	there, err := git.Output(ctx, o.Root, "ls-remote", "origin", "refs/heads/"+joined)
	if err != nil {
		return request, false, err
	}
	if _, err := git.Output(ctx, o.Root, "push", "--quiet", "origin", "HEAD:refs/heads/"+joined); err != nil {
		return request, false, err
	}
	numbers := make([]string, len(requests))
	var body strings.Builder
	body.WriteString("These pull requests were joined in one branch and checked together. Each was reviewed by itself. Merging this one merges them all.\n\n")
	for i, r := range requests {
		numbers[i] = fmt.Sprintf("#%d", r.Number)
		fmt.Fprintf(&body, "- #%d %s\n", r.Number, r.Title)
	}
	request, err = pull.OpenFor(ctx, o.Root, joined, requests[0].Base, "Merge "+strings.Join(numbers, ", ")+" together", body.String())
	for _, r := range requests {
		request.Checks = append(request.Checks, r.Checks...) // It will get the checks that they got.
	}
	return request, !strings.HasPrefix(there, head), err
}

// marked waits until GitHub shows each pull request as merged. Their commits are in the base
// already, so one that it is slow with is only named.
func marked(ctx context.Context, o check.Options, numbers []int) error {
	started := time.Now()
	for {
		var open []int
		for _, n := range numbers {
			if r, err := pull.View(ctx, o.Root, n); err != nil || r.State != "MERGED" {
				open = append(open, n)
			}
		}
		if len(open) == 0 {
			fmt.Fprintf(o.Stdout, "GitHub shows PRs %s as merged\n", list(numbers))
			return nil
		}
		if time.Since(started) > patience {
			fmt.Fprintf(o.Stdout, "Their commits are all in main, but GitHub doesn't show PRs %s as merged yet. Look again later\n", list(open))
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
