package cli_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/irakli941/istack-cli/internal/cli"
	"github.com/irakli941/istack-cli/internal/events"
	"github.com/irakli941/istack-cli/internal/git"
)

// fakeGitHub is the GitHub CLI over a bare repository and pull requests kept in files: the
// first in pr.json, any other in pr-<number>.json. It answers "gh api" the way GitHub's REST interface does.
func fakeGitHub(dir string, args []string) int {
	fail := func(why ...any) int {
		fmt.Fprintln(os.Stderr, why...)
		return 1
	}
	if len(args) < 4 || args[0] != "api" || args[1] != "--method" {
		return fail("GraphQL is not available:", args)
	}
	remote := func(args ...string) string {
		out, _ := exec.Command("git", append([]string{"-C", filepath.Join(dir, "remote.git")}, args...)...).Output()
		return strings.TrimSpace(string(out))
	}
	file := func(number string) string {
		// The pull request of most tests is in pr.json, whatever its number is.
		only := map[string]any{}
		data, _ := os.ReadFile(filepath.Join(dir, "pr.json"))
		if _ = json.Unmarshal(data, &only); fmt.Sprint(only["number"]) == number {
			return filepath.Join(dir, "pr.json")
		}
		return filepath.Join(dir, "pr-"+number+".json")
	}
	read := func(number string) map[string]any {
		pr := map[string]any{}
		data, err := os.ReadFile(file(number))
		if err != nil || json.Unmarshal(data, &pr) != nil {
			return nil
		}
		return pr
	}
	save := func(number string, pr map[string]any) {
		data, _ := json.Marshal(pr)
		_ = os.WriteFile(file(number), data, 0o600)
	}
	head := func(pr map[string]any) string { return remote("rev-parse", "refs/heads/"+pr["headRefName"].(string)) }
	rest := func(pr map[string]any) map[string]any {
		from := "o/r"
		if pr["isCrossRepository"] == true {
			from = "someone/r"
		}
		merged := pr["state"] == "MERGED"
		commit := pr["mergeCommit"]
		if pr["state"] == "OPEN" && remote("merge-base", head(pr), "main") == head(pr) {
			merged, commit = true, remote("rev-parse", "main") // Another merge brought it along.
		}
		return map[string]any{
			"number": pr["number"], "title": pr["title"], "body": pr["body"], "draft": pr["isDraft"],
			"state": strings.ToLower(strings.Replace(pr["state"].(string), "MERGED", "CLOSED", 1)), "merged": merged,
			"mergeable": pr["mergeable"] == "MERGEABLE", "merge_commit_sha": commit,
			"base": map[string]any{"ref": pr["baseRefName"], "repo": map[string]any{"full_name": "o/r"}},
			"head": map[string]any{"ref": pr["headRefName"], "sha": head(pr), "repo": map[string]any{"full_name": from}},
		}
	}
	answer := func(what any) int {
		fmt.Fprintln(os.Stderr, "a hint from gh")
		_ = json.NewEncoder(os.Stdout).Encode(what)
		return 0
	}
	var sent map[string]string
	if slices.Contains(args, "--input") {
		if err := json.NewDecoder(os.Stdin).Decode(&sent); err != nil {
			return fail(err)
		}
	}
	path, query, _ := strings.Cut(strings.TrimPrefix(args[3], "repos/{owner}/{repo}/"), "?")
	words := strings.Split(path, "/")
	switch what := args[2] + " " + words[0]; {
	case what == "GET commits":
		files, _ := filepath.Glob(filepath.Join(dir, "pr*.json"))
		runs, statuses := []any{}, []any{}
		for _, name := range files {
			number := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(filepath.Base(name), "pr"), "-"), ".json")
			pr := read(cmp.Or(number, "7"))
			if pr == nil {
				continue
			}
			if head(pr) != words[1] {
				continue
			}
			checks, _ := pr["statusCheckRollup"].([]any)
			if late, ok := pr["fakeLateCheck"]; ok && words[2] == "check-runs" {
				if _, seen := pr["fakeSeen"]; seen {
					checks = []any{late}
				}
				pr["fakeSeen"] = true
				save(cmp.Or(number, "7"), pr)
			}
			for _, c := range checks {
				c := c.(map[string]any)
				if c["context"] != nil {
					statuses = append(statuses, map[string]any{"context": c["context"], "state": strings.ToLower(c["state"].(string))})
					continue
				}
				run := map[string]any{"name": c["name"], "conclusion": nil, "details_url": c["detailsUrl"], "started_at": c["startedAt"]}
				if said, _ := c["conclusion"].(string); said != "" {
					run["conclusion"] = strings.ToLower(said)
				}
				runs = append(runs, run)
			}
		}
		if words[2] == "status" {
			return answer(map[string]any{"total_count": len(statuses), "statuses": statuses})
		}
		return answer(map[string]any{"total_count": len(runs), "check_runs": runs})
	case what == "GET actions":
		if words[2] == "987" {
			return fail("404: that is no workflow run")
		}
		return answer(map[string]any{"name": "workflow of run " + words[2]})
	case what == "GET pulls" && len(words) == 1:
		open := []any{}
		_, branch, _ := strings.Cut(query, "{owner}:")
		if pr := read("100"); pr != nil && pr["headRefName"] == branch && pr["state"] == "OPEN" {
			open = append(open, rest(pr))
		}
		return answer(open)
	case what == "POST pulls":
		pr := map[string]any{
			"number": 100, "title": sent["title"], "body": sent["body"], "state": "OPEN", "isDraft": false, "isCrossRepository": false,
			"baseRefName": sent["base"], "headRefName": sent["head"], "mergeable": "MERGEABLE", "statusCheckRollup": []any{},
		}
		if late := read("7")["fakeJoinedCheck"]; late != nil {
			pr["fakeLateCheck"] = late
		}
		save("100", pr)
		return answer(rest(pr))
	}
	pr := read(words[1])
	if pr == nil {
		return fail("no such pull request:", args)
	}
	switch args[2] {
	case "GET":
	case "PATCH":
		pr["body"] = sent["body"]
		if _, ok := pr["fakeMovesMainOnEdit"]; ok {
			delete(pr, "fakeMovesMainOnEdit")
			remote("update-ref", "refs/heads/main", remote("-c", "user.name=x", "-c", "user.email=x@example.com", "commit-tree", "-p", "main", "-m", "moved", "main^{tree}"))
		}
	case "PUT":
		if words[2] != "merge" || sent["merge_method"] != "merge" || sent["sha"] != head(pr) {
			return fail("head branch was modified:", args, sent)
		}
		if _, ok := pr["fakeQueue"]; ok {
			return 0
		}
		pr["state"], pr["mergeCommit"] = "MERGED", head(pr)
		if text, ok := pr["fakeOthersFile"].(string); ok {
			// Someone merged on GitHub's own page in the last second.
			pr["mergeCommit"] = text
		}
		remote("update-ref", "refs/heads/main", pr["mergeCommit"].(string))
		save(words[1], pr)
		return answer(map[string]any{"merged": true})
	}
	save(words[1], pr)
	return answer(rest(pr))
}

// request is a pull request that is ready to merge: a level 2 project on the branch "work".
type request struct {
	*repo
	gitHub string
	fields map[string]any
}

const (
	level2 = "istack: 2\ncheck lint: true\ncheck test: true\ntests: tests\nscreens: ui\nguards: lint.config\n"
	ready  = "## Why\nTo test it.\n\n## Review\nNo findings\n\n## Local checks\n<!-- hint -->\n\nFooter\n"
)

func newRequest(t *testing.T) *request {
	t.Helper()
	r := newRepo(t)
	r.write("harness/checks", level2)
	r.write(".githooks/pre-commit", fixture(t, "pre-commit"))
	r.chmod(".githooks/pre-commit", 0o755)
	r.write("src/code.txt", "bug\n")
	r.write("tests/old.txt", "a test\n")
	r.write("lint.config", "strict\n")
	r.commit("a level 2 project")

	dir := t.TempDir()
	r.git("clone", "--quiet", "--bare", ".", filepath.Join(dir, "remote.git"))
	r.git("remote", "add", "origin", filepath.Join(dir, "remote.git"))
	r.git("checkout", "--quiet", "-b", "work")
	r.write("src/code.txt", "bug\nnew\n")
	r.commit("the work")
	r.git("push", "--quiet", "origin", "work")

	onPath(t, "gh")
	t.Setenv("FAKE_GH_DIR", dir)
	p := &request{r, dir, map[string]any{
		"number": 7, "title": "New work", "body": ready, "state": "OPEN",
		"isDraft": false, "isCrossRepository": false, "baseRefName": "main", "headRefName": "work",
		"mergeable": "MERGEABLE", "statusCheckRollup": []any{},
	}}
	p.save()
	return p
}

func (p *request) save() {
	p.t.Helper()
	data, err := json.Marshal(p.fields)
	if err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.gitHub, "pr.json"), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *request) set(field string, value any) {
	p.t.Helper()
	p.fields[field] = value
	p.save()
}

func (p *request) saved() (state, body string) {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.gitHub, "pr.json"))
	if err != nil {
		p.t.Fatal(err)
	}
	var pr struct{ State, Body string }
	if err := json.Unmarshal(data, &pr); err != nil {
		p.t.Fatal(err)
	}
	return pr.State, pr.Body
}

// push commits everything and pushes the branch.
func (p *request) push(message string) {
	p.t.Helper()
	p.commit(message)
	p.git("push", "--quiet", "origin", "work")
}

// mainMoves commits a file to main on GitHub, as another machine would.
func (p *request) mainMoves(file, text string) {
	p.t.Helper()
	other := filepath.Join(p.t.TempDir(), "other")
	p.git("clone", "--quiet", "--branch", "main", filepath.Join(p.gitHub, "remote.git"), other)
	if err := os.WriteFile(filepath.Join(other, file), []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
	p.git("-C", other, "add", "--all")
	p.git("-C", other, "commit", "--quiet", "--message", "someone else's work")
	p.git("-C", other, "push", "--quiet", "origin", "main")
}

func (p *request) mainOnGitHub() string {
	return p.git("-C", filepath.Join(p.gitHub, "remote.git"), "rev-parse", "main")
}

func TestMerge(t *testing.T) {
	t.Run("merges the commit that passed and writes the proof into the pull request", func(t *testing.T) {
		p := newRequest(t)
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7 into main\n")
		state, body := p.saved()
		if state != "MERGED" || p.mainOnGitHub() != p.git("rev-parse", "HEAD") {
			t.Errorf("state %s, main at %s", state, p.mainOnGitHub())
		}
		for _, piece := range []string{
			"## Local checks\n<!-- istack merge -->\nChecked by `istack merge` on " + p.git("rev-parse", "HEAD")[:9],
			"- pass lint: 0s\n- pass test: 0s\n", "- pass review: every finding is answered", "<!-- /istack merge -->\n<!-- hint -->\n\nFooter\n",
		} {
			if !strings.Contains(body, piece) {
				t.Errorf("the body has no %q:\n%s", piece, body)
			}
		}
		if got := p.logged(); got[len(got)-1] != (events.Event{Command: "merge", Check: "merge", Result: events.Pass}) {
			t.Errorf("logged %+v", got)
		}
	})
	t.Run("ends with what is still to do by hand", func(t *testing.T) {
		p := newRequest(t)
		p.write("harness/checks", level2+"after app.toml: npm run deploy\nafter extensions: npm run deploy\nafter schema: tell the team\n")
		p.write("app.toml", "new\n")
		for _, name := range []string{"a", "b", "c"} {
			p.write("extensions/"+name+".txt", "new\n")
		}
		p.set("body", ready+"\nGuards changed: names the steps after a merge\n")
		p.push("change what is deployed by hand")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "- still to do by hand: npm run deploy (changed: app.toml, extensions/a.txt, extensions/b.txt and 1 more)\n")
		if strings.Contains(out, "tell the team") {
			t.Errorf("a step nobody needs:\n%s", out)
		}
		if _, body := p.saved(); !strings.Contains(body, "- still to do by hand: npm run deploy") {
			t.Errorf("the pull request doesn't say it:\n%s", body)
		}
	})
	t.Run("refuses a path git can't read before the checks run", func(t *testing.T) {
		p := newRequest(t)
		p.write("harness/checks", level2+"after /infra: deploy it\n")
		p.set("body", ready+"\nGuards changed: names the steps after a merge\n")
		p.push("a path outside the project")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Error, "outside repository")
		if strings.Contains(out, "> test") {
			t.Errorf("the checks ran first:\n%s", out)
		}
	})
	t.Run("does not run the checks again on files that passed", func(t *testing.T) {
		p := newRequest(t)
		runs := filepath.Join(t.TempDir(), "runs")
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: echo x >> "+runs, 1))
		p.set("body", ready+"\nGuards changed: the test counts its runs\n")
		p.push("count the runs")
		p.istack("check", "--pr", "7")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Every check already passed on exactly these files\n", "- pass test: 0s")
		if got, _ := os.ReadFile(runs); string(got) != "x\n" {
			t.Errorf("the test ran %d times, want once", strings.Count(string(got), "x"))
		}
	})
	t.Run("brings the newest main in, checks the result and merges that", func(t *testing.T) {
		p := newRequest(t)
		p.istack("check")
		p.mainMoves("other.txt", "new\n")
		moved := p.mainOnGitHub()
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main into this branch\n", "> test: true")
		if p.read("other.txt") != "new\n" || p.mainOnGitHub() != p.git("rev-parse", "HEAD") {
			t.Error("what was merged is not what was checked")
		}
		p.git("merge-base", "--is-ancestor", moved, "HEAD")
	})
	t.Run("starts over when main moves while the checks run", func(t *testing.T) {
		p := newRequest(t)
		// The first run of the test moves main, as a merge on another machine would.
		once := filepath.Join(t.TempDir(), "once")
		remote := filepath.Join(p.gitHub, "remote.git")
		script := fmt.Sprintf(`test -e %[1]s || { touch %[1]s; git -C %[2]s update-ref refs/heads/main $(git -C %[2]s commit-tree -p main -m moved main^{tree}); }`, once, remote)
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: "+script, 1))
		p.set("body", ready+"\nGuards changed: the test moves main\n")
		p.push("a test that moves main")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main into this branch\n", "Merged PR 7")
	})
	t.Run("starts over when main moves while GitHub catches up", func(t *testing.T) {
		p := newRequest(t)
		p.set("fakeMovesMainOnEdit", true)
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main into this branch\n", "Merged PR 7")
	})
	t.Run("runs a check that main has just added", func(t *testing.T) {
		p := newRequest(t)
		p.mainMoves("harness/checks", level2+"check types: exit 1\n")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "> types: exit 1", "Not merged: a check failed")
	})
	builds := func(one, two map[string]any) []any {
		one["startedAt"], two["startedAt"] = "2027-01-10T10:00:00Z", "2027-01-10T10:05:00Z"
		for _, c := range []map[string]any{one, two} {
			c["name"], c["workflowName"] = "build", "ci"
		}
		return []any{two, one}
	}
	for _, c := range []struct {
		name   string
		checks []any
		code   int
		want   string
	}{
		{"a cancelled check that ran again passes", builds(map[string]any{"conclusion": "CANCELLED"}, map[string]any{"conclusion": "SUCCESS"}), cli.OK, "Merged PR 7"},
		{"a failed check that was started again passes", builds(
			map[string]any{"conclusion": "FAILURE", "detailsUrl": "https://github.com/o/r/actions/runs/5/job/1"},
			map[string]any{"conclusion": "SUCCESS", "detailsUrl": "https://github.com/o/r/actions/runs/5/job/2"}), cli.OK, "Merged PR 7"},
		{"a check that failed for the push and passed for the pull request fails", builds(
			map[string]any{"conclusion": "FAILURE", "detailsUrl": "https://github.com/o/r/actions/runs/5/job/1"},
			map[string]any{"conclusion": "SUCCESS", "detailsUrl": "https://github.com/o/r/actions/runs/6/job/2"}), cli.Failed, "GitHub's own checks failed: build"},
		{"a cancelled check is not replaced by one of another workflow", builds(
			map[string]any{"conclusion": "CANCELLED", "detailsUrl": "https://github.com/o/r/actions/runs/5/job/1"},
			map[string]any{"conclusion": "SUCCESS", "detailsUrl": "https://github.com/o/r/actions/runs/6/job/2"}), cli.Failed, "GitHub's own checks failed: build"},
		{"a cancelled check of another app is named", []any{map[string]any{
			"name": "scan", "conclusion": "CANCELLED", "startedAt": "2027-01-10T10:00:00Z", "detailsUrl": "https://github.com/o/r/runs/987",
		}}, cli.Failed, "GitHub's own checks failed: scan"},
		{"a second run in the queue is waited for", []any{
			map[string]any{"name": "build", "conclusion": "SUCCESS", "startedAt": "2027-01-10T10:00:00Z"},
			map[string]any{"name": "build", "conclusion": "", "startedAt": "0001-01-01T00:00:00Z"},
		}, cli.Failed, "still running"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newRequest(t)
			p.set("statusCheckRollup", c.checks)
			code, out := p.istack("merge", "7")
			expect(t, code, out, c.code, c.want)
		})
	}
	t.Run("waits for GitHub's checks to start", func(t *testing.T) {
		p := newRequest(t)
		p.write(".github/workflows/ci.yml", "on: pull_request\n")
		p.push("a workflow")
		p.set("fakeLateCheck", map[string]any{"name": "build", "conclusion": "FAILURE"})
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "GitHub's own checks failed: build")
	})
	t.Run("works with a tag named like the branch and a user's own git settings", func(t *testing.T) {
		p := newRequest(t)
		p.git("tag", "work")
		p.git("config", "merge.ff", "only")
		p.mainMoves("other.txt", "new\n")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
	})
	t.Run("pushes commits the pull request doesn't have yet", func(t *testing.T) {
		p := newRequest(t)
		p.write("src/code.txt", "bug\nnewer\n")
		p.commit("not pushed")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
		if p.mainOnGitHub() != p.git("rev-parse", "HEAD") {
			t.Error("merged an older commit")
		}
	})
	t.Run("replaces the proof of an earlier try", func(t *testing.T) {
		p := newRequest(t)
		p.set("body", "## Review\nNo findings\n<!-- istack merge -->\nold proof\n<!-- /istack merge -->\nFooter")
		p.istack("merge", "7")
		if _, body := p.saved(); strings.Contains(body, "old proof") || strings.Count(body, "<!-- istack merge -->") != 1 || !strings.HasSuffix(body, "Footer") {
			t.Errorf("the body is\n%s", body)
		}
	})
	t.Run("waits for another merge of the same repository", func(t *testing.T) {
		p := newRequest(t)
		if err := os.MkdirAll(p.path(".git/istack"), 0o700); err != nil {
			t.Fatal(err)
		}
		lock, err := os.Create(p.path(".git/istack/merge.lock"))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(300*time.Millisecond, func() { _ = lock.Close() })
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Another merge of this repository is going on. Waiting for my turn...\n", "Merged PR 7")
	})

	t.Run("waits for another merge in the same checkout before it reads anything", func(t *testing.T) {
		p := newRequest(t)
		lock, err := os.Create(p.path(".git/istack-merge.lock"))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		// The files the other merge is bringing in.
		p.write("theirs.txt", "half merged\n")
		time.AfterFunc(2*time.Second, func() {
			_ = os.Remove(p.path("theirs.txt"))
			_ = lock.Close()
		})
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Waiting for my turn...\n", "Merged PR 7")
	})
	t.Run("holds a branch to the rules that main has now", func(t *testing.T) {
		p := newRequest(t)
		p.write("ui/page.txt", "new\n")
		p.push("a page")
		p.mainMoves("harness/checks", strings.Replace(level2, "screens: ui\n", "", 1))
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "- pass screens: no screens listed", "Merged PR 7")
	})

	const unanswered = "## Review\n- fixed, found while testing: the total\n"
	t.Run("names a review line without an answer before the checks run", func(t *testing.T) {
		p := newRequest(t)
		p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: echo THE-CHECK-RAN", 1))
		p.set("body", unanswered+"Guards changed: to test it\n")
		p.push("a check that shows it ran")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "- review: a finding has no answer yet")
		if strings.Contains(out, "lint") {
			t.Errorf("the checks ran first\n%s", out)
		}
	})
	t.Run("names a broken rule before it waits for another merge", func(t *testing.T) {
		p := newRequest(t)
		if err := os.MkdirAll(p.path(".git/istack"), 0o700); err != nil {
			t.Fatal(err)
		}
		lock, err := os.Create(p.path(".git/istack/merge.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		// Lets go in the end, so a merge that waits first fails the test and doesn't hang it.
		time.AfterFunc(20*time.Second, func() { _ = lock.Close() })
		p.set("body", unanswered)
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "- review: a finding has no answer yet")
		if strings.Contains(out, "Waiting for my turn") {
			t.Errorf("waited first\n%s", out)
		}
	})

	refusals := []struct {
		name   string
		damage func(p *request)
		want   string
	}{
		{"work that is not committed", func(p *request) { p.write("new.txt", "x") }, "these files are not committed. Commit them, or add them to .gitignore:\n?? new.txt"},
		{"a check that fails", func(p *request) {
			p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: false", 1))
			p.set("body", ready+"Guards changed: to test it\n")
			p.push("break the test")
		}, "Not merged: a check failed"},
		{"checks that change the files", func(p *request) {
			p.write("harness/checks", strings.Replace(level2, "check test: true", "check test: echo x > made.txt", 1))
			p.set("body", ready+"Guards changed: to test it\n")
			p.push("a test that writes")
		}, "the checks passed but changed files in the checkout"},
		{"a new file that git is told to hide", func(p *request) {
			p.git("config", "status.showUntrackedFiles", "no")
			p.write("new.txt", "x")
		}, "these files are not committed"},
		{"a merge that GitHub only queued", func(p *request) { p.set("fakeQueue", true) }, "GitHub put PR 7 in its merge queue"},
		{"a pull request without a review", func(p *request) { p.set("body", "## Why\nx") }, "- review: run /code-review, then answer each finding"},
		{"conflict marks left in a file", func(p *request) {
			p.write("src/code.txt", "<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> origin/main\n")
			p.push("settle main")
		}, "- conflicts: git's conflict marks (<<<<<<<) were added in src/code.txt. Settle them"},
		{"a pull request that is merged", func(p *request) { p.set("state", "MERGED") }, "PR 7 is in main already, so there is nothing left to merge"},
		{"a draft", func(p *request) { p.set("isDraft", true) }, "PR 7 is a draft"},
		{"a pull request from a fork", func(p *request) { p.set("isCrossRepository", true) }, "comes from a fork"},
		{"a pull request on top of another", func(p *request) { p.set("baseRefName", "parent") }, "PR 7 would go into parent and never reach main. Merge that one first, then: gh api -X PATCH repos/{owner}/{repo}/pulls/7 -f base=main"},
		{"the checkout of another branch", func(p *request) { p.git("checkout", "--quiet", "-b", "elsewhere") }, "PR 7 is the branch work and this checkout is on elsewhere"},
		{"a branch someone else pushed to", func(p *request) {
			p.write("src/code.txt", "theirs\n")
			p.push("theirs")
			p.git("reset", "--quiet", "--hard", "HEAD~1")
		}, "PR 7 has commits this checkout doesn't"},
		{"a conflict with main", func(p *request) {
			p.mainMoves("clash.txt", "theirs\n")
			p.write("clash.txt", "ours\n")
			p.push("clash")
		}, "main and this branch change the same lines. Run: git merge origin/main"},
		{"a broken rule before it looks at the conflict with main", func(p *request) {
			p.mainMoves("clash.txt", "theirs\n")
			p.write("clash.txt", "ours\n")
			p.push("clash")
			p.set("body", "")
		}, "Not merged: the pull request is not ready\n- review: run /code-review"},
		{"a check that failed on GitHub", func(p *request) {
			p.set("statusCheckRollup", []any{map[string]any{"name": "build", "status": "COMPLETED", "conclusion": "FAILURE"}, map[string]any{"context": "deploy", "state": "SUCCESS"}})
		}, "GitHub's own checks failed: build"},
		{"a check that still runs on GitHub", func(p *request) {
			p.set("statusCheckRollup", []any{map[string]any{"name": "build", "status": "IN_PROGRESS", "conclusion": ""}})
		}, "GitHub's own checks are still running"},
	}
	for _, c := range refusals {
		t.Run("refuses "+c.name, func(t *testing.T) {
			p := newRequest(t)
			c.damage(p)
			before := p.mainOnGitHub()
			code, out := p.istack("merge", "7")
			expect(t, code, out, cli.Failed, c.want)
			if p.mainOnGitHub() != before {
				t.Error("main changed")
			}
			if last := p.logged(); last[len(last)-1].Command != "merge" || last[len(last)-1].Result != events.Fail {
				t.Errorf("logged %+v", last)
			}
			if _, err := os.Stat(p.path(".git/MERGE_HEAD")); err == nil {
				t.Error("left a merge half done")
			}
		})
	}
	t.Run("a broken rule leaves the branch as it was when main is ahead", func(t *testing.T) {
		p := newRequest(t)
		p.mainMoves("src/theirs.txt", "theirs\n")
		p.set("body", "")
		before := p.git("rev-parse", "HEAD")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "- review: run /code-review")
		if after := p.git("rev-parse", "HEAD"); after != before {
			t.Errorf("the branch moved from %s to %s", before, after)
		}
	})
	t.Run("takes conflict marks that are explained", func(t *testing.T) {
		p := newRequest(t)
		p.write("src/code.txt", "<<<<<<< HEAD\n")
		p.push("an example")
		p.set("body", ready+"Conflict marks kept: a test reads them\n")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
	})
	t.Run("refuses a line of docs/hot.md that main and the branch both changed", func(t *testing.T) {
		p := newRequest(t)
		p.write(".gitattributes", "docs/hot.md merge=union\n")
		p.write("docs/hot.md", "- [Bills](specs/bills.md): part 1 is built.\n")
		p.set("body", ready)
		p.push("a page every branch changes")
		p.git("push", "--quiet", "origin", "work:main")
		p.mainMoves("docs/hot.md", "- [Bills](specs/bills.md): part 2 is built.\n")
		p.write("docs/hot.md", "- [Bills](specs/bills.md): part 1 is built, with extras.\n")
		p.push("extras")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.Failed, "- doubled: docs/hot.md has two lines about one thing", `"[Bills](specs/bills.md): part `)
		p.write("docs/hot.md", "- [Bills](specs/bills.md): part 2 is built, with extras.\n")
		p.push("one line")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
	})
	t.Run("takes a branch with doubled lines that main has settled since", func(t *testing.T) {
		p := newRequest(t)
		const one, two = "- [Bills](specs/bills.md): part 1 is built.\n", "- [Bills](specs/bills.md): part 2 is built.\n"
		const between = "\nWords between them.\n\nMore words.\n\n"
		p.write("docs/hot.md", one+between+two+between+"The end.\n")
		p.push("two lines about one thing")
		p.git("push", "--quiet", "origin", "work:main")
		p.mainMoves("docs/hot.md", between+two+between+"The end.\n")
		p.write("docs/hot.md", one+between+two+between+"The end, for now.\n")
		p.push("another line")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Merged PR 7")
	})
	for _, args := range [][]string{{"merge"}, {"merge", "x"}, {"merge", "0"}, {"merge", "7", "7"}} {
		t.Run("refuses "+strings.Join(args, " "), func(t *testing.T) {
			code, out := newRepo(t).istack(args...)
			expect(t, code, out, cli.Error, "usage: istack merge <number> [<number> ...]")
		})
	}
}

func TestPullRequestRules(t *testing.T) {
	cases := []struct {
		name   string
		change func(p *request)
		want   string // starts with "- pass" or "- FAIL"
	}{
		{"no findings", func(*request) {}, "- pass review: every finding"},
		{"findings that all have an answer", func(p *request) {
			p.set("body", "## Review\n- fixed: a crash\n- later: a long name, in docs/hot.md\n- dismissed: a race, one writer only\n## Next")
		}, "- pass review"},
		{"a finding that is still open", func(p *request) { p.set("body", "## Review\n- fixed: a\n- open: a crash\n") }, `- FAIL review: a finding has no answer yet. Start it with "fixed:", "later:" or "dismissed:": - open: a crash`},
		{"a finding without an answer among others", func(p *request) { p.set("body", "## Review\n- fixed: a typo\n- crash when the cart is empty\n") }, `- FAIL review: a finding has no answer yet. Start it with "fixed:", "later:" or "dismissed:": - crash when`},
		{"a numbered finding without an answer", func(p *request) { p.set("body", "## Review\nNo findings\n1. a crash\n") }, "- FAIL review: a finding has no answer yet"},
		{"no findings yet", func(p *request) { p.set("body", "## Review\nNo findings yet, still to run\n") }, "- FAIL review: run /code-review"},
		{"no findings, after the number of rounds", func(p *request) { p.set("body", "## Review\none round: no findings.\n") }, "- pass review"},
		{"no findings, and where from", func(p *request) { p.set("body", "## Review\nNo findings from `/code-review` (low) on this branch.\n") }, "- pass review"},
		{"no findings, and how many rounds", func(p *request) { p.set("body", "## Review\nNo findings in one round of `/code-review`.\n") }, "- pass review"},
		{"no findings from it yet", func(p *request) { p.set("body", "## Review\nNo findings from `/code-review` yet\n") }, "- FAIL review: run /code-review"},
		{"no findings yet, as a list item", func(p *request) { p.set("body", "## Review\n- No findings from `/code-review` yet\n") }, "- FAIL review: a finding has no answer yet"},
		{"no findings, before a sentence that it did not run", func(p *request) { p.set("body", "## Review\nNo findings. Not run yet\n") }, "- FAIL review: run /code-review"},
		{"no findings, and something else that is not done yet", func(p *request) { p.set("body", "## Review\nNo findings. The new page is not linked yet.\n") }, "- pass review"},
		{"no findings, but not run", func(p *request) { p.set("body", "## Review\nnot run: no findings\n") }, "- FAIL review: run /code-review"},
		{"no findings, with a word about it", func(p *request) { p.set("body", "## Review\n- No findings: two passes.\n") }, "- pass review"},
		{"an empty review", func(p *request) { p.set("body", "## Review\n\n## Next\n- fixed: x") }, "- FAIL review: run /code-review"},
		{"a review only in the template's comment", func(p *request) { p.set("body", "## Review\n<!--\n- fixed: x\nNo findings -->\n") }, "- FAIL review"},
		{"the hint pasted as the answer", func(p *request) { p.set("body", "## Review\n- fixed: <what>\n") }, "- FAIL review"},
		{"a body with Windows line ends", func(p *request) { p.set("body", "## Review\r\n- fixed: a crash\r\n") }, "- pass review"},
		{"no review of a change to docs/ alone", func(p *request) {
			p.git("reset", "--quiet", "--hard", "main")
			p.write("docs/hot.md", p.read("docs/hot.md")+"more\n")
			p.commit("docs")
			p.set("body", "")
		}, "- pass review: only docs/ changed"},

		{"a title that is no bug fix", func(p *request) { p.set("title", "Prefix every name") }, "- pass fix: not a bug fix"},
		{"a bug fix without proof", func(p *request) { p.set("title", "fix(cart): the total") }, "- FAIL fix: show that the test catches the bug: istack prove"},
		{"a bug fix that says why no test can fail", func(p *request) {
			p.set("title", "Fix a typo")
			p.set("body", ready+"No failing test: a word on a page\n")
		}, "- pass fix: no failing test, explained"},

		{"code that loosens nothing", func(*request) {}, "- pass guards: no check was loosened"},
		{"a change to the linter's settings", func(p *request) { p.write("lint.config", "loose\n"); p.commit("x") }, `- FAIL guards: write "Guards changed: <why>" in the PR body for lint.config`},
		{"a change to the deny list", func(p *request) { p.write(".claude/settings.json", "{}"); p.commit("x") }, "- FAIL guards: "},
		{"a deleted test", func(p *request) { p.remove("tests/old.txt"); p.commit("x") }, "for tests/old.txt (deleted)"},
		{"a renamed test", func(p *request) { p.git("mv", "tests/old.txt", "tests/new.txt"); p.commit("x") }, "- pass guards"},
		{"a deleted test beside a new one that looks like it", func(p *request) {
			same := strings.Repeat("the same setup in both\n", 12)
			p.git("checkout", "--quiet", "main")
			p.write("tests/cart.txt", same+"cart one\ncart two\ncart three\n")
			p.commit("a cart test")
			p.git("push", "--quiet", "origin", "main")
			p.git("checkout", "--quiet", "work")
			p.git("merge", "--quiet", "main")
			p.remove("tests/cart.txt")
			p.write("tests/order.txt", same+"order one\norder two\norder three\norder four\n")
			p.commit("x")
		}, "for tests/cart.txt (deleted)"},
		{"fewer tests in a file that stays", func(p *request) {
			p.git("checkout", "--quiet", "main")
			p.write("tests/a.js", "it('adds', f)\nit('removes', f)\ntest('total', f)\n")
			p.commit("three tests")
			p.git("push", "--quiet", "origin", "main")
			p.git("checkout", "--quiet", "work")
			p.git("merge", "--quiet", "main")
			p.write("tests/a.js", "it('adds one', f)\nif (/x/.test(y)) f()\n")
			p.commit("x")
		}, "for 2 fewer tests"},
		{"one test fewer", func(p *request) {
			p.git("checkout", "--quiet", "main")
			p.write("tests/a.js", "it('adds', f)\nit('removes', f)\n")
			p.commit("two tests")
			p.git("push", "--quiet", "origin", "main")
			p.git("checkout", "--quiet", "work")
			p.git("merge", "--quiet", "main")
			p.write("tests/a.js", "it('adds', f)\n")
			p.commit("x")
		}, "for 1 fewer test\n"},
		{"a skipped test", func(p *request) { p.write("tests/a.js", "it.skip('works')\n"); p.commit("x") }, `"it.skip" added 1×`},
		{"a silenced lint rule", func(p *request) { p.write("src/a.js", "// eslint-disable-next-line\n"); p.commit("x") }, `"eslint-disable" added 1×`},
		{"the same words in a page", func(p *request) { p.write("docs/a.md", "never write eslint-disable\n"); p.commit("x") }, "- pass guards"},
		{"a loosened guard with the reason", func(p *request) {
			p.write("lint.config", "loose\n")
			p.commit("x")
			p.set("body", ready+"Guards changed: the rule is wrong for tests\n")
		}, "- pass guards: explained in the PR body: lint.config"},

		{"a screen nobody shows", func(p *request) { p.write("ui/page.txt", "x"); p.commit("x") }, "- FAIL screens: add screenshots"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newRequest(t)
			c.change(p)
			code, out := p.istack("check", "--pr", "7")
			wantCode := cli.OK
			if !strings.HasPrefix(c.want, "- pass") {
				wantCode = cli.Failed
			}
			expect(t, code, out, wantCode, c.want)
		})
	}
	t.Run("moving a line that skips a test is no change", func(t *testing.T) {
		p := newRequest(t)
		p.git("checkout", "--quiet", "main")
		p.write("tests/a.js", "it.skip('works')\n")
		p.commit("a skipped test")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "work")
		p.git("merge", "--quiet", "main")
		p.write("tests/a.js", "\n\nit.skip('works well')\n")
		p.commit("move it")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass guards")
	})
	t.Run("names every broken rule at once and runs no slow check", func(t *testing.T) {
		p := newRequest(t)
		p.set("title", "fix it")
		p.set("body", "")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL review", "- FAIL fix", "- pass lint: 0s\n- pass test: 0s")
	})
	t.Run("leaves out the hints gh prints when all went well", func(t *testing.T) {
		p := newRequest(t)
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass review")
		if strings.Contains(out, "a hint from gh") {
			t.Errorf("gh's hint is in the output:\n%s", out)
		}
	})
	t.Run("stops when GitHub can't be read", func(t *testing.T) {
		p := newRequest(t)
		t.Setenv("FAKE_GH_DIR", t.TempDir())
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Error, "can't read PR 7")
	})
}

func TestProve(t *testing.T) {
	// The test greps for the bug, so it fails while the bug is there.
	const test = "sh tests/bug.sh"
	fixed := func(t *testing.T) *request {
		t.Helper()
		p := newRequest(t)
		p.write("src/code.txt", "good\n")
		p.write("src/new.txt", "part of the fix\n")
		p.remove("lint.config")
		p.write("tests/bug.sh", "if grep bug src/code.txt; then exit 1; fi\n")
		p.push("fix the bug")
		p.set("title", "fix: the bug")
		return p
	}
	t.Run("proves a test that fails without the fix, and the merge accepts it", func(t *testing.T) {
		p := fixed(t)
		head := p.git("rev-parse", "HEAD")
		code, out := p.istack("prove", "--failure", "bug", test)
		expect(t, code, out, cli.OK, "> with the fix: "+test, "> without the fix: "+test+"\nbug\n", "proved: it passes with the fix, and without it it prints: bug\n")
		if p.git("status", "--porcelain") != "" || p.git("rev-parse", "HEAD") != head || p.read("src/code.txt") != "good\n" {
			t.Error("the checkout is not as it was")
		}
		p.set("body", ready+"Guards changed: no linter in this one\n")
		p.write("src/more.txt", "x")
		p.push("a later commit")
		code, out = p.istack("merge", "7")
		expect(t, code, out, cli.OK, "- pass fix: without the fix, `"+test+"` fails")
	})
	t.Run("waits for a place like a check does", func(t *testing.T) {
		p := fixed(t)
		other, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("ISTACK_PLACES"))
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(2*time.Second, func() { _ = other.Close() })
		code, out := p.istack("prove", "--failure", "bug", test)
		expect(t, code, out, cli.OK, "Waiting for a place...\n> with the fix", "proved: ")
	})
	t.Run("proves nothing about a branch that moved on while it waited", func(t *testing.T) {
		p := fixed(t)
		other, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("ISTACK_PLACES"))
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(2*time.Second, func() {
			_, _ = git.Output(context.Background(), p.dir, "commit", "--quiet", "--allow-empty", "--message", "more")
			_ = other.Close()
		})
		code, out := p.istack("prove", "--failure", "bug", test)
		expect(t, code, out, cli.Error, "Waiting for a place...", "got new commits while istack waited")
	})
	t.Run("keeps the proof when only docs/ changes after it", func(t *testing.T) {
		p := fixed(t)
		p.write("docs/log.md", "a decision\n")
		p.push("write the decision down")
		p.istack("prove", "--failure", "bug", test)
		p.write("docs/log.md", "the decision, in better words\n")
		p.push("better words")
		p.set("body", ready+"Guards changed: no linter in this one\n")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass fix: without the fix, `"+test+"` fails")
	})
	t.Run("asks again when a fix that is only in docs/ changed after the proof", func(t *testing.T) {
		p := newRequest(t)
		p.git("reset", "--quiet", "--hard", "main")
		p.write("docs/price.md", "good\n")
		p.write("tests/bug.sh", "test -e docs/price.md || { echo bug; exit 1; }\n")
		p.commit("fix the price")
		p.git("push", "--quiet", "--force", "origin", "work")
		p.set("title", "fix: the price")
		code, out := p.istack("prove", "--failure", "bug", test)
		expect(t, code, out, cli.OK, "proved")
		p.write("docs/price.md", "another\n")
		p.push("another price")
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
	})
	t.Run("asks again when code in docs/ changed after the proof", func(t *testing.T) {
		p := fixed(t)
		p.write("docs/site/app.js", "good\n")
		p.push("the site too")
		p.istack("prove", "--failure", "bug", test)
		p.write("docs/site/app.js", "another\n")
		p.push("another site")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
	})
	t.Run("asks again when the test changed after the proof", func(t *testing.T) {
		p := fixed(t)
		p.istack("prove", "--failure", "bug", test)
		p.write("tests/bug.sh", "true\n")
		p.push("a test that catches nothing")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
	})
	t.Run("keeps the proof when main changes other lines of the same file", func(t *testing.T) {
		p := newRequest(t)
		long := "bug\n" + strings.Repeat("a line\n", 20)
		p.git("checkout", "--quiet", "main")
		p.write("src/long.txt", long)
		p.commit("a long file")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "work")
		p.git("merge", "--quiet", "main")
		p.write("src/long.txt", strings.Replace(long, "bug", "good", 1))
		p.write("tests/bug.sh", "if grep bug src/long.txt; then exit 1; fi\n")
		p.push("fix the bug")
		p.set("title", "fix: the bug")
		p.istack("prove", "--failure", "bug", test)
		p.git("checkout", "--quiet", "main")
		p.write("src/long.txt", long+"the end\n")
		p.commit("another line")
		p.git("push", "--quiet", "origin", "main")
		p.git("checkout", "--quiet", "work")
		code, out := p.istack("merge", "7")
		expect(t, code, out, cli.OK, "Bringing the newest main", "- pass fix: without the fix")
	})
	t.Run("compares with the branch the pull request is based on", func(t *testing.T) {
		p := newRequest(t)
		p.git("push", "--quiet", "origin", "work:parent")
		p.write("src/code.txt", "good\n")
		p.write("tests/bug.sh", "if grep new src/code.txt; then exit 1; fi\n")
		p.push("fix what the parent added")
		p.set("title", "fix: the bug")
		p.set("baseRefName", "parent")
		p.istack("prove", "--failure", "grep", "! grep bug src/code.txt")
		code, out := p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "istack prove --base parent <command that runs it>")
		code, out = p.istack("prove", "--base", "parent", "--failure", "new", test)
		expect(t, code, out, cli.OK, "proved")
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.OK, "- pass fix")
	})
	t.Run("refuses a test that passes without the fix", func(t *testing.T) {
		p := fixed(t)
		code, out := p.istack("prove", "--failure", "bug", "true")
		expect(t, code, out, cli.Failed, "not proved: the test passes without the fix")
		code, out = p.istack("check", "--pr", "7")
		expect(t, code, out, cli.Failed, "- FAIL fix")
	})
	t.Run("refuses a test that fails with the fix", func(t *testing.T) {
		code, out := fixed(t).istack("prove", "--failure", "bug", "false")
		expect(t, code, out, cli.Failed, "not proved: the test fails with the fix too")
	})
	t.Run("keeps the quotes of a command given in words", func(t *testing.T) {
		p := fixed(t)
		p.write("tests/a b.sh", p.read("tests/bug.sh"))
		p.push("a name with a space")
		code, out := p.istack("prove", "--failure", "bug", "--", "sh", "tests/a b.sh")
		expect(t, code, out, cli.OK, "> with the fix: sh 'tests/a b.sh'\n", "proved")
	})
	t.Run("puts the fix back after Ctrl-C", func(t *testing.T) {
		p := fixed(t)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			for data := []byte(nil); !strings.Contains(string(data), "bug"); time.Sleep(20 * time.Millisecond) {
				data, _ = os.ReadFile(p.path("src/code.txt"))
			}
			cancel()
		}()
		code, out := run(ctx, p.dir, "", "prove", "--failure", "bug", "if grep bug src/code.txt; then exec sleep 30; fi")
		expect(t, code, out, cli.Interrupted)
		if p.git("status", "--porcelain") != "" || p.read("src/code.txt") != "good\n" {
			t.Error("the fix is not back")
		}
	})
	t.Run("needs a changed test", func(t *testing.T) {
		p := newRequest(t)
		code, out := p.istack("prove", "true")
		expect(t, code, out, cli.Error, "this branch has 0 changed tests and 1 other changed files")
	})
	t.Run("needs the work committed", func(t *testing.T) {
		p := fixed(t)
		p.write("src/code.txt", "half done\n")
		code, out := p.istack("prove", "--failure", "bug", test)
		expect(t, code, out, cli.Error, "these files are not committed")
		if p.read("src/code.txt") != "half done\n" {
			t.Error("the work is gone")
		}
	})
	t.Run("needs a command", func(t *testing.T) {
		code, out := newRepo(t).istack("prove", "--")
		expect(t, code, out, cli.Error, "usage: istack prove [--base <branch>] [--since <commit>] [--failure <text>] [--helper <new file>] <command that runs the test>")
	})
}

func TestQuietOutput(t *testing.T) {
	level2Repo := func(t *testing.T, checks string) *repo {
		t.Helper()
		r := newRepo(t)
		r.write("harness/checks", "istack: 2\ntests: tests\n"+checks)
		r.commit("level 2")
		return r
	}
	t.Run("says nothing of a check that passes but that it passed", func(t *testing.T) {
		r := level2Repo(t, "check lint: echo noise; echo more >&2\ncheck test: true\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "\n> lint: echo noise; echo more >&2\npass, 0s\n")
		if strings.Contains(out, "\nnoise") || strings.Contains(out, "\nmore") {
			t.Errorf("printed the output of a check that passed:\n%s", out)
		}
		if got := r.read(".git/istack-logs/lint.log"); got != "noise\nmore\n" {
			t.Errorf("the log holds %q", got)
		}
	})
	t.Run("counts the warnings of a check that passes and says where they are", func(t *testing.T) {
		r := level2Repo(t, "check lint: echo '3:1 warning x'; echo 'WARN y'; echo '0 errors, 2 warnings'\ncheck test: echo '4 pages, 0 problems, 0 warnings'; echo no warnings\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "\npass, 0s. 3 lines mention a warning: "+r.path(".git/istack-logs/lint.log")+"\n", "echo no warnings\npass, 0s\n")
	})
	t.Run("shows the end of a check that fails and where the rest is", func(t *testing.T) {
		r := level2Repo(t, "check lint: true\ncheck test: seq 1 300; exit 1\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "\n201\n", "\n300\nFAIL, 0s. The whole output: "+r.path(".git/istack-logs/test.log")+"\n")
		if strings.Contains(out, "\n200\n") {
			t.Error("showed more than the end")
		}
	})
	t.Run("cuts a line nobody can read", func(t *testing.T) {
		r := level2Repo(t, "check lint: printf 'é%.0s' $(seq 1 2000); exit 1\ncheck test: true\n")
		_, out := r.istack("check")
		if longest := slices.MaxFunc(strings.Split(out, "\n"), func(a, b string) int { return len(a) - len(b) }); len(longest) > 510 {
			t.Errorf("a line of %d bytes", len(longest))
		}
	})
	t.Run("a check that ends with 77 says that it did not run", func(t *testing.T) {
		r := level2Repo(t, "check lint: true\ncheck test: true\ncheck paid: echo start; echo no key on this machine; exit 77\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.OK, "- skip paid: no key on this machine")
	})
	t.Run("the tests can't skip themselves", func(t *testing.T) {
		r := level2Repo(t, "check lint: true\ncheck test: exit 77\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "- FAIL test")
	})
	t.Run("in level 1 a check that ends with 77 fails, as it always did", func(t *testing.T) {
		r := newRepo(t)
		r.write("harness/checks", passing+"check paid: exit 77\n")
		code, out := r.istack("check")
		expect(t, code, out, cli.Failed, "- FAIL paid")
	})
}

func TestDoctorLevel2(t *testing.T) {
	healthy := func(t *testing.T) *request {
		t.Helper()
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		return p
	}
	t.Run("passes a hook with a step of the project's own", func(t *testing.T) {
		p := healthy(t)
		p.write(".githooks/pre-commit", p.read(".githooks/pre-commit")+"test -f harness/checks\n")
		code, out := p.istack("doctor")
		expect(t, code, out, cli.OK, "21 guards tried, 0 problems\n")
	})
	t.Run("passes a project whose guards all work", func(t *testing.T) {
		code, out := healthy(t).istack("doctor")
		expect(t, code, out, cli.OK, "21 guards tried, 0 problems\n")
	})
	cases := map[string]struct {
		damage func(p *request)
		want   string
	}{
		"a hook that lets secrets in":       {func(p *request) { p.write(".githooks/pre-commit", "#!/bin/sh\nexit 0\n") }, "let a secret key into a commit"},
		"a hook that refuses all":           {func(p *request) { p.write(".githooks/pre-commit", "#!/bin/sh\necho Refused: no; exit 1\n") }, "refused an ordinary line"},
		"a hook that fails before it looks": {func(p *request) { p.write(".githooks/pre-commit", "#!/bin/sh\nexit 1\n") }, "let a secret key into a commit"},
		"no hook for commits":               {func(p *request) { p.remove(".githooks/pre-commit") }, ".githooks/pre-commit: can't run it"},
		"a merge that skips istack": {func(p *request) {
			p.write(".claude/settings.json", strings.ReplaceAll(p.read(".claude/settings.json"), "gh pr merge", "gh pr mango"))
		}, `the deny list lacks "Bash(gh pr merge*)", so nothing stops a merge that skips the checks`},
	}
	for name, c := range cases {
		t.Run("fails on "+name, func(t *testing.T) {
			p := healthy(t)
			c.damage(p)
			code, out := p.istack("doctor")
			expect(t, code, out, cli.Failed, c.want)
		})
	}
}

// tryCommit commits what is staged, with the hooks, and returns what git said.
func (p *request) tryCommit() (string, error) {
	cmd := exec.Command("git", "commit", "--quiet", "--message", "x")
	cmd.Dir = p.dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestPreCommitHook(t *testing.T) {
	letters := strings.Repeat("aB3d", 90)
	stripe := "sk_" + "live_" + letters[:24]
	commit := func(t *testing.T, file, text string) (refused bool, said string) {
		t.Helper()
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		p.write(file, text+"\n")
		p.git("add", "--all", "--force")
		said, err := p.tryCommit()
		return err != nil, said
	}
	t.Run("names the file and doesn't print the key", func(t *testing.T) {
		refused, said := commit(t, "src/a b.txt", "key: "+stripe)
		if !refused || !strings.Contains(said, "src/a b.txt") || strings.Contains(said, stripe) {
			t.Errorf("refused %v, said\n%s", refused, said)
		}
	})
	for file, refuse := range map[string]bool{
		".env": true, "app/.env.local": true, ".env.example": false, "café/.env": true, "café/.env.example": false, "src/.environment": false,
		".env-prod": true, ".env_prod": true, ".env-example": false, ".envrc": false, ".env.d/prod": true, ".env copy": true, ".env~": true, ".env1": true, "src/a.env.ts": false,
	} {
		t.Run(fmt.Sprintf("a file named %s, refused: %v", file, refuse), func(t *testing.T) {
			if refused, said := commit(t, file, "KEY=1"); refused != refuse {
				t.Errorf("refused %v, said\n%s", refused, said)
			}
		})
	}
	password := letters[:12]
	for _, line := range []string{
		"postgres" + "://app:P@ss" + password + "@db.acme.io/app", "postgres" + "://app:" + password + "@localhost.acme.io/app",
		"postgres" + "://app:" + password + "@example.com.acme.io/app", "mysql2" + "://app:" + password + "@db.acme.io/app",
		"sqlserver" + "://app:" + password + "@db.acme.io", "postgresql+asyncpg" + "://app:" + password + "@db.acme.io/app",
		"postgres" + "://app:" + password + "@[2001:db8::1]:5432/app",
		"postgres" + "://app:" + password + "@pg.prod.svc.cluster.local:5432/app", "postgres" + "://app:ab,cd{9@db.acme.io/x",
		"postgresql" + "://app:" + password + "@dpg-c1a2b3c4d5e6f7g8h9i0-a/app", "redis" + "://default:" + password + "@red-c1a2b3c4d5e6f7g8h9i0:6379",
		"postgres" + "://app:$ecret9Pw@db.acme.io/x", "mongodb" + "://app:" + password + "@a.acme.io:27017,b.acme.io:27017/x", "redis" + "://:" + password + "@cache.acme.io:6379",
	} {
		t.Run("refuses a database address: "+line, func(t *testing.T) {
			if refused, said := commit(t, "src/db.txt", line); !refused {
				t.Error("let it through: " + said)
			}
		})
	}
	for _, line := range []string{
		"postgres" + "://postgres:postgres@localhost:5432/app", "postgres" + "://postgres:postgres@127.0.0.1:5432/app",
		"postgres" + "://postgres:postgres@0.0.0.0:5432/app", "postgres" + "://postgres:postgres@[::1]:5432/app",
		"postgres" + "://postgres:postgres@pg.default.svc.cluster.local/app", "mysql" + "://root:rootroot@db:3306/app",
		"postgres" + "://user:password@db.example.com/app", "postgres" + "://user:password@db.example/app",
		"postgres" + "://app:${DB_PASSWORD}@db.acme.io/app", "postgres" + "://app:$DB_PASSWORD@db.acme.io/app",
		"postgres" + "://postgres:hunter2hunter@localhost/app.db", "mongodb" + "://app:hunter2hunter@db.example.com/app.users",
		"Use " + "postgres" + "://app:hunter2hunter@db.example.com.", "postgres" + "://app:hunter2hunter@localhost",
		"postgres" + "://app:%(password)s@db.acme.io/x", "postgres" + "://app:$(pw)@db.acme.io/x", "postgres" + "://app:$dbPass@db.acme.io/x",
		"postgres" + "://app:{{ .Values.pw }}@db.acme.io/x", "postgres" + "://app:{{pw}}@db.acme.io/x",
		"postgres" + "://%s:%s@db.acme.io/app", "postgres" + "://app:[YOUR-PASSWORD]@db.acme.io/app",
		"postgres" + "://app:****@db.acme.io/app", "postgres" + "://db.acme.io/app",
		`{"redis":"` + "redis" + `://localhost:6379","email":"ops@acme.io"}`, "redis" + "://cache:6379,ops@acme.io",
		".task-admin-permission-settings-page { color: red }",
		`const header = "-----BEGIN RSA ` + `PRIVATE KEY-----"`,
	} {
		t.Run("lets through: "+line, func(t *testing.T) {
			if refused, said := commit(t, "src/db.txt", line); refused {
				t.Error(said)
			}
		})
	}
	header := "-----BEGIN RSA " + "PRIVATE KEY-----"
	for name, text := range map[string]string{
		"on lines of its own": header + "\n" + letters[:64], "with Windows line ends": header + "\r\n" + letters[:64],
		"that is locked": header + "\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00\n\n" + letters[:64],
		"on one line":    `key = "` + header + `\n` + letters[:64] + `"`, "indented": "  key: |\n    " + header + "\n    " + letters[:64],
	} {
		t.Run("refuses a private key "+name, func(t *testing.T) {
			if refused, said := commit(t, "src/key.txt", text); !refused {
				t.Error("let it through: " + said)
			}
		})
	}
	t.Run("refuses a private key put where a stand-in was", func(t *testing.T) {
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		end := "-----END RSA " + "PRIVATE KEY-----"
		p.write("key.pem", header+"\nREPLACE_ME\n"+end+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err != nil {
			t.Fatal("refused the stand-in: " + out)
		}
		p.write("key.pem", header+"\n"+letters[:64]+"\n"+end+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err == nil {
			t.Error("let the key through: " + out)
		}
	})
	for name, text := range map[string]string{
		"a certificate after a made-up key": header + " not a secret\n" + "-----END RSA " + "PRIVATE KEY-----\n-----BEGIN CERTIFICATE-----\n" + letters[:64],
		"a line of slashes after a header":  `const h = "` + header + "\"\n" + strings.Repeat("/", 48),
	} {
		t.Run("lets through "+name, func(t *testing.T) {
			if refused, said := commit(t, "src/key.txt", text); refused {
				t.Error(said)
			}
		})
	}
	utf16 := strings.Join(strings.Split("name\n"+stripe+"\n", ""), "\x00") + "\x00"
	for name, text := range map[string]string{"with a zero byte": "\x00\n" + stripe, "in UTF-16": "\xff\xfe" + utf16} {
		t.Run("finds a key in a file "+name, func(t *testing.T) {
			if refused, said := commit(t, "dump.txt", text); !refused {
				t.Error("let it through: " + said)
			}
		})
	}
	t.Run("finds a key in a file git is told not to compare", func(t *testing.T) {
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		p.write(".gitattributes", "*.lock -diff\n")
		p.write("a.lock", stripe+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err == nil {
			t.Error("let it through: " + out)
		}
	})
	t.Run("finds a key and a .env in files that replace a link", func(t *testing.T) {
		for file, text := range map[string]string{"linked.txt": stripe, ".env": "A=1"} {
			p := newRequest(t)
			if err := os.Symlink("README.md", p.path(file)); err != nil {
				t.Fatal(err)
			}
			p.git("add", "--all", "--force")
			p.git("commit", "--quiet", "--message", "a link")
			p.git("config", "core.hooksPath", ".githooks")
			p.remove(file)
			p.write(file, text+"\n")
			p.git("add", "--all", "--force")
			if out, err := p.tryCommit(); err == nil {
				t.Errorf("let %s through: %s", file, out)
			}
		}
	})
	t.Run("finds a key after a line that isn't UTF-8", func(t *testing.T) {
		t.Setenv("LC_ALL", "en_US.UTF-8")
		if refused, said := commit(t, "src/latin.txt", "caf\xe9 line\n"+stripe); !refused {
			t.Error("let it through: " + said)
		}
	})
	t.Run("finds a key beside a file git needs a missing converter to show", func(t *testing.T) {
		p := newRequest(t)
		p.git("config", "core.hooksPath", ".githooks")
		p.git("config", "diff.pdf.textconv", "no-such-program")
		p.write(".gitattributes", "*.pdf diff=pdf\n")
		p.write("a.pdf", "x\n")
		p.write("z.txt", stripe+"\n")
		p.git("add", "--all")
		if out, err := p.tryCommit(); err == nil {
			t.Error("let it through: " + out)
		}
	})
	t.Run("lets a made-up key through when its line says so", func(t *testing.T) {
		if refused, said := commit(t, "tests/x.txt", stripe+" // not a secret"); refused {
			t.Error(said)
		}
	})
}

// Every service in the hook's list has made-up keys here, one for each form its key takes. They are
// put together from pieces, so this file holds nothing that looks like a key.
func TestPreCommitHookKnowsServices(t *testing.T) {
	hex, low, up, mix := strings.Repeat("0a1b2c3d", 16), strings.Repeat("a1b2", 32), strings.Repeat("A1B2", 32), strings.Repeat("aB3d", 64)
	uuid := hex[:8] + "-" + hex[:4] + "-4" + hex[:3] + "-" + hex[:4] + "-" + hex[:12]
	keys := map[string][]string{
		"1Password": {"ops_" + "eyJ" + mix[:250], "A3" + "-" + up[:6] + "-" + up[:6] + "-" + up[:5] + "-" + up[:5] + "-" + up[:5], "A3" + "-" + up[:6] + "-" + up[:11] + "-" + up[:5] + "-" + up[:5] + "-" + up[:5]},
		"Adobe":     {"p8" + "e-" + mix[:32]}, "age": {"AGE-SECRET" + "-KEY-1" + up[:58]}, "Airtable": {"pa" + "t" + mix[:14] + "." + hex[:64]},
		"Aiven": {"AVN" + "S_" + mix[:19]}, "Alibaba": {"LTA" + "I" + mix[:20]}, "Anthropic": {"sk-" + "ant-api03-" + mix[:93] + "AA"},
		"Apify": {"apify" + "_api_" + mix[:36]}, "Artifactory": {"AKC" + "p" + mix[:69]},
		"Atlassian": {"ATATT" + "3xFfGF0" + mix[:100], "ATCTT" + "3xFfGN0" + mix[:100], "ATBB" + mix[:32], "BBD" + "C-" + mix[:44]},
		"AWS":       {"AK" + "IA" + up[:16], "AS" + "IA" + up[:16], "ABS" + "K" + mix[:120]}, "Azure": {"aB3" + "8Q" + "~" + mix[:34]},
		"Baseten": {"b1" + "0_" + mix[:8] + "." + mix[:32]}, "Brevo": {"xkey" + "sib-" + hex[:64] + "-" + mix[:16], "xsmtp" + "sib-" + hex[:64] + "-" + mix[:16]},
		"Buildkite": {"bku" + "a_" + low[:40]}, "CircleCI": {"CCI" + "PAT_" + mix[:22] + "_" + hex[:40]}, "ClickHouse": {"4b" + "1d" + mix[:38]},
		"Clojars": {"CLO" + "JARS_" + low[:60]},
		"Cloudflare": {
			"cf" + "k_" + mix[:40] + hex[:8], "cf" + "ut_" + mix[:40] + hex[:8], "cf" + "at_" + mix[:40] + hex[:8], "cf" + "ast_" + mix[:40] + hex[:8],
			"cf" + "oat_" + mix[:43], "v1" + ".0-" + hex[:24] + "-" + hex[:73] + hex[:73], "eyJ" + "hIjoi" + mix[:160],
		},
		"Contentful": {"CFP" + "AT-" + mix[:43]}, "crates.io": {"ci" + "o" + mix[:32]}, "Databricks": {"dap" + "i" + hex[:32]}, "Deno": {"dd" + "p_" + mix[:36], "dd" + "w_" + mix[:36]},
		"DigitalOcean": {"do" + "p_v1_" + hex[:64], "do" + "o_v1_" + hex[:64], "do" + "r_v1_" + hex[:64]},
		"Discord":      {"M" + mix[:23] + "." + mix[:6] + "." + mix[:38], "https://discord" + ".com/api/webhooks/123456789012345678/" + mix[:68]},
		"Docker":       {"dckr" + "_pat_" + mix[:27], "dckr" + "_oat_" + mix[:32]}, "Doppler": {"dp" + ".pt." + mix[:43], "dp" + ".st.prd." + mix[:43]},
		"Duffel": {"duffel" + "_live_" + mix[:43]}, "Dynatrace": {"dt0" + "c01." + up[:24] + "." + up[:64]}, "EasyPost": {"EZ" + "AK" + mix[:54]},
		"ElevenLabs": {"sk" + "_" + hex[:48]}, "Figma": {"fig" + "d_" + mix[:40]}, "Firebase": {mix[:22] + ":APA" + "91b" + mix[:134]},
		"Flutterwave": {"FLWSE" + "CK-" + low[:32] + "-X", "FLWSE" + "CK_TEST-" + low[:32] + "-X"},
		"Fly.io":      {"fo" + "1_" + mix[:43], "fm" + "2_" + mix[:120], "fm" + "1r_" + mix[:120]}, "Frame.io": {"fio" + "-u-" + mix[:64]},
		"GitHub": {"gh" + "p_" + mix[:36], "gh" + "s_" + mix[:36], "github" + "_pat_" + mix[:82]},
		"GitLab": {"glp" + "at-" + mix[:20], "glr" + "t-" + mix[:20], "glc" + "bt-64_" + mix[:20], "GR13" + "48941" + mix[:20]},
		"Google": {"AI" + "za" + mix[:35], "GOC" + "SPX-" + mix[:28], "ya" + "29." + mix[:60]}, "Grafana": {"gls" + "a_" + mix[:32] + "_" + hex[:8], "gl" + "c_" + mix[:60]},
		"Groq": {"gs" + "k_" + mix[:52]}, "HashiCorp": {"hv" + "s." + mix[:92], "hv" + "s." + mix[:24], mix[:14] + ".atlas" + "v1." + mix[:67]}, "Heroku": {"HRK" + "U-AA" + mix[:58]},
		"HubSpot": {"pat" + "-na1-" + uuid}, "Hugging Face": {"hf" + "_" + strings.Repeat("aBcD", 9)[:34], "api" + "_org_" + strings.Repeat("aBcD", 9)[:34]},
		"Infracost": {"ic" + "o-" + mix[:32]}, "Klaviyo": {"pk" + "_" + hex[:34], "pk" + "_" + mix[:6] + "_" + hex[:34]}, "Langfuse": {"sk-" + "lf-" + uuid},
		"LangSmith": {"lsv" + "2_pt_" + hex[:32] + "_" + hex[:10]}, "LaunchDarkly": {"sd" + "k-" + uuid, "ap" + "i-" + uuid}, "Linear": {"lin" + "_api_" + mix[:40]},
		"Mailchimp": {hex[:32] + "-us" + "21"}, "MailerSend": {"mls" + "n." + hex[:64]}, "Mailgun": {"ke" + "y-" + hex[:32], hex[:32] + "-" + hex[:8] + "-" + hex[:8]},
		"MaxMind": {mix[:6] + "_" + mix[:29] + "_m" + "mk"}, "Meta": {"EA" + "A" + mix[:180]},
		"Microsoft Teams": {"https://acme.webhook" + ".office.com/webhookb2/" + uuid + "@" + uuid + "/IncomingWebhook/" + hex[:32] + "/" + uuid},
		"MongoDB Atlas":   {"mdb" + "_sa_sk_" + mix[:40]}, "Neon": {"np" + "g_" + mix[:12], "nap" + "i_" + low[:64]}, "New Relic": {"NRA" + "K-" + up[:27]},
		"Notion": {"nt" + "n_" + "12345678901" + mix[:35], "secret" + "_" + mix[:43]}, "npm": {"npm" + "_" + mix[:36]}, "NVIDIA": {"nva" + "pi-" + mix[:64]},
		"Octopus Deploy": {"AP" + "I-" + up[:26]}, "OpenAI": {"sk-" + "proj-" + mix[:120], "sk-" + "svcacct-" + mix[:120], "sk-" + "admin-" + mix[:120], "sk-" + mix[:20] + "T3Blbk" + "FJ" + mix[:20]},
		"OpenRouter": {"sk-" + "or-v1-" + hex[:64]}, "OpenShift": {"sha" + "256~" + mix[:43]}, "Paddle": {"pdl" + "_live_apikey_" + low[:26] + "_" + mix[:22]},
		"Perplexity": {"ppl" + "x-" + mix[:48]}, "Pinecone": {"pcs" + "k_" + mix[:6] + "_" + mix[:63]}, "PlanetScale": {"psc" + "ale_pw_" + mix[:43], "psc" + "ale_tkn_" + mix[:43]},
		"PostHog": {"ph" + "x_" + mix[:43]}, "Postman": {"PMA" + "K-" + hex[:24] + "-" + hex[:34]}, "Prefect": {"pn" + "u_" + mix[:36]}, "Pulumi": {"pu" + "l-" + hex[:40]},
		"PyPI": {"pyp" + "i-AgEIcHlwaS5vcmc" + mix[:120]}, "Ramp": {"ramp" + "_sec_" + mix[:48]}, "ReadMe": {"rdm" + "e_" + low[:70]}, "Replicate": {"r" + "8_" + mix[:37]},
		"Resend": {"r" + "e_" + mix[:8] + "_" + mix[:24]}, "RubyGems": {"ruby" + "gems_" + hex[:48]}, "Salesforce": {"00" + "D" + mix[:12] + "!" + mix[:96]},
		"Scalingo": {"tk" + "-us-" + mix[:48]}, "SendGrid": {"S" + "G." + mix[:22] + "." + mix[:43]}, "Sentry": {"sntr" + "ys_eyJ" + mix[:150] + "_" + mix[:43], "sntr" + "yu_" + hex[:64]},
		"Shippo": {"shippo" + "_live_" + hex[:40]}, "Shopify": {"shp" + "at_" + hex[:32], "shp" + "ss_" + hex[:32], "prt" + "api_" + mix[:32]},
		"Slack": {"xox" + "b-1234567890-1234567890-" + mix[:24], "xap" + "p-1-" + up[:11] + "-1234567890-" + hex[:64], "https://hooks.slack" + ".com/services/" + "T" + up[:10] + "/B" + up[:10] + "/" + mix[:24]},
		"Sonar": {"sq" + "p_" + hex[:40]}, "Sourcegraph": {"sg" + "p_" + hex[:40], "sg" + "p_" + hex[:16] + "_" + hex[:40], "sl" + "k_" + hex[:64]},
		"Square": {"sq0" + "atp-" + mix[:22], "EAA" + "A" + mix[:30] + "-" + mix[:30]}, "Stripe": {"sk_" + "live_" + mix[:24], "rk_" + "live_" + mix[:24], "whs" + "ec_" + mix[:32]},
		"Supabase": {"sb_" + "secret_" + mix[:31], "sb" + "p_" + hex[:40]}, "Tailscale": {"tsk" + "ey-auth-" + mix[:17] + "-" + mix[:32]}, "Tavily": {"tvl" + "y-" + mix[:32]},
		"Telegram": {"1234567890" + ":A" + "A" + mix[:33]}, "Twilio": {"S" + "K" + hex[:32]}, "Typeform": {"tf" + "p_" + mix[:44]}, "Vercel": {"vercel" + "_blob_rw_" + mix[:16] + "_" + mix[:30]},
		"Voiceflow": {"V" + "F.DM." + hex[:24] + "." + mix[:16]}, "Weights & Biases": {"wan" + "db_v1_" + mix[:27] + "_" + mix[:49]}, "WooCommerce": {"c" + "s_" + hex[:40], "c" + "k_" + hex[:40]},
		"xAI": {"xa" + "i-" + mix[:80]}, "Zapier": {"https://hooks.zapier" + ".com/hooks/catch/1234567/" + low[:7]},
	}
	hook, err := os.ReadFile("testdata/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(hook), "\nservices='\n")
	list, _, _ = strings.Cut(list, "\n'\n")
	p := newRequest(t)
	p.git("config", "core.hooksPath", ".githooks")
	files := map[string]string{}
	for i, line := range strings.Split(list, "\n") {
		service, _, _ := strings.Cut(line, ": ")
		if len(keys[service]) == 0 {
			t.Errorf("no made-up key for %q", service)
		}
		for j, key := range keys[service] {
			// The name of the variable gives nothing away: only the form of the key can.
			for form, line := range []string{`x "` + key + `"`, "x=" + key, `"x\n` + key + `"`} {
				file := fmt.Sprintf("src/%d-%d-%d.txt", i, j, form)
				files[file] = service
				p.write(file, line+"\n")
			}
		}
		delete(keys, service)
	}
	for service := range keys {
		t.Errorf("%q is not in the hook's list", service)
	}
	p.git("add", "--all")
	said, _ := p.tryCommit()
	for file, service := range files {
		if !strings.Contains(said, file+"\n") {
			t.Errorf("let a key of %s through, %s", service, file)
		}
	}
}

// A name with a long run of zeros, as migrations have, is a file name and no stand-in for a key.
func TestPreCommitHookNamesFile(t *testing.T) {
	p := newRequest(t)
	p.git("config", "core.hooksPath", ".githooks")
	p.write("00000000000000_init", "sk_"+"live_"+strings.Repeat("aB3d", 6)+"\n")
	p.git("add", "--all")
	if said, err := p.tryCommit(); err == nil || !strings.Contains(said, "\n00000000000000_init\n") {
		t.Errorf("%v\n%s", err, said)
	}
}

// A tool that breaks in the middle of the search leaves no answer, which is not a clean one.
func TestPreCommitHookBrokenSearch(t *testing.T) {
	p := newRequest(t)
	p.git("config", "core.hooksPath", ".githooks")
	p.write("a.txt", "an ordinary line\n")
	p.git("add", "--all")
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "sed"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", broken+string(os.PathListSeparator)+os.Getenv("PATH"))
	if said, err := p.tryCommit(); err == nil || !strings.Contains(said, "Refused: the search") {
		t.Errorf("%v\n%s", err, said)
	}
}

// A key of a service nobody listed is known by the name beside it.
func TestPreCommitHookReadsNames(t *testing.T) {
	random := "q7Rk2mZx9Lw4Tn8Vb3Yc6Hd1"
	short := random[:12]
	hex := "9f3ac07be1524d86a0b7" + "c35e18f2d49066ab71ce"
	jwk := "f83OJ3D2xF1Bg8vub9tLe1gH" + "Mzv76WIn3yQ8u7ZkP0s"
	pem := "-----BEGIN PRIVATE" + " KEY-----\n" + strings.Repeat("aB3d", 16)
	for text, refuse := range map[string]bool{
		`const apiKey = "` + random + `";`: true, "ACME_API_KEY=" + random: true, "acme_token: '" + random + "'": true,
		`{"clientSecret": "` + random + `"}`: true, "CLOUDFLARE_API_TOKEN=" + hex: true, "X-Auth-Key: " + hex[:37]: true, "R2_SECRET_ACCESS_KEY=" + hex: true,
		"Authorization: Bearer " + random: true, "acme deploy --token " + random: true, `const token: string = "` + random + `"`: true, "https://acme.io/?api_key=" + random: true,
		"a token, then api_key = " + random: true,
		"DB_PASSWORD=" + short:              true, "PGPASSWORD='" + short + "' psql": true,
		"Server=tcp:db.acme.io;User ID=app;Password=" + short + ";": true, "jdbc:postgresql://db.acme.io/app?user=app&password=" + short: true,
		"clickhouse" + "://app:" + short + "@db.acme.io/app": true,

		`os.environ["ACME_API_KEY"] = "` + random + `"`: true, `config['client_secret'] = '` + random + "'": true, `"{\"api_key\": \"` + random + `\"}"`: true,
		"ACME_API_KEY_PROD=" + random: true, "ACME_TOKEN_2=" + random: true, "SMTP_PASS=" + short: true, "<password>" + short + "</password>": true,
		`ACME_TOKEN="` + random + `.Zp5Xw2"`: true, "s3://AK" + "IAA1B2A1B2A1B2A1B2:x@bucket": true, "url=x%3DAK" + "IAA1B2A1B2A1B2A1B2": true,
		`{"kty":"RSA","d":"` + strings.Repeat("aB3d", 170) + `aB3"}`: true, `{"kty":"EC","crv":"P-521","d":"` + strings.Repeat("aB3d", 22) + `"}`: true,

		"DB_PASSWORD='q7Rk2mZ" + "x9Lw4.Tn8Vb3'": true, "PASSWORD='q7Rk2&m" + "Zx9Lw4Tn8'": true, `headers["X-Api-Key"] = "` + random + `"`: true,
		"define('AUTH_KEY', '" + random + "')": true, `os.getenv("API_KEY", "` + random + `")`: true, `process.env.API_KEY || "` + random + `"`: true,
		"TOTP_SECRET=JBSWY3DPEHPK" + "3PXPJBSWY3DPEHPK3PXP": true, "API_TOKEN=q7rk2mzx9lw4" + "tn8vb3yc6hd1": true,
		strings.Repeat(`e.token=t(n),`, 400) + `api_key:"` + random + `",` + strings.Repeat("e=1,", 400): true,

		"PrivateKey = " + jwk + "=": true, "VAPID_PRIVATE_KEY=" + jwk: true, "PRIVATE_KEY=0x" + hex + hex[:24]: true,
		`{"kty":"EC","crv":"P-256","d":"` + jwk + `"}`: true, "tls.key: " + base64.StdEncoding.EncodeToString([]byte(pem)): true,
		"tls.key: " + base64.StdEncoding.EncodeToString([]byte(strings.Replace(pem, "PRIVATE", "RSA PRIVATE", 1))):                 true,
		"tls.key: " + base64.StdEncoding.EncodeToString([]byte(strings.Replace(pem, "PRIVATE", "EC PRIVATE", 1))):                  true,
		"tls.key: " + base64.StdEncoding.EncodeToString([]byte(strings.Replace(pem, "PRIVATE", "OPENSSH PRIVATE", 1))):             true,
		"tls.key: " + base64.StdEncoding.EncodeToString([]byte(strings.Replace(pem, "PRIVATE", "ENCRYPTED PRIVATE", 1))):           true,
		"key: MIIEvQIBADANBgkq" + "hkiG9w0BAQEFAASC" + strings.Repeat("aB3d", 16):                                                  true,
		"key: MIIEpAIBAAKC" + "AQEA" + strings.Repeat("aB3d", 16):                                                                  true,
		"key: MC4CAQAwBQYDK2Vw" + "BCIEI" + strings.Repeat("aB3d", 10) + "a":                                                       true,
		"key: MIGHAgEAMBMGByqG" + "SM49AgEGCCqGSM49AwEHBG0w" + strings.Repeat("aB3d", 16):                                          true,
		"tls.key: " + base64.StdEncoding.EncodeToString([]byte(strings.Replace(pem, "PRIVATE", "OPENSSH PRIVATE", 1)))[:64] + "\n": true,
		"Private-Lines: 8\n" + strings.Repeat("aB3d", 16):                                                                          true,
		"-----BEGIN SSH2 ENCRYPTED PRIVATE" + " KEY-----\n" + strings.Repeat("aB3d", 16):                                           true,
		"x eyJhbGciOiJIUzI1NiJ9" + ".eyJyb2xlIjoic2VydmljZV9yb2xlIn0." + strings.Repeat("aB3d", 10):                                true,

		`const apiKey = "` + random + `" // not a secret`: false, "ACME_API_KEY=your-api-key-goes-here-1": false, "apiKey = process.env.ACME_API_KEY_2": false,
		`tokenKey: "checkout-extension-2-settings-page"`: false, "const token = generateTokenForUser2(user)": false, "API_KEY=${ACME_API_KEY_V2_PRODUCTION}": false,
		"password = 'correct-horse-battery-1'": false, `"password": "$2b$10$q7Rk2mZx9Lw4Tn8Vb3Yc6Hd1"`: false, "GITHUB_TOKEN=gh" + "p_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx": false,
		"TURNSTILE_SECRET_KEY=1x0000000000000000000000000000000AA": false, "private_key: /etc/ssl/acme/private/server-1.key": false,
		"commit " + hex: false, "sha256:4b1d" + strings.Repeat("0a1b2c", 10): false, "api_key_id=" + random: false, "bypass " + short: false, `PASS="\x1b[32mPASS"`: false,
		`apiKey: "${ACME_API_KEY_V2}-aB3daB3daB3d"`: false, `"token": "The token a1b2c3 is not valid for shop 42"`: false, `"integrity": "sha512-` + random + random + `=="`: false, "CLOUDFLARE_ACCOUNT_ID=" + hex[:32]: false,
		"-----BEGIN CERTIFICATE-----\n" + "MIIDdzCCAl+gAwIBAgIEAgAAuTANBgkq" + "hkiG9w0BAQUFADBaMQswCQYDVQQG": false,
		"key: MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8A" + strings.Repeat("aB3d", 16):                                  false,
		`const wasm = "AGFzbQEAAAAB` + "AK" + `IARBC0YNDCAFIANCKIhwZlYAJ/fwBgAn9"`:                            false, `wasm = "AGFzbQ` + "AT" + `BBACAEEPkJIAMoAgghBCADKAIMCzYCIAA"`: false,
		"x eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9" + ".eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6IkpvaG4gRG9lIn0." + strings.Repeat("aB3d", 10): false,
		`<path d="M12.5 3v4a1 1 0 0 0 1 1h4M17 21H7a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h7l5 5v11"/>`:                                          false,
	} {
		t.Run(fmt.Sprintf("%.40s, refused: %v", text, refuse), func(t *testing.T) {
			p := newRequest(t)
			p.git("config", "core.hooksPath", ".githooks")
			p.write("src/a.txt", text+"\n")
			p.git("add", "--all")
			if said, err := p.tryCommit(); (err != nil) != refuse {
				t.Errorf("%s\n%s", text, said)
			}
		})
	}
}

// The place is free again after a run, so the next one doesn't wait.
func TestPlaceIsFreed(t *testing.T) {
	r := newRepo(t)
	r.istack("check")
	listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("ISTACK_PLACES"))
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
}
