package check

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
)

var (
	// A picture, or one line that says why there is none. "<why>" is the hint, not a reason.
	shown = regexp.MustCompile(`!\[[^\]]*\]\(|<img |(?m)^No screenshots: *[^\s<]`)
	// The pull request template explains itself in comments, which show nothing.
	comment = regexp.MustCompile(`(?s)<!--.*?(?:-->|\z)`)
)

// screens fails a pull request that changes a file people see without showing the change.
// It reports whether the check passed, with a note for the summary.
func screens(ctx context.Context, o Options, paths []string) (passed bool, note string) {
	if len(paths) == 0 {
		return true, "no screens listed in " + config.Path
	}
	changed, body, err := changedScreens(ctx, o, paths)
	switch {
	case err != nil:
		fmt.Fprintln(o.Stderr, err)
		return false, fmt.Sprintf("could not read PR %d", o.PR)
	case len(changed) == 0:
		return true, "nothing people see changed"
	case shown.MatchString(comment.ReplaceAllString(body, "")):
		return true, "shown or explained in the PR body"
	}
	return false, `add screenshots or "No screenshots: <why>" for ` + strings.Join(changed, ", ")
}

func changedScreens(ctx context.Context, o Options, paths []string) (changed []string, body string, err error) {
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", strconv.Itoa(o.PR), "--json", "body,baseRefName")
	cmd.Dir = o.Root
	cmd.Stderr = o.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, "", fmt.Errorf("gh pr view %d: %w", o.PR, err)
	}
	var pr struct {
		Body string `json:"body"`
		Base string `json:"baseRefName"`
	}
	if err := json.Unmarshal(out, &pr); err != nil || pr.Base == "" {
		return nil, "", fmt.Errorf("gh pr view %d: no base branch in its answer", o.PR)
	}
	if _, err := git.Output(ctx, o.Root, "fetch", "--quiet", "origin", "refs/heads/"+pr.Base); err != nil {
		return nil, "", err
	}
	diff, err := git.Output(ctx, o.Root, append([]string{"diff", "--name-only", "-z", "FETCH_HEAD...HEAD", "--"}, paths...)...)
	if err != nil {
		return nil, "", err
	}
	return strings.FieldsFunc(diff, func(r rune) bool { return r == 0 }), pr.Body, nil
}
