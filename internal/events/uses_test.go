package events_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/irakli941/istack-cli/internal/events"
)

func TestUsedKeepsTheSpecsOfAGrilling(t *testing.T) {
	const cart = "docs/specs/cart.md"
	for _, c := range []struct {
		skill, asked string
		want         []string
	}{
		{"grilling", cart, []string{cart}},
		{"grill-me", cart, []string{cart}},
		{"skills:grilling", cart, []string{cart}},
		{"grilling", "Grill /Users/me/app-worktrees/x/docs/specs/cart.md, both sides", []string{cart}},
		{"grilling", "the spec `docs/specs/cart.md`.", []string{cart}},
		{"grilling", "Is it in **docs/specs/cart.md**?", []string{cart}},
		{"grilling", "(docs/specs/cart.md#edge-cases)", []string{cart}},
		{"grilling", "docs/specs/shop.md\ndocs/specs/cart.md docs/specs/shop.md", []string{"docs/specs/shop.md", cart}},
		{"grilling", "docs/specs/კალათა.md", []string{"docs/specs/კალათა.md"}},
		{"grilling", "docs/specs/my-cart.md", []string{"docs/specs/my-cart.md"}},
		{"grilling", "docs/specs/cart.md.md", []string{"docs/specs/cart.md.md"}},
		{"grilling", "", nil},
		{"grilling", "all of docs/specs/ and docs/research/cart.md", nil},
		{"code-review", cart, nil},
		{"my-grilling", cart, nil},
	} {
		log := events.Log{Path: filepath.Join(t.TempDir(), "events.jsonl")}
		log.Used("/app", c.skill, c.asked)
		uses, err := log.Uses()
		if err != nil || len(uses) != 1 {
			t.Fatalf("%d uses, %v", len(uses), err)
		}
		if uses[0].Part != c.skill || !slices.Equal(uses[0].Specs, c.want) {
			t.Errorf("%s %q kept %q of %q, want %q", c.skill, c.asked, uses[0].Specs, uses[0].Part, c.want)
		}
	}
}
