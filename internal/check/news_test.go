package check

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestNews(t *testing.T) {
	noon := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	run := func(when time.Time, useless string, owed ...string) fullRun {
		return fullRun{Commit: "abc", When: when, Owed: owed, Useless: useless}
	}
	later := noon.Add(time.Hour)
	for name, c := range map[string]struct {
		mine  fullRun
		known *fullRun
		want  *fullRun // nil when there is nothing to tell
	}{
		"nobody knows the run":                {run(noon, "", "a"), nil, new(run(noon, "", "a"))},
		"they know all of it":                 {run(noon, "", "a"), new(run(noon, "", "a")), nil},
		"they know more":                      {run(noon, "", "a"), new(run(noon, "no use", "a", "b")), nil},
		"a test failed here since":            {run(noon, "", "a", "c"), new(run(noon, "", "a")), new(run(noon, "", "a", "c"))},
		"each saw another test fail":          {run(noon, "", "a", "c"), new(run(noon, "", "a", "b")), new(run(noon, "", "a", "b", "c"))},
		"it turned out to be of no use":       {run(noon, "no use", "a"), new(run(noon, "", "a")), new(run(noon, "no use", "a"))},
		"they name a failed test twice":       {run(noon, "", "a", "b"), new(run(noon, "", "a", "a")), new(run(noon, "", "a", "b"))},
		"every test ran again here":           {run(later, ""), new(run(noon, "", "a")), new(run(later, ""))},
		"every test ran again on another one": {run(noon, "", "a"), new(run(later, "")), nil},
	} {
		t.Run(name, func(t *testing.T) {
			known := ""
			if c.known != nil {
				data, err := json.Marshal(c.known)
				if err != nil {
					t.Fatal(err)
				}
				known = string(data)
			}
			text, err := c.mine.news(known)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == nil {
				if text != "" {
					t.Errorf("told %s", text)
				}
				return
			}
			var got fullRun
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("told %q: %v", text, err)
			}
			if !got.When.Equal(c.want.When) || got.Useless != c.want.Useless || !slices.Equal(got.Owed, c.want.Owed) {
				t.Errorf("told %+v, want %+v", got, *c.want)
			}
		})
	}
}
