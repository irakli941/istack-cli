package config_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/irakli941/istack-cli/internal/config"
)

func TestParse(t *testing.T) {
	cfg, err := config.Parse(strings.NewReader(`# What runs before a merge.
istack: 1

check docs: istack docs
  check lint:   npm run lint:strict  
check unit tests: go test ./...
format: gofmt -w
screens: app/routes
screens: app/components
tests: *_test.go
tests: e2e
guards: .golangci.yml
after app.toml: npm run deploy: production
`))
	if err != nil {
		t.Fatal(err)
	}
	want := config.Config{
		Level: 1,
		Checks: []config.Check{
			{Name: "docs", Command: "istack docs"},
			{Name: "lint", Command: "npm run lint:strict"},
			{Name: "unit tests", Command: "go test ./..."},
		},
		Format:  "gofmt -w",
		Screens: []string{"app/routes", "app/components"},
		Tests:   []string{"*_test.go", "e2e"},
		Guards:  []string{".golangci.yml"},
		After:   []config.After{{Path: "app.toml", Step: "npm run deploy: production"}},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
	if !cfg.Has("lint") || cfg.Has("test") {
		t.Errorf("Has: lint %v, test %v; want true, false", cfg.Has("lint"), cfg.Has("test"))
	}
}

func TestParseRefuses(t *testing.T) {
	cases := []struct {
		name, file, want string
	}{
		{"a line that is none of the four kinds", "istack: 1\nnonsense\n", "line 2: expected"},
		{"a check without a command", "istack: 1\ncheck lint:\n", "line 2: expected"},
		{"a check without a name", "istack: 1\ncheck: true\n", "line 2: expected"},
		{"a step without its file", "istack: 1\nafter: npm run deploy\n", "line 2: expected"},
		{"a word that only starts like check", "istack: 1\nchecks lint: true\n", "line 2: expected"},
		{"the same check twice", "istack: 1\ncheck lint: a\ncheck lint: b\n", `line 3: a second check named "lint"`},
		{"always without trunk", "istack: 2\ntests: a\nalways: a\n", `no "trunk: <hours>"`},
		{"trunk without always", "istack: 2\ntests: a\ntrunk: 12\n", `no "always: <path>" line`},
		{"trunk at level 1", "istack: 1\ntrunk: 12\nalways: a\n", `needs "istack: 2"`},
		{"trunk without a number", "istack: 2\ntests: a\ntrunk: on\n", `"trunk: on" is not a number of hours`},
		{"trunk for more than a week", "istack: 2\ntests: a\ntrunk: 200\n", `"trunk: 200" is not a number of hours`},
		{"trunk twice", "istack: 2\ntests: a\ntrunk: 1\ntrunk: 2\n", `a second "trunk:" line`},
		{"two formatters", "istack: 1\nformat: a\nformat: b\n", `line 3: a second "format:" line`},
		{"no level", "check lint: true\n", `has no "istack: <level>" line`},
		{"two levels", "istack: 1\nistack: 1\n", `line 2: a second "istack:" line`},
		{"a level that is not a number", "istack: one\n", `line 1: "istack: one" is not a level`},
		{"level zero", "istack: 0\n", "is not a level"},
		{"a level newer than this build", "istack: 6\n", "needs istack level 6 and this istack knows up to 5"},
		{"level 2 without the test files", "istack: 2\n", `has no "tests: <path>" line`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := config.Parse(strings.NewReader(c.file))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got error %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestBlanks(t *testing.T) {
	got := config.Blanks("run {{LINT_COMMAND}} then {{TEST_COMMAND}}, not {{lower}} or {single}")
	if len(got) != 2 || got[0] != "{{LINT_COMMAND}}" || got[1] != "{{TEST_COMMAND}}" {
		t.Errorf("got %q", got)
	}
}
