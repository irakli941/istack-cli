// Package pull reads a pull request and holds it to the rules its text must answer.
package pull

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Request is a pull request as GitHub sees it.
type Request struct {
	Number    int
	Title     string
	Body      string
	State     string  // OPEN, CLOSED or MERGED
	Draft     bool    `json:"isDraft"`
	Fork      bool    `json:"isCrossRepository"`
	Base      string  `json:"baseRefName"`
	Branch    string  `json:"headRefName"`
	Head      string  `json:"headRefOid"`
	Mergeable string  // MERGEABLE, CONFLICTING, or UNKNOWN while GitHub works it out
	Checks    []Check `json:"statusCheckRollup"`
}

// Check is one of GitHub's own checks. A check run has a name, a status and a conclusion; the
// older commit status has a context and a state.
type Check struct {
	Name, Conclusion string
	Context, State   string
	WorkflowName     string
	DetailsURL       string `json:"detailsUrl"`
	StartedAt        time.Time
}

const (
	// ForRules is what the rules read. A token that can't see GitHub's checks can still read it.
	ForRules = "number,title,body,baseRefName"
	// ForMerge is what a merge reads.
	ForMerge = ForRules + ",state,isDraft,isCrossRepository,headRefName,headRefOid,mergeable,statusCheckRollup"
)

// View reads the named fields of pull request number with the GitHub CLI.
func View(ctx context.Context, root string, number int, fields string, stderr io.Writer) (Request, error) {
	var said bytes.Buffer
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", strconv.Itoa(number), "--json", fields)
	cmd.Dir = root
	// The GitHub CLI prints hints there when all went well. Only an error is worth showing.
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil {
		_, _ = said.WriteTo(stderr)
		return Request{}, fmt.Errorf("gh pr view %d: %w", number, err)
	}
	var r Request
	if err := json.Unmarshal(out, &r); err != nil || r.Base == "" {
		return Request{}, fmt.Errorf("gh pr view %d: no base branch in its answer", number)
	}
	return r, nil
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
	return c.Name == later.Name && c.WorkflowName == later.WorkflowName && c.Context == later.Context &&
		later.StartedAt.After(c.StartedAt) &&
		(c.result() == "CANCELLED" || run != "" && run == workflowRun.FindString(later.DetailsURL))
}
