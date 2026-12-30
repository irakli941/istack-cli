package check

import (
	"strings"
	"testing"
)

func TestOthers(t *testing.T) {
	for _, c := range []struct {
		name, processes, want string
	}{
		{"a quiet machine", "  2.0 /sbin/launchd\n 90.0 node\n", ""},
		{"many small programs", strings.Repeat("4.0 idle\n", 200), ""},
		{"another test run", " 150.0 /opt/homebrew/bin/node\n120.5 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome\n 40.0 node\n0.0 sh\n", "Other programs kept 3.1 of this machine's 4 cores busy right after it: node, Google Chrome. "},
		{"commas for points", "250,5 node\n", "Other programs kept 2.5 of this machine's 4 cores"},
		{"nothing that can be read", "ps: illegal option\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := others(c.processes, 4); (got == "") != (c.want == "") || !strings.HasPrefix(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
