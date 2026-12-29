package pull

import (
	"regexp"
	"strings"

	"github.com/irakli941/istack-cli/internal/docs"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
)

var noGrilling = regexp.MustCompile(`(?m)^No grilling run` + reason)

// spec: a new spec was argued with before anything was built on it. What a spec says about its
// own grilling proves nothing, so the rule looks for a run of the skill that named the spec.
func (c change) spec() (bool, string, error) {
	pages, err := c.changedPages()
	if err != nil {
		return false, "", err
	}
	outside, err := c.changed(anyChange, ".", ":(exclude)docs")
	if err != nil {
		return false, "", err
	}
	uses, err := c.log.Uses()
	if err != nil {
		return false, "", err
	}
	project, err := git.Main(c.ctx, c.root)
	if err != nil {
		return false, "", err
	}
	var grilled, settled, broken, excused []string
	for _, p := range pages {
		wrong := ""
		switch {
		case p.path == "docs/specs/README.md":
			// It explains the status line, and may show one.
		case !docs.IsSpec(p.path):
			if docs.Unbuilt(p.now) && (!docs.Unbuilt(p.before) || docs.IsSpec(p.old)) {
				wrong = `has a spec's "Status:" line but isn't in docs/specs/. Move it there, so it is held as a spec`
			}
		case docs.IsSpec(p.old) && p.before != docs.Draft && !p.rewritten:
			// It was past draft on the base branch, so it was settled before this change.
			settled = append(settled, p.path)
		case p.now == docs.Draft && len(outside) == 0:
			// Nothing is built on it yet.
		default:
			names := []string{p.path}
			if !p.rewritten || p.before == docs.Draft {
				names = append(names, p.old)
			}
			run, found := events.LastGrilling(uses, project, names...)
			if found {
				grilled = append(grilled, p.path+" on "+run.Local().Format("2 Jan 2006 at 15:04"))
			} else {
				wrong = "no run of the grilling skill on this machine named it. Call the skill with this path and settle what it asks. Questions you asked without the skill don't count"
			}
		}
		if wrong != "" {
			broken = append(broken, p.path+": "+wrong)
			excused = append(excused, p.path)
		}
	}
	var notes []string
	if len(grilled) > 0 {
		notes = append(notes, "grilled: "+strings.Join(grilled, ", "))
	}
	switch {
	case len(broken) > 0 && !noGrilling.MatchString(c.text):
		return false, strings.Join(broken, ". Also ") + `. If it ran somewhere else or isn't needed, write "No grilling run: <where it ran, or why not>" in the PR body`, nil
	case len(broken) > 0:
		notes = append(notes, "explained in the PR body: "+strings.Join(excused, ", "))
	case len(grilled)+len(settled) == 0:
		notes = append(notes, "no spec to grill yet")
	}
	if len(settled) > 0 {
		notes = append(notes, "settled on "+c.Base+" before this change: "+strings.Join(settled, ", "))
	}
	return true, strings.Join(notes, "; "), nil
}

// page is a page under docs/ that the pull request adds or changes. old is its path on the base
// branch, empty when it is new. before and now are what its status line says.
type page struct {
	path, old   string
	before, now string
	rewritten   bool // moved and changed so much that it may be another page
}

func (c change) changedPages() ([]page, error) {
	fork, err := git.Output(c.ctx, c.root, "merge-base", c.base, "HEAD")
	if err != nil {
		return nil, err
	}
	out, err := git.Output(c.ctx, c.root, "diff", "--name-status", "-z", "-M", "--diff-filter=AMR", fork, "HEAD", "--", "docs")
	if err != nil {
		return nil, err
	}
	var pages []page
	// A status, then the path. A rename has two paths, the old one first.
	for fields := git.Paths(out); len(fields) > 1; {
		p := page{path: fields[1]}
		switch fields[0][0] {
		case 'M':
			p.old = p.path
		case 'R':
			p.old, p.path = fields[1], fields[2]
			p.rewritten = fields[0] < "R075" // git writes how alike they are, from R050 to R100.
			fields = fields[1:]
		}
		fields = fields[2:]
		if !strings.HasSuffix(p.path, ".md") {
			continue
		}
		if p.now, err = c.status("HEAD", p.path); err != nil {
			return nil, err
		}
		if p.old != "" {
			if p.before, err = c.status(fork, p.old); err != nil {
				return nil, err
			}
		}
		pages = append(pages, p)
	}
	return pages, nil
}

func (c change) status(revision, path string) (string, error) {
	text, err := git.Output(c.ctx, c.root, "show", revision+":"+path)
	return docs.Status(text), err
}
