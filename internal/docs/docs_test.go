package docs_test

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	"github.com/irakli941/istack-cli/internal/docs"
)

var today = time.Date(2026, time.March, 10, 12, 0, 0, 0, time.UTC)

// project is a small, correct project. Each case breaks one thing in a copy of it.
type project map[string]string

func correct() project {
	return project{
		"CLAUDE.md":               "@docs/hot.md\nSee `harness/checks` and `ui/later.txt`.\n",
		"harness/checks":          "istack: 1\ncheck lint: true\ncheck test: true\nscreens: ui\n",
		"ui/later.txt":            "x\n",
		"docs/README.md":          "# Index\n[p](product.md) [d](decisions.md) [h](hot.md) [a](adr/README.md) [s](specs/README.md) [r](research/README.md) [o](decisions/1.md)\n",
		"docs/hot.md":             "# Now\nUpdated: 10 Mar 2026\n",
		"docs/product.md":         "# Product\n## Features\n| F | S | L |\n|---|---|---|\n| [Mail](specs/mail.md) | on | 2 Jan 2026, by hand |\n| Later | planned | no |\n",
		"docs/specs/README.md":    "# Specs\n",
		"docs/specs/mail.md":      "# Mail\nStatus: tested live (2 Jan 2026, by hand)\nWill add `ui/new.txt`.\n",
		"docs/decisions.md":       "# Decisions\n## A thing (2 Jan 2026)\n",
		"docs/decisions/1.md":     "# Decisions\n## A thing (2 Jan 2026)\n",
		"docs/adr/README.md":      "# ADRs\n## Index\n| # | D | S |\n|---|---|---|\n| [0001](0001-a.md) | A | Accepted |\n",
		"docs/adr/0001-a.md":      "# 0001. A\n\n## Status\nAccepted, 2 Jan 2026.\n",
		"docs/research/README.md": "# Research\n[t](topic.md#the-é-part-1)\n",
		"docs/research/topic.md":  "# Topic\nChecked: 10 Mar 2026\n## The É part\n## The É part\n",
	}
}

func (p project) add(file, text string) { p[file] += text }

func (p project) replace(file, old, with string) {
	if !strings.Contains(p[file], old) {
		panic(file + " has no " + old)
	}
	p[file] = strings.Replace(p[file], old, with, 1)
}

// padTo grows a file to a number of characters, with a letter that takes two bytes.
func (p project) padTo(file string, characters int) {
	p[file] += strings.Repeat("é", characters-utf8.RuneCountInString(p[file]))
}

func lint(t *testing.T, p project, newestCommit time.Time) docs.Report {
	t.Helper()
	fsys := fstest.MapFS{}
	for file, text := range p {
		fsys[file] = &fstest.MapFile{Data: []byte(text)}
	}
	report, err := docs.Lint(fsys, slices.Sorted(maps.Keys(p)), newestCommit, today)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCorrectProject(t *testing.T) {
	report := lint(t, correct(), today)
	var out bytes.Buffer
	report.Write(&out)
	if got, want := out.String(), "12 pages, 0 problems, 0 warnings\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestProblems(t *testing.T) {
	cases := []struct {
		name   string
		change func(project)
		want   []string // one piece of each problem, in order; no others are allowed
	}{
		{
			"a broken link", func(p project) { p.add("docs/hot.md", "[x](gone.md)\n") },
			[]string{"docs/hot.md: links to gone.md, which doesn't exist"},
		},
		{
			"a link to a heading the page doesn't have", func(p project) { p.add("docs/research/README.md", "[x](topic.md#nope)\n") },
			[]string{"docs/research/README.md: links to topic.md#nope, but that page has no such heading"},
		},
		{
			"a link to a heading of its own page", func(p project) { p.add("docs/hot.md", "[x](#now) [y](#then)\n") },
			[]string{"docs/hot.md: links to #then, but that page has no such heading"},
		},
		{
			"a named file that is gone", func(p project) { p.add("CLAUDE.md", "`ui/gone.txt`\n") },
			[]string{"CLAUDE.md: names ui/gone.txt, which doesn't exist"},
		},
		{
			"a missing import", func(p project) { p.add("CLAUDE.md", "@docs/gone.md\n") },
			[]string{"CLAUDE.md: imports docs/gone.md, which doesn't exist"},
		},
		{
			"an orphan page", func(p project) { p["docs/lost.md"] = "# Lost\n" },
			[]string{"docs/lost.md: is an orphan: add a row in docs/README.md"},
		},
		{
			"an index only its own links point at", func(p project) { p["docs/lost/README.md"] = "# Lost\n[top](#lost) [same](README.md)\n" },
			[]string{"docs/lost/README.md: is an orphan"},
		},
		{"a page linked from a page that is no index", func(p project) {
			p["docs/lost.md"] = "# Lost\n"
			p.add("docs/hot.md", "[lost](lost.md)\n")
		}, []string{"docs/lost.md: is an orphan"}},
		{"an orphan spec", func(p project) {
			p["docs/specs/lost.md"] = "# Lost\nStatus: draft\n"
			p.add("docs/specs/README.md", "[lost](lost.md)\n")
		}, []string{"docs/specs/lost.md: is an orphan: link it from its feature's row in docs/product.md"}},
		{
			"product ahead of its spec", func(p project) { p["docs/specs/mail.md"] = "# M\nStatus: building (branch x)\n" },
			[]string{
				"docs/product.md, Mail: says on, but docs/specs/mail.md says building",
				"docs/product.md, Mail: says tested live: 2 Jan 2026, by hand, but docs/specs/mail.md says building",
			},
		},
		{
			"product behind its spec", func(p project) { p.replace("docs/product.md", "| on | 2 Jan 2026, by hand", "| planned | no") },
			[]string{
				"docs/product.md, Mail: says planned, but docs/specs/mail.md says tested live",
				"docs/product.md, Mail: says tested live: no, but docs/specs/mail.md says tested live",
			},
		},
		{
			"live in one page only", func(p project) { p["docs/specs/mail.md"] = "# M\nStatus: built (PR 1)\n" },
			[]string{"docs/product.md, Mail: says tested live: 2 Jan 2026, by hand, but docs/specs/mail.md says built"},
		},
		{
			"tested live without a date", func(p project) { p.replace("docs/product.md", "2 Jan 2026, by hand", "yes") },
			[]string{`docs/product.md, Mail: "tested live" needs "no", or the date and how`},
		},
		{
			"tested live on a day that doesn't exist", func(p project) { p.replace("docs/product.md", "2 Jan 2026, by hand", "31 Feb 2026, by hand") },
			[]string{`docs/product.md, Mail: "tested live" needs "no", or the date and how`},
		},
		{
			"an unknown status word", func(p project) { p.replace("docs/product.md", "| planned", "| works") },
			[]string{`docs/product.md, Later: status is "works"; use planned, built or on`},
		},
		{
			"a built feature without a spec", func(p project) { p.replace("docs/product.md", "| Later | planned", "| Later | built") },
			[]string{"docs/product.md, Later: is built without a link to its spec"},
		},
		{
			"a spec without a status", func(p project) { p["docs/specs/mail.md"] = "# Mail\n" },
			[]string{`docs/specs/mail.md: needs a line "Status: draft | grilled | building | built | tested live"`},
		},
		{
			"an ADR its index disagrees with", func(p project) {
				p.replace("docs/adr/0001-a.md", "Accepted, 2 Jan 2026.", "Replaced by 0002, 3 Jan 2026.")
			},
			[]string{`docs/adr/0001-a.md: says "Replaced by 0002", but the ADR index says "Accepted"`},
		},
		{
			"an ADR without a status", func(p project) { p["docs/adr/0001-a.md"] = "# 0001. A\n" },
			[]string{`docs/adr/0001-a.md: says "nothing", but the ADR index says "Accepted"`},
		},
		{"two ADRs with one number", func(p project) {
			p["docs/adr/0001-b.md"] = p["docs/adr/0001-a.md"]
			p.add("docs/adr/README.md", "[b](0001-b.md)\n")
		}, []string{"docs/adr/0001-b.md: has the same number as docs/adr/0001-a.md"}},
		{
			"an undated decision", func(p project) { p.add("docs/decisions.md", "## No date\n") },
			[]string{`docs/decisions.md: "No date" has no date; write "## Title (10 Jan 2027)"`},
		},
		{
			"an undated decision in a folded file", func(p project) { p.add("docs/decisions/1.md", "## No date\n") },
			[]string{`docs/decisions/1.md: "No date" has no date`},
		},
		{
			"research without a date", func(p project) { p.replace("docs/research/topic.md", "Checked: 10 Mar 2026\n", "") },
			[]string{`docs/research/topic.md: needs a line "Checked: 10 Jan 2027"`},
		},
		{
			"a hot.md without a date", func(p project) { p["docs/hot.md"] = "# Now\n" },
			[]string{`docs/hot.md: needs a line "Updated: 10 Jan 2027"`},
		},
		{"no hot.md", func(p project) {
			delete(p, "docs/hot.md")
			p.replace("docs/README.md", " [h](hot.md)", "")
			p.replace("CLAUDE.md", "@docs/hot.md\n", "")
		}, []string{"docs/hot.md: is missing; every session starts from it"}},
		{
			"a hot.md one character too long", func(p project) { p.padTo("docs/hot.md", 4001) },
			[]string{"docs/hot.md: is 4001 characters, over 4000"},
		},
		{
			"a CLAUDE.md one character too long", func(p project) { p.padTo("CLAUDE.md", 10001) },
			[]string{"CLAUDE.md: is 10001 characters, over 10000"},
		},
		{
			"a blank left after setup", func(p project) { p["harness/checks"] = "istack: 1\ncheck lint: true\ncheck test: {{TEST_COMMAND}}\n" },
			[]string{"harness/checks: still has the blank {{TEST_COMMAND}}"},
		},
		{
			"a blank left in a page", func(p project) { p.add("docs/hot.md", "Built with {{STACK}}.\n") },
			[]string{"docs/hot.md: still has the blank {{STACK}}"},
		},
		{
			"a fence that never closes hides only what follows it", func(p project) { p.add("docs/hot.md", "[a](gone.md)\n```\n[b](gone-too.md)\n") },
			[]string{"docs/hot.md: links to gone.md"},
		},
		{
			"a fence closed by a shorter run stays open", func(p project) { p.add("docs/hot.md", "````\n```\n[a](in.md)\n````\n[b](out.md)\n") },
			[]string{"docs/hot.md: links to out.md"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := correct()
			c.change(p)
			report := lint(t, p, today)
			if len(report.Warnings) != 0 {
				t.Errorf("warnings: %v", report.Warnings)
			}
			got := make([]string, len(report.Problems))
			for i, f := range report.Problems {
				got[i] = f.Where + ": " + f.Message
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %d problems, want %d:\n%s", len(got), len(c.want), strings.Join(got, "\n"))
			}
			for i, want := range c.want {
				if !strings.Contains(got[i], want) {
					t.Errorf("problem %d is %q, want it to hold %q", i+1, got[i], want)
				}
			}
		})
	}
}

func TestNoProblem(t *testing.T) {
	cases := []struct {
		name   string
		change func(project)
	}{
		{"a path in a folder the project doesn't have is an example", func(p project) { p.add("CLAUDE.md", "`other/gone.txt`\n") }},
		{"a link in a code block", func(p project) { p.add("docs/hot.md", "```\n[x](gone.md)\n```\n") }},
		{"a link in a code block fenced with tildes", func(p project) { p.add("docs/hot.md", "~~~md\n[x](gone.md)\n~~~\n") }},
		{"a link in an indented code block with a language", func(p project) { p.add("docs/hot.md", "1. Step:\n   ```sh\n   [x](gone.md)\n   ```\n") }},
		{"a link in inline code", func(p project) { p.add("docs/hot.md", "Write `[x](gone.md)`.\n") }},
		{"three backticks used as inline code open no block", func(p project) { p.add("docs/hot.md", "```not a fence``` and `ui/later.txt`\n") }},
		{"a link to another site", func(p project) { p.add("docs/hot.md", "[a](https://example.com/gone.md) [b](mailto:a@example.com)\n") }},
		{"a link from the root of the repository", func(p project) { p.add("docs/hot.md", "[a](/docs/product.md) [b](/ui/later.txt)\n") }},
		{"a link to a folder", func(p project) { p.add("docs/hot.md", "[a](adr/) [b](../ui)\n") }},
		{"a heading link into a file that is no page", func(p project) { p.add("docs/hot.md", "[a](../harness/checks#L2)\n") }},
		{"a spec names a file it will add", func(p project) { p.add("docs/specs/mail.md", "And `ui/next.txt`.\n") }},
		{"the log names a file that is gone", func(p project) { p.add("docs/decisions.md", "Deleted `ui/old.txt`.\n") }},
		{"the entry that sums up folded entries", func(p project) { p.add("docs/decisions.md", "## Still in force, from folded entries\n") }},
		{"a blank during setup", func(p project) {
			p[".claude/skills/start-project/SKILL.md"] = "# Start\nFill {{PROJECT_NAME}}.\n"
			p["harness/checks"] = "istack: 1\ncheck lint: {{LINT_COMMAND}}\ncheck test: true\n"
			p["docs/hot.md"] = "# Now\nUpdated: {{DATE}}\n"
		}},
		{"a template row in the features table", func(p project) {
			p[".claude/skills/start-project/SKILL.md"] = "# Start\n"
			p.add("docs/product.md", "| {{FEATURE}} | {{STATUS}} | {{LIVE}} |\n")
		}},
		{"pages as long as they may be", func(p project) {
			p.padTo("docs/hot.md", 3000)
			p.padTo("CLAUDE.md", 9700)
			p.padTo("docs/decisions.md", 40000)
		}},
		{"Windows line ends", func(p project) {
			for file, text := range p {
				p[file] = strings.ReplaceAll(text, "\n", "\r\n")
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := correct()
			c.change(p)
			if report := lint(t, p, today); len(report.Problems)+len(report.Warnings) != 0 {
				t.Errorf("problems %v, warnings %v", report.Problems, report.Warnings)
			}
		})
	}
}

func TestStaleness(t *testing.T) {
	t.Run("research past its date warns and does not fail", func(t *testing.T) {
		p := correct()
		p.replace("docs/research/topic.md", "10 Mar 2026", "2 Jan 2020")
		report := lint(t, p, today)
		if len(report.Problems) != 0 || len(report.Warnings) != 1 {
			t.Fatalf("problems %v, warnings %v", report.Problems, report.Warnings)
		}
		var out bytes.Buffer
		report.Write(&out)
		want := "warning  docs/research/topic.md: checked 2 Jan 2020. Look its facts up again\n12 pages, 0 problems, 1 warnings\n"
		if out.String() != want {
			t.Errorf("got %q, want %q", out.String(), want)
		}
	})
	t.Run("research checked over 180 days ago warns", func(t *testing.T) {
		p := correct()
		p.replace("docs/research/topic.md", "10 Mar 2026", "11 Sep 2025")
		if report := lint(t, p, today); len(report.Warnings) != 1 {
			t.Errorf("warnings %v", report.Warnings)
		}
	})
	t.Run("research checked under 180 days ago is fresh", func(t *testing.T) {
		p := correct()
		p.replace("docs/research/topic.md", "10 Mar 2026", "12 Sep 2025")
		if report := lint(t, p, today); len(report.Warnings) != 0 {
			t.Errorf("warnings %v", report.Warnings)
		}
	})
	twoWeeksOn := time.Date(2026, time.March, 24, 0, 0, 0, 0, time.UTC)
	t.Run("hot.md 14 days behind the newest commit is fine", func(t *testing.T) {
		if report := lint(t, correct(), twoWeeksOn); len(report.Problems) != 0 {
			t.Errorf("problems %v", report.Problems)
		}
	})
	t.Run("hot.md further behind the newest commit fails", func(t *testing.T) {
		report := lint(t, correct(), twoWeeksOn.Add(time.Second))
		if len(report.Problems) != 1 || !strings.Contains(report.Problems[0].Message, "was updated 10 Mar 2026 and work has gone on since") {
			t.Errorf("problems %v", report.Problems)
		}
	})
	t.Run("a repository without commits has no stale hot.md", func(t *testing.T) {
		p := correct()
		p.replace("docs/hot.md", "10 Mar 2026", "2 Jan 2020")
		if report := lint(t, p, time.Time{}); len(report.Problems) != 0 {
			t.Errorf("problems %v", report.Problems)
		}
	})
	t.Run("a log ready to fold warns", func(t *testing.T) {
		p := correct()
		p.padTo("docs/decisions.md", 40001)
		report := lint(t, p, today)
		if len(report.Problems) != 0 || len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0].Message, "40001 characters. Fold the oldest entries") {
			t.Errorf("problems %v, warnings %v", report.Problems, report.Warnings)
		}
	})
}

func TestRoadmapNamesEveryFeature(t *testing.T) {
	at := func(level, features, roadmap string) docs.Report {
		p := correct()
		p.replace("harness/checks", "istack: 1", "istack: "+level+"\ntests: ui")
		p.add("docs/product.md", features)
		p["docs/roadmap.md"] = "# Roadmap\n" + roadmap
		p.add("docs/README.md", "[r](roadmap.md)\n")
		return lint(t, p, today)
	}
	const features = "| Desk · **Rooms and room types:** many at once | planned | no |\n"
	if got := at("5", features, "- **Desk:** Mail; later;\n  rooms and\n  room types\n"); len(got.Problems) != 0 {
		t.Errorf("a complete roadmap: %v", got.Problems)
	}
	got := at("5", features, "Mail, later\n")
	if len(got.Problems) != 1 || !strings.Contains(got.Problems[0].Message, `has the feature "rooms and room types", which docs/roadmap.md doesn't name`) {
		t.Errorf("a missing feature: %v", got.Problems)
	}
	if got := at("5", "| Rooms | planned | no |\n", "Mail, later, bathrooms\n"); len(got.Problems) != 1 {
		t.Errorf("a name inside another word: %v", got.Problems)
	}
	if got := at("4", features, "Mail\n"); len(got.Problems) != 0 {
		t.Errorf("level 4: %v", got.Problems)
	}
}

func TestPagesAlmostFull(t *testing.T) {
	for page, limit := range map[string]int{"CLAUDE.md": 10_000, "docs/hot.md": 4_000} {
		p := correct()
		p.padTo(page, limit)
		got := lint(t, p, today)
		want := fmt.Sprintf("%d characters, and %d is the limit", limit, limit)
		if len(got.Problems) != 0 || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0].Message, want) {
			t.Errorf("%s: %+v", page, got)
		}
	}
}

func TestStatus(t *testing.T) {
	for text, want := range map[string]string{
		"# Cart\nStatus: draft\n":                                "draft",
		"# Cart\r\nStatus: grilled\r\n":                          "grilled",
		"Checked: 1 Jan 2026\n\nStatus: **draft, not ready.**\n": "draft",
		"Status: tested live (1 Jan 2026)\n":                     "tested live",
		"Status: approved\n":                                     "",
		"Status: drafty\n":                                       "",
		"# How\n\n```\nStatus: draft\n```\n":                     "",
		"The page says Status: draft at first.\n":                "",
		"## Status\ndraft\n":                                     "",
	} {
		if got := docs.Status(text); got != want {
			t.Errorf("Status(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestConflictMarks(t *testing.T) {
	const clash = "<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> origin/main\n"
	for _, c := range []struct {
		name, text string
		warnings   int
	}{
		{"a clash left in a page", clash, 1},
		{"one mark left behind", "ours\n>>>>>>> origin/main\n", 1},
		{"a clash shown as an example", "```\n" + clash + "```\n", 0},
		{"an underlined heading", "Heading\n=======\n", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := correct()
			p.add("docs/hot.md", c.text)
			if got := lint(t, p, today); len(got.Problems) != 0 || len(got.Warnings) != c.warnings {
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestDoubledLines(t *testing.T) {
	const line = "Bookings: the data and the API are built. "
	for _, c := range []struct {
		name, text string
		warnings   int
	}{
		{"one line twice, changed", "- " + line + "No screens.\n- " + line + "Screens too.\n", 1},
		{"one step twice, under other numbers", "1. " + line + "\n2. " + line + "More.\n", 1},
		{"one page twice, in other words", "- [Cleaning](https://x.test/cleaning.md), ready.\n- [Cleaning and tasks](https://x.test/cleaning.md): with screens.\n", 1},
		{"two parts of one page", "- [Moving](https://x.test/bills.md#1-moving): built.\n- [Splitting](https://x.test/bills.md#2-splitting): next.\n", 0},
		{"lines about one thing", "- Bookings: the data is built.\n- Bookings: the screens are next.\n", 0},
		{"short lines", "- Bookings\n- Bookings\n", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := correct()
			p.add("docs/hot.md", c.text)
			if got := lint(t, p, today); len(got.Problems) != 0 || len(got.Warnings) != c.warnings {
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestDoubledSince(t *testing.T) {
	const old = "- [Cleaning](cleaning.md), ready.\n- [Cleaning and tasks](cleaning.md): with screens.\n"
	for _, c := range []struct {
		name, text string
		doubled    int
	}{
		{"an old pair", old, 0},
		{"an old pair, reworded", "- [Cleaning](cleaning.md), ready.\n- [All of cleaning](cleaning.md): every screen is built.\n", 0},
		{"a third line", old + "- [Cleaning](cleaning.md): part 3.\n", 1},
		{"another pair", old + "- [Bills](bills.md): 1.\n- [Bills](bills.md): 2.\n", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := docs.Doubled(c.text, old); len(got) != c.doubled {
				t.Errorf("%q", got)
			}
		})
	}
}
