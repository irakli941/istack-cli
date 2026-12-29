package prove

import "testing"

// What the runners really wrote: vitest 5.1.2, jest, pytest.
func TestOwnCheck(t *testing.T) {
	const run = "\n    at file:///app/node_modules/vitest/dist/chunks/run.js:1695:35"
	for message, want := range map[string]bool{
		"AssertionError: expected 2 to be 1 // Object.is equality\n    at /app/a.test.ts:7:27":                                     true,
		"AssertionError [ERR_ASSERTION]: 1 == 2\n    at /app/a.test.ts:10:23":                                                      true,
		"Error: promise resolved \"1\" instead of rejecting\n    at _Assertion.__VITEST_REJECTS__ (file:///x.js:2181:33)":          true,
		"Error: expected 1 to be 2\n    at Proxy.__VITEST_POLL_CHAIN__ (file:///x.js:7405:47)":                                     true,
		"Error: Snapshot `a 1` mismatched\n    at assertMatchResult (file:///x.js:7761:23)":                                        true,
		"Error: expect(received).toBe(expected) // Object.is equality\n\nExpected: 1\nReceived: 2":                                 true,
		"Error: \x1b[2mexpect(\x1b[22m\x1b[31mreceived\x1b[39m).toBe()":                                                            true,
		"assert.equal(received, expected)\n\nExpected value to be equal to:\n  2":                                                  true,
		"Error: Property failed after 3 tests\n{ seed: 1 }\nCounterexample: [5]\nGot AssertionError: expected 5 to be less than 5": true,
		"Error: Property failed after 3 tests\nCounterexample: [5]\nGot error: Property failed by returning false":                 true,
		"Error: Property failed after 1 tests\n{ seed: 1 }\nCounterexample: [0]\nGot TypeError: m.gone is not a function":          false,
		"Error: Property failed after 1 tests\n{ seed: 1 }\nCounterexample: [0]\nShrunk 0 time(s)":                                 false,
		"TypeError: __vite_ssr_import_2__.gone is not a function\n    at /app/a.test.ts:9:30":                                      false,
		"Error: expected a token\n    at parse (/app/src/parse.ts:3:1)" + run:                                                      false,
		"TestTimeoutError: Test timed out in 50ms.\n    at task (file:///app/node_modules/vitest/dist/chunks/run.js:1:1)":          false,
		"TimeoutError: locator.waitFor: Timeout 5000ms exceeded.\n    at /app/a.test.ts:9:30":                                      false,
	} {
		if got := ownCheck(message); got != want {
			t.Errorf("ownCheck(%q) = %v", message, got)
		}
	}
}

func TestMissing(t *testing.T) {
	for why, want := range map[string]bool{
		"AssertionError: expected [Function] to not throw an error but 'TypeError: m.gone is not a function' was thrown": true,
		"Cannot find module './nothere' imported from /app/b.test.ts":                                                    true,
		"NameError: name 'foo' is not defined":                                                                           true,
		`error: relation "rooms" does not exist`:                                                                         true,
		"sh: istack: not found":                                                                                          true,
		"AssertionError: expected 2 to be 1":                                                                             false,
		"AssertionError: expected 'not found' to be 'ok'":                                                                false,
		"AssertionError: expected the room to exist":                                                                     false,
	} {
		if got := missing.MatchString(why); got != want {
			t.Errorf("missing(%q) = %v", why, got)
		}
	}
}

func TestReadable(t *testing.T) {
	for command, want := range map[string]string{
		"go test ./...":                           "go test",
		"cd app && go test .":                     "go test",
		"npx vitest run src/a.test.ts -t 'a | b'": "vitest",
		"node node_modules/.bin/vitest run":       "vitest",
		"npx jest a.test.js":                      "jest",
		"v/bin/pytest -q test_a.py":               "pytest",
		"python3 -m pytest test_a.py":             "pytest",
		"npx vitest run a.test.ts | tail":         "", // The report's options would go to tail.
		"npx vitest run a.test.ts && echo done":   "",
		"npm test":                                "",
		"grep 'go test' README.md":                "",
		"sh tests/vitest.sh":                      "",
	} {
		got := ""
		if r := readable(command); r != nil {
			got = r.name
		}
		if got != want {
			t.Errorf("readable(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestAsked(t *testing.T) {
	for command, want := range map[string]string{
		"cd a && go test ./...; go test 'go test'": "cd a && go test -json ./...; go test -json 'go test'",
		"python3 -m pytest -q":                     "python3 -m pytest --junitxml='/r' -q",
		"npx jest a.test.js":                       "npx jest a.test.js --json --outputFile='/r'",
	} {
		if got := readable(command).asked(command, "/r"); got != want {
			t.Errorf("asked(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestReadJest(t *testing.T) {
	got, err := readJest([]byte(`{"testResults":[
		{"name":"/app/b.test.ts","status":"failed","message":"Cannot find module './x'","assertionResults":[]},
		{"name":"/app/a.test.ts","status":"failed","message":"","assertionResults":[
			{"fullName":"cart ok","status":"passed","failureMessages":[]},
			{"fullName":"cart off","status":"skipped","failureMessages":[]},
			{"fullName":"cart own","status":"failed","failureMessages":["TypeError: x\n    at a","AssertionError: expected 2 to be 1\n    at /app/a.test.ts:7:27"]}]}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.broken != "Cannot find module './x'" || len(got.results) != 2 || !got.results[0].passed ||
		got.results[1].why != "AssertionError: expected 2 to be 1" || !got.results[1].own {
		t.Errorf("%+v", got)
	}
}

func TestReadPytest(t *testing.T) {
	got, err := readPytest([]byte(`<?xml version="1.0" encoding="utf-8"?><testsuites><testsuite>
		<testcase classname="test_a" name="own"><failure message="assert 1 == 2">x</failure></testcase>
		<testcase classname="test_a" name="name"><failure message="NameError: name 'foo' is not defined">x</failure></testcase>
		<testcase classname="test_a" name="raises"><failure message="Failed: DID NOT RAISE ValueError">x</failure></testcase>
		<testcase classname="test_a" name="fixture"><error message="failed on setup">x</error></testcase>
		<testcase classname="test_a" name="skip"><skipped/></testcase>
		<testcase classname="test_a" name="ok" /></testsuite></testsuites>`), nil)
	if err != nil {
		t.Fatal(err)
	}
	own := map[string]bool{}
	for _, r := range got.results {
		own[r.name] = r.own
	}
	if len(own) != 4 || !own["own"] || own["name"] || !own["raises"] || own["ok"] || got.broken == "" {
		t.Errorf("%+v", got)
	}
}
