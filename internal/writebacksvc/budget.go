package writebacksvc

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrTooManyStarts reports that the starts of write-back jobs used the budget of
// their Git host connection. Wait one minute.
var ErrTooManyStarts = errors.New("too many edits for this Git host connection")

// ErrTooManyViews reports that the views of edits used the budget of their Git
// host connection. Wait one minute.
var ErrTooManyViews = errors.New("too many views of edits for this Git host connection")

const (
	// startsPerWindow is the most starts of one connection that call the Git host
	// in one window. A later check can refuse such a start, so the limit of open
	// jobs does not bound the calls.
	//
	// All namespaces of one GitHub App share 80 signed requests in one minute on
	// one instance. At the first use of a connection, a start and a view cost two of
	// them, and a delivery three or four. They cost less while the server still has the
	// tokens of the connection. So the three budgets of one connection take at most 40
	// when no call needs a retry. The rest is for the retries, the cleanups and the
	// other connections.
	startsPerWindow = 5
	// viewsPerWindow is the most views of one connection that call the Git host
	// in one window. A view from memory does not count. The views have a budget of
	// their own, so that the views of one connection do not use up its starts.
	viewsPerWindow = 5
	// deliveriesPerWindow is the most deliveries of one connection that call the
	// Git host in one window. The next one waits in the queue.
	deliveriesPerWindow = 5
	window              = time.Minute
	// maxTurnWait is the longest wait of a delivery before it asks for its turn
	// again. The turns are in the memory of this instance, and a person can cancel
	// a job that has one, so a longer wait can be too long.
	maxTurnWait = 10 * window
)

// budget counts the uses of each connection on this instance in the last window.
type budget struct {
	mu   sync.Mutex
	used map[string]usage
	// most is the most uses of one connection in one window, and full is the error
	// of the next one.
	most int
	full error
}

// connectionKey is the key of the Git host connection id of ns in a budget.
func connectionKey(ns namespace.Name, id string) string { return ns.String() + "/" + id }

func newBudget(most int, full error) *budget {
	return &budget{mu: sync.Mutex{}, used: map[string]usage{}, most: most, full: full}
}

type usage struct {
	// taken holds the times of the uses, and turns the later times that turn gave.
	taken, turns []time.Time
}

// take counts one use of the connection key at now. It returns the error full of
// the budget when the connection has no use left.
func (b *budget) take(key string, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.use(key, now) {
		return fmt.Errorf("%w: the most is %d in one minute", b.full, b.most)
	}

	return nil
}

// turn counts one use of the connection key at now and returns zero. When the
// connection has no use left, it counts none and returns the wait until a use is
// free. Each caller that waits gets a time of its own, so that many of them do
// not come back at the same time for a few uses.
func (b *budget) turn(key string, now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.use(key, now) {
		return 0
	}

	u := b.used[key]
	all := slices.Concat(u.taken, u.turns)
	at := all[len(all)-b.most].Add(window)

	if at.Sub(now) > maxTurnWait {
		return maxTurnWait
	}

	u.turns = append(u.turns, at)
	b.used[key] = u

	return at.Sub(now)
}

// use counts one use of key at now, or returns false. The caller holds b.mu.
func (b *budget) use(key string, now time.Time) bool {
	// The map holds only the connections with a use in the last window or a turn.
	for k, u := range b.used {
		u.taken = slices.DeleteFunc(u.taken, func(at time.Time) bool { return now.Sub(at) >= window })
		u.turns = slices.DeleteFunc(u.turns, func(at time.Time) bool { return !at.After(now) })
		b.used[k] = u

		if len(u.taken)+len(u.turns) == 0 {
			delete(b.used, k)
		}
	}

	u := b.used[key]
	if len(u.taken) >= b.most {
		return false
	}

	u.taken = append(u.taken, now)
	b.used[key] = u

	return true
}

// errBusy reports that a delivery waits for its turn.
var errBusy = errors.New("the deliveries of this Git host connection used their share of the calls")

// waitError is errBusy with the time to wait.
type waitError struct{ after time.Duration }

func (e waitError) Error() string { return errBusy.Error() }

func (e waitError) Unwrap() error { return errBusy }

// waitOf returns the time that a delivery with the error err waits in the queue,
// and false when err is a different error. The budget of the app frees one call
// at a time, and a delivery needs several, so it waits for the whole window.
func waitOf(err error) (time.Duration, bool) {
	if w, ok := errors.AsType[waitError](err); ok {
		return w.after, true
	}

	return window, errors.Is(err, forge.ErrAppBudget)
}
