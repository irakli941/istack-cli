// Package events keeps the log of what istack checked on this machine, for programs that show
// it: a status in the menu bar, a notification, a report. It holds verdicts and findings, and
// never a command's output.
package events

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// The values of Event.Result.
const (
	Pass = "pass"
	Fail = "fail"
)

// The log starts a new file past this size and keeps the one before it, so it can't grow
// without end.
const maxSize = 1 << 20

// RunEnv names the variable that carries a run's id to the commands it starts, so an
// "istack docs" that "istack check" runs writes its lines under the same id.
const RunEnv = "ISTACK_RUN"

// Event is one line of the log.
type Event struct {
	Time    time.Time `json:"time"`            // when the check ended, in UTC
	Run     string    `json:"run,omitempty"`   // the same on every line of one run
	Project string    `json:"project"`         // the root of the checkout
	Command string    `json:"command"`         // the istack command that wrote the line
	Check   string    `json:"check,omitempty"` // empty on the line that closes a check run
	Result  string    `json:"result"`
	Reason  string    `json:"reason,omitempty"` // why it failed
}

// Log is the file events are appended to, one JSON object to a line. The zero Log records
// nothing.
type Log struct {
	Path string
	Run  string
}

// Default returns the log of this machine: the file ISTACK_EVENTS names, else
// istack/events.jsonl in the user's state folder.
func Default() Log {
	run := os.Getenv(RunEnv)
	if run == "" {
		run = strconv.FormatInt(time.Now().UnixMilli(), 36) + "-" + strconv.Itoa(os.Getpid())
	}
	if path := os.Getenv("ISTACK_EVENTS"); filepath.IsAbs(path) {
		return Log{path, run}
	}
	state := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		home, err := os.UserHomeDir()
		if err != nil {
			return Log{}
		}
		state = filepath.Join(home, ".local", "state")
	}
	return Log{filepath.Join(state, "istack", "events.jsonl"), run}
}

// Record appends the event, stamped with the time now. A log that can't be written is no
// reason to fail a check, so it reports nothing.
func (l Log) Record(e Event) {
	if l.Path == "" || l.Path == os.DevNull {
		return
	}
	e.Time, e.Run = now(), l.Run
	appendLine(l.Path, e)
}

func now() time.Time { return time.Now().UTC().Truncate(time.Second) }

// appendLine adds v as one line of JSON to the log at path, and starts a new file when that one
// has grown too big.
func appendLine(path string, v any) {
	line, err := json.Marshal(v)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	// Two runs that start a new file at the same moment would each move the other's away.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() > maxSize {
		_ = os.Rename(path, path+".1")
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	_, _ = file.Write(append(line, '\n'))
}
