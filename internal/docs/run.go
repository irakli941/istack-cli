package docs

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
)

// Run lints the project at root, prints the report and logs each problem. It reports whether
// docs/ has no problems.
func Run(ctx context.Context, root string, out io.Writer, log events.Log) (bool, error) {
	// From git, not the disk: macOS ignores letter case, GitHub and Linux don't.
	listed, err := git.Output(ctx, root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return false, err
	}
	var files []string
	for file := range strings.SplitSeq(listed, "\x00") {
		if file == "" {
			continue
		}
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err == nil && !info.IsDir() {
			files = append(files, file)
		}
	}
	report, err := Lint(os.DirFS(root), files, newestCommit(ctx, root), time.Now())
	if err != nil {
		return false, err
	}
	report.Write(out)
	if note := cameWith(ctx, root); note != "" && len(report.Problems) > 0 {
		fmt.Fprintln(out, note)
	}
	if len(report.Problems) == 0 {
		log.Record(events.Event{Project: root, Command: "docs", Check: "docs", Result: events.Pass})
	}
	for _, problem := range report.Problems {
		log.Record(events.Event{Project: root, Command: "docs", Check: "docs", Result: events.Fail, Reason: problem.Where + ": " + problem.Message})
	}
	return len(report.Problems) == 0, nil
}

// cameWith says how much of a page that is too long was on main before. Two branches that each had
// room can be too long together, and the second one then looks like the only cause.
func cameWith(ctx context.Context, root string) string {
	var notes []string
	for page, limit := range map[string]int{"CLAUDE.md": claudeMax, hotPage: hotMax} {
		now, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(page)))
		if err != nil || utf8.RuneCount(now) <= limit {
			continue
		}
		before, err := git.Output(ctx, root, "show", "origin/main:"+page)
		if err != nil {
			continue // No origin, or the page is new.
		}
		notes = append(notes, fmt.Sprintf("%s has %d characters on origin/main already, so this branch only brings %d. Shorten what is old", page, utf8.RuneCountInString(before), utf8.RuneCount(now)-utf8.RuneCountInString(before)))
	}
	slices.Sort(notes)
	return strings.Join(notes, "\n")
}

func newestCommit(ctx context.Context, root string) time.Time {
	stamp, err := git.Output(ctx, root, "log", "-1", "--format=%ct")
	if err != nil {
		return time.Time{}
	}
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}
