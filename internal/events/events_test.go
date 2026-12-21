package events_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/irakli941/istack-cli/internal/events"
)

func TestDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for name, c := range map[string]struct{ named, state, want string }{
		"the file ISTACK_EVENTS names":              {"/tmp/mine.jsonl", "/state", "/tmp/mine.jsonl"},
		"the state folder for a file named by half": {"mine.jsonl", "/state", "/state/istack/events.jsonl"},
		"the state folder the system names":         {"", "/state", "/state/istack/events.jsonl"},
		"~/.local/state when it names none":         {"", "", filepath.Join(home, ".local/state/istack/events.jsonl")},
		"~/.local/state when it names no place":     {"", "relative", filepath.Join(home, ".local/state/istack/events.jsonl")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ISTACK_EVENTS", c.named)
			t.Setenv("XDG_STATE_HOME", c.state)
			if got := events.Default().Path; got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a run started by another keeps that run's id", func(t *testing.T) {
		t.Setenv("ISTACK_RUN", "outer")
		if got := events.Default().Run; got != "outer" {
			t.Errorf("got %q", got)
		}
	})
	t.Run("a run of its own gets an id", func(t *testing.T) {
		t.Setenv("ISTACK_RUN", "")
		if got := events.Default().Run; !strings.HasSuffix(got, "-"+strconv.Itoa(os.Getpid())) {
			t.Errorf("got %q", got)
		}
	})
}

func TestRecord(t *testing.T) {
	t.Run("appends one line to an event, in a folder it makes", func(t *testing.T) {
		log := events.Log{Path: filepath.Join(t.TempDir(), "state", "events.jsonl"), Run: "r1"}
		log.Record(events.Event{Project: "/app", Command: "check", Check: "lint", Result: events.Pass})
		log.Record(events.Event{Project: "/app", Command: "check", Check: "test", Result: events.Fail, Reason: "exit status 1"})

		lines := strings.Split(strings.TrimSuffix(read(t, log.Path), "\n"), "\n")
		if len(lines) != 2 {
			t.Fatalf("%d lines, want 2:\n%s", len(lines), lines)
		}
		if !strings.HasSuffix(lines[0], `Z","run":"r1","project":"/app","command":"check","check":"lint","result":"pass"}`) {
			t.Errorf("first line is %s", lines[0])
		}
		if !strings.HasSuffix(lines[1], `"check":"test","result":"fail","reason":"exit status 1"}`) {
			t.Errorf("second line is %s", lines[1])
		}
	})
	t.Run("keeps the log to its owner", func(t *testing.T) {
		log := events.Log{Path: filepath.Join(t.TempDir(), "state", "events.jsonl")}
		log.Record(events.Event{})
		for path, want := range map[string]os.FileMode{log.Path: 0o600, filepath.Dir(log.Path): 0o700} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("%s has mode %o, want %o", path, got, want)
			}
		}
	})
	t.Run("starts a new file when the log is over 1 MiB, and keeps the old one", func(t *testing.T) {
		log := events.Log{Path: filepath.Join(t.TempDir(), "events.jsonl")}
		old := strings.Repeat("x", 1<<20+1)
		if err := os.WriteFile(log.Path, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		log.Record(events.Event{Check: "lint"})
		if got := read(t, log.Path+".1"); got != old {
			t.Errorf("the old log holds %d bytes, want it whole", len(got))
		}
		if got := read(t, log.Path); strings.Count(got, "\n") != 1 || !strings.Contains(got, `"check":"lint"`) {
			t.Errorf("the new log holds %q", got)
		}
	})
	t.Run("runs that start a new file at the same moment lose nothing", func(t *testing.T) {
		log := events.Log{Path: filepath.Join(t.TempDir(), "events.jsonl")}
		old := strings.Repeat("x", 1<<20+1)
		if err := os.WriteFile(log.Path, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		var runs sync.WaitGroup
		for range 8 {
			runs.Go(func() { log.Record(events.Event{Check: "lint"}) })
		}
		runs.Wait()
		if got := read(t, log.Path+".1"); got != old {
			t.Errorf("the old log holds %d bytes, want it whole", len(got))
		}
		if got := strings.Count(read(t, log.Path), "\n"); got != 8 {
			t.Errorf("the new log holds %d lines, want 8", got)
		}
	})
	t.Run("a log sent to the null device leaves no lock file beside it", func(t *testing.T) {
		events.Log{Path: os.DevNull}.Record(events.Event{Check: "lint"})
		if _, err := os.Stat(os.DevNull + ".lock"); err == nil {
			t.Error("a lock file was made beside the null device")
		}
	})
	t.Run("a log of exactly 1 MiB still grows", func(t *testing.T) {
		log := events.Log{Path: filepath.Join(t.TempDir(), "events.jsonl")}
		if err := os.WriteFile(log.Path, []byte(strings.Repeat("x", 1<<20)), 0o600); err != nil {
			t.Fatal(err)
		}
		log.Record(events.Event{})
		if _, err := os.Stat(log.Path + ".1"); err == nil {
			t.Error("started a new file")
		}
	})
	t.Run("a log that can't be written stops nothing", func(t *testing.T) {
		events.Log{Path: filepath.Join(t.TempDir(), "events.jsonl", "under-a-file")}.Record(events.Event{})
		events.Log{}.Record(events.Event{})
	})
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
