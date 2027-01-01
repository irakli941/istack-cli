package check

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/ledger"
	"github.com/irakli941/istack-cli/internal/pull"
	"github.com/irakli941/istack-cli/internal/shell"
)

// A full run of the tests can take a quarter of an hour, and most of what fails in it is a test at
// fault. So a merge doesn't repeat all of them after a small repair: the newest full run on the
// branch counts, with the tests that failed and the ones the repair touches run again.

const (
	fullRuns = "fullruns" // The ledger allows no dash in it.
	// More failed test files than this, and the fault is not in a few tests.
	mostFailed = 10
	// The limit for changes to the program since the full run, all of them together.
	mostFiles = 5
	mostLines = 50
)

// The one runner that can tell which tests a change touches, called with nothing of its own: an
// option could leave tests out.
var plainVitest = regexp.MustCompile(`^((?:(?:npx|bunx|yarn|pnpm|pnpm exec) )?vitest) run$`)

// Code whose importers vitest can follow. A test can use any other file without a trace.
var followed = []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"}

// fullRun is a run of every test, and which test files don't count as passed since.
type fullRun struct {
	Commit string
	Where  string // the kind of machine
	When   time.Time
	Files  int      // how many test files ran
	Failed []string // the ones that failed in it
	Owed   []string // the same, and the ones that failed when only some were run again
	Stray  []string // the ones that failed only because an error outside their tests came from them
	// Why nothing can be built on it, "" when something can.
	Useless string
}

// plan is which tests to run again, and what the summary says about it.
type plan struct {
	from    fullRun
	owed    []string // test files that have to be in the report
	main    []string // the ones of them that failed in main
	touched []string // changed files
	unseen  []string // changed screens
	readers []string // tests that name a changed file
}

// tests runs the project's tests: all of them, or only some when o.Base is set and the newest full
// run on this branch leaves only those open. note is for the summary.
func (r *run) tests(ctx context.Context, c config.Check, log string, env []string) (result shell.Result, note string, err error) {
	vitest := plainVitest.FindStringSubmatch(c.Command)
	if vitest == nil || git.Clean(ctx, r.Root) != nil {
		result, err = shell.Quiet(ctx, r.Root, c.Command, log, env)
		return result, "", err
	}
	head, err := git.Output(ctx, r.Root, "rev-parse", "HEAD")
	if err != nil {
		return result, "", err
	}
	file := strings.TrimSuffix(log, ".log") + ".json"
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return result, "", err
	}
	some, why, err := r.repair(ctx)
	if err != nil {
		return result, "", err
	}
	if r.cfg.Trunk > 0 && r.Base != "" && some == nil {
		return r.trunk(ctx, c, vitest[1], head, file, log, env)
	}
	if some == nil {
		if why != "" {
			fmt.Fprintln(r.Stdout, "Every test runs: "+why)
		}
		result, err = r.everyTest(ctx, c, head, file, log, env)
		return result, "", err
	}

	note = some.note()
	fmt.Fprintln(r.Stdout, "Not every test runs. "+note)
	names := slices.Compact(slices.Sorted(slices.Values(slices.Concat(some.owed, some.touched, some.readers))))
	if len(names) == 0 {
		return result, note, nil
	}
	for i, name := range names {
		names[i] = quote("./" + name)
	}
	command := vitest[1] + " related --run" + reportTo(file) + " " + strings.Join(names, " ")
	if result, err = shell.Quiet(ctx, r.Root, command, log, env); err != nil {
		return result, "", err
	}
	ran, failed, problem := readReport(r.Root, file)
	if result.Reason != "" {
		stray, known := strayFrom(log, ran)
		failed = append(failed, stray...)
		some.from.Owed = slices.Compact(slices.Sorted(slices.Values(slices.Concat(some.from.Owed, failed))))
		if problem != "" || len(failed) == 0 || !known {
			some.from.Useless = "the last run of some tests broke off"
		}
		return result, note, r.keepFull(ctx, some.from)
	}
	left := slices.DeleteFunc(slices.Clone(some.owed), func(name string) bool { return slices.Contains(ran, name) })
	if problem == "" && len(left) > 0 {
		problem = "it left out " + strings.Join(left, ", ")
	}
	if problem != "" {
		some.from.Useless = "running only some tests did not work: " + problem
		if err := r.keepFull(ctx, some.from); err != nil {
			return result, "", err
		}
		fmt.Fprintln(r.Stdout, some.from.Useless)
		return r.tests(ctx, c, log, env) // All of them now, because the full run is of no use any more.
	}
	return result, fmt.Sprintf("%s. %d test files ran now", note, len(ran)), nil
}

func reportTo(file string) string {
	return " --bail=0 --reporter=default --reporter=json --outputFile.json=" + quote(file)
}

// everyTest runs all of them and keeps how it went for the next merge.
func (r *run) everyTest(ctx context.Context, c config.Check, head, file, log string, env []string) (shell.Result, error) {
	// What an earlier try left must not count for this one.
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return shell.Result{}, err
	}
	result, err := shell.Quiet(ctx, r.Root, c.Command+reportTo(file), log, env)
	if err != nil {
		return result, err
	}
	return result, r.keepFull(ctx, readFull(r.Root, head, file, log, result))
}

// plan decides which tests are enough. It returns nil when every test has to run, and why when
// there was a full run to build on.
func (r *run) plan(ctx context.Context) (some *plan, why string, err error) {
	if r.Base == "" {
		return nil, "", nil
	}
	from, err := r.newestFull(ctx)
	if from == nil || err != nil {
		return nil, "", err
	}
	if from.Useless != "" {
		return nil, from.Useless, nil
	}
	if len(from.Owed) > mostFailed {
		return nil, fmt.Sprintf("%d test files failed since the full run started, and more than %d are too many to run again by themselves", len(from.Owed), mostFailed), nil
	}
	for _, name := range from.Owed {
		if _, err := os.Stat(filepath.Join(r.Root, filepath.FromSlash(name))); err != nil {
			return nil, name + " failed in the full run and is gone now", nil //nolint:nilerr // Whatever hides the file, it can't run.
		}
	}

	changed := func(paths ...string) ([]string, error) {
		out, err := git.Output(ctx, r.Root, append([]string{"diff", "--name-only", "-z", "--no-renames", from.Commit, "HEAD", "--"}, paths...)...)
		return git.Paths(out), err
	}
	matching := func(paths []string) ([]string, error) {
		if len(paths) == 0 {
			return nil, nil // git would take no path as every path.
		}
		return changed(paths...)
	}
	all, err := changed()
	if err != nil {
		return nil, "", err
	}
	guards, err := matching(slices.Concat(pull.GuardFiles, r.cfg.Guards))
	if err != nil {
		return nil, "", err
	}
	if len(guards) > 0 {
		return nil, guards[0] + " changed since the full run, and it holds the rules", nil
	}
	tests, err := matching(r.cfg.Tests)
	if err != nil {
		return nil, "", err
	}
	light, err := matching(r.cfg.Light)
	if err != nil {
		return nil, "", err
	}
	screens, err := matching(r.cfg.Screens)
	if err != nil {
		return nil, "", err
	}

	some = &plan{from: *from, owed: from.Owed}
	var program []string
	for _, name := range all {
		isPage := strings.HasPrefix(name, "docs/") && strings.HasSuffix(name, ".md")
		isTest := slices.Contains(tests, name)
		switch {
		case isPage, isTest, slices.Contains(light, name):
		case !slices.Contains(followed, path.Ext(name)):
			return nil, name + " changed since the full run, and nothing tells which tests use it", nil
		default:
			program = append(program, name)
		}
		if !isPage {
			some.touched = append(some.touched, name)
		}
		if !isTest && slices.Contains(screens, name) {
			some.unseen = append(some.unseen, name)
		}
	}
	lines, err := r.linesChanged(ctx, from.Commit, program)
	if err != nil {
		return nil, "", err
	}
	if len(program) > mostFiles || lines > mostLines {
		return nil, fmt.Sprintf("%d lines in %d files of the program changed since the full run. Up to %d lines in %d files count as a small repair", lines, len(program), mostLines, mostFiles), nil
	}
	some.readers, err = r.naming(ctx, all)
	return some, "", err
}

func (r *run) linesChanged(ctx context.Context, from string, files []string) (int, error) {
	if len(files) == 0 {
		return 0, nil
	}
	out, err := git.Output(ctx, r.Root, append([]string{"--literal-pathspecs", "diff", "--numstat", "--no-renames", from, "HEAD", "--"}, files...)...)
	if err != nil {
		return 0, err
	}
	total := 0
	for line := range strings.Lines(out) {
		for _, word := range strings.Fields(line)[:2] {
			count, err := strconv.Atoi(word)
			if err != nil { // "-" is a file that git can't count the lines of.
				count = mostLines + 1
			}
			total += count
		}
	}
	return total, nil
}

// naming returns the tests that hold the path of a changed file: they may read it as a text.
func (r *run) naming(ctx context.Context, files []string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	args := []string{"grep", "-l", "-z", "-F"}
	for _, file := range files {
		args = append(args, "-e", file)
	}
	out, err := git.Output(ctx, r.Root, slices.Concat(args, []string{"HEAD", "--"}, r.cfg.Tests)...)
	if git.ExitCode(err) == 1 { // No test names one.
		return nil, nil
	}
	names := git.Paths(out)
	for i := range names {
		names[i] = strings.TrimPrefix(names[i], "HEAD:")
	}
	return names, err
}

func (p plan) note() string {
	failed := "no test file failed"
	if n := len(p.from.Failed); n > 0 {
		failed = fmt.Sprintf("%s failed: %s", files(n, "test file"), strings.Join(p.from.Failed, ", "))
	}
	if len(p.from.Stray) > 0 {
		failed += ". An error outside the tests came from " + strings.Join(p.from.Stray, ", ")
	}
	said := fmt.Sprintf("Run fully on %s, on %s, %s: %s, and %s", p.from.Commit[:min(9, len(p.from.Commit))], p.from.Where, p.from.When.Format("2006-01-02 15:04 UTC"), files(p.from.Files, "test file"), failed)
	said += ". " + onlyAgain
	var again []string
	if len(p.owed) > 0 {
		again = append(again, "what failed")
	}
	if len(p.touched)+len(p.readers) > 0 {
		again = append(again, "the tests touched by the "+files(len(p.touched), "file")+" changed since")
	}
	said += cmp.Or(strings.Join(again, " and "), "nothing, because only pages changed since")
	if len(p.main) > 0 {
		said += ". Failed in main's last full run, so it has to pass: " + strings.Join(p.main, ", ")
	}
	if len(p.unseen) > 0 {
		said += ". No test is known to open these changed screens: " + strings.Join(p.unseen, ", ")
	}
	return said
}

func files(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// newestFull returns the newest full run on a commit that only this branch has, nil when there is
// none. An older one never stands in for it: the newest may have found what the older one didn't.
func (r *run) newestFull(ctx context.Context) (*fullRun, error) {
	kept, err := r.keptFull(ctx)
	if err != nil {
		return nil, err
	}
	var newest *fullRun
	for _, text := range kept {
		var f fullRun
		if err := json.Unmarshal([]byte(text), &f); err != nil {
			return nil, fmt.Errorf("a full run that was kept can't be read: %w", err)
		}
		switch {
		case time.Since(f.When) > passLasts || newest != nil && f.When.Before(newest.When):
			continue
		case newest != nil && f.When.Equal(newest.When) && f.Commit == newest.Commit:
			newest.learn(f)
			continue
		}
		// A commit that git doesn't have here is no part of this branch either.
		if mine, err := git.Contains(ctx, r.Root, "HEAD", f.Commit); err != nil || !mine {
			continue
		}
		if merged, err := git.Contains(ctx, r.Root, r.Base, f.Commit); err != nil || merged {
			continue
		}
		newest = &f
	}
	return newest, nil
}

// learn adds what another machine knows of the same run. Each may have seen tests fail since.
func (f *fullRun) learn(other fullRun) {
	f.Owed = slices.Compact(slices.Sorted(slices.Values(slices.Concat(f.Owed, other.Owed))))
	f.Useless = cmp.Or(f.Useless, other.Useless)
}

// news is what the other machines should know of a full run after this one told them, "" when they
// know it all. known is what they have, "" for nothing.
func (f fullRun) news(known string) (string, error) {
	if known != "" {
		var theirs fullRun
		if err := json.Unmarshal([]byte(known), &theirs); err != nil {
			return "", err
		}
		if theirs.When.After(f.When) {
			return "", nil
		}
		if theirs.When.Equal(f.When) {
			isNew := func(name string) bool { return !slices.Contains(theirs.Owed, name) }
			if !slices.ContainsFunc(f.Owed, isNew) && (f.Useless == "" || theirs.Useless != "") {
				return "", nil
			}
			f.learn(theirs)
		}
	}
	data, err := json.Marshal(f)
	return string(data), err
}

// keptFull returns the full runs that this machine kept and the ones that others shared.
func (r *run) keptFull(ctx context.Context) ([]string, error) {
	folder, err := git.Keep(ctx, r.Root, fullRuns)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	page, err := ledger.Open(ctx, r.Root)
	if err != nil {
		return nil, err
	}
	kept, err := page.All(ctx, fullRuns, int(passLasts/(24*time.Hour)))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(folder, entry.Name()))
		if err != nil {
			return nil, err
		}
		kept = append(kept, string(data))
	}
	return kept, nil
}

// keepFull remembers a full run here and tells the other machines, because a repair is often
// merged from another one: a cloud session can get a new machine at any time.
func (r *run) keepFull(ctx context.Context, f fullRun) error {
	folder, err := git.Keep(ctx, r.Root, fullRuns)
	if err != nil {
		return err
	}
	forgetOld(folder)
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(folder, f.Commit), data, 0o600); err != nil {
		return err
	}
	if err := ledger.Tell(ctx, r.Root, fullRuns, f.Commit, f.news); err != nil {
		fmt.Fprintf(r.Stderr, "could not tell other machines about this run. The next istack check or istack merge here tries again, and until then a merge there can run every test: %v\n", err)
	}
	return nil
}

// SendFull tells the other machines about full runs that they never heard of, because GitHub was out
// of reach when they ended. It stops nothing: what fails now goes with the next command.
func SendFull(ctx context.Context, o Options) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := sendFull(ctx, o.Root); err != nil {
		fmt.Fprintf(o.Stderr, "could not look whether other machines know the full runs from here: %v\n", err)
	}
}

func sendFull(ctx context.Context, root string) error {
	folder, err := git.Keep(ctx, root, fullRuns)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	var mine []fullRun
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(folder, entry.Name()))
		if err != nil {
			return err
		}
		var f fullRun
		// One that can't be read is for keptFull to tell of.
		if json.Unmarshal(data, &f) == nil && time.Since(f.When) < passLasts {
			mine = append(mine, f)
		}
	}
	if len(mine) == 0 {
		return nil
	}
	// One look is enough to see that the others know everything, which is so nearly every time.
	page, err := ledger.Open(ctx, root)
	if err != nil {
		return err
	}
	for _, f := range mine {
		known, err := page.Find(ctx, fullRuns, f.Commit, int(passLasts/(24*time.Hour))+1)
		if err != nil {
			return err
		}
		text, err := f.news(known)
		if err != nil {
			return err
		}
		if text == "" {
			continue
		}
		if err := ledger.Tell(ctx, root, fullRuns, f.Commit, f.news); err != nil {
			return err
		}
	}
	return nil
}

// readFull is what a run of every test leaves for the next merge.
func readFull(root, commit, file, log string, result shell.Result) fullRun {
	f := fullRun{Commit: commit, Where: ledger.Here(), When: time.Now().UTC()}
	ran, failed, problem := readReport(root, file)
	stray, known := strayFrom(log, ran)
	f.Stray = slices.DeleteFunc(stray, func(name string) bool { return slices.Contains(failed, name) })
	failed = slices.Sorted(slices.Values(slices.Concat(failed, f.Stray)))
	f.Files, f.Failed, f.Owed, f.Useless = len(ran), failed, failed, problem
	switch {
	case f.Useless != "":
	case len(ran) == 0:
		f.Useless = "the last full run found no tests"
	case result.Reason != "" && len(failed) == 0, !known:
		// Such an error belongs to no test, so no test can show that it is gone.
		f.Useless = "the last full run also failed outside its tests"
	}
	return f
}

var (
	colours  = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	caught   = regexp.MustCompile(`Vitest caught (\d+) unhandled errors? during the test run`)
	cameFrom = regexp.MustCompile(`(?m)^This error originated in "([^"]+)" test file\.`)
)

// strayFrom returns the test files that vitest names for errors outside any test. An error stops
// when its file runs clean again. known is false when one of them has no file, so nothing can show
// that it is gone.
func strayFrom(log string, ran []string) (from []string, known bool) {
	data, err := os.ReadFile(log)
	if err != nil {
		return nil, false
	}
	printed := colours.ReplaceAllString(string(data), "")
	if !strings.Contains(printed, "Unhandled Error") {
		return nil, true
	}
	at := caught.FindAllStringSubmatchIndex(printed, -1)
	if len(at) != 1 {
		return nil, false
	}
	named := cameFrom.FindAllStringSubmatch(printed[at[0][1]:], -1)
	if printed[at[0][2]:at[0][3]] != strconv.Itoa(len(named)) {
		return nil, false
	}
	for _, name := range named {
		if !slices.Contains(ran, name[1]) {
			return nil, false
		}
		from = append(from, name[1])
	}
	return slices.Compact(slices.Sorted(slices.Values(from))), true
}

// readReport names the test files that ran and the ones that failed, as paths in the project.
func readReport(root, file string) (ran, failed []string, problem string) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, "the last run of the tests left no report"
	}
	var said struct {
		Files []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"testResults"`
	}
	if err := json.Unmarshal(data, &said); err != nil {
		return nil, nil, "the last run of the tests left a report that can't be read"
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	for _, f := range said.Files {
		name, err := filepath.Rel(root, f.Name)
		if err != nil || !filepath.IsLocal(name) {
			return nil, nil, "the last run of the tests names a file outside the project"
		}
		name = filepath.ToSlash(name)
		ran = append(ran, name)
		if f.Status != "passed" {
			failed = append(failed, name)
		}
	}
	return ran, failed, ""
}

func quote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'" }
