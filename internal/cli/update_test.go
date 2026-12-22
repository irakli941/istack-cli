package cli_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/update"
)

// fakeRelease is the GitHub CLI over one release, kept as files: its tag, its archive, and
// "verified" when the release workflow built it.
func fakeRelease(dir string, args []string) int {
	tag, _ := os.ReadFile(filepath.Join(dir, "tag"))
	line := strings.Join(args, " ")
	archive := fmt.Sprintf("istack_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	switch {
	case line == "release view -R github.com/irakli941/istack-cli --json tagName --jq .tagName" && len(tag) > 0:
		fmt.Println(string(tag))
		return 0
	case strings.HasPrefix(line, "release download "+string(tag)+" -R github.com/irakli941/istack-cli --pattern "+archive+" --dir "):
		data, err := os.ReadFile(filepath.Join(dir, "archive"))
		if err == nil {
			err = os.WriteFile(filepath.Join(args[len(args)-1], archive), data, 0o600)
		}
		if err == nil {
			return 0
		}
	case strings.HasPrefix(line, "attestation verify ") && strings.HasSuffix(line, archive+" --hostname github.com --repo irakli941/istack-cli --signer-workflow irakli941/istack-cli/.github/workflows/release.yml --source-ref refs/tags/"+string(tag)+" --deny-self-hosted-runners"):
		if _, err := os.Stat(filepath.Join(dir, "verified")); err == nil {
			return 0
		}
		fmt.Fprintln(os.Stderr, "no attestation matches")
		return 1
	}
	fmt.Fprintln(os.Stderr, "fake gh doesn't know:", line)
	return 1
}

// updating is a project beside the template it was made from, and an installed istack.
type updating struct {
	*repo
	template *repo
	program  string
	release  string
	execs    [][]string
}

func newUpdating(t *testing.T) *updating {
	t.Helper()
	template := newRepo(t)
	template.write("CLAUDE.md", "rule one\n\nrule two\n\nrule three\n\nrule four\n")
	template.write("docs/hot.md", "the template's own page\n")
	template.write("README.md", "about istack\n")
	template.write(".claude/skills/old/SKILL.md", "old\n")
	template.write(".claude/skills/grill/SKILL.md", "grill\n")
	template.write(".claude/skills/start-project/SKILL.md", "setup\n")
	template.commit("version one")

	project := newRepo(t)
	for file := range strings.Lines(template.git("ls-files")) {
		file = strings.TrimSpace(file)
		project.write(file, template.read(file))
	}
	project.remove(".claude/skills/start-project/SKILL.md")
	project.write("README.md", "about my app\n")
	project.write("docs/hot.md", "where my app stands\n")
	remote := filepath.Join(t.TempDir(), "remote.git")
	project.git("init", "--quiet", "--bare", remote)
	project.git("remote", "add", "origin", remote)

	u := &updating{repo: project, template: template, release: t.TempDir()}
	u.program = filepath.Join(t.TempDir(), "istack")
	if err := os.WriteFile(u.program, []byte("the old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(self, filepath.Join(bin, "gh")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_RELEASE_DIR", u.release)
	u.publish("v0.3.0", "", true)
	u.save()
	return u
}

// save commits the project and pushes it to main on GitHub.
func (u *updating) save() {
	u.t.Helper()
	u.commit("my app")
	u.git("push", "--quiet", "origin", "HEAD:main")
}

// record says the project has the template's current files.
func (u *updating) record() {
	u.write("harness/version", "istack v0.2.9, files of "+u.template.git("rev-parse", "HEAD")+"\n")
}

// publish makes tag the latest release. Its program says it is the version says.
func (u *updating) publish(tag, says string, verified bool) {
	u.t.Helper()
	var archive bytes.Buffer
	zip := gzip.NewWriter(&archive)
	tape := tar.NewWriter(zip)
	script := "#!/bin/sh\necho " + says + "\n"
	err := tape.WriteHeader(&tar.Header{Name: "istack", Mode: 0o755, Size: int64(len(script))})
	if err == nil {
		_, err = io.WriteString(tape, script)
	}
	files := map[string]string{"tag": tag}
	if err = errors.Join(err, tape.Close(), zip.Close()); err != nil {
		u.t.Fatal(err)
	}
	files["archive"] = archive.String()
	if verified {
		files["verified"] = ""
	} else if err := os.Remove(filepath.Join(u.release, "verified")); err != nil {
		u.t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(u.release, name), []byte(text), 0o600); err != nil {
			u.t.Fatal(err)
		}
	}
}

func (u *updating) update(version string) (int, string) {
	return u.updateIn(u.dir, version)
}

func (u *updating) updateIn(dir, version string) (int, string) {
	u.t.Helper()
	var out bytes.Buffer
	code := cli.Run(u.t.Context(), cli.Process{
		Args:    []string{"update"},
		Dir:     dir,
		Version: version,
		Program: u.program,
		Exec: func(path string, args, _ []string) error {
			u.execs = append(u.execs, append([]string{path}, args...))
			return nil
		},
		Template: update.Template{URL: u.template.dir, Commit: u.template.git("rev-parse", "HEAD")},
		Stdin:    strings.NewReader(""),
		Stdout:   &out,
		Stderr:   &out,
	})
	return code, out.String()
}

func (u *updating) has(file, want string) {
	u.t.Helper()
	if got := u.read(file); got != want {
		u.t.Errorf("%s holds %q, want %q", file, got, want)
	}
}

func (u *updating) lacks(file string) {
	u.t.Helper()
	if _, err := os.Stat(u.path(file)); !errors.Is(err, os.ErrNotExist) {
		u.t.Errorf("%s is there (%v)", file, err)
	}
}

func TestUpdateFiles(t *testing.T) {
	// Every way a file can differ, with and without a record of the version.
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("brings what is new and keeps what the project changed, recorded=%v", recorded), func(t *testing.T) {
			u := newUpdating(t)
			u.write("CLAUDE.md", "rule one\n\nrule two\n\nrule three\n\nmy rule four\n\nmy rule five\n")
			u.write(".claude/skills/mine/SKILL.md", "mine\n")
			if recorded {
				u.record()
			}
			u.save()
			u.template.write("CLAUDE.md", "rule one, better\n\nrule two\n\nrule three\n\nrule four\n")
			u.template.write(".claude/skills/new/SKILL.md", "new\n")
			u.template.write(".githooks/new-hook", "#!/bin/sh\n")
			u.template.chmod(".githooks/new-hook", 0o755)
			u.template.write("docs/hot.md", "the template moved on\n")
			u.template.write("README.md", "more about istack\n")
			u.template.remove(".claude/skills/old/SKILL.md")
			u.template.commit("version two")

			code, out := u.update("v0.3.0")
			expect(t, code, out, cli.OK, "on the branch istack-v0.3.0", "new       .claude/skills/new/SKILL.md", "changed   CLAUDE.md", "removed   .claude/skills/old/SKILL.md")
			u.has("CLAUDE.md", "rule one, better\n\nrule two\n\nrule three\n\nmy rule four\n\nmy rule five\n")
			u.has(".claude/skills/new/SKILL.md", "new\n")
			u.has(".claude/skills/mine/SKILL.md", "mine\n")
			u.has("README.md", "about my app\n")
			u.has("docs/hot.md", "where my app stands\n")
			u.lacks(".claude/skills/old/SKILL.md")
			u.lacks(".claude/skills/start-project/SKILL.md")
			if info, err := os.Stat(u.path(".githooks/new-hook")); err != nil || info.Mode()&0o100 == 0 {
				t.Errorf("the new hook can't run: %v %v", info, err)
			}
			if on := u.git("branch", "--show-current"); on != "istack-v0.3.0" {
				t.Errorf("on the branch %q", on)
			}
			if u.git("rev-parse", "HEAD") != u.git("rev-parse", "main") {
				t.Error("the update committed something")
			}
			if left := u.git("diff", "--name-only") + u.git("ls-files", "--others"); left != "" {
				t.Errorf("not staged: %s", left)
			}

			u.save()
			u.git("checkout", "--quiet", "-B", "main")
			code, out = u.update("v0.3.0")
			expect(t, code, out, cli.OK, "This project has every file of istack v0.3.0")
			if on := u.git("branch", "--show-current"); on != "main" {
				t.Errorf("nothing to do, and yet on the branch %q", on)
			}
		})
	}

	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("leaves lines that both changed to be settled, and git refuses to commit them, recorded=%v", recorded), func(t *testing.T) {
			u := newUpdating(t)
			u.write("CLAUDE.md", "rule one\n\nmy rule two\n\nrule three\n\nrule four\n")
			if recorded {
				u.record()
			}
			u.save()
			u.template.write("CLAUDE.md", "rule one\n\nrule two, better\n\nrule three\n\nrule four\n")
			u.template.commit("version two")

			code, out := u.update("v0.3.0")
			expect(t, code, out, cli.Failed, "settle    CLAUDE.md", "never drop a guard")
			for _, line := range []string{"<<<<<<<", "my rule two", "rule two, better", ">>>>>>>"} {
				if !strings.Contains(u.read("CLAUDE.md"), line) {
					t.Errorf("CLAUDE.md lacks %q:\n%s", line, u.read("CLAUDE.md"))
				}
			}
			commit := exec.Command("git", "commit", "--message", "too early")
			commit.Dir = u.dir
			if said, err := commit.CombinedOutput(); err == nil {
				t.Errorf("git committed it: %s", said)
			}
		})
	}

	t.Run("a file the project changed and istack dropped is the project's now", func(t *testing.T) {
		u := newUpdating(t)
		u.write(".claude/skills/old/SKILL.md", "old, and mine\n")
		u.record()
		u.save()
		u.template.remove(".claude/skills/old/SKILL.md")
		u.template.write(".claude/skills/new/SKILL.md", "new\n")
		u.template.commit("version two")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.OK)
		u.has(".claude/skills/old/SKILL.md", "old, and mine\n")
	})

	t.Run("a file the project deleted stays deleted, even when istack changes it", func(t *testing.T) {
		u := newUpdating(t)
		u.remove(".claude/skills/grill/SKILL.md")
		u.record()
		u.save()
		u.template.write(".claude/skills/grill/SKILL.md", "grill harder\n")
		u.template.write(".claude/skills/new/SKILL.md", "new\n")
		u.template.commit("version two")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.OK, "new       .claude/skills/new/SKILL.md")
		u.lacks(".claude/skills/grill/SKILL.md")
	})

	t.Run("without a record, each file starts from the version it is closest to", func(t *testing.T) {
		u := newUpdating(t)
		u.template.write("CLAUDE.md", "rule one\n\nrule 2\n\nrule 3\n\nrule four\n")
		u.template.write(".claude/skills/grill/SKILL.md", "grill harder\n")
		u.template.commit("version two")
		// This project copied one file of version two by hand, and added to it.
		u.write("CLAUDE.md", "rule one\n\nrule 2\n\nrule 3\n\nrule four\n\nmine\n")
		u.save()
		u.template.write("CLAUDE.md", "rule one\n\nrule 2\n\nrule 3, better\n\nrule four\n")
		u.template.commit("version three")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.OK)
		u.has("CLAUDE.md", "rule one\n\nrule 2\n\nrule 3, better\n\nrule four\n\nmine\n")
		u.has(".claude/skills/grill/SKILL.md", "grill harder\n")
	})

	t.Run("a deny rule of the project's own stays", func(t *testing.T) {
		u := newUpdating(t)
		mine := strings.Replace(u.read(".claude/settings.json"), `"Bash(rm -rf *)",`, `"Bash(rm -rf *)",`+"\n"+`      "Bash(drop database *)",`, 1)
		u.write(".claude/settings.json", mine)
		u.record()
		u.save()
		u.template.write(".claude/settings.json", strings.Replace(u.template.read(".claude/settings.json"), `"deny": [`, `"deny": [`+"\n"+`      "Bash(new rule *)",`, 1))
		u.template.commit("version two")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.OK)
		u.has(".claude/settings.json", strings.Replace(mine, `"deny": [`, `"deny": [`+"\n"+`      "Bash(new rule *)",`, 1))
	})

	t.Run("the deny list stays on while the settings wait to be settled", func(t *testing.T) {
		u := newUpdating(t)
		mine := strings.Replace(u.read(".claude/settings.json"), `"deny": [`, `"deny": [`+"\n"+`      "Bash(my rule *)",`, 1)
		u.write(".claude/settings.json", mine)
		u.record()
		u.save()
		u.template.write(".claude/settings.json", strings.Replace(u.template.read(".claude/settings.json"), `"deny": [`, `"deny": [`+"\n"+`      "Bash(new rule *)",`, 1))
		u.template.commit("version two")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.Failed, "settle    .claude/settings.json", "git show :3:.claude/settings.json")
		u.has(".claude/settings.json", mine)
		if theirs := u.git("show", ":3:.claude/settings.json"); !strings.Contains(theirs, "Bash(new rule *)") {
			t.Errorf("istack's version is not there to compare: %s", theirs)
		}
	})

	t.Run("a user's own git settings change nothing", func(t *testing.T) {
		u := newUpdating(t)
		u.write("hooks/post-checkout", "#!/bin/sh\nexit 1\n")
		u.chmod("hooks/post-checkout", 0o755)
		u.write("CLAUDE.md", "my rule one\n")
		u.record()
		u.save()
		u.git("config", "core.hooksPath", "hooks")
		u.git("config", "rerere.enabled", "true")
		u.git("config", "rerere.autoUpdate", "true")
		u.template.write("CLAUDE.md", "rule one, better\n")
		u.template.commit("version two")
		for range 2 {
			code, out := u.update("v0.3.0")
			expect(t, code, out, cli.Failed, "settle    CLAUDE.md")
			u.write("CLAUDE.md", "settled\n")
			u.commit("settled")
			u.git("-c", "core.hooksPath=/dev/null", "checkout", "--quiet", "main")
			u.git("branch", "--quiet", "-D", "istack-v0.3.0")
		}
	})

	t.Run("never writes over a file that only the older branch ignores", func(t *testing.T) {
		u := newUpdating(t)
		u.write(".gitignore", "local.json\n")
		u.save()
		u.git("checkout", "--quiet", "-b", "older")
		u.git("checkout", "--quiet", "main")
		u.remove(".gitignore")
		u.write("local.json", "everyone's\n")
		u.save()
		u.git("checkout", "--quiet", "older")
		u.write("local.json", "only on this machine\n")
		u.template.write(".claude/skills/new/SKILL.md", "new\n")
		u.template.commit("version two")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.Error, "local.json")
		u.has("local.json", "only on this machine\n")
	})

	t.Run("starts from main on GitHub, not from the branch it is run on", func(t *testing.T) {
		u := newUpdating(t)
		u.git("checkout", "--quiet", "-b", "work")
		u.write("half.txt", "half done\n")
		u.commit("half done")
		u.template.write(".claude/skills/new/SKILL.md", "new\n")
		u.template.commit("version two")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.OK)
		u.lacks("half.txt")
	})

	t.Run("a project written for a newer istack can update", func(t *testing.T) {
		u := newUpdating(t)
		u.write("harness/checks", "istack: 99\n")
		u.save()
		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.OK, "This project has every file of istack v0.3.0")
	})

	t.Run("never writes over a file git ignores, and goes back to where it was", func(t *testing.T) {
		u := newUpdating(t)
		u.write(".gitignore", ".claude/skills/new/\n")
		u.save()
		u.git("checkout", "--quiet", "-b", "work")
		u.write(".claude/skills/new/SKILL.md", "only on this machine\n")
		u.template.write(".claude/skills/new/SKILL.md", "new\n")
		u.template.commit("version two")

		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.Error, ".claude/skills/new/SKILL.md is on this machine but not in git")
		u.has(".claude/skills/new/SKILL.md", "only on this machine\n")
		if on := u.git("status", "--porcelain", "--branch"); on != "## work" {
			t.Errorf("the checkout is %q", on)
		}
		if left := u.git("branch", "--list", "istack-*"); left != "" {
			t.Errorf("left the branch %s", left)
		}
	})

	refusals := []struct {
		name, says string
		before     func(u *updating)
	}{
		{"changes that are not committed", "these files are not committed", func(u *updating) { u.write("CLAUDE.md", "half a rule\n") }},
		{"a branch from an earlier update", "the branch istack-v0.3.0 is there already", func(u *updating) { u.git("branch", "istack-v0.3.0") }},
		{"a version from a newer istack", "harness/version names a version this istack doesn't know", func(u *updating) {
			u.write("harness/version", "istack v0.9.0, files of "+strings.Repeat("1", 40)+"\n")
			u.save()
		}},
	}
	for _, r := range refusals {
		t.Run("refuses "+r.name+" and changes nothing", func(t *testing.T) {
			u := newUpdating(t)
			u.template.write(".claude/skills/new/SKILL.md", "new\n")
			u.template.commit("version two")
			r.before(u)
			before := u.git("status", "--porcelain", "--branch")
			code, out := u.update("v0.3.0")
			expect(t, code, out, cli.Error, r.says)
			if after := u.git("status", "--porcelain", "--branch"); after != before {
				t.Errorf("the checkout was %q and is %q", before, after)
			}
		})
	}
}

func TestUpdateProgram(t *testing.T) {
	const old = "the old program"
	installed := func(t *testing.T, u *updating) string {
		t.Helper()
		data, err := os.ReadFile(u.program)
		if err != nil {
			t.Fatal(err)
		}
		if beside, _ := filepath.Glob(u.program + ".*"); beside != nil {
			t.Errorf("left behind: %v", beside)
		}
		return string(data)
	}

	t.Run("installs a newer release and lets it update the project", func(t *testing.T) {
		t.Cleanup(func(old int) func() { return func() { syscall.Umask(old) } }(syscall.Umask(0o077)))
		u := newUpdating(t)
		link := filepath.Join(t.TempDir(), "istack")
		if err := os.Symlink(u.program, link); err != nil {
			t.Fatal(err)
		}
		file := u.program
		u.program = link
		u.publish("v0.10.0", "v0.10.0", true)
		code, out := u.update("v0.9.1")
		expect(t, code, out, cli.OK, "istack is now v0.10.0 (it was v0.9.1)")
		if info, err := os.Stat(link); err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("the new program's mode: %v %v", info, err)
		}
		if want := [][]string{{link, "istack", "update"}}; !slices.EqualFunc(u.execs, want, slices.Equal) {
			t.Errorf("started %v, want %v", u.execs, want)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("the link is gone: %v %v", info, err)
		}
		u.program = file
		if got := installed(t, u); got != "#!/bin/sh\necho v0.10.0\n" {
			t.Errorf("the program is %q", got)
		}
	})

	for _, c := range []struct {
		name, tag, says string
		verified        bool
		want            string
	}{
		{"a release nobody can vouch for", "v0.4.0", "v0.4.0", false, "can't verify that irakli941/istack-cli built it"},
		{"a program that is not the release it says", "v0.4.0", "v0.3.0", true, "the program in it says it is v0.3.0"},
	} {
		t.Run("keeps the program when the latest is "+c.name, func(t *testing.T) {
			u := newUpdating(t)
			u.publish(c.tag, c.says, c.verified)
			code, out := u.update("v0.3.0")
			expect(t, code, out, cli.Error, "istack v0.4.0 was not installed", c.want)
			if got := installed(t, u); got != old || u.execs != nil {
				t.Errorf("the program is %q and started %v", got, u.execs)
			}
		})
	}

	for _, version := range []string{"v0.3.0", "v0.3.1", "v1.0.0", "v0.3.0-0.20270101000000-abcdefabcdef", "(devel)"} {
		t.Run("keeps "+version+" when the latest is v0.3.0", func(t *testing.T) {
			u := newUpdating(t)
			code, out := u.update(version)
			expect(t, code, out, cli.OK, "This project has every file of istack "+version)
			if got := installed(t, u); got != old || u.execs != nil {
				t.Errorf("the program is %q and started %v", got, u.execs)
			}
		})
	}

	t.Run("outside a project it updates the program only", func(t *testing.T) {
		u := newUpdating(t)
		code, out := u.updateIn(t.TempDir(), "v0.3.0")
		expect(t, code, out, cli.OK, "istack is v0.3.0. To update a project's files too, run this in the project")
	})

	t.Run("says what is missing without the GitHub CLI", func(t *testing.T) {
		u := newUpdating(t)
		git, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		code, out := u.update("v0.3.0")
		expect(t, code, out, cli.Error, "istack update needs the GitHub CLI")
	})
}
