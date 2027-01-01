package ledger

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

const turnFile = "turn"

// ErrLost says that another machine took the turn, because this one was silent for too long, such
// as a laptop that slept.
var ErrLost = errors.New("this machine was silent for so long that another merge took the turn. Try again")

// Pace is how often things happen around a turn. Only tests use another one than Usual.
type Pace struct {
	Look  time.Duration // between two looks while waiting
	Beat  time.Duration // between two signs of life from who has the turn
	Stale time.Duration // without a sign of life for this long, the turn is free
}

// Usual is the pace of a real merge.
var Usual = Pace{Look: 15 * time.Second, Beat: 2 * time.Minute, Stale: 10 * time.Minute}

// holder is who has the turn. Beat grows with each sign of life. It holds no time, because the
// clocks of two machines differ: who waits measures with its own.
type holder struct {
	ID   string `json:"id"`
	What string `json:"what"`
	Beat int    `json:"beat"`
}

// Turn is the right to merge, held by one machine at a time.
type Turn struct {
	Waited bool // another machine merged first, so what was read before may be old

	root string
	mu   sync.Mutex // one sign of life at a time
	me   holder
	stop context.CancelFunc
	done chan struct{}
}

// Take waits until no other machine merges. what says what this one merges. Before it waits it
// asks worthIt, because a merge that would be refused should hear so now.
func Take(ctx context.Context, root, what string, pace Pace, out io.Writer, worthIt func() error) (*Turn, error) {
	t := &Turn{root: root, me: holder{ID: rand.Text(), What: what}, done: make(chan struct{})}
	var seen holder
	since := time.Now()
	told := false
	for {
		var busy holder
		err := write(ctx, root, "Turn: "+what, func(p Page) (change map[string]string, err error) {
			if busy, err = p.turn(ctx); err != nil {
				return nil, err
			}
			if busy != seen {
				seen, since = busy, time.Now()
			}
			if busy.ID != "" && busy.ID != t.me.ID && time.Since(since) < pace.Stale {
				return nil, errBusy
			}
			return t.me.line(1)
		})
		if err == nil {
			t.me.Beat = 1
			break
		}
		if !errors.Is(err, errBusy) {
			return nil, err
		}
		if !told {
			if err := worthIt(); err != nil {
				return nil, err
			}
			fmt.Fprintf(out, "Another machine is merging: %s. Waiting for my turn...\n", busy.What)
			told, t.Waited = true, true
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pace.Look):
		}
	}
	beats, stop := context.WithCancel(ctx)
	t.stop = stop
	go func() {
		defer close(t.done)
		for {
			select {
			case <-beats.Done():
				return
			case <-time.After(pace.Beat):
				// One that fails is no reason to stop a long test: the next may work, and Hold
				// asks again before anything is merged.
				_ = t.Hold(beats)
			}
		}
	}()
	return t, nil
}

var errBusy = errors.New("another machine has the turn")

func (p Page) turn(ctx context.Context) (h holder, err error) {
	text, err := p.Read(ctx, turnFile)
	if err != nil || text == "" {
		return h, err
	}
	return h, json.Unmarshal([]byte(text), &h)
}

func (h holder) line(beat int) (map[string]string, error) {
	h.Beat = beat
	text, err := json.Marshal(h)
	return map[string]string{turnFile: string(text)}, err
}

// Hold gives a sign of life. When it returns nil, nobody else can have the turn for a while.
func (t *Turn) Hold(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := t.me.Beat + 1
	err := write(ctx, t.root, "Still: "+t.me.What, func(p Page) (map[string]string, error) {
		if now, err := p.turn(ctx); err != nil {
			return nil, err
		} else if now.ID != t.me.ID {
			return nil, ErrLost
		}
		return t.me.line(next)
	})
	if err == nil {
		t.me.Beat = next
	}
	return err
}

// Release gives the turn back, also when the merge was stopped. ended says how it went, such as
// Done, and why says more when there is more to say.
func (t *Turn) Release(ctx context.Context, ended, why string) error {
	t.stop()
	<-t.done
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	said := ended + ": " + t.me.What
	if why != "" {
		first, rest, _ := strings.Cut(why, "\n")
		said = strings.TrimSpace(said + ": " + first + "\n\n" + rest)
	}
	err := write(ctx, t.root, said, func(p Page) (map[string]string, error) {
		if now, err := p.turn(ctx); err != nil {
			return nil, err
		} else if now.ID != t.me.ID {
			return nil, ErrLost
		}
		return map[string]string{turnFile: ""}, nil
	})
	if errors.Is(err, ErrLost) {
		return nil // Somebody else has it. There is nothing to give back.
	}
	return err
}
