package check

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/shell"
)

// With a "trunk:" line small pull requests go into main one by one, and the full run belongs to main
// and not to each of them. A merge runs the tests the project always wants, the pull request's own,
// and whatever failed in main's last full run, so while main is broken only its repair gets in.

// chosen is which test files are enough for one pull request.
type chosen struct {
	tests []string
	note  string
}

// Every run that left tests out has one of these in its summary.
const (
	someTests = "This merge runs "
	onlyAgain = "Only run again: "
)

// StillCounts reports whether a pass on the same files is enough for a merge now. One that left
// tests out was chosen by main's full runs of that moment, and a later one can ask for more.
func StillCounts(ctx context.Context, cfg config.Config, o Options, summary string) (bool, error) {
	if cfg.Trunk == 0 {
		return !strings.Contains(summary, someTests), nil
	}
	if !strings.Contains(summary, someTests) && !strings.Contains(summary, onlyAgain) {
		return true, nil
	}
	r := &run{Options: o, cfg: cfg}
	some, _, err := r.repair(ctx)
	if err != nil {
		return false, err
	}
	if some != nil && strings.Contains(summary, some.note()) {
		return true, nil
	}
	pick, _, err := r.choose(ctx)
	if pick == nil || err != nil {
		return false, err
	}
	if strings.Contains(summary, pick.note) {
		return true, nil
	}
	return r.ranMore(ctx, pick.tests, summary)
}

// mainBefore is how many steps of main a pass may be old.
const mainBefore = 100

// ranMore reports whether the pass is from before something of this branch got into main, and all
// these tests ran then: less belongs to the change now, on the same files.
func (r *run) ranMore(ctx context.Context, tests []string, summary string) (bool, error) {
	out, err := git.Output(ctx, r.Root, "rev-list", "--first-parent", "--skip=1", "--max-count="+strconv.Itoa(mainBefore), r.Base)
	if err != nil {
		return false, err
	}
	ran := false
	for base := range strings.Lines(out) {
		then := *r
		then.Base = strings.TrimSpace(base)
		pick, _, err := then.choose(ctx)
		if err != nil {
			return false, err
		}
		if pick == nil || !strings.Contains(summary, pick.note) {
			continue
		}
		// The note only counts the tests, so each place in main that fits it has to have them all.
		if slices.ContainsFunc(tests, func(name string) bool { return !slices.Contains(pick.tests, name) }) {
			return false, nil
		}
		ran = true
	}
	return ran, nil
}

// repair is plan, and with a "trunk:" line also what main asks for: a full run of its own spares a
// branch the tests that always run, but not what is owed in main.
func (r *run) repair(ctx context.Context) (some *plan, why string, err error) {
	some, why, err = r.plan(ctx)
	if some == nil || err != nil || r.cfg.Trunk == 0 {
		return some, why, err
	}
	runs, err := r.fullRunsIn(ctx, "HEAD")
	if err != nil {
		return nil, "", err
	}
	fresh, err := r.fresh(ctx, runs)
	if fresh == nil || err != nil {
		return nil, "", err
	}
	owed, useless, err := r.owed(ctx, runs)
	if useless != "" || err != nil {
		return nil, "", err
	}
	needsAll, err := r.list(ctx, []string{"diff", "--name-only", "--no-renames", some.from.Commit, "HEAD"}, r.cfg.Full)
	if len(needsAll) > 0 || err != nil {
		return nil, "", err
	}
	some.main = slices.DeleteFunc(owed, func(name string) bool { return slices.Contains(some.owed, name) })
	some.owed = slices.Concat(some.owed, some.main)
	return some, "", nil
}

// trunk runs the tests for a merge of a project with a "trunk:" line.
func (r *run) trunk(ctx context.Context, c config.Check, vitest, head, file, log string, env []string) (shell.Result, string, error) {
	pick, why, err := r.choose(ctx)
	if err != nil {
		return shell.Result{}, "", err
	}
	if pick != nil {
		fmt.Fprintln(r.Stdout, "Not every test runs. "+pick.note)
		names := make([]string, len(pick.tests))
		for i, name := range pick.tests {
			names[i] = quote("./" + name)
		}
		// "related" takes whole paths. "run" would take every path that holds one of them.
		result, err := shell.Quiet(ctx, r.Root, vitest+" related --run"+reportTo(file)+" "+strings.Join(names, " "), log, env)
		if err != nil || result.Reason != "" {
			return result, pick.note, err
		}
		ran, _, problem := readReport(r.Root, file)
		left := slices.DeleteFunc(pick.tests, func(name string) bool { return slices.Contains(ran, name) })
		if problem == "" && len(left) > 0 {
			problem = "it left out " + strings.Join(left, ", ")
		}
		if problem == "" {
			return result, fmt.Sprintf("%s. %s ran now", pick.note, files(len(ran), "test file")), nil
		}
		why = "running only some tests did not work: " + problem
	}
	fmt.Fprintln(r.Stdout, "Every test runs: "+why)
	result, err := r.everyTest(ctx, c, head, file, log, env)
	return result, "Every test ran: " + why, err
}

// choose returns nil, and why, when every test has to run.
func (r *run) choose(ctx context.Context) (pick *chosen, why string, err error) {
	runs, err := r.fullRunsIn(ctx, "HEAD")
	if err != nil {
		return nil, "", err
	}
	if len(runs) == 0 {
		return nil, "main has no full run from the last 7 days", nil
	}
	fresh, err := r.fresh(ctx, runs)
	if err != nil {
		return nil, "", err
	}
	if fresh == nil {
		return nil, fmt.Sprintf("something in main has waited more than %d hours for a full run", r.cfg.Trunk), nil
	}
	owed, useless, err := r.owed(ctx, runs)
	if err != nil || useless != "" {
		return nil, useless, err
	}

	diff := []string{"diff", "--name-only", "--no-renames", r.Base, "HEAD"}
	// A guard is not among them: the checks it holds rules for run in full in every merge.
	needsAll, err := r.list(ctx, diff, r.cfg.Full)
	if err != nil {
		return nil, "", err
	}
	if len(needsAll) > 0 {
		return nil, needsAll[0] + " changed, and it can change what any test does", nil
	}
	changed, err := r.list(ctx, diff, []string{"."})
	if err != nil {
		return nil, "", err
	}
	tests, err := r.list(ctx, []string{"ls-files"}, r.cfg.Tests)
	if err != nil {
		return nil, "", err
	}
	always, err := r.list(ctx, []string{"ls-files"}, r.cfg.Always)
	if err != nil {
		return nil, "", err
	}
	for _, name := range owed {
		if !slices.Contains(tests, name) {
			return nil, name + " failed in the last full run and is gone now", nil
		}
	}
	naming, err := r.naming(ctx, changed)
	if err != nil {
		return nil, "", err
	}

	own := slices.DeleteFunc(slices.Clone(tests), func(test string) bool {
		return !slices.Contains(naming, test) && !slices.ContainsFunc(changed, func(file string) bool {
			return file == test || stem(file) == stem(test)
		})
	})
	always = slices.DeleteFunc(always, func(name string) bool { return !slices.Contains(tests, name) })
	all := slices.Compact(slices.Sorted(slices.Values(slices.Concat(always, own, owed))))
	if len(all) == 0 {
		return nil, "no test is known to belong to this change", nil
	}
	note := fmt.Sprintf("Main's last full run was on %s, on %s, %s. "+someTests+"%s: the %d that always run and the %d that belong to this change",
		fresh.Commit[:min(9, len(fresh.Commit))], fresh.Where, fresh.When.Format("2006-01-02 15:04 UTC"), files(len(all), "test file"), len(always), len(own))
	if len(owed) > 0 {
		note += ", and what failed in the last full run, which has to pass before anything is merged: " + strings.Join(owed, ", ")
	}
	return &chosen{all, note}, "", nil
}

// list runs a git command that prints paths, only for these paths.
func (r *run) list(ctx context.Context, command, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil // git would take no path as every path.
	}
	out, err := git.Output(ctx, r.Root, slices.Concat(command, []string{"-z", "--"}, paths)...)
	return git.Paths(out), err
}

// fresh returns the newest full run that main hasn't left behind for too long, nil without one.
func (r *run) fresh(ctx context.Context, runs []fullRun) (*fullRun, error) {
	var fresh *fullRun
	for i := range runs {
		late, err := r.late(ctx, runs[i])
		if err != nil {
			return nil, err
		}
		if !late && (fresh == nil || runs[i].When.After(fresh.When)) {
			fresh = &runs[i]
		}
	}
	return fresh, nil
}

// owed returns the test files that these full runs leave open. useless says why nothing can be
// built on one of them, and is "" when something can.
func (r *run) owed(ctx context.Context, runs []fullRun) (owed []string, useless string, err error) {
	last, err := r.newestOnly(ctx, runs)
	if err != nil {
		return nil, "", err
	}
	for _, f := range last {
		if f.Useless != "" {
			return nil, f.Useless, nil
		}
		owed = append(owed, f.Owed...)
	}
	return slices.Compact(slices.Sorted(slices.Values(owed))), "", nil
}

// stem is what a file and its test share: cash for pages/cash.tsx and cash.test.ts.
func stem(file string) string {
	name, _, _ := strings.Cut(path.Base(file), ".")
	return name
}

// late reports whether something has been in main for longer than the project allows without being
// part of this full run.
func (r *run) late(ctx context.Context, f fullRun) (bool, error) {
	tree, err := git.Output(ctx, r.Root, "rev-parse", f.Commit+"^{tree}")
	if err != nil {
		return false, err
	}
	out, err := git.Output(ctx, r.Root, "log", "--first-parent", "--format=%ct %T", r.Base, "^"+f.Commit)
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(out) {
		at, files, _ := strings.Cut(strings.TrimSpace(line), " ")
		seconds, err := strconv.ParseInt(at, 10, 64)
		if err != nil {
			return false, err
		}
		// A merge right after a full run holds the very files that ran.
		if files != tree && time.Since(time.Unix(seconds, 0)) > time.Duration(r.cfg.Trunk)*time.Hour {
			return true, nil
		}
	}
	return false, nil
}

// fullRunsIn returns the full runs on commits that are part of head.
func (r *run) fullRunsIn(ctx context.Context, head string) ([]fullRun, error) {
	kept, err := r.keptFull(ctx)
	if err != nil {
		return nil, err
	}
	var runs []fullRun
	for _, text := range kept {
		var f fullRun
		if err := json.Unmarshal([]byte(text), &f); err != nil {
			return nil, fmt.Errorf("a full run that was kept can't be read: %w", err)
		}
		if time.Since(f.When) > passLasts {
			continue
		}
		// A commit that git doesn't have here is no part of this branch either.
		if in, err := git.Contains(ctx, r.Root, head, f.Commit); err == nil && in {
			runs = append(runs, f)
		}
	}
	return runs, nil
}

// newestOnly leaves out each full run that a later one followed on the same files or on newer ones.
// One on another branch is no answer to what failed in main, however late it ran.
func (r *run) newestOnly(ctx context.Context, runs []fullRun) ([]fullRun, error) {
	var last []fullRun
	for _, f := range runs {
		followed := false
		for _, g := range runs {
			if !g.When.After(f.When) {
				continue
			}
			in, err := git.Contains(ctx, r.Root, g.Commit, f.Commit)
			if err != nil {
				return nil, err
			}
			followed = followed || in
		}
		if !followed {
			last = append(last, f)
		}
	}
	return last, nil
}
