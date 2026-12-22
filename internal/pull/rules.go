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
	guardsChanged = regexp.MustCompile(`(?m)^Guards changed` + reason)
	reviewSection = regexp.MustCompile(`(?ms)^## Review[ \t]*$(.*?)(?:^## |\z)`)
	reviewed      = regexp.MustCompile(`(?im)^(?:[-*] (?:fixed|later|dismissed)` + reason + `|(?:[-*] )?no findings\b)`)
	openFinding   = regexp.MustCompile(`(?im)^[-*] open\b.*`)
)

// The files every project's own guards live in.
var guardFiles = []string{config.Path, ".claude/settings.json", ".githooks"}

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

// change is a pull request's text and its diff against the base branch.
type change struct {
	Request
	ctx  context.Context
	root string
	cfg  config.Config
	base string // the newest commit of the base branch
	text string // the body without its comments
}

// Rules holds the pull request to every rule of the project's level.
func Rules(ctx context.Context, root string, cfg config.Config, r Request) ([]Verdict, error) {
	base, err := git.Fetch(ctx, root, r.Base)
	if err != nil {
		return nil, err
	}
	c := change{r, ctx, root, cfg, base, comment.ReplaceAllString(strings.ReplaceAll(r.Body, "\r\n", "\n"), "")}
	rules := []struct {
		name string
		hold func() (bool, string, error)
	}{{"screens", c.screens}}
	if cfg.Level >= 2 {
		rules = append(rules, []struct {
			name string
			hold func() (bool, string, error)
		}{{"review", c.review}, {"fix", c.provenFix}, {"guards", c.guards}}...)
	}
	var verdicts []Verdict
	for _, rule := range rules {
		passed, note, err := rule.hold()
		if err != nil {
			return nil, err
		}
		verdicts = append(verdicts, Verdict{rule.name, passed, note})
	}
	return verdicts, nil
}

// Screens is the one rule of level 1. A pull request that can't be read fails it.
func Screens(ctx context.Context, root string, cfg config.Config, number int, stderr io.Writer) Verdict {
	if len(cfg.Screens) == 0 {
		return Verdict{"screens", true, "no screens listed in " + config.Path}
	}
	r, err := View(ctx, root, number, stderr)
	var verdicts []Verdict
	if err == nil {
		verdicts, err = Rules(ctx, root, cfg, r)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return Verdict{"screens", false, fmt.Sprintf("could not read PR %d", number)}
	}
	return verdicts[0]
}

// changed lists the files under paths the pull request changes, all of them without paths.
func (c change) changed(filter string, paths ...string) ([]string, error) {
	args := []string{"diff", "--name-only", "-z", "-M", "--diff-filter=" + filter, c.base + "...HEAD", "--"}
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
	switch {
	case err != nil:
		return false, "", err
	case len(changed) == 0:
		return true, "nothing people see changed", nil
	case picture.MatchString(c.text):
		return true, "shown or explained in the PR body", nil
	}
	return false, `add screenshots or "No screenshots: <why>" for ` + strings.Join(changed, ", "), nil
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
	if open := openFinding.FindString(section); open != "" {
		return false, "a finding has no answer yet: " + strings.TrimSpace(open), nil
	}
	answers := len(reviewed.FindAllString(section, -1))
	if answers == 0 {
		return false, `run /code-review, then answer each finding under "## Review" in the PR body: "- fixed: <what>", "- later: <what, and where it is written down>" or "- dismissed: <what, and why>". With none, write "No findings"`, nil
	}
	return true, "every finding is answered in the PR body", nil
}

// provenFix: the test of a bug fix fails without the fix.
func (c change) provenFix() (bool, string, error) {
	if !fix.MatchString(c.Title) {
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
	return false, `show that the test catches the bug: istack prove <command that runs it>. If no test can, write "No failing test: <why>" in the PR body`, nil
}

// guards: a change that loosens what checks the code says so.
func (c change) guards() (bool, string, error) {
	loosened, err := c.changed(anyChange, slices.Concat(guardFiles, c.cfg.Guards)...)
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
	off, err := c.switchedOff()
	if err != nil {
		return false, "", err
	}
	loosened = append(loosened, off...)
	switch {
	case len(loosened) == 0:
		return true, "no check was loosened", nil
	case guardsChanged.MatchString(c.text):
		return true, "explained in the PR body: " + strings.Join(loosened, ", "), nil
	}
	return false, `write "Guards changed: <why>" in the PR body for ` + strings.Join(loosened, ", "), nil
}

// switchedOff lists the ways to skip a test or a lint rule that the pull request adds more of
// than it takes away, so moving a line is no change.
func (c change) switchedOff() ([]string, error) {
	diff, err := git.Output(c.ctx, c.root, "diff", "-U0", "--no-color", "--no-ext-diff", c.base+"...HEAD", "--", ".", ":(exclude)*.md")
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
			for _, way := range switchedOff.FindAllString(line, -1) {
				count[way]++
			}
		case inHunk && line[0] == '-':
			for _, way := range switchedOff.FindAllString(line, -1) {
				count[way]--
			}
		}
	}
	var added []string
	for _, way := range slices.Sorted(maps.Keys(count)) {
		if count[way] > 0 {
			added = append(added, fmt.Sprintf("%q added %d×", way, count[way]))
		}
	}
	return added, nil
}
