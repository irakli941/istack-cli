// Package update brings istack to its latest release: the program on this machine, and the files
// a project got from the template.
package update

import (
	"bytes"
	"context"
	"encoding/json"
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
	latest, err := latestRelease(ctx)
	if err != nil {
		return false, fmt.Errorf("can't ask GitHub for the latest release: %w", err)
	}
	if !newer(latest.Tag, p.Version) {
		return false, nil
	}
	if err := p.replace(ctx, latest); err != nil {
		return false, fmt.Errorf("istack %s was not installed: %w", latest.Tag, err)
	}
	fmt.Fprintf(out, "istack is now %s (it was %s)\n", latest.Tag, p.Version)
	return true, nil
}

// release is a release as GitHub's REST interface tells it. "gh release download" uses GraphQL,
// which a Claude Code session in the cloud may not.
type release struct {
	Tag    string `json:"tag_name"`
	Assets []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"assets"`
}

func latestRelease(ctx context.Context) (r release, err error) {
	said, err := gh(ctx, "api", "--hostname", host, "repos/"+repo+"/releases/latest")
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(said), &r); err != nil {
		return r, fmt.Errorf("its answer can't be read: %w", err)
	}
	return r, nil
}

// download writes the release's file of this name to path.
func (r release) download(ctx context.Context, name, path string) error {
	for _, asset := range r.Assets {
		if asset.Name != name {
			continue
		}
		data, err := gh(ctx, "api", "--hostname", host, "--header", "Accept: application/octet-stream",
			fmt.Sprintf("repos/%s/releases/assets/%d", repo, asset.ID))
		if err != nil {
			return err
		}
		return os.WriteFile(path, []byte(data), 0o600)
	}
	return fmt.Errorf("the release has no file %s", name)
}

// replace puts a release where the program is. It has to be the archive that the release
// workflow built from that tag, and it has to run here.
func (p Program) replace(ctx context.Context, latest release) error {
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
	if err := latest.download(ctx, name, archive); err != nil {
		return err
	}
	if _, err := gh(ctx, "attestation", "verify", archive, "--hostname", host, "--repo", repo,
		"--signer-workflow", repo+"/.github/workflows/release.yml",
		"--source-ref", "refs/tags/"+latest.Tag, "--deny-self-hosted-runners"); err != nil {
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
	if strings.TrimSpace(said) != latest.Tag {
		return fmt.Errorf("the program in it says it is %s", strings.TrimSpace(said))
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
	// Such a session reads a release only of a repository that is attached to it.
	if err != nil && strings.Contains(err.Error(), "403") && os.Getenv("CLAUDE_CODE_REMOTE") == "true" {
		err = fmt.Errorf("GitHub refused. If this cloud session doesn't have the repository yet, attach %s to it with push access, then run istack update again (%w)", repo, err)
	}
	return said, err
}

// output returns what a command printed, byte for byte, because it can be a file.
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
	return string(out), nil
}
