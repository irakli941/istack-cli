// Package pull reads a pull request and holds it to the rules its text must answer.
package pull

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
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
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", strconv.Itoa(number), "--json", fields)
	cmd.Dir = root
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if err != nil {
		return Request{}, fmt.Errorf("gh pr view %d: %w", number, err)
	}
	var r Request
	if err := json.Unmarshal(out, &r); err != nil || r.Base == "" {
		return Request{}, fmt.Errorf("gh pr view %d: no base branch in its answer", number)
	}
	return r, nil
}

// Unfinished sorts GitHub's own checks into the ones that failed and the ones still running.
// A check that ran more than once on a commit counts by its newest run.
func (r Request) Unfinished() (failed, running []string) {
	type key struct{ workflow, name, context string }
	newest := map[key]int{}
	for i, c := range r.Checks {
		k := key{c.WorkflowName, c.Name, c.Context}
		if last, ran := newest[k]; !ran || !c.StartedAt.Before(r.Checks[last].StartedAt) {
			newest[k] = i
		}
	}
	for i, c := range r.Checks {
		if newest[key{c.WorkflowName, c.Name, c.Context}] != i {
			continue
		}
		name, result := c.Name, c.Conclusion
		if c.Context != "" {
			name, result = c.Context, c.State
		}
		switch strings.ToUpper(result) {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
		case "", "PENDING", "EXPECTED":
			running = append(running, name)
		default:
			failed = append(failed, name)
		}
	}
	return failed, running
}
