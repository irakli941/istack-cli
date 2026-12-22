package check

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/irakli941/istack-cli/internal/git"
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
	old, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	for _, entry := range old {
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > passLasts {
			_ = os.Remove(filepath.Join(folder, entry.Name()))
		}
	}
	return os.WriteFile(filepath.Join(folder, tree), []byte(strings.Join(summary, "\n")), 0o600)
}

// Passed returns the summary of the run that passed on exactly the files of the newest commit,
// or "" when there was none.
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
		return "", nil
	}
	if err != nil {
		return "", err
	}
	summary, err := os.ReadFile(file)
	return string(summary), err
}
