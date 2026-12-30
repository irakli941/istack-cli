package pull

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/session"
)

var (
	docsUnchanged = regexp.MustCompile(`(?m)^Docs unchanged` + reason)
	decided       = regexp.MustCompile(`(?m)^Decided in chat: *([^\s<].*)$`)
	nothing       = regexp.MustCompile(`(?i)^(?:nothing|none)[\s.!]*$`)
	sameSession   = regexp.MustCompile(`(?m)^Same session` + reason)
)

// The rules a light change is spared. The project's checks, its screenshots and its guards hold for
// every change.
var spared = []string{"review", "kind", "fix", "feature", "docs", "session"}

// Light returns why this branch is a light change, or "". It is one when every file it touches
// outside docs/ is under a "light:" path, and none of them is a test or holds a rule.
func Light(ctx context.Context, root string, cfg config.Config, base string) (string, error) {
	if len(cfg.Light) == 0 {
		return "", nil
	}
	touched := func(paths ...string) ([]string, error) {
		// Without renames, so a file that moves into a light folder counts where it was too.
		out, err := git.Output(ctx, root, append([]string{"diff", "--name-only", "-z", "--no-renames", base + "...HEAD", "--"}, paths...)...)
		return git.Paths(out), err
	}
	all, err := touched(".", ":(exclude)docs")
	if err != nil || len(all) == 0 {
		return "", err
	}
	light, err := touched(cfg.Light...)
	if err != nil {
		return "", err
	}
	strict, err := touched(slices.Concat(guardFiles, cfg.Guards, cfg.Tests)...)
	if err != nil {
		return "", err
	}
	for _, file := range all {
		if !slices.Contains(light, file) || slices.Contains(strict, file) {
			return "", nil
		}
	}
	return "a light change: only " + strings.Join(cfg.Light, ", ") + " changed", nil
}

// docs: the pages that say where work stands move with the work, and what was decided in a chat is
// written down. A program can't hear a chat, so it asks.
func (c change) docs() (bool, string, error) {
	outside, err := c.changed(anyChange, ".", ":(exclude)docs")
	switch {
	case err != nil:
		return false, "", err
	case len(outside) == 0:
		return true, "only docs/ changed", nil
	}
	pages, err := c.changed(anyChange, "docs")
	if err != nil {
		return false, "", err
	}
	const hot = "docs/hot.md"
	excused := docsUnchanged.MatchString(c.text)
	var missing []string
	if !slices.Contains(pages, hot) && !excused {
		missing = append(missing, "bring "+hot+` up to date, or write "Docs unchanged: <why>" in the PR body`)
	}
	isFeature := c.kinds["feature"] || feature.MatchString(c.Title)
	scope := func(page string) bool { return page == "docs/product.md" || strings.HasPrefix(page, "docs/specs/") }
	if isFeature && !excused && !slices.ContainsFunc(pages, scope) {
		missing = append(missing, `say in docs/product.md or the spec how far the feature got, or write "Docs unchanged: <why>" in the PR body`)
	}
	switch said := decided.FindStringSubmatch(c.text); {
	case said == nil:
		missing = append(missing, `think back over what the person decided in chat that a page says differently or not at all, then write "Decided in chat: nothing" or "Decided in chat: <what, and the page that has it>" in the PR body`)
	case !nothing.MatchString(said[1]) && !slices.ContainsFunc(pages, func(page string) bool { return page != hot }):
		missing = append(missing, "the PR body names a decision from chat, but no page in docs/ besides "+hot+" changed. Write it where it belongs, such as docs/product.md or docs/decisions.md")
	}
	if len(missing) > 0 {
		return false, strings.Join(missing, ". Also "), nil
	}
	return true, "up to date, or explained in the PR body", nil
}

// What git's logs say when a commit was there already. Anything else means that it was made here.
var arrived = regexp.MustCompile(`^(?:$|branch: |checkout: |clone: |fetch\b|storing head|update by push|pull\b[^(]*: (?:Fast-forward|Merge made|storing head)|merge |reset: |commit \(merge\))`)

// brought reports whether no commit of this pull request was made on this machine.
func (c change) brought() bool {
	mine, err := git.Output(c.ctx, c.root, "rev-list", "--no-merges", c.base+"..HEAD")
	if err != nil {
		return false
	}
	log, err := git.Output(c.ctx, c.root, "log", "--walk-reflogs", "--all", "--format=%H %gs", "HEAD", "--")
	if err != nil || log == "" {
		return false // Without the logs there is no telling.
	}
	commits := strings.Fields(mine)
	for line := range strings.Lines(log) {
		commit, how, _ := strings.Cut(strings.TrimSpace(line), " ")
		if slices.Contains(commits, commit) && !arrived.MatchString(how) {
			return false
		}
	}
	return true
}

// oneTask: a session that merged a task leaves the next one to a fresh session.
func (c change) oneTask() (bool, string, error) {
	outside, err := c.changed(anyChange, ".", ":(exclude)docs")
	switch {
	case err != nil:
		return false, "", err
	case len(outside) == 0:
		return true, "only docs/ changed", nil
	case c.session == "":
		return true, "not in a Claude Code session, so there is nothing to compare", nil
	}
	merged, err := session.Merged(c.ctx, c.root, c.session)
	if err != nil {
		return false, "", err
	}
	merged = slices.DeleteFunc(merged, func(pr int) bool { return pr == c.Number })
	switch {
	case len(merged) == 0:
		return true, "the first task of this session", nil
	case c.brought():
		return true, "made on another machine, so this session only merges it", nil
	case sameSession.MatchString(c.text):
		return true, "a further task after " + session.Names(merged) + ", explained in the PR body", nil
	}
	return false, "this session already merged " + session.Names(merged) + `. Push this branch, make docs/hot.md exact and let a fresh session go on. When it belongs to the same task, or the person asked for it here, write "Same session: <why>" in the PR body`, nil
}
