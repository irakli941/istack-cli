package pull

import (
	"context"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/docs"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/prove"
)

// Verdict is what one rule says about a pull request.
type Verdict struct {
	Rule   string
	Passed bool
	Note   string
}

// A line in the body that explains something holds a reason. "<why>" is the hint, not a reason.
const reason = `: *[^\s<]`

var (
	picture = regexp.MustCompile(`!\[[^\]]*\]\(|<img |(?m)^No screenshots` + reason)
	// The pull request template explains itself in comments, which answer nothing.
	comment       = regexp.MustCompile(`(?s)<!--.*?(?:-->|\z)`)
	fix           = regexp.MustCompile(`(?i)^(bug ?)?fix(es|ed)?\b`)
	noFailingTest = regexp.MustCompile(`(?m)^No failing test` + reason)
	// What git writes around a clash. A line of only "=======" also underlines a heading.
	conflictMark  = regexp.MustCompile(`^(?:<{7}|>{7}|\|{7})\s`)
	marksKept     = regexp.MustCompile(`(?m)^Conflict marks kept` + reason)
	guardsChanged = regexp.MustCompile(`(?m)^Guards changed` + reason)
	reviewSection = regexp.MustCompile(`(?ms)^## Review[ \t]*$(.*?)(?:^## |\z)`)
	finding       = regexp.MustCompile(`(?m)^(?:[-*+]|\d+[.)])[ \t]+.*`)
	answered      = regexp.MustCompile(`(?i)^\S+[ \t]+(?:fixed|later|dismissed)` + reason)
	noFindings    = regexp.MustCompile(`(?im)^(?:[-*+][ \t]+)?(?:(?:one|two|three|\d+)[ \t]+(?:rounds?|pass(?:es)?)[:,][ \t]*)?no findings(?:[ \t]*[.:;,(].*|[ \t]+(?:from|in|on|by|after|at|for|left)\b.*)?[ \t]*$`)
	// "yet" in the claim itself, or a word that nothing was run. What else the line says is free.
	notYet   = regexp.MustCompile(`(?i)^(?:[^.:;]|[.:;]\S)*\byet\b|\bnot[ \t]+(?:been[ \t]+)?(?:run|reviewed|started|done)[ \t]+yet\b`)
	kindLine = regexp.MustCompile(`(?m)^Kind:(.*)$`)
	feature  = regexp.MustCompile(`(?i)^feat(ure)?\b`)
	noTest   = regexp.MustCompile(`(?m)^No test` + reason)
	tried    = regexp.MustCompile(`(?m)^(?:Tried|Not tried)` + reason)
)

// What a "Kind:" line says, in the words a failure explains.
const kindMeans = `"Kind: feature" (people can do something new), "Kind: fix" (something worked wrong) or "Kind: other" (the rest). More than one can fit: "Kind: feature, fix"`

// GuardFiles is where every project's own guards live.
var GuardFiles = []string{config.Path, ".claude/settings.json", ".githooks"}

// Ways to switch a test or a lint rule off from inside the code, in the languages people use.
var switchedOff = regexp.MustCompile(strings.Join([]string{
	`\b(?:it|test|describe|suite|context|bench)\.(?:skip|only|todo)\b`,
	`\bx(?:it|test|describe)\(`,
	`\b[tb]\.Skip(?:Now|f)?\(`,
	`@(?:pytest\.mark\.|unittest\.)(?:skip|xfail)`,
	`@(?:Disabled|Ignore)\b`,
	`#\[ignore`,
	`\bXCTSkip`,
	`\b(?:eslint|oxlint|stylelint|swiftlint|rubocop|pylint|shellcheck|ktlint)[-:]? ?disable`,
	`@ts-(?:ignore|nocheck|expect-error)`,
	`\bbiome-ignore`,
	`//nolint`,
	`# ?noqa`,
	`# ?type: ?ignore`,
	`#!?\[allow\(`,
	`@SuppressWarnings`,
}, "|"))

// The start of one test, in the languages people use. A name after a dot is a method, such as
// a regular expression's test().
var oneTest = regexp.MustCompile(`(?:^|[^.\w])(?:it|test)(?:\.each\b.*?\))?\(|\bfunc Test\w|\bdef test_|@(?:Parameterized)?Test\b|#\[(?:\w+::)?test\b`)

// change is a pull request's text and its diff against the base branch.
type change struct {
	Request
	ctx     context.Context
	root    string
	cfg     config.Config
	log     events.Log
	session string // the Claude Code session this runs in, "" outside one
	base    string // the newest commit of the base branch
	text    string // the body without its comments
	// What the "Kind:" lines say, from level 3 on. strange is a line that says something else.
	kinds   map[string]bool
	strange string
}

// plain is a body without its comments, with one kind of line end.
func plain(body string) string {
	return comment.ReplaceAllString(strings.ReplaceAll(body, "\r\n", "\n"), "")
}

// Rules holds the pull request to every rule of the project's level. session is the Claude Code
// session this runs in, "" outside one.
func Rules(ctx context.Context, root string, cfg config.Config, r Request, log events.Log, session string) ([]Verdict, error) {
	base, err := git.Fetch(ctx, root, r.Base)
	if err != nil {
		return nil, err
	}
	text := plain(r.Body)
	c := change{Request: r, ctx: ctx, root: root, cfg: cfg, log: log, session: session, base: base, text: text}
	type held struct {
		name string
		hold func() (bool, string, error)
	}
	rules := []held{{"screens", c.screens}}
	switch {
	case cfg.Level >= 3:
		c.readKinds()
		rules = append(rules, held{"review", c.review}, held{"kind", c.kind}, held{"fix", c.provenFix}, held{"feature", c.triedFeature}, held{"guards", c.guards})
	case cfg.Level == 2:
		rules = append(rules, held{"review", c.review}, held{"fix", c.provenFix}, held{"guards", c.guards})
	}
	if cfg.Level >= 4 {
		rules = append(rules, held{"spec", c.spec})
	}
	if cfg.Level >= 5 {
		rules = append(rules, held{"docs", c.docs}, held{"session", c.oneTask})
	}
	light, err := Light(ctx, root, cfg, base)
	if err != nil {
		return nil, err
	}
	var verdicts []Verdict
	for _, rule := range rules {
		if light != "" && slices.Contains(spared, rule.name) {
			verdicts = append(verdicts, Verdict{rule.name, true, light})
			continue
		}
		passed, note, err := rule.hold()
		if err != nil {
			return nil, err
		}
		verdicts = append(verdicts, Verdict{rule.name, passed, note})
	}
	unsettled, err := c.unsettled()
	return append(verdicts, unsettled...), err
}

// Unsettled holds the checkout at root to the rules about a merge that isn't finished, against the
// base that was fetched. It is for several pull requests joined in one branch: each is held to the
// other rules by itself, and what any of them explains counts here.
func Unsettled(ctx context.Context, root, base string, requests []Request) ([]Verdict, error) {
	var texts []string
	for _, r := range requests {
		texts = append(texts, plain(r.Body))
	}
	return change{ctx: ctx, root: root, base: base, text: strings.Join(texts, "\n")}.unsettled()
}

// unsettled looks at every level, because such a merge isn't finished. It speaks only when
// something is wrong.
func (c change) unsettled() ([]Verdict, error) {
	var verdicts []Verdict
	marked, err := c.marked()
	if err != nil {
		return nil, err
	}
	if marked != nil {
		verdicts = append(verdicts, Verdict{"conflicts", marksKept.MatchString(c.text), `git's conflict marks (<<<<<<<) were added in ` + strings.Join(marked, ", ") + `. Settle them, or write "Conflict marks kept: <why>" in the PR body`})
	}
	doubled, err := c.doubled()
	if err != nil {
		return nil, err
	}
	if len(doubled) > 0 {
		verdicts = append(verdicts, Verdict{"doubled", false, `docs/hot.md has two lines about one thing, which git leaves when two branches change one line. Make them one that is true now, and commit. The second begins with "` + strings.Join(doubled, `", "`) + `"`})
	}
	return verdicts, nil
}

// doubled finds lines of docs/hot.md that begin like another one and didn't where the branch left
// its base. The base may have settled an old pair since, and that comes in with the merge.
func (c change) doubled() ([]string, error) {
	const hot = "docs/hot.md"
	changed, err := c.changed("AMRT", hot)
	if err != nil || len(changed) == 0 {
		return nil, err
	}
	now, err := git.Output(c.ctx, c.root, "show", "HEAD:"+hot)
	if err != nil {
		return nil, err
	}
	fork, err := git.Output(c.ctx, c.root, "merge-base", c.base, "HEAD")
	if err != nil {
		return nil, err
	}
	before, err := git.Output(c.ctx, c.root, "show", fork+":"+hot)
	if err != nil {
		before = "" // The page is new.
	}
	return docs.Doubled(now, before), nil
}

// marked lists the files in which the pull request adds more of git's conflict marks than it
// takes away.
func (c change) marked() ([]string, error) {
	all, err := c.count(conflictMark, ".")
	if err != nil || len(all) == 0 {
		return nil, err
	}
	files, err := c.changed("AMRT")
	if err != nil {
		return nil, err
	}
	var marked []string
	for _, file := range files {
		marks, err := c.count(conflictMark, ":(top,literal)"+file)
		if err != nil {
			return nil, err
		}
		for _, n := range marks {
			if n > 0 {
				marked = append(marked, file)
				break
			}
		}
	}
	return marked, nil
}

// Level1 holds the pull request to what level 1 asks. One that can't be read fails.
func Level1(ctx context.Context, root string, cfg config.Config, number int, stderr io.Writer) []Verdict {
	r, err := View(ctx, root, number)
	var verdicts []Verdict
	if err == nil {
		verdicts, err = Rules(ctx, root, cfg, r, events.Log{}, "") // Level 1 has no rule that reads the log.
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return []Verdict{{"screens", false, fmt.Sprintf("could not read PR %d", number)}}
	}
	return verdicts
}

// changed lists the files under paths the pull request changes, all of them without paths.
func (c change) changed(filter string, paths ...string) ([]string, error) {
	args := []string{"diff", "--name-only", "-z", "-M90%", "--diff-filter=" + filter, c.base + "...HEAD", "--"}
	out, err := git.Output(c.ctx, c.root, append(args, paths...)...)
	return git.Paths(out), err
}

const anyChange = "ACDMRT"

// screens: a change people see is shown.
func (c change) screens() (bool, string, error) {
	if len(c.cfg.Screens) == 0 {
		return true, "no screens listed in " + config.Path, nil
	}
	changed, err := c.changed(anyChange, c.cfg.Screens...)
	if err == nil && len(changed) > 0 && len(c.cfg.Tests) > 0 {
		// Nobody sees a test that lies beside its screen.
		var tests []string
		tests, err = c.changed(anyChange, c.cfg.Tests...)
		changed = slices.DeleteFunc(changed, func(file string) bool { return slices.Contains(tests, file) })
	}
	switch {
	case err != nil:
		return false, "", err
	case len(changed) == 0:
		return true, "nothing people see changed", nil
	case picture.MatchString(c.text):
		return true, "shown or explained in the PR body", nil
	}
	return false, `add screenshots or "No screenshots: <why>" for ` + strings.Join(changed, ", ") + ". A screenshot is ![what it shows](link) or <img src=\"link\">, and not only a file name", nil
}

// foundNothing reports whether a review section says that the review ran and found nothing.
func foundNothing(section string) bool {
	return slices.ContainsFunc(noFindings.FindAllString(section, -1), func(line string) bool { return !notYet.MatchString(line) })
}

// review: someone read the change, and every finding has an answer.
func (c change) review() (bool, string, error) {
	outside, err := c.changed(anyChange, ".", ":(exclude)docs")
	if err != nil {
		return false, "", err
	}
	if len(outside) == 0 {
		return true, "only docs/ changed", nil
	}
	section := ""
	if match := reviewSection.FindStringSubmatch(c.text); match != nil {
		section = match[1]
	}
	findings := finding.FindAllString(section, -1)
	for _, line := range findings {
		if !answered.MatchString(line) && !foundNothing(line) {
			return false, `a finding has no answer yet. Start it with "fixed:", "later:" or "dismissed:": ` + strings.TrimSpace(line), nil
		}
	}
	if len(findings) == 0 && !foundNothing(section) {
		return false, `run /code-review, then answer each finding under "## Review" in the PR body: "- fixed: <what>", "- later: <what, and where it is written down>" or "- dismissed: <what, and why>". With none, start a line with "No findings"`, nil
	}
	return true, "every finding is answered in the PR body", nil
}

func (c *change) readKinds() {
	c.kinds = map[string]bool{}
	for _, line := range kindLine.FindAllStringSubmatch(c.text, -1) {
		for word := range strings.SplitSeq(line[1], ",") {
			switch word = strings.ToLower(strings.TrimSpace(word)); word {
			case "":
			case "feature", "fix", "other":
				c.kinds[word] = true
			default:
				c.strange = strings.TrimSpace(line[0])
			}
		}
	}
}

// kind: the pull request says what it is, so the rules for a fix and a feature don't hang on
// how its title is worded.
func (c change) kind() (bool, string, error) {
	outside, err := c.changed(anyChange, ".", ":(exclude)docs")
	switch {
	case err != nil:
		return false, "", err
	case len(outside) == 0:
		return true, "only docs/ changed", nil
	case c.strange != "":
		return false, fmt.Sprintf("%q is not a kind. Write %s", c.strange, kindMeans), nil
	case len(c.kinds) == 0:
		return false, "say what this is in the PR body: " + kindMeans, nil
	}
	return true, strings.Join(slices.Sorted(maps.Keys(c.kinds)), ", "), nil
}

// triedFeature: something new has a test, and someone used it in the running app.
func (c change) triedFeature() (bool, string, error) {
	if !c.kinds["feature"] && !feature.MatchString(c.Title) {
		return true, "not a feature", nil
	}
	outside, err := c.changed(anyChange, ".", ":(exclude)docs")
	switch {
	case err != nil:
		return false, "", err
	case len(outside) == 0:
		return true, "only docs/ changed", nil
	}
	tested := noTest.MatchString(c.text)
	if !tested {
		// Only a move with no edit counts as a rename, so it adds no test.
		args := []string{"diff", "--name-only", "-z", "-M100%", "--diff-filter=ACMT", c.base + "...HEAD", "--"}
		out, err := git.Output(c.ctx, c.root, append(args, c.cfg.Tests...)...)
		if err != nil {
			return false, "", err
		}
		tested = out != ""
	}
	var missing []string
	if !tested {
		missing = append(missing, `add a test, or write "No test: <why>" in the PR body`)
	}
	if !tried.MatchString(c.text) {
		missing = append(missing, `use it in the running app, then write "Tried: <what you did, and what you saw>" or "Not tried: <why>" in the PR body`)
	}
	if len(missing) > 0 {
		return false, strings.Join(missing, ". Also "), nil
	}
	return true, "tested and tried, or explained in the PR body", nil
}

// provenFix: the test of a bug fix fails without the fix.
func (c change) provenFix() (bool, string, error) {
	if !fix.MatchString(c.Title) && !c.kinds["fix"] {
		return true, "not a bug fix", nil
	}
	command, err := prove.Find(c.ctx, c.root, c.base)
	switch {
	case err != nil:
		return false, "", err
	case command != "":
		return true, fmt.Sprintf("without the fix, `%s` fails", command), nil
	case noFailingTest.MatchString(c.text):
		return true, "no failing test, explained in the PR body", nil
	}
	return false, `show that the test catches the bug: istack prove ` + c.onto() + `<command that runs it>. Do it again when the test or the fix changes. If no test can, write "No failing test: <why>" in the PR body`, nil
}

// onto is the option that tells istack prove about a base that isn't main.
func (c change) onto() string {
	if c.Base == "main" {
		return ""
	}
	return "--base " + c.Base + " "
}

// guards: a change that loosens what checks the code says so.
func (c change) guards() (bool, string, error) {
	loosened, err := c.changed(anyChange, slices.Concat(GuardFiles, c.cfg.Guards)...)
	if err != nil {
		return false, "", err
	}
	deleted, err := c.changed("D", c.cfg.Tests...)
	if err != nil {
		return false, "", err
	}
	for _, file := range deleted {
		loosened = append(loosened, file+" (deleted)")
	}
	tests, err := c.count(oneTest, c.cfg.Tests...)
	if err != nil {
		return false, "", err
	}
	total := 0
	for _, n := range tests {
		total += n
	}
	switch {
	case total == -1:
		loosened = append(loosened, "1 fewer test")
	case total < 0:
		loosened = append(loosened, fmt.Sprintf("%d fewer tests", -total))
	}
	off, err := c.count(switchedOff, ".", ":(exclude)*.md")
	if err != nil {
		return false, "", err
	}
	for _, way := range slices.Sorted(maps.Keys(off)) {
		if off[way] > 0 {
			loosened = append(loosened, fmt.Sprintf("%q added %d×", way, off[way]))
		}
	}
	switch {
	case len(loosened) == 0:
		return true, "no check was loosened", nil
	case guardsChanged.MatchString(c.text):
		return true, "explained in the PR body: " + strings.Join(loosened, ", "), nil
	}
	return false, `write "Guards changed: <why>" in the PR body for ` + strings.Join(loosened, ", "), nil
}

// count finds each match of what in the changed lines under paths: how many more the pull
// request adds than it takes away, so moving a line is no change.
func (c change) count(what *regexp.Regexp, paths ...string) (map[string]int, error) {
	args := []string{"diff", "-U0", "--no-color", "--no-ext-diff", c.base + "...HEAD", "--"}
	diff, err := git.Output(c.ctx, c.root, append(args, paths...)...)
	if err != nil {
		return nil, err
	}
	count := map[string]int{}
	inHunk := false
	for line := range strings.Lines(diff) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case inHunk && line[0] == '+':
			for _, match := range what.FindAllString(line[1:], -1) {
				count[match]++
			}
		case inHunk && line[0] == '-':
			for _, match := range what.FindAllString(line[1:], -1) {
				count[match]--
			}
		}
	}
	return count, nil
}
