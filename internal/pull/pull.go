// Package pull reads a pull request and holds it to the rules its text must answer.
package pull

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Request is a pull request as GitHub sees it.
type Request struct {
	Number      int
	Title       string
	Body        string
	State       string // OPEN, CLOSED or MERGED
	Draft       bool
	Fork        bool
	Base        string
	Branch      string
	Head        string  // the newest commit GitHub has of it
	MergeCommit string  // where it went into the base, once it is merged
	Mergeable   string  // MERGEABLE, CONFLICTING, or UNKNOWN while GitHub works it out
	Checks      []Check // only ForMerge fills it
}

// Check is one of GitHub's own checks. A check run has a name, a status and a conclusion; the
// older commit status has a context and a state.
type Check struct {
	Name, Conclusion string
	Context, State   string
	Workflow         string // only known where a check was cancelled
	DetailsURL       string
	StartedAt        time.Time
}

// Unfinished sorts GitHub's own checks into the ones that failed and the ones still running.
func (r Request) Unfinished() (failed, running []string) {
	for _, c := range r.Checks {
		switch c.result() {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
		case "", "PENDING", "EXPECTED":
			running = append(running, cmp.Or(c.Context, c.Name))
		default:
			if !slices.ContainsFunc(r.Checks, c.replacedBy) {
				failed = append(failed, cmp.Or(c.Context, c.Name))
			}
		}
	}
	return failed, running
}

func (c Check) result() string {
	if c.Context != "" {
		return strings.ToUpper(c.State)
	}
	return strings.ToUpper(c.Conclusion)
}

var workflowRun = regexp.MustCompile(`/runs/\d+`)

// replacedBy reports whether later is a newer try of c: a job started again in the same run, or
// any later run when c was cancelled. A push and a pull request can each start a run of one
// workflow, and then both count.
func (c Check) replacedBy(later Check) bool {
	run := workflowRun.FindString(c.DetailsURL)
	return c.Name == later.Name && c.Workflow == later.Workflow && c.Context == later.Context &&
		later.StartedAt.After(c.StartedAt) &&
		(c.result() == "CANCELLED" || run != "" && run == workflowRun.FindString(later.DetailsURL))
}
