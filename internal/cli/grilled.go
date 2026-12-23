package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/irakli941/istack-cli/internal/git"
)

// grills reports whether a skill argues with a plan, a plugin's own included.
func grills(skill string) bool {
	return slices.Contains([]string{"grilling", "grill-me"}, skill[strings.LastIndex(skill, ":")+1:])
}

const specsFolder = "docs/specs/"

// grilled returns the specs that a grilling was asked about, as paths from the root of the
// project that owns them. dir is where the session was started, home the project of dir.
func grilled(ctx context.Context, dir, home, asked string) map[string][]string {
	// A path is read up to its first space, so the project's own, which may have one, goes first.
	checkout, _ := git.Toplevel(ctx, dir) // Outside a repository there is none.
	for _, root := range []string{dir, checkout, home} {
		if root != "" {
			asked = strings.ReplaceAll(asked, root+"/"+specsFolder, specsFolder)
		}
	}
	specs := map[string][]string{}
	apart := func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("\"'`()[]<>,;:#", r) }
	for _, word := range strings.FieldsFunc(asked, apart) {
		folder, name, found := strings.Cut(word, specsFolder)
		name = strings.TrimRight(name, ".!?*")
		if !found || !strings.HasSuffix(name, ".md") {
			continue
		}
		spec, project := specsFolder+name, home
		if folder = strings.TrimLeft(folder, "@*"); folder != "" && folder != "./" {
			project = owner(ctx, dir, folder)
		}
		if project != "" && !slices.Contains(specs[project], spec) {
			specs[project] = append(specs[project], spec)
		}
	}
	return specs
}

// owner returns the project whose root is folder, or "" when folder isn't there or is only a
// part of a project.
func owner(ctx context.Context, dir, folder string) string {
	if rest, short := strings.CutPrefix(folder, "~/"); short {
		user, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		folder = filepath.Join(user, rest)
	}
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(dir, folder)
	}
	within, err := git.Output(ctx, folder, "rev-parse", "--show-prefix")
	if err != nil || strings.TrimSpace(within) != "" {
		return ""
	}
	project, err := git.Main(ctx, folder)
	if err != nil {
		return ""
	}
	return project
}
