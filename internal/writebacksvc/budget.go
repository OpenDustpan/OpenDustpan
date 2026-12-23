package writebacksvc

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrTooManyStarts reports that the starts of write-back jobs used the budget of
// their Git host connection. Wait one minute.
var ErrTooManyStarts = errors.New("too many edits for this Git host connection")

const (
	// startsPerWindow is the most starts of one connection that call the Git host
	// in one window. A later check can refuse such a start, so the limit of open
	// jobs does not bound the calls.
	startsPerWindow = 30
	startWindow     = time.Minute
)

// budget counts the starts of each connection on this instance.
type budget struct {
	mu   sync.Mutex
	used map[string]usage
}

type usage struct {
	since time.Time
	count int
}

// take counts one start of the connection key at now. It returns
// ErrTooManyStarts when the window of the connection is full.
func (b *budget) take(key string, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	// The map holds only the connections of the current window.
	for k, u := range b.used {
		if now.Sub(u.since) >= startWindow {
			delete(b.used, k)
		}
	}

	u, ok := b.used[key]
	if !ok {
		u.since = now
	}

	if u.count >= startsPerWindow {
		return fmt.Errorf("%w: the most is %d in one minute", ErrTooManyStarts, startsPerWindow)
	}

	u.count++
	b.used[key] = u

	return nil
}
