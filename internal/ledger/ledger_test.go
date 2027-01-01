package ledger_test

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/ledger"
)

// machines returns clones of one repository, each as another machine has it.
func machines(t *testing.T, count int) []string {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "test")
		t.Setenv("GIT_"+who+"_EMAIL", "test@example.com")
	}
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	git(t, dir, "init", "--quiet", "--bare", "--initial-branch=main", remote)
	clones := make([]string, count)
	for i := range clones {
		clones[i] = filepath.Join(dir, "machine"+string(rune('a'+i)))
		git(t, dir, "clone", "--quiet", remote, clones[i])
	}
	return clones
}

// hurried makes every try to reach GitHub end after patience.
func hurried(t *testing.T, patience time.Duration) {
	t.Helper()
	usual := ledger.Patience
	ledger.Patience = []time.Duration{patience, patience, patience}
	t.Cleanup(func() { ledger.Patience = usual })
}

// silentOnce is GitHub's side of a git command that gives no answer the first time.
func silentOnce(t *testing.T, command string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "silent")
	text := "#!/bin/sh\nif mkdir '" + dir + "/asked' 2>/dev/null; then exec sleep 60; fi\nexec git " + command + " \"$@\"\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func find(t *testing.T, dir, kind, key string, days int) string {
	t.Helper()
	page, err := ledger.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	text, err := page.Find(t.Context(), kind, key, days)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestKeep(t *testing.T) {
	t.Run("a line kept on one machine is found on another", func(t *testing.T) {
		m := machines(t, 2)
		if got := find(t, m[1], "passed", "abc", 7); got != "" {
			t.Errorf("found %q before anything was kept", got)
		}
		for key, text := range map[string]string{"abc": "one\n\ntwo", "def": "other"} {
			if err := ledger.Keep(t.Context(), m[0], "passed", key, text); err != nil {
				t.Fatal(err)
			}
		}
		if got := find(t, m[1], "passed", "abc", 7); got != "one\n\ntwo" {
			t.Errorf("found %q", got)
		}
		if got := find(t, m[1], "proofs", "abc", 7); got != "" {
			t.Errorf("found %q under another kind", got)
		}
	})
	t.Run("lines that machines keep at the same moment are all there", func(t *testing.T) {
		m := machines(t, 4)
		var all sync.WaitGroup
		for i, dir := range m {
			all.Go(func() {
				if err := ledger.Keep(t.Context(), dir, "passed", string(rune('a'+i)), "text"); err != nil {
					t.Error(err)
				}
			})
		}
		all.Wait()
		for i := range m {
			if find(t, m[0], "passed", string(rune('a'+i)), 7) != "text" {
				t.Errorf("the line of machine %d is lost", i)
			}
		}
	})
	t.Run("an old line doesn't count, and a very old one goes", func(t *testing.T) {
		m := machines(t, 1)
		blob := git(t, m[0], "hash-object", "-w", filepath.Join(m[0], ".git", "HEAD"))
		name := func(days int) string {
			return "passed-" + time.Now().UTC().AddDate(0, 0, -days).Format("20060102") + "-abc"
		}
		tree := exec.Command("git", "mktree")
		tree.Dir, tree.Stdin = m[0], strings.NewReader("100644 blob "+blob+"\t"+name(40)+"\n100644 blob "+blob+"\t"+name(8)+"\n")
		made, err := tree.Output()
		if err != nil {
			t.Fatal(err)
		}
		commit := git(t, m[0], "commit-tree", strings.TrimSpace(string(made)), "-m", "old")
		git(t, m[0], "push", "--quiet", "origin", commit+":refs/heads/"+ledger.Branch)
		if got := find(t, m[0], "passed", "abc", 7); got != "" {
			t.Errorf("found %q after 8 days", got)
		}
		if err := ledger.Keep(t.Context(), m[0], "passed", "new", "text"); err != nil {
			t.Fatal(err)
		}
		if find(t, m[0], "passed", "abc", 10) == "" {
			t.Error("the line of 8 days ago went too")
		}
		if left := git(t, m[0], "ls-remote", "origin"); left == "" || find(t, m[0], "passed", "abc", 60) == "" {
			t.Error("nothing is left")
		}
		git(t, m[0], "fetch", "--quiet", "origin", ledger.Branch)
		if files := git(t, m[0], "ls-tree", "--name-only", "FETCH_HEAD"); strings.Contains(files, name(40)) {
			t.Errorf("the line of 40 days ago is still there:\n%s", files)
		}
	})
	t.Run("leaves FETCH_HEAD to the merge that reads it", func(t *testing.T) {
		m := machines(t, 2)
		if err := ledger.Keep(t.Context(), m[0], "passed", "abc", "text"); err != nil {
			t.Fatal(err)
		}
		find(t, m[1], "passed", "abc", 7)
		if _, err := os.Stat(filepath.Join(m[1], ".git", "FETCH_HEAD")); err == nil {
			t.Error("FETCH_HEAD was written")
		}
	})
	t.Run("says why when GitHub refuses the branch", func(t *testing.T) {
		m := machines(t, 1)
		hook := filepath.Join(filepath.Dir(m[0]), "remote.git", "hooks", "pre-receive")
		if err := os.WriteFile(hook, []byte("#!/bin/sh\necho no such right >&2\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := ledger.Keep(t.Context(), m[0], "passed", "abc", "text")
		if err == nil || !strings.Contains(err.Error(), "no such right") {
			t.Errorf("got %v", err)
		}
	})
	for command, setting := range map[string]string{"upload-pack": "remote.origin.uploadpack", "receive-pack": "remote.origin.receivepack"} {
		t.Run("tries again when GitHub gives no answer to a "+command, func(t *testing.T) {
			hurried(t, 2*time.Second)
			m := machines(t, 2)
			git(t, m[0], "config", setting, silentOnce(t, command))
			if err := ledger.Keep(t.Context(), m[0], "passed", "abc", "text"); err != nil {
				t.Fatal(err)
			}
			if got := find(t, m[1], "passed", "abc", 7); got != "text" {
				t.Errorf("found %q", got)
			}
		})
	}
	t.Run("a line that builds on the one there is made again when another machine was quicker", func(t *testing.T) {
		m := machines(t, 2)
		asked := 0
		err := ledger.Tell(t.Context(), m[0], "passed", "abc", func(known string) (string, error) {
			if asked++; asked == 1 {
				if err := ledger.Keep(t.Context(), m[1], "passed", "abc", "theirs"); err != nil {
					t.Error(err)
				}
			}
			return known + " and mine", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := find(t, m[1], "passed", "abc", 7); got != "theirs and mine" {
			t.Errorf("found %q", got)
		}
	})
	t.Run("a command that leaves a program behind still counts", func(t *testing.T) {
		m := machines(t, 2)
		if err := ledger.Keep(t.Context(), m[0], "passed", "abc", "text"); err != nil {
			t.Fatal(err)
		}
		git(t, m[1], "config", "remote.origin.uploadpack", "sleep 20 & git-upload-pack")
		start := time.Now()
		if got := find(t, m[1], "passed", "abc", 7); got != "text" {
			t.Errorf("found %q", got)
		}
		if took := time.Since(start); took > 15*time.Second {
			t.Errorf("it waited %s for the program", took)
		}
	})
	t.Run("a page that takes long to fetch gets through on the last try", func(t *testing.T) {
		m := machines(t, 2)
		if err := ledger.Keep(t.Context(), m[0], "passed", "abc", "text"); err != nil {
			t.Fatal(err)
		}
		hurried(t, 2*time.Second)
		// It answers at once which page is the newest, and is slow to send it.
		asked := filepath.Join(t.TempDir(), "asked")
		git(t, m[1], "config", "remote.origin.uploadpack", "mkdir '"+asked+"' 2>/dev/null || sleep 5; git-upload-pack")
		if got := find(t, m[1], "passed", "abc", 7); got != "text" {
			t.Errorf("found %q", got)
		}
	})
	t.Run("gives up when GitHub never answers", func(t *testing.T) {
		hurried(t, 100*time.Millisecond)
		m := machines(t, 1)
		git(t, m[0], "config", "remote.origin.uploadpack", "sleep 60; true")
		start := time.Now()
		err := ledger.Keep(t.Context(), m[0], "passed", "abc", "text")
		if err == nil || !strings.Contains(err.Error(), "no answer within") {
			t.Errorf("got %v", err)
		}
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("it took %s", took)
		}
	})
	t.Run("does nothing without an origin", func(t *testing.T) {
		m := machines(t, 1)
		git(t, m[0], "remote", "remove", "origin")
		if err := ledger.Keep(t.Context(), m[0], "passed", "abc", "text"); err != nil {
			t.Error(err)
		}
		if got := find(t, m[0], "passed", "abc", 7); got != "" {
			t.Errorf("found %q", got)
		}
	})
}

func fine() error { return nil }

func TestTurn(t *testing.T) {
	quick := ledger.Pace{Look: 5 * time.Millisecond, Beat: 50 * time.Millisecond, Stale: time.Minute}
	t.Run("only one machine has it at a time, and each gets it", func(t *testing.T) {
		m := machines(t, 4)
		var having, turns atomic.Int32
		var all sync.WaitGroup
		for _, dir := range m {
			all.Go(func() {
				for range 3 {
					turn, err := ledger.Take(t.Context(), dir, "a merge", quick, io.Discard, fine)
					if err != nil {
						t.Error(err)
						return
					}
					if having.Add(1) != 1 {
						t.Error("two machines have the turn")
					}
					time.Sleep(60 * time.Millisecond) // Long enough for a sign of life.
					if err := turn.Hold(t.Context()); err != nil {
						t.Error(err)
					}
					having.Add(-1)
					if err := turn.Release(t.Context(), "Done", ""); err != nil {
						t.Error(err)
					}
					turns.Add(1)
				}
			})
		}
		all.Wait()
		if turns.Load() != 12 {
			t.Errorf("%d turns, want 12", turns.Load())
		}
	})
	t.Run("a machine that went silent loses it, and learns so before it merges", func(t *testing.T) {
		m := machines(t, 2)
		asleep, err := ledger.Take(t.Context(), m[0], "the first", ledger.Pace{Beat: time.Hour, Stale: time.Hour, Look: time.Millisecond}, io.Discard, fine)
		if err != nil {
			t.Fatal(err)
		}
		var said strings.Builder
		next, err := ledger.Take(t.Context(), m[1], "the second", ledger.Pace{Beat: time.Hour, Stale: 200 * time.Millisecond, Look: 10 * time.Millisecond}, &said, fine)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(said.String(), "Another machine is merging: the first. Waiting for my turn...") {
			t.Errorf("said %q", said.String())
		}
		if err := asleep.Hold(t.Context()); !errors.Is(err, ledger.ErrLost) {
			t.Errorf("got %v, want ErrLost", err)
		}
		if err := asleep.Release(t.Context(), "Done", ""); err != nil {
			t.Error(err)
		}
		if err := next.Hold(t.Context()); err != nil {
			t.Errorf("the one that slept gave the other's turn away: %v", err)
		}
	})
	t.Run("a machine that gives signs of life keeps it", func(t *testing.T) {
		m := machines(t, 2)
		// Many signs of life fit in the time after which it would count as gone.
		pace := ledger.Pace{Look: 20 * time.Millisecond, Beat: 100 * time.Millisecond, Stale: 5 * time.Second}
		turn, err := ledger.Take(t.Context(), m[0], "a long one", pace, io.Discard, fine)
		if err != nil {
			t.Fatal(err)
		}
		var done atomic.Bool
		time.AfterFunc(7*time.Second, func() {
			done.Store(true)
			_ = turn.Release(t.Context(), "Done", "")
		})
		if _, err := ledger.Take(t.Context(), m[1], "the next", pace, io.Discard, fine); err != nil {
			t.Fatal(err)
		}
		if !done.Load() {
			t.Error("the turn was taken away")
		}
	})
	t.Run("who would be refused hears so before it waits", func(t *testing.T) {
		m := machines(t, 2)
		if _, err := ledger.Take(t.Context(), m[0], "the first", quick, io.Discard, fine); err != nil {
			t.Fatal(err)
		}
		refused := errors.New("not ready")
		if _, err := ledger.Take(t.Context(), m[1], "the second", quick, io.Discard, func() error { return refused }); !errors.Is(err, refused) {
			t.Errorf("got %v", err)
		}
	})
}
