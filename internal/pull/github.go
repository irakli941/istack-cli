package pull

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Everything goes through "gh api" and GitHub's REST interface. "gh pr" uses GraphQL, which a
// Claude Code session in the cloud may not.

// call asks GitHub about this repository. path comes after repos/{owner}/{repo}/. body is sent as
// JSON when it isn't nil, and the answer is read into answer when that isn't nil.
func call(ctx context.Context, root, method, path string, body, answer any) error {
	args := []string{"api", "--method", method, "repos/{owner}/{repo}/" + path}
	cmd := exec.CommandContext(ctx, "gh", args...)
	if body != nil {
		text, err := json.Marshal(body)
		if err != nil {
			return err
		}
		cmd.Args = append(cmd.Args, "--input", "-")
		cmd.Stdin = bytes.NewReader(text)
	}
	cmd.Dir = root
	// The GitHub CLI prints hints there when all went well. Only an error is worth showing.
	var said bytes.Buffer
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(said.String()))
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(out, answer); err != nil {
		return fmt.Errorf("gh %s: its answer can't be read: %w", strings.Join(args, " "), err)
	}
	return nil
}

type side struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		Name string `json:"full_name"`
	} `json:"repo"` // null when the fork is gone
}

type pullAnswer struct {
	Number      int    `json:"number"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	State       string `json:"state"`
	Draft       bool   `json:"draft"`
	Merged      bool   `json:"merged"`
	Mergeable   *bool  `json:"mergeable"` // null while GitHub works it out
	MergeCommit string `json:"merge_commit_sha"`
	Base        side   `json:"base"`
	Head        side   `json:"head"`
}

func (a pullAnswer) request() Request {
	r := Request{
		Number: a.Number, Title: a.Title, Body: a.Body, State: strings.ToUpper(a.State), Draft: a.Draft,
		Base: a.Base.Ref, Branch: a.Head.Ref, Head: a.Head.SHA, Mergeable: "UNKNOWN",
		Fork: a.Head.Repo == nil || a.Base.Repo == nil || a.Head.Repo.Name != a.Base.Repo.Name,
	}
	if a.Merged {
		r.State, r.MergeCommit = "MERGED", a.MergeCommit
	}
	if a.Mergeable != nil {
		r.Mergeable = map[bool]string{true: "MERGEABLE", false: "CONFLICTING"}[*a.Mergeable]
	}
	return r
}

// View reads pull request number, without GitHub's own checks. A token that can't see those can
// still read the rest.
func View(ctx context.Context, root string, number int) (Request, error) {
	var a pullAnswer
	if err := call(ctx, root, "GET", fmt.Sprintf("pulls/%d", number), nil, &a); err != nil {
		return Request{}, fmt.Errorf("can't read PR %d: %w", number, err)
	}
	if a.Base.Ref == "" {
		return Request{}, fmt.Errorf("can't read PR %d: no base branch in GitHub's answer", number)
	}
	return a.request(), nil
}

// ForMerge reads pull request number with GitHub's own checks on its newest commit.
func ForMerge(ctx context.Context, root string, number int) (Request, error) {
	r, err := View(ctx, root, number)
	if err != nil {
		return r, err
	}
	r.Checks, err = checksOn(ctx, root, r.Head)
	return r, err
}

const perPage = 100 // the most GitHub gives at once

func checksOn(ctx context.Context, root, commit string) ([]Check, error) {
	var checks []Check
	for page := 1; ; page++ {
		var runs struct {
			Total int `json:"total_count"`
			Runs  []struct {
				Name       string    `json:"name"`
				Conclusion string    `json:"conclusion"`
				DetailsURL string    `json:"details_url"`
				StartedAt  time.Time `json:"started_at"`
			} `json:"check_runs"`
		}
		if err := call(ctx, root, "GET", fmt.Sprintf("commits/%s/check-runs?per_page=%d&page=%d", commit, perPage, page), nil, &runs); err != nil {
			return nil, err
		}
		for _, c := range runs.Runs {
			checks = append(checks, Check{Name: c.Name, Conclusion: c.Conclusion, DetailsURL: c.DetailsURL, StartedAt: c.StartedAt})
		}
		if len(runs.Runs) == 0 || len(checks) >= runs.Total {
			break
		}
	}
	if err := nameWorkflows(ctx, root, checks); err != nil {
		return nil, err
	}
	for page, seen := 1, 0; ; page++ {
		var older struct {
			Total    int `json:"total_count"`
			Statuses []struct {
				Context string `json:"context"`
				State   string `json:"state"`
			} `json:"statuses"`
		}
		if err := call(ctx, root, "GET", fmt.Sprintf("commits/%s/status?per_page=%d&page=%d", commit, perPage, page), nil, &older); err != nil {
			return nil, err
		}
		for _, s := range older.Statuses {
			checks = append(checks, Check{Context: s.Context, State: s.State})
		}
		seen += len(older.Statuses)
		if len(older.Statuses) == 0 || seen >= older.Total {
			return checks, nil
		}
	}
}

// Other apps have a /runs/ in their links too, with a number that is no workflow run.
var actionsRun = regexp.MustCompile(`/actions/runs/(\d+)`)

// nameWorkflows looks up the workflow of each check that shares its name with a cancelled one. Only
// a later run of the same workflow takes the place of that one, and a check run doesn't say which
// it belongs to.
func nameWorkflows(ctx context.Context, root string, checks []Check) error {
	names := map[string]string{}
	for i, c := range checks {
		run := actionsRun.FindStringSubmatch(c.DetailsURL)
		unclear := slices.ContainsFunc(checks, func(o Check) bool { return o.Name == c.Name && o.result() == "CANCELLED" })
		if run == nil || !unclear {
			continue
		}
		if _, known := names[run[1]]; !known {
			var about struct {
				Name string `json:"name"`
			}
			if err := call(ctx, root, "GET", "actions/runs/"+run[1], nil, &about); err != nil {
				return err
			}
			names[run[1]] = about.Name
		}
		checks[i].Workflow = names[run[1]]
	}
	return nil
}

// Rewrite replaces the text of pull request number.
func Rewrite(ctx context.Context, root string, number int, body string) error {
	return call(ctx, root, "PATCH", fmt.Sprintf("pulls/%d", number), map[string]string{"body": body}, nil)
}

// Merge merges pull request number with a merge commit, only when head is still its newest commit.
func Merge(ctx context.Context, root string, number int, head string) error {
	return call(ctx, root, "PUT", fmt.Sprintf("pulls/%d/merge", number), map[string]string{"sha": head, "merge_method": "merge"}, nil)
}

// OpenFor returns the open pull request of branch into base, and makes one when there is none.
func OpenFor(ctx context.Context, root, branch, base, title, body string) (Request, error) {
	var open []pullAnswer
	if err := call(ctx, root, "GET", "pulls?state=open&base="+base+"&head={owner}:"+branch, nil, &open); err != nil {
		return Request{}, err
	}
	if len(open) > 0 {
		return open[0].request(), nil
	}
	var made pullAnswer
	err := call(ctx, root, "POST", "pulls", map[string]string{"title": title, "head": branch, "base": base, "body": body}, &made)
	return made.request(), err
}
