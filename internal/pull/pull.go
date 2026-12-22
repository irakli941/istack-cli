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
	Name, Status, Conclusion string
	Context, State           string
}

const fields = "number,title,body,state,isDraft,isCrossRepository,baseRefName,headRefName,headRefOid,mergeable,statusCheckRollup"

// View reads pull request number with the GitHub CLI.
func View(ctx context.Context, root string, number int, stderr io.Writer) (Request, error) {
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
func (r Request) Unfinished() (failed, running []string) {
	for _, c := range r.Checks {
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
