package cli_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// refused tells whether a deny rule matches the command the way Claude Code matches it: a *
// stands for any text, and the rest has to be there as written.
// https://code.claude.com/docs/en/permissions#wildcard-patterns
func refused(t *testing.T, rules []string, command string) bool {
	t.Helper()
	for _, rule := range rules {
		pattern, isBash := strings.CutPrefix(strings.TrimSuffix(rule, ")"), "Bash(")
		if !isBash {
			continue
		}
		matched, err := regexp.MatchString("^"+strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*")+"$", command)
		if err != nil {
			t.Fatal(err)
		}
		if matched {
			return true
		}
	}
	return false
}

func TestDenyList(t *testing.T) {
	var settings struct {
		Permissions struct{ Deny []string }
	}
	if err := json.Unmarshal([]byte(fixture(t, "settings.json")), &settings); err != nil {
		t.Fatal(err)
	}
	// git takes options before the name of the command, and the rule has to hold after them too.
	for _, git := range []string{"git", "git -C ../app", "git -c user.name=me", "git --no-pager", "git -C ../app -c user.name=me"} {
		for _, rest := range []string{
			"commit -n",
			"commit -n -m x",
			"commit -nm x",
			"commit -an",
			"commit -anm x",
			"commit -m x -n",
			"commit -m x -an",
			"commit -q -n -m x",
			"commit -q -nm x",
			"commit -q -an -m x",
			"commit -q -anm x",
			"commit -qn",
			"commit -qnm x",
			"commit -qan",
			"commit -aqnm x",
			"commit -m x -qn",
			"commit --no-verify -m x",
			"push --force",
			"push origin work --force-with-lease",
			"push -f",
			"push origin work -f",
			"push origin +work",
			"push origin +HEAD:work",
			"push -u origin other +work",
		} {
			if command := git + " " + rest; !refused(t, settings.Permissions.Deny, command) {
				t.Errorf("nothing stops %q", command)
			}
		}
		for _, rest := range []string{
			"commit -m x",
			"commit -am x",
			"commit --amend --no-edit",
			"commit -qm x",
			"commit -qam x",
			`commit -m "Add a quick-qnorm + a sum"`,
			`commit -m "Refuse a push to main, not to main-menu"`,
			"push -u origin work",
			"push origin main-menu",
			"push origin c++",
			"log --grep=commit -n 5",
			"log -n 5 main",
		} {
			if command := git + " " + rest; refused(t, settings.Permissions.Deny, command) {
				t.Errorf("%q is refused", command)
			}
		}
	}
	// The pre-push hook refuses these however they are written, unless it is switched off.
	for _, command := range []string{
		"git push origin main",
		"git push origin main --tags",
		"git push origin HEAD:main",
		"git -c core.hooksPath=/dev/null push origin HEAD:refs/heads/main",
		"git -c core.hooksPath=/dev/null commit -m x",
		"git -C ../app -c core.hookspath= commit -m x",
	} {
		if !refused(t, settings.Permissions.Deny, command) {
			t.Errorf("nothing stops %q", command)
		}
	}
}
