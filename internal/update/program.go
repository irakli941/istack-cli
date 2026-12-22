// Package update brings istack to its latest release: the program on this machine, and the files
// a project got from the template.
package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/irakli941/istack-cli/internal/shell"
)

const (
	repo    = "irakli941/istack-cli"
	host    = "github.com"
	install = "https://github.com/irakli941/istack-cli#install"
)

// Program is the istack that is running.
type Program struct {
	Version string
	Path    string
}

// Newest installs the latest release over the program when that is newer, and reports whether it
// did. A program built from source stays as it is.
func (p Program) Newest(ctx context.Context, out io.Writer) (updated bool, err error) {
	if _, released := number(p.Version); !released {
		fmt.Fprintf(out, "This istack (%s) is not a release, so the program stays as it is\n", p.Version)
		return false, nil
	}
	latest, err := gh(ctx, "release", "view", "-R", host+"/"+repo, "--json", "tagName", "--jq", ".tagName")
	if err != nil {
		return false, fmt.Errorf("can't ask GitHub for the latest release: %w", err)
	}
	if !newer(latest, p.Version) {
		return false, nil
	}
	if err := p.replace(ctx, latest); err != nil {
		return false, fmt.Errorf("istack %s was not installed: %w", latest, err)
	}
	fmt.Fprintf(out, "istack is now %s (it was %s)\n", latest, p.Version)
	return true, nil
}

// replace puts a release where the program is. It has to be the archive that the release
// workflow built from that tag, and it has to run here.
func (p Program) replace(ctx context.Context, tag string) error {
	if p.Path == "" {
		return errors.New("this system doesn't say where the program is. Install it by hand: " + install)
	}
	// The file itself, so a link to it stays a link.
	target, err := filepath.EvalSymlinks(p.Path)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "istack-update-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	name := fmt.Sprintf("istack_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	archive := filepath.Join(tmp, name)
	if _, err := gh(ctx, "release", "download", tag, "-R", host+"/"+repo, "--pattern", name, "--dir", tmp); err != nil {
		return err
	}
	if _, err := gh(ctx, "attestation", "verify", archive, "--hostname", host, "--repo", repo,
		"--signer-workflow", repo+"/.github/workflows/release.yml",
		"--source-ref", "refs/tags/"+tag, "--deny-self-hosted-runners"); err != nil {
		return fmt.Errorf("can't verify that %s built it: %w", repo, err)
	}
	if _, err := output(ctx, "tar", "-xzf", archive, "-C", tmp, "istack"); err != nil {
		return err
	}
	fresh := filepath.Join(tmp, "istack")
	said, err := output(ctx, fresh, "version")
	if err != nil {
		return fmt.Errorf("it doesn't run here: %w", err)
	}
	if said != tag {
		return fmt.Errorf("the program in it says it is %s", said)
	}

	// Copied beside the old file and moved over it, so a run in progress keeps its program and a
	// copy cut short leaves the old one whole.
	data, err := os.ReadFile(fresh)
	if err != nil {
		return err
	}
	staged, err := os.CreateTemp(filepath.Dir(target), "istack.*")
	if err == nil {
		defer func() { _ = os.Remove(staged.Name()) }()
		_, err = staged.Write(data)
		// Said apart, because a new file is only its owner's. Everyone on the machine may run it.
		err = errors.Join(err, staged.Chmod(0o755), staged.Close())
	}
	if err == nil {
		err = os.Rename(staged.Name(), target)
	}
	if err != nil {
		return fmt.Errorf("%w. Install it by hand: %s", err, install)
	}
	return nil
}

// number reads a release such as v0.3.0. Anything after the numbers makes it no release.
func number(version string) (n [3]int, ok bool) {
	_, err := fmt.Sscanf(version, "v%d.%d.%d", &n[0], &n[1], &n[2])
	return n, err == nil && version == fmt.Sprintf("v%d.%d.%d", n[0], n[1], n[2])
}

func newer(version, than string) bool {
	a, ok := number(version)
	b, _ := number(than)
	for i := range a {
		if a[i] != b[i] {
			return ok && a[i] > b[i]
		}
	}
	return false
}

func gh(ctx context.Context, args ...string) (string, error) {
	said, err := output(ctx, "gh", args...)
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("istack update needs the GitHub CLI: https://cli.github.com")
	}
	return said, err
}

func output(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", shell.ErrInterrupted
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", filepath.Base(name), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
