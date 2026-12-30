package check

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// busy says what else works hard on this machine, "" when little does. It is asked right after a
// check failed: the check's own programs have ended by then, so what is left belongs to others. A
// test that ran out of time beside them says nothing about the change.
func busy(ctx context.Context) string {
	// Names only. A program's arguments can hold a secret.
	said, err := exec.CommandContext(ctx, "ps", "-Ao", "pcpu=,comm=").Output()
	if err != nil {
		return "" // It only explains. The failure stands without it.
	}
	return others(string(said), runtime.NumCPU())
}

func others(processes string, cores int) string {
	const (
		small = 5.0 // percent of one core
		named = 3
	)
	total := 0.0
	by := map[string]float64{}
	for line := range strings.Lines(processes) {
		used, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		// Some languages write 12,5.
		percent, err := strconv.ParseFloat(strings.Replace(used, ",", ".", 1), 64)
		if err != nil || percent < small {
			continue
		}
		total += percent
		by[filepath.Base(strings.TrimSpace(command))] += percent
	}
	if total < float64(cores)*50 {
		return ""
	}
	var names []string
	for name := range by {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if by[a] != by[b] {
			return int(by[b]*10) - int(by[a]*10)
		}
		return strings.Compare(a, b)
	})
	names = names[:min(named, len(names))]
	return fmt.Sprintf("Other programs kept %.1f of this machine's %d cores busy right after it: %s. If a time limit ran out, that may be why. Run it again when they are done", total/100, cores, strings.Join(names, ", "))
}
