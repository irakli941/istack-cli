package check

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/git"
	"github.com/irakli941/istack-cli/internal/ledger"
)

const (
	passes = "passed"
	// A pass older than this is forgotten: the tools on the machine have moved on.
	passLasts = 7 * 24 * time.Hour
)

// keepPass remembers that every check passed on exactly these files, named by their git tree.
func keepPass(ctx context.Context, root, tree string, summary []string) error {
	folder, err := git.Keep(ctx, root, passes)
	if err != nil {
		return err
	}
	forgetOld(folder)
	return os.WriteFile(filepath.Join(folder, tree), []byte(strings.Join(summary, "\n")), 0o600)
}

func forgetOld(folder string) {
	old, _ := os.ReadDir(folder) // What can't be read now is forgotten another time.
	for _, entry := range old {
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > passLasts {
			_ = os.Remove(filepath.Join(folder, entry.Name()))
		}
	}
}

// sharePass tells every other machine the same.
func sharePass(ctx context.Context, root, tree, commit string, summary []string) error {
	where := fmt.Sprintf("Every check passed on these files on %s, %s, %s", ledger.Here(), commit, now())
	return ledger.Keep(ctx, root, passes, tree, where+"\n"+strings.Join(summary, "\n"))
}

// Passed returns the summary of the run that passed on exactly the files of the newest commit, on
// this machine or another one, or "" when there was none.
func Passed(ctx context.Context, root string) (string, error) {
	folder, err := git.Keep(ctx, root, passes)
	if err != nil {
		return "", err
	}
	tree, err := git.Output(ctx, root, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return "", err
	}
	file := filepath.Join(folder, tree)
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) || err == nil && time.Since(info.ModTime()) > passLasts {
		page, err := ledger.Open(ctx, root)
		if err != nil {
			return "", err
		}
		return page.Find(ctx, passes, tree, int(passLasts/(24*time.Hour)))
	}
	if err != nil {
		return "", err
	}
	summary, err := os.ReadFile(file)
	return string(summary), err
}
