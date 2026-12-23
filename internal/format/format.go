// Package format runs the project's formatter on what is committed, or on the file Claude Code
// just wrote, so the format check never fails on spacing.
package format

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/irakli941/istack-cli/internal/config"
	"github.com/irakli941/istack-cli/internal/git"
)

// Edited reads what Claude Code sends a PostToolUse hook and formats the file it names with
// the project's "format:" command. project is the folder the session works in. It stays
// silent and never fails: the format check is the gate.
func Edited(ctx context.Context, project string, hook io.Reader) {
	var event struct {
		Input struct {
			File string `json:"file_path"`
		} `json:"tool_input"`
	}
	if err := json.NewDecoder(hook).Decode(&event); err != nil {
		return
	}
	file := event.Input.File
	if info, err := os.Stat(file); !filepath.IsAbs(file) || err != nil || !info.Mode().IsRegular() {
		return
	}
	// The file's own checkout is the root: a worktree of the project lives outside its folder.
	// Any other repository is someone else's, and its format command is not ours to run.
	root, err := git.Toplevel(ctx, filepath.Dir(file))
	if err != nil || !sameRepository(ctx, root, project) {
		return
	}
	cfg, err := config.Load(root)
	if err != nil || cfg.Format == "" || len(config.Blanks(cfg.Format)) > 0 {
		return
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", cfg.Format+` "$1"`, "format", file)
	cmd.Dir = root
	_ = cmd.Run()
}

func sameRepository(ctx context.Context, a, b string) bool {
	first, err := git.CommonDir(ctx, a)
	if err != nil {
		return false
	}
	second, err := git.CommonDir(ctx, b)
	return err == nil && first == second
}
