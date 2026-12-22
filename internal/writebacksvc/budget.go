package writebacksvc

import (
	"errors"
	"fmt"
	"sync"
	"time"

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
	startsPerWindow = 30
	// viewsPerWindow is the most views of one connection that call the Git host
	// in one window. The views have a budget of their own, so that they never stop
	// a start, and a start never stops an approver from reading the edits.
	viewsPerWindow = 60
	window         = time.Minute
)

// budget counts the uses of each connection on this instance.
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
	since time.Time
	count int
}

// take counts one use of the connection key at now. It returns the error full of
// the budget when the window of the connection is full.
func (b *budget) take(key string, now time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	// The map holds only the connections of the current window.
	for k, u := range b.used {
		if now.Sub(u.since) >= window {
			delete(b.used, k)
		}
	}

	u, ok := b.used[key]
	if !ok {
		u.since = now
	}

	if u.count >= b.most {
		return fmt.Errorf("%w: the most is %d in one minute", b.full, b.most)
	}

	u.count++
	b.used[key] = u

	return nil
}
