// Package config reads harness/checks, the one file where a project tells istack what to run.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Path is where the file lives, from the root of the project.
const Path = "harness/checks"

// Skills is where a project keeps its skills.
const Skills = ".claude/skills/"

// The newest rules level this build knows. A rule that could fail a project that passes today
// only ever ships as a new level, so updating istack never turns a project red.
const maxLevel = 5

// A full run is forgotten after a week, so a longer wait would promise too much.
const mostHours = 7 * 24

const expected = `expected "istack: <level>", "check <name>: <command>", "format: <command>", "screens: <path>", "tests: <path>", "guards: <path>", "light: <path>", "copied: <skill folder>", "trunk: <hours>", "always: <path>", "full: <path>" or "after <path>: <step>". A newer istack may know more lines: istack update`

// Check is one command a merge needs to pass.
type Check struct {
	Name    string
	Command string
}

// After is a step someone does by hand once a change to Path is merged, such as a deploy.
type After struct {
	Path string
	Step string
}

// Config is harness/checks, parsed.
type Config struct {
	Level   int
	Checks  []Check
	Format  string
	Screens []string // files people see
	Tests   []string // test files, as git pathspecs
	Guards  []string // files that hold a rule, such as the linter's settings
	After   []After
	// Files where a mistake loses no data and no money, such as wording. A pull request that changes
	// nothing else takes a shorter way.
	Light []string
	// How many hours a change may be in main before a full run of the tests has to cover it, 0 when each
	// pull request needs a full run of its own.
	Trunk int
	// With Trunk: where the tests are that every merge runs, and the files whose change needs all of them.
	Always []string
	Full   []string
	// Folders of skills copied from another repository, kept as they came.
	Copied []string
}

var blank = regexp.MustCompile(`\{\{[A-Z_]+\}\}`)

// Blanks returns the {{BLANKS}} the template left in text for setup to fill.
func Blanks(text string) []string {
	return blank.FindAllString(text, -1)
}

// Has reports whether a check with this name is listed.
func (c Config) Has(name string) bool {
	return slices.ContainsFunc(c.Checks, func(check Check) bool { return check.Name == name })
}

// Load reads the harness/checks of the project at root.
func Load(root string) (Config, error) {
	file, err := os.Open(filepath.Join(root, filepath.FromSlash(Path)))
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("%s is missing", Path)
	}
	if err != nil {
		return Config{}, err
	}
	defer file.Close()

	return Parse(file)
}

// Parse reads the contents of a harness/checks file.
func Parse(r io.Reader) (Config, error) {
	var cfg Config
	lines := bufio.NewScanner(r)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if err := cfg.add(line); err != nil {
			return Config{}, fmt.Errorf("%s line %d: %w", Path, number, err)
		}
	}
	if err := lines.Err(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", Path, err)
	}
	if cfg.Level == 0 {
		return Config{}, fmt.Errorf(`%s has no "istack: <level>" line. Add "istack: %d"`, Path, maxLevel)
	}
	if cfg.Level >= 2 && len(cfg.Tests) == 0 {
		return Config{}, fmt.Errorf(`%s has no "tests: <path>" line. Level 2 needs to know which files are tests, such as "tests: *_test.go"`, Path)
	}
	switch {
	case cfg.Trunk == 0 && len(cfg.Always)+len(cfg.Full) > 0:
		return Config{}, fmt.Errorf(`%s has an "always:" or "full:" line and no "trunk: <hours>". Without it every pull request gets a full run`, Path)
	case cfg.Trunk > 0 && len(cfg.Always) == 0:
		return Config{}, fmt.Errorf(`%s has "trunk:" and no "always: <path>" line. Name the tests that every merge runs, such as those about money`, Path)
	case cfg.Trunk > 0 && cfg.Level < 2:
		return Config{}, fmt.Errorf(`%s has "trunk:", which needs "istack: 2" or higher`, Path)
	}
	return cfg, nil
}

func (c *Config) setTrunk(value string) error {
	hours, err := strconv.Atoi(value)
	switch {
	case c.Trunk != 0:
		return errors.New(`a second "trunk:" line`)
	case err != nil || hours < 1 || hours > mostHours:
		return fmt.Errorf(`"trunk: %s" is not a number of hours from 1 to %d`, value, mostHours)
	}
	c.Trunk = hours
	return nil
}

func (c *Config) add(line string) error {
	key, value, found := strings.Cut(line, ":")
	key, value = strings.TrimSpace(key), strings.TrimSpace(value)
	if !found || value == "" {
		return errors.New(expected)
	}
	switch words := strings.Fields(key); {
	case key == "istack":
		return c.setLevel(value)
	case key == "format":
		if c.Format != "" {
			return errors.New(`a second "format:" line`)
		}
		c.Format = value
	case key == "screens":
		c.Screens = append(c.Screens, value)
	case key == "tests":
		c.Tests = append(c.Tests, value)
	case key == "guards":
		c.Guards = append(c.Guards, value)
	case key == "light":
		c.Light = append(c.Light, value)
	case key == "trunk":
		return c.setTrunk(value)
	case key == "always":
		c.Always = append(c.Always, value)
	case key == "full":
		c.Full = append(c.Full, value)
	case key == "copied":
		folder := path.Clean(value)
		if !strings.HasPrefix(folder, Skills) {
			return fmt.Errorf("\"copied: %s\" is not the folder of a skill. Write \"copied: %s<name>\"", value, Skills)
		}
		c.Copied = append(c.Copied, folder)
	case len(words) > 1 && words[0] == "check":
		name := strings.Join(words[1:], " ")
		if c.Has(name) {
			return fmt.Errorf("a second check named %q", name)
		}
		c.Checks = append(c.Checks, Check{Name: name, Command: value})
	case len(words) > 1 && words[0] == "after":
		c.After = append(c.After, After{Path: strings.Join(words[1:], " "), Step: value})
	default:
		return errors.New(expected)
	}
	return nil
}

func (c *Config) setLevel(value string) error {
	level, err := strconv.Atoi(value)
	switch {
	case err != nil || level < 1:
		return fmt.Errorf(`"istack: %s" is not a level. Write "istack: %d"`, value, maxLevel)
	case c.Level != 0:
		return errors.New(`a second "istack:" line`)
	case level > maxLevel:
		return fmt.Errorf("this project needs istack level %d and this istack knows up to %d. Run: istack update", level, maxLevel)
	}
	c.Level = level
	return nil
}
