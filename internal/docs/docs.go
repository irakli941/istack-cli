// Package docs lints docs/, the wiki every task starts from. It finds what a machine can find:
// broken pointers, orphan pages, pages past their date, and pages that contradict each other
// about status. Whether a page is still true is for a person or an agent to judge.
//
// Problems fail. Warnings don't, because time passing must not block an unrelated change.
package docs

import (
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/irakli941/istack-cli/internal/config"
)

const (
	claudeMax   = 10_000 // characters. Every session loads CLAUDE.md whole.
	claudeNear  = 9_700  // characters. A rule or two still fits.
	hotMax      = 4_000  // characters. Every session loads docs/hot.md whole too.
	hotNear     = 3_000  // characters. Several sessions can each still add a line.
	hotDays     = 14
	checkedDays = 180    // facts from outside are looked up again after this
	logMax      = 40_000 // characters in docs/decisions.md before old entries are folded
)

const (
	hotPage     = "docs/hot.md"
	indexPage   = "docs/README.md"
	logPage     = "docs/decisions.md"
	productPage = "docs/product.md"
	roadmapPage = "docs/roadmap.md"
	adrIndex    = "docs/adr/README.md"
	specs       = "docs/specs/"
	setupSkill  = ".claude/skills/start-project"
	folded      = "Still in force, from folded entries"
)

// hotRoom says how docs/hot.md gets shorter without losing what a session needs.
const hotRoom = "Change the line of a piece of work instead of adding one, take out what is finished or no longer true, and move detail to the page of the part it is about"

// Finding is one thing wrong, and the page or row it is wrong in.
type Finding struct {
	Where   string
	Message string
}

// Report is what one run found.
type Report struct {
	Pages    int
	Problems []Finding
	Warnings []Finding
}

// Write prints the report, one finding to a line, with the counts last.
func (r Report) Write(w io.Writer) {
	for _, f := range r.Warnings {
		fmt.Fprintf(w, "warning  %s: %s\n", f.Where, f.Message)
	}
	for _, f := range r.Problems {
		fmt.Fprintf(w, "problem  %s: %s\n", f.Where, f.Message)
	}
	fmt.Fprintf(w, "%d pages, %d problems, %d warnings\n", r.Pages, len(r.Problems), len(r.Warnings))
}

type site struct {
	pages      []string
	text       map[string]string
	prose      map[string]string // text without fenced code
	links      map[string][]link
	linkedFrom map[string]map[string]bool
	exists     map[string]bool // every file, and every folder that holds one
	anchors    map[string]map[string]bool
	checks     string // the text of harness/checks
	inSetup    bool
	report     Report
}

// link is a Markdown link to a file or a heading of this project.
type link struct {
	href   string
	target string // the file, as a path from the root
	anchor string
}

// Lint checks the pages among files, which are the project's paths from its root, in the order
// findings should be reported. newestCommit is zero for a repository without commits.
func Lint(fsys fs.FS, files []string, newestCommit, now time.Time) (Report, error) {
	s := &site{
		text:       map[string]string{},
		prose:      map[string]string{},
		links:      map[string][]link{},
		linkedFrom: map[string]map[string]bool{},
		exists:     map[string]bool{},
		anchors:    map[string]map[string]bool{},
	}
	for _, file := range files {
		for p := file; p != "."; p = path.Dir(p) {
			s.exists[p] = true
		}
		if file != config.Path && !isPage(file) {
			continue
		}
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return Report{}, err
		}
		if file == config.Path {
			s.checks = string(data)
			continue
		}
		s.load(file, strings.ReplaceAll(string(data), "\r\n", "\n"))
	}
	s.inSetup = s.exists[setupSkill]
	s.report.Pages = len(s.pages)

	s.pointers()
	s.orphans()
	s.features()
	s.planned()
	s.adrs()
	s.logDates()
	s.checkedDates(now)
	s.sizes()
	s.hotUpdated(newestCommit)
	s.blanks()
	return s.report, nil
}

func (s *site) load(page, text string) {
	s.pages = append(s.pages, page)
	s.text[page] = text
	s.prose[page] = withoutFences(text)
	for _, m := range markdownLink.FindAllStringSubmatch(inlineCode.ReplaceAllString(s.prose[page], ""), -1) {
		href := m[1]
		if scheme.MatchString(href) {
			continue
		}
		file, anchor, _ := strings.Cut(href, "#")
		target := page
		if file != "" {
			target = resolve(page, file)
		}
		s.links[page] = append(s.links[page], link{href, target, anchor})
		if target == page {
			continue
		}
		if s.linkedFrom[target] == nil {
			s.linkedFrom[target] = map[string]bool{}
		}
		s.linkedFrom[target][page] = true
	}
}

func (s *site) problem(where, format string, args ...any) {
	s.report.Problems = append(s.report.Problems, Finding{where, fmt.Sprintf(format, args...)})
}

func (s *site) warning(where, format string, args ...any) {
	s.report.Warnings = append(s.report.Warnings, Finding{where, fmt.Sprintf(format, args...)})
}

func isPage(file string) bool {
	if !strings.HasSuffix(file, ".md") {
		return false
	}
	return file == "CLAUDE.md" || file == "README.md" ||
		strings.HasPrefix(file, "docs/") || strings.HasPrefix(file, ".claude/skills/")
}

var (
	inlineCode   = regexp.MustCompile("`[^`\n]*`")
	markdownLink = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	scheme       = regexp.MustCompile(`^[a-z]+:`)
	namedFile    = regexp.MustCompile("`((?:[" + word + ".-]+/)+[" + word + ".-]+\\.[" + word + "]+)`")
	imported     = regexp.MustCompile(`(?m)^@(\S+)$`)
)

// What Perl and PCRE call \w, for text in any language. Go's \w is ASCII only.
const word = `\pL\pM\p{Nd}\p{Pc}`

func (s *site) pointers() {
	// A page that came from another repository names that one's files, and correcting it would make
	// it a copy no more. A mistake in harness/checks is reported where it is read.
	cfg, _ := config.Parse(strings.NewReader(s.checks))
	for _, page := range s.pages {
		if slices.ContainsFunc(cfg.Copied, func(folder string) bool { return strings.HasPrefix(page, folder+"/") }) {
			continue
		}
		for _, l := range s.links[page] {
			switch {
			case !s.exists[l.target]:
				s.problem(page, "links to %s, which doesn't exist. Fix the link, or bring the page back", l.href)
			case l.anchor != "" && s.text[l.target] != "" && !s.headings(l.target)[l.anchor]:
				s.problem(page, "links to %s, but that page has no such heading", l.href)
			}
		}
		// The log and the specs name files as they were or will be, so only their docs/ pointers
		// are held to today's tree. A path in a folder the project doesn't have is an example.
		record := isLog(page) || strings.HasPrefix(page, specs)
		for _, m := range namedFile.FindAllStringSubmatch(s.prose[page], -1) {
			top, _, _ := strings.Cut(m[1], "/")
			if !s.exists[top] || (record && top != "docs") {
				continue
			}
			if !s.exists[m[1]] {
				s.problem(page, "names %s, which doesn't exist", m[1])
			}
		}
		for _, m := range imported.FindAllStringSubmatch(s.prose[page], -1) {
			if !s.exists[resolve(page, m[1])] {
				s.problem(page, "imports %s, which doesn't exist", m[1])
			}
		}
	}
}

// resolve turns a link's target into a path from the root. A leading slash means the root, as
// GitHub reads it.
func resolve(page, target string) string {
	if strings.HasPrefix(target, "/") {
		return strings.TrimPrefix(path.Clean(target), "/")
	}
	return path.Join(path.Dir(page), target)
}

var (
	heading   = regexp.MustCompile(`(?m)^#{1,6}[ \t]+(.*)$`)
	linkText  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	notAnchor = regexp.MustCompile(`[^\pL\pN\s_-]`)
	space     = regexp.MustCompile(`\s`)
)

// headings returns the ids GitHub gives a page's headings.
func (s *site) headings(page string) map[string]bool {
	if ids, ok := s.anchors[page]; ok {
		return ids
	}
	ids, seen := map[string]bool{}, map[string]int{}
	for _, m := range heading.FindAllStringSubmatch(s.prose[page], -1) {
		id := strings.ToLower(strings.TrimSpace(linkText.ReplaceAllString(m[1], "$1")))
		id = space.ReplaceAllString(notAnchor.ReplaceAllString(id, ""), "-")
		if n := seen[id]; n > 0 {
			ids[fmt.Sprintf("%s-%d", id, n)] = true
		} else {
			ids[id] = true
		}
		seen[id]++
	}
	s.anchors[page] = ids
	return ids
}

func (s *site) orphans() {
	for _, page := range s.pages {
		if !strings.HasPrefix(page, "docs/") || page == indexPage {
			continue
		}
		from := s.linkedFrom[page]
		if IsSpec(page) {
			if !from[productPage] {
				s.problem(page, "is an orphan: link it from its feature's row in %s", productPage)
			}
			continue
		}
		indexed := false
		for linker := range from {
			indexed = indexed || isIndex(linker)
		}
		if !indexed {
			s.problem(page, "is an orphan: add a row in %s or its folder's README saying when to read it", indexPage)
		}
	}
}

func isIndex(page string) bool {
	rest, ok := strings.CutPrefix(page, "docs/")
	if !ok {
		return false
	}
	return rest == "README.md" || (strings.HasSuffix(rest, "/README.md") && strings.Count(rest, "/") == 1)
}

// Draft is what a spec's status line says until the spec was grilled.
const Draft = "draft"

// Status returns what the status line of a spec says, or "" when it has none or uses a word of
// its own.
func Status(text string) string {
	return firstGroup(specStatus, withoutFences(strings.ReplaceAll(text, "\r\n", "\n")))
}

// Unbuilt reports whether a status is one that only a spec has. A runbook can be tested live too.
func Unbuilt(status string) bool {
	return status == Draft || status == "grilled" || status == "building"
}

// IsSpec reports whether a page is a spec by where it is.
func IsSpec(page string) bool {
	return strings.HasPrefix(page, specs) && page != specs+"README.md"
}

func isLog(page string) bool {
	return page == logPage || (strings.HasPrefix(page, "docs/decisions/") && path.Base(page) != "README.md")
}

var (
	featureLink = regexp.MustCompile(`\[([^\]]+)\]\(([^)#]+)\)`)
	specStatus  = regexp.MustCompile(`(?m)^Status:[ \t*]*(draft|grilled|building|built|tested live)\b`)
	adrPage     = regexp.MustCompile(`^docs/adr/(\d{4})-`)
	adrStatus   = regexp.MustCompile(`(?m)^## Status\s+(\w+(?: by \d{4})?)`)
)

func (s *site) features() {
	for _, row := range tableRows(s.prose[productPage], "Features") {
		feature, status, live := cell(row, 0), cell(row, 1), cell(row, 2)
		if strings.Contains(feature, "{{") {
			continue
		}
		name, spec := feature, ""
		if m := featureLink.FindStringSubmatch(feature); m != nil {
			name, spec = m[1], resolve(productPage, m[2])
		}
		where := productPage + ", " + name
		if status != "planned" && status != "built" && status != "on" {
			s.problem(where, `status is "%s"; use planned, built or on`, status)
			continue
		}
		if _, dated := day(live); live != "no" && !dated {
			s.problem(where, `"tested live" needs "no", or the date and how`)
		}
		if spec == "" {
			if status != "planned" {
				s.problem(where, "is %s without a link to its spec", status)
			}
			continue
		}
		if s.text[spec] == "" {
			continue
		}
		m := specStatus.FindStringSubmatch(s.text[spec])
		if m == nil {
			s.problem(spec, `needs a line "Status: draft | grilled | building | built | tested live"`)
			continue
		}
		specSays := m[1]
		productSaysBuilt := status != "planned"
		specSaysBuilt := specSays == "built" || specSays == "tested live"
		if productSaysBuilt != specSaysBuilt {
			s.problem(where, "says %s, but %s says %s", status, spec, specSays)
		}
		if (live != "no") != (specSays == "tested live") {
			s.problem(where, "says tested live: %s, but %s says %s", live, spec, specSays)
		}
	}
}

var (
	boldText = regexp.MustCompile(`\*\*(.+?)\*\*`)
	marks    = regexp.MustCompile("[*_`:]")
)

// planned finds features that the roadmap doesn't name, from level 5 on. A feature gets into the
// scope in a chat, and then nobody has said when it comes.
func (s *site) planned() {
	cfg, err := config.Parse(strings.NewReader(s.checks))
	if err != nil || cfg.Level < 5 || s.text[roadmapPage] == "" {
		return
	}
	flat := func(text string) string {
		text = marks.ReplaceAllString(linkText.ReplaceAllString(text, "$1"), "")
		return strings.ToLower(strings.Join(strings.Fields(text), " "))
	}
	roadmap := flat(s.prose[roadmapPage])
	for _, row := range tableRows(s.prose[productPage], "Features") {
		name := cell(row, 0)
		if strings.Contains(name, "{{") {
			continue
		}
		// A row can say more than the name, which is then in bold or the text of the link.
		if m := boldText.FindStringSubmatch(name); m != nil {
			name = m[1]
		} else if m := featureLink.FindStringSubmatch(name); m != nil {
			name = m[1]
		}
		if name = strings.Trim(flat(name), " ."); name != "" && !names(roadmap, name) {
			s.problem(productPage, "has the feature %q, which %s doesn't name. Say there in which phase it comes", name, roadmapPage)
		}
	}
}

// names reports whether text holds name as words of its own, and not inside another word.
func names(text, name string) bool {
	return regexp.MustCompile(`(?:^|[^\pL\pM\pN])` + regexp.QuoteMeta(name) + `(?:$|[^\pL\pM\pN])`).MatchString(text)
}

func (s *site) adrs() {
	indexRows := tableRows(s.prose[adrIndex], "Index")
	byNumber := map[string]string{}
	for _, page := range s.pages {
		m := adrPage.FindStringSubmatch(page)
		if m == nil {
			continue
		}
		number := m[1]
		if first, taken := byNumber[number]; taken {
			s.problem(page, "has the same number as %s; renumber the newer one", first)
		}
		byNumber[number] = page

		status, found := "nothing", false
		if m := adrStatus.FindStringSubmatch(s.text[page]); m != nil {
			status, found = m[1], true
		}
		for _, row := range indexRows {
			if !strings.Contains(cell(row, 0), "["+number+"]") {
				continue
			}
			if indexed := cell(row, 2); !found || !strings.HasPrefix(indexed, status) {
				s.problem(page, `says "%s", but the ADR index says "%s"`, status, indexed)
			}
			break
		}
	}
}

var (
	logEntry = regexp.MustCompile(`(?m)^## (.*)$`)
	checked  = regexp.MustCompile(`(?m)^Checked:[ \t]*(.*)$`)
	updated  = regexp.MustCompile(`(?m)^Updated:[ \t]*(.*)$`)
)

func (s *site) logDates() {
	for _, page := range s.pages {
		if !isLog(page) {
			continue
		}
		for _, m := range logEntry.FindAllStringSubmatch(s.prose[page], -1) {
			if _, dated := day(m[1]); !dated && m[1] != folded {
				s.problem(page, `"%s" has no date; write "## Title (10 Jan 2027)"`, m[1])
			}
		}
	}
}

func (s *site) checkedDates(now time.Time) {
	for _, page := range s.pages {
		outside := strings.HasPrefix(page, "docs/platforms/") || strings.HasPrefix(page, "docs/research/")
		if !outside || path.Base(page) == "README.md" {
			continue
		}
		line := firstGroup(checked, s.text[page])
		switch on, dated := day(line); {
		case !dated:
			s.problem(page, `needs a line "Checked: 10 Jan 2027", the day its facts were looked up`)
		case now.Sub(on) > checkedDays*24*time.Hour:
			s.warning(page, "checked %s. Look its facts up again", line)
		}
	}
}

func (s *site) sizes() {
	s.size("CLAUDE.md", claudeMax, "Move detail to a page in docs/ and leave a line saying when to read it")
	if length := utf8.RuneCountInString(s.text["CLAUDE.md"]); length > claudeNear && length <= claudeMax {
		s.warning("CLAUDE.md", "%d characters, and %d is the limit. Move a rule about one part of the code to .claude/rules/ before the next one has no room", length, claudeMax)
	}
	if s.text[hotPage] == "" {
		s.problem(hotPage, "is missing; every session starts from it")
	}
	s.size(hotPage, hotMax, hotRoom)
	if length := utf8.RuneCountInString(s.text[hotPage]); length > hotNear && length <= hotMax {
		s.warning(hotPage, "%d characters, and %d is the limit, so a session beside this one may have no room for its line. %s", length, hotMax, hotRoom)
	}
	s.doubled()
	s.unsettled()
	if length := utf8.RuneCountInString(s.text[logPage]); length > logMax {
		s.warning(logPage, "%d characters. Fold the oldest entries (docs-checkup skill)", length)
	}
}

var listLine = regexp.MustCompile(`(?m)^(?:[-*+]|\d+[.)])[ \t]+(.+)$`)

// The page a line is about, when it begins with a link to it.
var firstLink = regexp.MustCompile(`^(?:\*\*)?\[[^\]]*\]\(([^)\s]+)`)

// Doubled returns the start of each list line that begins like an earlier one: with the same link,
// or the same words. git keeps both when two branches changed one line of docs/hot.md, and only
// one of them is still true. What begins alike as often in before is no news, however reworded.
func Doubled(text, before string) []string {
	old := map[string]int{}
	for _, line := range listLines(before) {
		for _, key := range line.keys {
			old[key]++
		}
	}
	seen := map[string]int{}
	var doubled []string
	for _, line := range listLines(text) {
		again := false
		for _, key := range line.keys {
			seen[key]++
			again = again || seen[key] > max(1, old[key])
		}
		if again {
			doubled = append(doubled, line.start)
		}
	}
	return doubled
}

type listed struct {
	start string
	keys  []string // what another line about the same thing begins with too
}

func listLines(text string) []listed {
	const alike = 30 // characters. Less, and two lines about one command look the same.
	var lines []listed
	for _, m := range listLine.FindAllStringSubmatch(withoutFences(text), -1) {
		start := []rune(m[1])
		var keys []string
		if len(start) >= alike {
			start = start[:alike]
			keys = append(keys, string(start))
		}
		if link := firstLink.FindStringSubmatch(m[1]); link != nil {
			keys = append(keys, "link "+link[1])
		}
		lines = append(lines, listed{string(start), keys})
	}
	return lines
}

func (s *site) doubled() {
	for _, start := range Doubled(s.text[hotPage], "") {
		s.warning(hotPage, `"%s…" begins like a line above it. When both came together in a merge, make them one that is true now`, start)
	}
}

var conflictMark = regexp.MustCompile(`(?m)^(?:<{7}|>{7}|\|{7})\s`)

// unsettled finds pages with git's conflict marks left in them, outside code blocks.
func (s *site) unsettled() {
	for _, page := range slices.Sorted(maps.Keys(s.prose)) {
		if conflictMark.MatchString(s.prose[page]) {
			s.warning(page, "holds git's conflict marks (<<<<<<<) from a merge. Settle them")
		}
	}
}

func (s *site) size(page string, limit int, fix string) {
	if length := utf8.RuneCountInString(s.text[page]); length > limit {
		s.problem(page, "is %d characters, over %d. %s", length, limit, fix)
	}
}

func (s *site) hotUpdated(newestCommit time.Time) {
	if s.text[hotPage] == "" {
		return
	}
	line := firstGroup(updated, s.text[hotPage])
	switch on, dated := day(line); {
	case !dated && !s.inSetup:
		s.problem(hotPage, `needs a line "Updated: 10 Jan 2027"`)
	case dated && newestCommit.Sub(on) > hotDays*24*time.Hour:
		s.problem(hotPage, "was updated %s and work has gone on since. Bring it up to date", line)
	}
}

// Blanks are allowed only while setup runs; its last step deletes the start-project skill.
func (s *site) blanks() {
	if s.inSetup {
		return
	}
	for _, page := range s.pages {
		for _, blank := range config.Blanks(s.text[page]) {
			s.problem(page, "still has the blank %s", blank)
		}
	}
	for _, blank := range config.Blanks(s.checks) {
		s.problem(config.Path, "still has the blank %s", blank)
	}
}

func firstGroup(pattern *regexp.Regexp, text string) string {
	if m := pattern.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

var date = regexp.MustCompile(`\b(\d{1,2} [A-Z][a-z]{2} 20\d\d)\b`)

// day finds the first date written like "10 Jan 2027". A date that doesn't exist, such as
// 31 Feb, is no date.
func day(text string) (time.Time, bool) {
	m := date.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, false
	}
	on, err := time.Parse("2 Jan 2006", m[1])
	return on, err == nil
}
