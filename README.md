# istack-cli

`istack` is the program behind [istack](https://github.com/irakli941/istack), a GitHub template for Claude Code projects. It runs a project's checks, merges only what passed them, keeps `docs/` true, and proves the project's guards still work.

It is one file with no runtime and no dependencies. It runs the same on macOS and Linux, for a project in any language.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/irakli941/istack-cli/main/install.sh | sh
```

The installer downloads the build for your machine from the [latest release](https://github.com/irakli941/istack-cli/releases/latest), checks it against the release's checksums, and puts it in `/usr/local/bin` or `~/.local/bin`. You don't need Go.

To update, run [`istack update`](#istack-update) in a project.

If you have Go 1.26 or later, this works too:

```sh
go install github.com/irakli941/istack-cli/cmd/istack@latest
```

On Windows, install it inside WSL.

Each release archive carries a build attestation. To check that an archive was built by this repository's release workflow:

```sh
gh attestation verify istack_darwin_arm64.tar.gz --repo irakli941/istack-cli
```

## Commands

| Command | What it does |
|---|---|
| `istack check` | Runs every check in `harness/checks`, in order, also after one failed, so one run shows everything that is wrong. It ends with a summary. |
| `istack check --pr <n>` | Does the same, and holds the pull request to [its rules](#pull-request-rules). It reads the pull request with `gh`. |
| `istack merge <n>` | [Merges a pull request](#istack-merge): only the files that passed every check, on top of the newest `main`. |
| `istack merge <n> <n> ...` | [Joins several pull requests](#several-at-once) in one branch, checks them together once and merges them all. |
| `istack prove <command>` | [Shows that a bug fix's test catches the bug](#istack-prove): it passes with the fix and fails on its own check without it. |
| `istack docs` | Finds broken links, orphan pages, stale pages, and pages that disagree about a feature's status. |
| `istack doctor` | Tries the project's [guards](#what-istack-doctor-checks): the git hooks, the setting that makes git run them, and the Claude Code settings. |
| `istack parts` | [Shows which parts and skills are on](#istack-parts), and when each was last used. |
| `istack format-staged` | [Formats the files a commit is about to hold](#formatting). The pre-commit hook calls it. |
| `istack format-edited` | Formats the file Claude Code just wrote, for a project that calls it from a `PostToolUse` hook. |
| `istack skill-used` | Records the skill Claude Code just used. Its [hooks](#istack-parts) call it. |
| `istack unsaved` | [Tells Claude which of its work is only on this machine](#the-save-reminder). Its hooks call it. |
| `istack one-task` | [Tells Claude that its session already finished a task](#one-task-per-session). Its hook calls it. |
| `istack update` | [Brings istack to its latest release](#istack-update): the program on this machine and the files of this project. |
| `istack record <check> <reason>` | Logs something a hook refused. The pre-push hook calls it after it has refused a push to `main`. |
| `istack version` | Prints the version. |

| Exit code | Meaning |
|---|---|
| 0 | Everything passed. |
| 1 | A check failed, a pull request was not merged, a test proved nothing, an update left lines to settle, or `docs` or `doctor` found a problem. |
| 2 | `istack` could not do its job: a wrong command, a wrong `harness/checks`, or a tool it needs failed. |
| 130 | You pressed Ctrl-C. |

`istack format-staged`, `istack skill-used`, `istack unsaved` and `istack one-task` always exit 0, because none of them may stop a commit, a command you typed, or Claude when it is done.

## `harness/checks`

A project lists what a merge needs in one file, `harness/checks`:

```
istack: 5

check docs: istack docs
check harness: istack doctor
check lint: golangci-lint run
check test: go test ./...

format: gofmt -w
tests: *_test.go
screens: app/routes
guards: .golangci.yml
light: app/texts
after infra: terraform apply
```

- `istack: 5` is the rules level the project was written for. See [Updates never fail a passing project](#updates-never-fail-a-passing-project).
- `check <name>: <command>` is one check. The command is any shell command and runs from the root of the project. Write the command itself, not the name of a script that holds it, such as one in `package.json`: changing this file needs a reason in the pull request, and changing that one doesn't. A project must have a check named `lint` and a check named `test`.
- `format: <command>` is the formatter. istack runs it from the root of the project, once for each file, with the file's full path as its last argument. See [Formatting](#formatting).
- `tests: <path>` is where the tests are: a folder such as `test`, or a pattern such as `*_test.go`. Level 2 needs at least one.
- `screens: <path>` is a file or folder that people see.
- `guards: <path>` is a file that holds a rule, such as the linter's settings. `harness/checks`, `.claude/settings.json` and `.githooks/` always count as guards.
- `light: <path>` is a file or folder where a mistake loses no data and no money, such as wording or colours. See [Light changes](#light-changes). An `istack` older than v0.8.0 refuses this line.
- `copied: <folder>` is a skill under `.claude/skills/` that came from another repository. `istack docs` doesn't check its links, so it can stay as it came. An `istack` older than v0.8.1 refuses this line.
- `trunk: <hours>`, `always: <path>` and `full: <path>` let small pull requests go into `main` one by one, without a full run of the tests for each. See [One by one into main](#one-by-one-into-main). An `istack` older than v0.9.4 refuses these lines.
- `after <path>: <step>` is something that has to be done by hand once a change to that file or folder is merged, such as a deploy that doesn't start by itself. `istack merge` ends with the steps the pull request asks for, and writes them into it. An `istack` older than v0.6.0 refuses this line.

`tests`, `screens`, `guards`, `light`, `copied` and `after` can each have more than one line. A path is a [git pathspec](https://git-scm.com/docs/gitglossary#def_pathspec).

`istack merge` tests the newest `main` with the packages that are installed. When your tools don't install them by themselves, make that the first check, such as `check packages: pnpm install --frozen-lockfile`.

`istack check` skips a command that still holds a `{{BLANK}}` from the template and says so in the summary. At level 2 a check can also skip itself: it ends with exit code 77, and its last line of output says why. It stays skipped for `istack merge` until `istack check` runs again. `lint` and `test` can't skip.

At level 2 a check that passes prints one line. When its output has warnings, that line counts them and names the log. A check that fails prints the last 100 lines of its output and the path of the whole log, so the reason is what Claude reads and not the 2,000 lines above it.

At most two runs of `istack check`, `istack merge` or `istack prove` test at once on one machine. A third run waits. Each run holds a local port, 24391 or 24392, until it ends. Set `ISTACK_PLACES` to a list of ports, such as `ISTACK_PLACES=24393`, to change the limit.

When one run fills the machine, such as one with browser tests, let them go one at a time: `"env": {"ISTACK_PLACES": "24391"}` in the project's `.claude/settings.json` does that for every session. istack can't hold back tests that are started without it. When a check fails while other programs keep half the machine busy, it names them.

## Formatting

The pre-commit hook runs `istack format-staged` after it has looked for secrets. Every file passes through a commit, whether Claude wrote it with an editing tool or through the shell. The command runs the formatter on the staged files, stages what changed, and names those files.

It leaves these alone:

- A file with changes that aren't staged, because formatting it would commit them. The output names it.
- A symlink and a submodule.
- While a commit concludes a merge, a file that is the same as on one of the sides.
- Every file, in `git commit <file>`. git commits from a second index there, so the file would look changed afterwards. The output says so.

When the formatter fails, one line names the files and the first reason, nothing of them is staged, and the commit goes on. `istack check` is where bad formatting fails. The formatter gets every staged file, so use one that skips what it doesn't know, or a command that checks the name itself. Without `istack` on the `PATH` the hook says that nothing was formatted.

`istack format-edited` still works for a project that calls it. It formats files of the project the session is in, its worktrees included, and never runs another repository's formatter.

## `istack parts`

A part that nobody uses should be visible. `istack parts` prints a table with a row for each part of the project: whether it is on, when it was last used on this machine, and how many times.

```
PART              STATE                                        LAST USED    TIMES
pstack            on, version 1.0.0                            23 Dec 2026  4
  pstack:deslop                                                23 Dec 2026  4
/code-review      on                                           20 Dec 2026  2
/security-review  on                                           never        0
grilling          on                                           23 Dec 2026  2
  docs/specs/cart.md                                           23 Dec 2026  2
istack check      on                                           23 Dec 2026  9
istack merge      on                                           22 Dec 2026  3
istack prove      on                                           never        0
formatter         off: no format: line in harness/checks       never        0
save reminder     on                                           22 Dec 2026  2

Counted on this machine since 1 Dec 2026.
The first skill counted in this project ran on 1 Dec 2026 at 10:41. Any before that are not in the table.
A skill counts when Claude calls it or you type it, not when Claude opens its file or runs its script.
```

The rows are the plugins that `.claude/settings.json` switches on, with the skills of each that were used, then the skills in `.claude/skills/`, with the specs that `grilling` and `grill-me` were asked about, the two reviews Claude Code builds in, any other skill that was used, and istack's own parts. `claude plugin list` tells a plugin's version and state.

Skills are counted by two hooks in `.claude/settings.json` that run `istack skill-used`: `PostToolUse` with the matcher `Skill` for the skills Claude runs, and `UserPromptExpansion` for the commands you type. The second one is written `istack skill-used || true`, because an older `istack` exits with 2 there, and Claude Code would block the command you typed. Without the hooks the table says so. The first one has `"onFailure": "block"`, so on a machine without `istack` Claude is told that nothing is counted. The skill has run by then.

So a 0 is not always proof that nobody used a skill. Two uses are not counted: one from before the hooks were in the project, also when they arrive in the middle of a session, and one where Claude follows a skill without calling it, by opening its file or running its script. Skills a subagent calls are counted.

## The save reminder

Work that is only on one machine is gone when that machine breaks. Two hooks in `.claude/settings.json` run `istack unsaved`:

- `SessionStart` notes which files are not committed and which commits are not pushed. Those are not the session's own.
- `Stop`, each time Claude stops, looks again. When there is something new, Claude is told what it is and saves it: a commit on a branch, and a push of that branch. Never to `main`, never by force, and without a pull request.

```
Some work of this session is only on this machine, and is lost if the machine breaks:
- Not committed in /Users/you/my-app, on main: docs/research/prices.md
- Not pushed: 2 new commits on cart
```

Claude is told once about each file and commit. A file that was saved and then changed again counts as new. Claude is never held back twice in a row.

It covers the folder the session was started in and the worktrees Claude worked in, with the branches that were checked out there. It finds those worktrees in the session's transcript: a command that worked or wrote there, or a file that was edited there. A command that only looks, such as `git status` or `cat`, doesn't count, so the work of another session is left alone.

It stays silent:

- while a subagent works, and while `istack merge` or `istack prove` runs in the background
- in plan mode
- in a checkout that is halfway through a merge or a rebase
- in a project without a remote

"Pushed" means that a branch of a remote had the commit at the last fetch or push. In a clone made with `--single-branch`, git doesn't write down that another branch was pushed, so Claude hears of its commits once although they are safe. Files in `.gitignore` and stashes are not looked at.

Both hooks are written `istack unsaved || true`, because an older `istack` exits with 2 there, and that would keep Claude from stopping. What a session knew is kept in `.git/istack/sessions` and deleted after 30 days. `istack parts` shows whether the hooks are there and how many times Claude was reminded.

## One task per session

A long session reads its whole past again with every step, so a second task in it costs more than in a fresh one. At level 5:

- `istack merge` notes which session merged a task, and says at the end that the next one belongs in a fresh session. Pages under `docs/` and [light changes](#light-changes) are no task.
- `istack one-task`, on the `UserPromptSubmit` hook, tells Claude the same when the person writes again, once after each merge. It is written `istack one-task || true`, because an exit code of 2 there throws away what the person wrote.
- The `session` rule refuses the next pull request of that session without a line `Same session: <why>`.

A branch that was made on another machine and only merged here needs no such line, and neither do [several merged at once](#several-at-once).

istack knows the session from `CLAUDE_CODE_SESSION_ID`, which Claude Code sets for the commands it runs. Where it is missing, the rule passes and says so. It doesn't see a second task before something is merged.

## Light changes

A changed word shouldn't take the steps of a payment. A pull request is light when every file it changes outside `docs/` is under a `light:` path in `harness/checks`, and none is a test or a guard. It passes the `review`, `kind`, `fix`, `feature`, `docs` and `session` rules without a word in its body. Every check still runs, and the `screens` and `guards` rules still hold.

istack compares the files, so nobody can call their own change light. `harness/checks` is a guard, so a pull request that adds a `light:` path is never light itself. List only files that hold no logic. Without a `light:` line nothing is light.

## `istack merge`

`istack merge <n>` is how a pull request reaches `main`. Run it in the checkout of the pull request's branch. It:

1. waits for any other `istack merge` of the same repository, on this machine or another one,
2. refuses a pull request that is closed, a draft, from a fork or based on another branch than `main`, and a checkout with uncommitted changes,
3. brings the newest `main` into the branch,
4. holds the pull request to its rules, before any slow check,
5. runs every check, or uses the pass from the last 7 days when one covers exactly these files, from this machine or another one. After [a small repair](#after-a-small-repair) only some tests run again,
6. pushes, waits for GitHub, and refuses when a check on GitHub failed or is still running,
7. writes the proof into the pull request, under `## Local checks`,
8. merges that commit and no other, with a merge commit,
9. asks GitHub whether the pull request is merged and `main` holds exactly the files that were checked, and names the [steps left to do by hand](#harnesschecks).

If `main` moves before step 8, it starts over from step 3.

Leave the checkout alone until it ends, and use another [worktree](https://git-scm.com/docs/git-worktree) for the next change. When files in it changed while the checks ran, it refuses, because what passed is not what would be merged.

When it refuses, it prints `Not merged:` and what to do.

It works in a Claude Code session in the cloud too. It asks GitHub through `gh api`, which those sessions may use, and not through `gh pr`, which they may not.

### After a small repair

A full run of the tests can take a quarter of an hour, and what fails in it is often the test. So `istack merge` doesn't repeat all of them after a small repair. It takes the newest full run on the branch and runs again:

- the test files that failed in it, or in a shorter run since,
- the test files that the changed files touch, which `vitest related` finds through their imports, and the ones that name a changed file.

Every other check, such as the linter, runs in full each time, and nothing is merged while one of these tests fails. The summary in the pull request says what ran fully, on which commit, and what only ran again.

Every test runs when:

- the program changed by more than 50 lines or in more than 5 files since the full run, all repairs and what came in from `main` counted together. Tests, `light:` files and pages in `docs/` don't count.
- a `guards:` file changed, or one that isn't TypeScript or JavaScript, such as a database migration or a stylesheet, unless it is a test, a `light:` file or a page.
- more than 10 test files failed, one that failed is gone, or something failed outside the tests and Vitest doesn't name the test file it came from. A file it does name counts as failed, and has to run clean again.
- the full run is older than 7 days, or is in `main` already. So each pull request, or each group merged at once, has a full run of its own.

The full run counts on every machine, also on a new one in the cloud, once the branch it ran on is pushed.

`istack check` always runs every test. The shorter way needs the test command to be `vitest run`, with or without `npx`, `pnpm exec` or the like in front, and no options. Any other command runs in full each time.

What can slip through: vitest can't see which tests open a screen in a browser. A screen that was changed after the full run is tried only by the tests that failed, and the summary names it.

### One by one into main

When the tests take an hour, a full run for each pull request makes people save changes up and merge them in one go, and then the faults come in one go too. With these lines the full run belongs to `main`:

```
trunk: 12
always: src/core
always: src/server/*.test.ts
full: package.json
```

A merge then runs, on top of the newest `main`:

- the tests under the `always:` paths. Put there what is quick, and what is about money, access and people's data,
- the tests the pull request changes, the ones that name a changed file, and the ones called like it: `cash.test.ts` for `pages/cash.tsx`,
- the tests that failed in the last full run on `main`. They have to pass, so while `main` is broken only its repair gets in.

When the branch has a full run of its own, the merge follows [the rule for a small repair](#after-a-small-repair) first: only what failed there or in `main`, and what the repair touches. So a large piece that ran in full doesn't run nearly everything twice. When the repair is too large for that rule, the list above counts.

The linter and every other check run in full, as always. `istack check --pr <n>` runs the same tests as the merge when the branch has the newest `main`, so one machine can check while another merges: the merge finds the pass and doesn't repeat it, unless `main` moved.

The full run is `istack check` in a checkout of the newest `main`. Run it several times a day, on any machine: the result counts everywhere. When something has been in `main` for more than the hours after `trunk:` and no full run has covered it, the next merge runs every test itself. So a forgotten full run makes a merge slow, and never lets anything through.

Every test also runs when the pull request changes a `full:` file, such as the list of packages, when a test that failed in the last full run is gone, or when that run failed outside its tests and no test file is named for it. A changed `guards:` file needs its reason and no full run, because the checks it is about run in full in every merge. The test command has to be the one that [a small repair](#after-a-small-repair) needs too.

What can slip through: a pull request can break a test that it doesn't run. It is then in `main` until the next full run finds it. So give people only a version of `main` that passed a full run.

### Several at once

`istack merge 12 14 15` joins these pull requests in one branch, in this order, on top of the newest `main`. It checks them together once, however many there are, and merges the branch through a pull request of its own. GitHub then shows each of them as merged. Run it in any clean checkout; it comes back to the branch you were on.

- Each pull request is held to its rules by itself, with its own text.
- When two change the same lines, it stops on the joined branch and names the pull request. Settle it there, commit, and run the same command again.
- When they fail together, nothing is merged. Leave out the one that breaks the others.
- Code that only makes them work together belongs in one of the pull requests, where it is reviewed. A commit of your own on the joined branch is refused, unless it only touches `docs/`.

### Several machines

What every machine has to know is kept in a branch of its own on GitHub, `istack-ledger`: whose turn it is to merge, which files passed, and which tests failed in a full run. It holds no code and shares no history with `main`. Don't merge or delete it.

- One machine merges at a time. It gives a sign of life every 2 minutes. One that was silent for 10 minutes, such as a laptop that slept, loses its turn, and finds that out before it merges.
- The branch's commits tell how each merge ended: `Done`, or `Not merged` and why. `Ended` means that a fault came after GitHub was asked to merge, so look at the pull request. An `istack` up to v0.9.1 wrote `Done` every time.
- A pass counts everywhere, named by the exact files it covers. One where a check skipped itself counts only on the machine it ran on. What passed on Linux counts on a Mac, so a fault that only a Mac shows is not found by a merge that uses such a pass.
- An `istack prove` that passed counts everywhere too, for 30 days.
- When GitHub gives no answer, `istack` stops waiting after 15 seconds and tries again twice, with more patience each time. A full run that still can't be sent stays on its machine, and the next `istack check` or `istack merge` there sends it.
- Whoever can push to the repository can write there. The branch stops accidents, not intent.
- An `istack` up to v0.9.0 doesn't know the branch. Update every machine that merges.

## `istack prove`

```sh
istack prove go test ./internal/cart -run TestEmptyCart
```

A test that passes with and without the fix proves nothing. `istack prove` runs the command with the fix. Then it takes everything but the tests back to where the branch left `main`, runs the command again, and puts the fix back. The same test has to pass the first time and fail on its own check the second. Commit the fix and its test first.

It says `not proved`, and why, when no test ran, when the code broke before the test started, and when the test failed because a function, a file or a table is missing. istack can't tell a missing thing that is the bug from one that went away with the fix, so such a bug needs `No failing test: <why>`.

| Option | When |
|---|---|
| `--since <commit>` | The code that is fixed is new on this branch. It takes the files back to that commit, the one before the fix, and not to `main`. |
| `--helper <path>` | The test uses a file outside `tests:` that is new on this branch. It stays in for both runs. A file that was there before the fix is refused. |
| `--failure '<text>'` | The bug is a crash, so the test stops before its own check: name words of the error. Or the command is none that istack can read. |

It reads the results of `go test`, `vitest`, `jest` and `pytest`, called by name. `vitest` and `jest` must stand alone in the command, without `|` or `&&`. For any other command, and for one of these that leaves no report, such as in a container, `--failure` is needed, and its text has to be in a test this branch changes. That is weaker: istack then knows what was printed, not which test ran.

It can't judge the check itself. A test that expects 201 and gets 500 failed on its own check, whatever caused the 500, so read the failure it prints. For a pull request that isn't based on `main`, name its base: `istack prove --base <branch> <command>`.

`istack merge` finds the proof by itself. When the test or the fix changes after that, prove it again. A change to a page under `docs/` doesn't count, unless the fix is only there.

## `istack update`

One command, run in a project, brings both parts of istack to the latest release:

1. **The program.** It downloads the release and replaces itself. It first checks with `gh attestation verify` that this repository's release workflow built the file from that release's tag. In a Claude Code session in the cloud, attach `irakli941/istack-cli` with push access first. When GitHub refuses, `istack update` says so.
2. **The project's files:** the rules in `CLAUDE.md`, the skills, the git hooks, the settings, and the pages under `docs/` that came from the [template](https://github.com/irakli941/istack). Each release names one commit of the template, and that is what a project gets.

The files arrive in a [worktree](https://git-scm.com/docs/git-worktree) beside the project, `../my-app-worktrees/istack-v0.3.0`, on a branch that starts from the newest `main`. The folder you work in is not touched, so you can update in the middle of something else. Nothing is committed, so `git diff HEAD` there shows the whole change. It then goes through a pull request and `istack merge` like any other.

What the project changed stays:

- git merges the template's changes into the project's files. A rule you added or reworded is still there.
- When you and the template changed the same lines, both versions stay in the file between conflict marks, and git refuses to commit until they are settled. Only `.claude/settings.json` keeps your version until then, so the deny list stays on.
- A file you deleted stays deleted. When the template changed it, the update says so, in case you only moved it. A file you changed stays when the template drops it.
- Your own pages are never touched: `README.md`, `docs/hot.md`, `docs/product.md`, `docs/roadmap.md`, `docs/decisions.md` and `docs/owner-todo.md`.

`harness/version` holds the version a project has, and the next update starts from it. A project without that file can update too: each file starts from the version of the template it is closest to. That first time, a file of the template that you deleted comes back once.

Nothing updates by itself. A project that stays on an older version keeps working with a newer program, because [a newer program keeps the older rules](#updates-never-fail-a-passing-project).

## Pull request rules

`istack check --pr <n>` and `istack merge <n>` hold a pull request to these rules, and name every broken one at once.

| Rule | Level | A pull request that | Needs |
|---|---|---|---|
| `screens` | 1 | changes something under a `screens:` path that is no test | A screenshot in its body, or `No screenshots: <why>`. |
| `review` | 2 | changes anything outside `docs/` | A `## Review` section that answers each finding: `- fixed: <what>`, `- later: <what, and where it is written down>` or `- dismissed: <what, and why>`. Or `No findings`. |
| `kind` | 3 | changes anything outside `docs/` | A line `Kind: feature` (people can do something new), `Kind: fix` (something worked wrong) or `Kind: other`. More than one can fit: `Kind: feature, fix`. |
| `fix` | 2 | has a title that starts with `fix` or `bugfix`, or from level 3 the kind `fix` | An `istack prove` that passed, or `No failing test: <why>`. |
| `feature` | 3 | has the kind `feature` or a title that starts with `feat` or `feature`, and changes anything outside `docs/` | A test added or changed under `tests:`, or `No test: <why>`. And `Tried: <what you did in the running app, and what you saw>`, or `Not tried: <why>`. |
| `spec` | 4 | adds a spec or takes one out of draft, or gives another page in `docs/` a spec's status line | [A run of the grilling skill](#grilled-specs) that named the spec, or `No grilling run: <where it ran, or why not>`. |
| `docs` | 5 | changes anything outside `docs/` | A change to `docs/hot.md`, and for a feature to `docs/product.md` or a spec, or `Docs unchanged: <why>`. And `Decided in chat: nothing`, or `Decided in chat: <what, and the page that has it>` with that page changed. |
| `session` | 5 | is a further task in a [session that already merged one](#one-task-per-session) | `Same session: <why>`. |
| `conflicts` | 1 | adds git's conflict marks, such as `<<<<<<< HEAD`, to any file | Them settled, or `Conflict marks kept: <why>`. |
| `doubled` | 1 | leaves two list lines in `docs/hot.md` that begin with the same link or the same 30 characters, where `main` has one | One line that is true now. |
| `guards` | 2 | changes a guard, deletes a test file, ends with fewer tests, or switches off a test or a lint rule | `Guards changed: <why>`. |

### Grilled specs

Before anything is built on a spec, the `grilling` skill argues with it. A spec can say that this happened when it didn't, so the `spec` rule looks for a run of the skill. [The hooks that count skills](#istack-parts) also note which files under `docs/specs/` a run of `grilling` or `grill-me` named, so call the skill with the path: `/grilling docs/specs/cart.md`.

- A spec needs a run when it is new, or was still `draft` on the base branch.
- A draft can be merged without one while the pull request changes only `docs/`.
- A spec that was past `draft` on the base branch is left alone, also when it moves. Moved and more than a quarter different, it counts as a new one.
- A page elsewhere in `docs/` that newly says `Status: draft`, `grilled` or `building` has to move to `docs/specs/`.

The rule sees that the skill ran and on which spec, not how good the questions were. It says nothing about a change that has no spec.

A run counts for the project whose spec it named, also when the session was started somewhere else. Runs are counted on one machine, and one from before v0.7.0 didn't note its spec. For those, and for a run in the cloud, write where or when it was: `No grilling run: a cloud session, 10 Jan 2027`.

## What `istack docs` checks

A page is a Markdown file under `docs/` or `.claude/skills/`, or `CLAUDE.md`, or `README.md`.

- A link to a file or a heading that doesn't exist.
- A file path in backticks, such as `` `docs/hot.md` ``, or a file imported with `@`, that doesn't exist.
- A page under `docs/` that no index links to. An index is `docs/README.md` or the `README.md` of a folder under `docs/`. A spec must be linked from `docs/product.md`.
- A feature whose status in `docs/product.md` disagrees with the `Status:` line of its spec.
- At level 5, a feature in `docs/product.md` that `docs/roadmap.md` doesn't name in the same words. When its row says more than the name, the name is the part in bold or the text of the link.
- A decision record whose status disagrees with the index in `docs/adr/README.md`, or two records with one number.
- A decision log entry without a date.
- A page in `docs/research/` or `docs/platforms/` without a `Checked:` date. After 180 days the date is a warning.
- A `CLAUDE.md` over 10,000 characters, or a `docs/hot.md` over 4,000 characters or more than 14 days behind the newest commit.
- A `{{BLANK}}` left from the template after setup.

A `CLAUDE.md` over 9,700 characters or a `docs/hot.md` over 3,000 is a warning, so there is time to make room. So are two lines in `docs/hot.md` that begin alike, which git leaves when two branches changed one line, and git's conflict marks left in a page.

Problems fail the check. Warnings don't, because time passing must not block an unrelated change.

## What `istack doctor` checks

- `.githooks/pre-push` refuses a push to `main` and a push that deletes it, and lets a push to a branch named `main-menu` through. The hook decides in plain `sh`, so it refuses on a machine without `istack` too.
- At level 2, `.githooks/pre-commit` refuses a commit with a secret key or a `.env` file, and lets an ordinary line through. The template's hook knows the keys of more than 100 services, private keys and database addresses with a password in them, and random values whose name says `secret`, `token`, `password` or `key`. It reads text and binary files. It must print `Refused` when it does. A step of your own goes above the formatting at the end of the hook, with `|| exit 1`.
- `core.hooksPath` is `.githooks`, so git runs those hooks.
- A `SessionStart` hook in `.claude/settings.json` sets `core.hooksPath`, so a fresh clone gets the hooks in its first session.
- At level 3, when `harness/checks` has a `format:` line, `.githooks/pre-commit` formats what is staged. The `istack` on the `PATH` has to know `istack format-staged`.
- At level 3, `.claude/settings.json` runs `istack skill-used` on `PostToolUse` (matcher `Skill`) and on `UserPromptExpansion`.
- At level 5, `.claude/settings.json` runs `istack one-task` on `UserPromptSubmit`.
- The deny list in `.claude/settings.json` holds these ten rules, word for word:

```
Bash(git * --no-verify*)
Bash(git push --force*)
Bash(git push * --force*)
Bash(git push -f*)
Bash(git push * -f*)
Bash(git push * main)
Bash(git push * main *)
Bash(git push *:main*)
Bash(rm -rf *)
Bash(rm -fr *)
```

- At level 2 it also holds these three, so a merge goes through `istack merge`:

```
Bash(gh pr merge*)
Bash(gh api *pulls/*/merge*)
Bash(gh api *mergePullRequest*)
```

The template's list has more than `istack doctor` asks for: the short forms `git commit -n` and `git commit -qn`, a force push written `git push origin +branch`, the rules for `-n` and a force push once more for a command that starts with an option of git itself, such as `git -C ../app commit -n`, and a command that switches the hooks off with `-c core.hooksPath=`.

It also warns, without failing, when your own skills folder (`~/.claude/skills`) has a different skill with the name of one of the project's. Claude Code uses yours then.

## The event log

`istack` keeps a log of what it checked on this machine, for a menu bar status, a notification or a report to read. It is one file for every project: `~/.local/state/istack/events.jsonl`, or `$XDG_STATE_HOME/istack/events.jsonl`, or the file `ISTACK_EVENTS` names with its full path.

Each line is one JSON object:

```json
{"time":"2027-01-10T14:30:05Z","run":"mk3x9f2a-4711","project":"/Users/you/my-app","command":"check","check":"lint","result":"fail","reason":"exit status 1"}
```

| Field | Holds |
|---|---|
| `time` | When the check ended, in UTC. |
| `run` | The same on every line of one run. An `istack docs` that `istack check` starts writes under the check's run. |
| `project` | The root of the checkout. A worktree has its own. |
| `command` | The command that wrote the line: `check`, `merge`, `docs`, `doctor` or `record`. |
| `check` | The check's name in `harness/checks`, or the name of a pull request rule. On a `merge`, `docs` or `doctor` line, the command again. On a `record` line, what the hook guards, such as `push`. Missing on the line that closes a run. |
| `result` | `pass` or `fail`. |
| `reason` | On a `fail` line, why. |

- `istack check` writes a line for each check it ran, passed or failed. It closes the run with a line that has no `check`: the result of the whole run. A run that Ctrl-C or an error stopped has no such line. The newest closing line of a project is its status.
- `istack merge` writes a `pass` line for a merge and a `fail` line for a refusal, with the reason.
- `istack docs` and `istack doctor` write a `fail` line for each problem, with the problem as the reason, and one `pass` line when they find none.
- The pre-push hook writes a `fail` line, through `istack record`, for each push to `main` it refuses.
- Lines are only added. Past 1 MiB the file becomes `events.jsonl.1` and a new one starts. `events.jsonl.lock` beside it keeps two runs from doing that at once.
- The log holds verdicts and findings, never a command's output. Only you can read it.

A reader should skip fields it doesn't know, because later versions may add some.

Uses of parts and skills, which `istack parts` shows, have a file of their own, `uses.jsonl` in the same folder. Checks fill the event log in a few days, and then when something was last used would be lost. A line holds the time, the project and the part:

```json
{"time":"2027-01-10T14:30:05Z","project":"/Users/you/my-app","part":"pstack:deslop"}
```

A run of `grilling` or `grill-me` also holds the specs it named, as `"specs":["docs/specs/cart.md"]`. Nothing else of what a skill was asked is kept.

`project` is the main checkout of the repository, so what a worktree used counts for its project and stays after the worktree is deleted. The file is locked, rotated and private the way the event log is.

## Updates never fail a passing project

`harness/checks` starts with a level, such as `istack: 2`. A rule that could fail a project that passes today ships as a new level, and a project moves to it when it updates its files. A newer `istack` keeps every older level as it was, so one binary serves every project on the machine. The exceptions are the `conflicts` and `doubled` rules, which hold at every level: a merge that left both sides standing isn't finished. A project written for a level this binary doesn't know gets a message to update, and nothing runs.

| Level | Adds |
|---|---|
| 1 | The checks, the docs lint, the deny list, the pre-push hook and the `screens` rule. |
| 2 | The `review`, `fix` and `guards` rules, `tests:`, the pre-commit hook, three deny rules for merges, checks that can skip, and short output. |
| 3 | The `kind` and `feature` rules, `fix` by kind as well as by title, and two more guards in `istack doctor`: formatting at commit and the hooks that count skills. |
| 4 | The `spec` rule. |
| 5 | The `docs` and `session` rules, a guard in `istack doctor` for the `istack one-task` hook, and a roadmap that names every feature. |

`istack update` brings a project the files a new level needs. Write the new level in `harness/checks` afterwards. From level 1, add a `tests:` line and a `guards:` line for the linter's settings too. Then run `istack doctor`: it names what is still missing.

## Where the rules come from

[docs/research.md](docs/research.md) lists what Google, Stripe, OpenAI, Spotify and other teams published about their own harnesses, and what istack took from each.

## Why Go

A skill is an instruction, and Claude can skip an instruction. So the checks are a real program that says no before a merge. Go builds it as one static file per platform: it works for a project in any language, needs nothing else installed, and behaves the same on every machine. The module has no dependencies, so `istack` is all there is to read.

## Develop

```sh
go test -race -timeout 20m ./...
golangci-lint run
shellcheck install.sh internal/cli/testdata/pre-push internal/cli/testdata/pre-commit
```

These are in `harness/checks`, so `istack merge <n>` runs them on your machine before a merge. They need `golangci-lint` and `shellcheck` there. GitHub runs no tests.

The tests make their own git repositories in temporary folders and need `git` on the `PATH`.

A release is a tag on a commit that passed `istack check`: `git tag v0.3.0 && git push origin v0.3.0`. Before it, put the newest commit of the template's `main` in `templateCommit` in `internal/update/files.go`. The workflow refuses a release that carries an older one. The [release workflow](.github/workflows/release.yml) builds, attests and publishes it.

## License

[MIT](LICENSE)
