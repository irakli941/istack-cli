package docs

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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
	if len(report.Problems) == 0 {
		log.Record(events.Event{Project: root, Command: "docs", Check: "docs", Result: events.Pass})
	}
	for _, problem := range report.Problems {
		log.Record(events.Event{Project: root, Command: "docs", Check: "docs", Result: events.Fail, Reason: problem.Where + ": " + problem.Message})
	}
	return len(report.Problems) == 0, nil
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
