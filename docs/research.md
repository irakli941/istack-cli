# How other teams run their harness

What teams that write code with agents at scale have published, and what istack took from each. Checked: 2026-12-22.

| Who | What they do | In istack |
|---|---|---|
| [Google, BugFixAgent](https://cloud.google.com/blog/topics/systems/bugfixagent-uses-gemini-to-automate-patch-remediation-at-scale) | The test of a fix must fail when the fix is taken out. A test that passes both ways is rejected. | `istack prove` and the `fix` rule |
| [Google, BugFixAgent](https://cloud.google.com/blog/topics/systems/bugfixagent-uses-gemini-to-automate-patch-remediation-at-scale) | One prompt with every lesson got too long to help. Rules now load by folder. | The template keeps `CLAUDE.md` to a page, and `istack docs` fails it past 10,000 characters |
| [Stripe, Minions](https://stripe.dev/blog/minions-stripes-one-shot-end-to-end-coding-agents-part-2) | The fixed steps of a run are code, and the agent does the rest. At most two rounds of CI. | `istack merge` is code. The template stops after two rounds of review fixes |
| [Shopify, Under the River](https://shopify.engineering/under-the-river) | A merge queue carries every change into one shared repository. | `istack merge` goes one at a time, always on the newest `main` |
| [Spotify, Honk](https://engineering.atspotify.com/2025/12/feedback-loops-background-coding-agents-part-3) | A check that passes says one line. A check that fails says only what matters. | Short output at level 2 |
| [Spotify, Honk](https://engineering.atspotify.com/2025/12/feedback-loops-background-coding-agents-part-3) | A second look catches agents that switch off a flaky test or drift from the task. | The `guards` rule |
| [Cloudflare](https://blog.cloudflare.com/ai-code-review) | Serious review findings block a merge. Suggestions don't. | The `review` rule: a finding can be fixed, written down for later, or dismissed with a reason |
| [Anthropic, harness design](https://www.anthropic.com/engineering/harness-design-long-running-apps) | An agent grades its own work too kindly, so a separate one judges it. | The `review` rule |
| [Anthropic, long-running agents](https://www.anthropic.com/engineering/effective-harnesses-for-long-running-agents) | An agent may not remove or edit a test to get it to pass. | The `guards` rule |
| [OpenAI](https://openai.com/index/harness-engineering) | About 100 lines of instructions, lint messages that carry the fix, checks that docs are fresh. | Every refusal says what to do. `istack docs` |
| [Copier](https://copier.readthedocs.io/en/latest/updating/) and [cruft](https://github.com/cruft/cruft), tools that keep projects in step with a template | The project records which version of the template it has. An update applies what changed since, and marks the lines both sides changed. | `istack update` and `harness/version` |

## Left out

- **A second paid agent that reviews every change.** `/code-review` in Claude Code does it when asked, and the `review` rule makes sure it was asked.
- **Checks after every answer Claude gives.** They slow every step, and [Cursor](https://cursor.com/blog/continually-improving-agent-harness) took guardrails like that out as models got better. The merge is where it counts. The [save reminder](../README.md#the-save-reminder) looks each time Claude stops, but runs no checks.
- **Statuses sent to GitHub.** The proof in the pull request says the same, and works without GitHub Actions.
- **A limit on the size of a pull request.** Small ones are easier to review, but no number fits every project.
- **Updates that install themselves.** Someone may want to stay on an older version, and a new rule should arrive in a pull request that someone started.
