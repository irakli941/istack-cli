package prove

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// result is how one test ended.
type result struct {
	name   string
	key    string // tells two tests with the same name apart
	passed bool
	why    string // what a failed test said, without its stack
	own    bool   // it failed on a check of its own, not on an error on the way there
}

// report is what a test runner says of one run.
type report struct {
	results []result // the tests that ran; a skipped one didn't
	broken  string   // why a file of tests never started
}

// runner is a test runner whose report istack can read.
type runner struct {
	name string
	call *regexp.Regexp
	// option makes the runner write its report to file.
	option func(file string) string
	// read reads the report from file, or from what the command printed.
	read func(file, printed []byte) (*report, error)
	// last is set when the option goes at the end of the command, which then holds nothing else.
	last bool
}

var runners = []runner{
	{name: "go test", call: regexp.MustCompile(`(?:^|[\s/;&|(])go test\b`), option: func(string) string { return "-json" }, read: readGo},
	{name: "vitest", call: regexp.MustCompile(`(?:^|[\s/])vitest(?:\.mjs)?(?:\s|$)`), option: vitestOption, read: readJest, last: true},
	{name: "jest", call: regexp.MustCompile(`(?:^|[\s/])jest(?:\.js)?(?:\s|$)`), option: jestOption, read: readJest, last: true},
	{name: "pytest", call: regexp.MustCompile(`(?:^|[\s/;&|(])(?:pytest|py\.test)\b`), option: pytestOption, read: readPytest},
}

var (
	quoted   = regexp.MustCompile(`'[^']*'|"(?:[^"\\]|\\.)*"|\\.`)
	joined   = regexp.MustCompile("[;&|<>\n`#]|\\$\\(")
	colour   = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	aStack   = regexp.MustCompile(`(?m)^\s+at .*$|^\s*>?\s*\d+ \|.*$`)
	setCheck = regexp.MustCompile(`\bat \S*(?:__VITEST_|__INLINE_SNAPSHOT|assertMatchResult)`)
)

// What a failure says when a name, a file or a table went away with the fix. The test then never
// looked at the bug.
var missing = regexp.MustCompile(`(?i)` + strings.Join([]string{
	`\bis not a function\b`, `\bis not a constructor\b`, `\bis not defined\b`,
	`\bcannot find (?:module|package|name)\b`, `\bmodule ?not ?found`, `\bno module named\b`,
	`\bfailed to (?:resolve import|load url)\b`, `\bdoes not provide an export\b`,
	`\b(?:ImportError|NameError|SyntaxError)\b`, `\bhas no attribute\b`, `\bcannot import name\b`,
	`\bundefined: \w`, `\bno such file or directory\b`, `\bENOENT\b`, `\bcommand not found\b`, `: not found$`,
	`\b(?:relation|column|table|function|type) \S+ (?:of relation \S+ )?does not exist\b`, `\bno such (?:table|column)\b`,
}, "|"))

// readable returns the runner a command starts, or nil when istack can't read its results.
func readable(command string) *runner {
	bare := bare(command)
	for i, r := range runners {
		if r.call.MatchString(bare) && (!r.last || !joined.MatchString(bare)) {
			return &runners[i]
		}
	}
	return nil
}

// bare is the command with its quoted parts blanked out, each letter in its place.
func bare(command string) string {
	return quoted.ReplaceAllStringFunc(command, func(text string) string { return strings.Repeat("_", len(text)) })
}

// asked is the command with the runner's option in it. The option is in the command and not in the
// environment, because a test can start the same runner itself.
func (r runner) asked(command, file string) string {
	if r.last {
		return command + " " + r.option(file)
	}
	var out strings.Builder
	done := 0
	for _, at := range r.call.FindAllStringIndex(bare(command), -1) {
		out.WriteString(command[done:at[1]] + " " + r.option(file))
		done = at[1]
	}
	return out.String() + command[done:]
}

func vitestOption(file string) string {
	return "--reporter=default --reporter=json --outputFile.json=" + quote(file)
}

func jestOption(file string) string { return "--json --outputFile=" + quote(file) }

func pytestOption(file string) string { return "--junitxml=" + quote(file) }

func quote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'" }

// load reads the report of a run. It returns nil when there is none: the runner stopped early, or
// the option never reached it.
func (r runner) load(file, log string) (*report, error) {
	printed, err := os.ReadFile(log)
	if err != nil {
		return nil, err
	}
	written, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return r.read(written, printed)
}

type goEvent struct{ Action, Package, Test, Output, OutputType string }

// goTest is what one Go test printed.
type goTest struct{ all, failure strings.Builder }

var goLine = regexp.MustCompile(`(?m)^\s+\S+\.go:\d+: `)

// why returns what the test failed with, and whether it crashed. What it logged on the way there
// says nothing about the failure.
func (t *goTest) why() (why string, crashed bool) {
	all := t.all.String()
	for _, crash := range []string{"panic: ", "fatal error: "} {
		if strings.HasPrefix(all, crash) {
			return all, true
		}
		if at := strings.Index(all, "\n"+crash); at >= 0 {
			return all[at+1:], true
		}
	}
	if t.failure.Len() > 0 {
		return strings.TrimSpace(t.failure.String()), false
	}
	// An older Go doesn't mark a failure. It is what the test said last.
	if at := goLine.FindAllStringIndex(all, -1); at != nil {
		all = all[at[len(at)-1][0]:]
	}
	return strings.TrimSpace(all), false
}

func readGo(_, printed []byte) (*report, error) {
	var out *report
	tests := map[string]*goTest{}
	var ended []goEvent
	var builds strings.Builder
	for line := range bytes.Lines(printed) {
		var e goEvent
		if json.Unmarshal(line, &e) != nil || e.Action == "" {
			continue // Not every line comes from go test.
		}
		out = &report{}
		key := e.Package + " " + e.Test
		if tests[key] == nil {
			tests[key] = &goTest{}
		}
		said := strings.TrimSpace(e.Output)
		switch {
		case e.Action == "build-output":
			builds.WriteString(e.Output)
		case e.Test == "":
		case e.Action == "output" && !strings.HasPrefix(said, "=== ") && !strings.HasPrefix(said, "--- "):
			tests[key].all.WriteString(e.Output)
			if strings.HasPrefix(e.OutputType, "error") {
				tests[key].failure.WriteString(e.Output)
			}
		case e.Action == "pass", e.Action == "fail":
			ended = append(ended, e)
		}
	}
	if out == nil {
		return nil, nil
	}
	for _, e := range ended {
		key := e.Package + " " + e.Test
		why, crashed := tests[key].why()
		out.results = append(out.results, result{name: e.Test, key: key, passed: e.Action == "pass", why: why, own: !crashed})
	}
	out.results = leaves(out.results)
	out.broken = strings.TrimSpace(builds.String())
	return out, nil
}

// leaves drops each Go test with a subtest that failed. It fails because of that one, whatever it
// printed itself.
func leaves(results []result) []result {
	return slices.DeleteFunc(slices.Clone(results), func(r result) bool {
		return !r.passed && slices.ContainsFunc(results, func(other result) bool {
			return !other.passed && strings.HasPrefix(other.key, r.key+"/")
		})
	})
}

// readJest reads the JSON of jest, which vitest writes too.
func readJest(file, _ []byte) (*report, error) {
	out := &report{}
	if len(file) == 0 {
		return nil, nil
	}
	var said struct {
		Files []struct {
			Name    string `json:"name"`
			Message string `json:"message"`
			Tests   []struct {
				Name     string   `json:"fullName"`
				Status   string   `json:"status"`
				Messages []string `json:"failureMessages"`
			} `json:"assertionResults"`
		} `json:"testResults"`
	}
	if err := json.Unmarshal(file, &said); err != nil {
		return nil, err
	}
	for _, f := range said.Files {
		if len(f.Tests) == 0 && out.broken == "" {
			out.broken = plain(f.Message)
		}
		for _, t := range f.Tests {
			if t.Status != "passed" && t.Status != "failed" {
				continue
			}
			r := result{name: t.Name, key: filepath.Base(f.Name) + " " + t.Name, passed: t.Status == "passed"}
			// A test can fail more than once, such as in its body and then in its clean-up.
			for i, message := range t.Messages {
				if own := ownCheck(message); own || i == 0 {
					r.why, r.own = plain(message), own
				}
				if r.own {
					break
				}
			}
			out.results = append(out.results, r)
		}
	}
	return out, nil
}

var (
	assertion = regexp.MustCompile(`^(?:AssertionError\b|Error: expect\(|expect\(|assert[.(])`)
	property  = regexp.MustCompile(`^(?:Error: )?Property failed after \d+ tests`)
	cause     = regexp.MustCompile(`(?m)^Got (.*)`)
	returned  = regexp.MustCompile(`(?i)^error: Property failed by returning false`)
)

// ownCheck reports whether a JavaScript failure comes from a check: an assertion, a snapshot, or
// a property whose own check failed.
func ownCheck(message string) bool {
	message = strings.TrimSpace(colour.ReplaceAllString(message, ""))
	if property.MatchString(message) {
		got := firstGroup(cause, message)
		return assertion.MatchString(got) || returned.MatchString(got)
	}
	// vitest throws a plain Error for a snapshot, "expect.poll", "rejects" and "resolves".
	first := ""
	if at := strings.Index(message, "\n    at "); at >= 0 {
		first, _, _ = strings.Cut(message[at+1:], "\n")
	}
	return assertion.MatchString(message) || strings.HasPrefix(message, "Error: ") && setCheck.MatchString(first)
}

// hidden reports whether a property test kept the reason of its failure to itself.
func hidden(why string) bool {
	return property.MatchString(why) && firstGroup(cause, why) == ""
}

func firstGroup(pattern *regexp.Regexp, text string) string {
	if m := pattern.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

// plain is a failure without colours, stack and quoted source.
func plain(message string) string {
	message = colour.ReplaceAllString(message, "")
	if at := aStack.FindStringIndex(message); at != nil {
		message = message[:at[0]]
	}
	return strings.TrimSpace(message)
}

func readPytest(file, _ []byte) (*report, error) {
	out := &report{}
	if len(file) == 0 {
		return nil, nil
	}
	type problem struct {
		Message string `xml:"message,attr"`
		Text    string `xml:",chardata"`
	}
	type testCase struct {
		Class   string    `xml:"classname,attr"`
		Name    string    `xml:"name,attr"`
		Failure *problem  `xml:"failure"`
		Error   *problem  `xml:"error"`
		Skipped *struct{} `xml:"skipped"`
	}
	var said struct {
		Cases []testCase `xml:"testsuite>testcase"`
	}
	if err := xml.Unmarshal(file, &said); err != nil {
		return nil, err
	}
	for _, c := range said.Cases {
		r := result{name: c.Name, key: c.Class + " " + c.Name}
		switch {
		case c.Skipped != nil:
			continue
		case c.Error != nil:
			// A file that can't be imported, or a fixture that fails: the test itself never ran.
			if out.broken == "" {
				out.broken = strings.TrimSpace(c.Error.Message + "\n" + c.Error.Text)
			}
			continue
		case c.Failure != nil:
			r.why = strings.TrimSpace(c.Failure.Message)
			r.own = pythonCheck.MatchString(r.why) && !strings.HasPrefix(r.why, "Failed: Timeout")
		default:
			r.passed = true
		}
		out.results = append(out.results, r)
	}
	return out, nil
}

var pythonCheck = regexp.MustCompile(`^(?:AssertionError\b|assert\b|Failed: )`)
