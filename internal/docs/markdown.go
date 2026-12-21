package docs

import "strings"

// withoutFences drops fenced code blocks, so a link or a file name inside an example is not
// read as a pointer. Go's regexp has no backreferences, and a fence closes on a line of its
// own character at least as long as the one that opened it, so this is a scanner.
func withoutFences(text string) string {
	var prose strings.Builder
	var open string
	for line := range strings.SplitAfterSeq(text, "\n") {
		mark := fence(line)
		switch {
		case open == "" && mark != "" && opens(line, mark):
			open = mark
		case open == "":
			prose.WriteString(line)
		case mark != "" && mark[0] == open[0] && len(mark) >= len(open) && strings.TrimSpace(line) == mark:
			open = ""
		}
	}
	return prose.String()
}

func fence(line string) string {
	line = strings.TrimLeft(line, " \t")
	if line == "" || (line[0] != '`' && line[0] != '~') {
		return ""
	}
	run := len(line) - len(strings.TrimLeft(line, line[:1]))
	if run < 3 {
		return ""
	}
	return line[:run]
}

// A backtick fence with more backticks later on its line is inline code. A tilde fence has no
// such limit.
func opens(line, mark string) bool {
	rest := strings.TrimLeft(line, " \t")[len(mark):]
	return mark[0] == '~' || !strings.Contains(rest, "`")
}

// tableRows returns the rows of the table under a "## heading", without the table's header.
func tableRows(prose, heading string) [][]string {
	var rows [][]string
	inside := false
	for line := range strings.SplitSeq(prose, "\n") {
		if title, ok := strings.CutPrefix(line, "## "); ok {
			inside = strings.TrimSpace(title) == heading
			continue
		}
		if inside && strings.HasPrefix(line, "|") {
			rows = append(rows, cells(line))
		}
	}
	const header = 2 // the names, then the line of dashes
	if len(rows) <= header {
		return nil
	}
	return rows[header:]
}

func cells(row string) []string {
	row = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(row), "|"), "|")
	cells := strings.Split(row, "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

func cell(row []string, i int) string {
	if i < len(row) {
		return row[i]
	}
	return ""
}
