// Package turngate bounds the work that runs at the same time and gives the
// sources of the work turns. A source that sends much work waits behind its own
// work: it takes one place in each turn, as every other source does. The gate
// refuses nothing by itself. The context of the caller ends the wait.
package turngate

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
)

// NoLimit is a count of places that never fills.
const NoLimit = 0

// ErrWaitEnded reports a wait that the context ended before a place was free.
var ErrWaitEnded = errors.New("no place was free before the wait ended")

// Gate is a set of places. Its zero value has no limit. It is safe for
// concurrent use.
type Gate struct {
	// sources holds each source with a place or a waiter, so that the map is
	// as large as the work in the gate and no larger.
	sources map[string]*source
	// turns holds the sources that have a waiter and can take a place, in the
	// order of their turns.
	turns     list.List
	mu        sync.Mutex
	places    int
	perSource int
	held      int
}

// source is the state of one source. turn is its element of Gate.turns, or nil.
type source struct {
	turn    *list.Element
	key     string
	waiters list.List
	held    int
}

// waiter is one call of Enter that waits. granted is closed, under the lock of
// the gate, when the waiter gets its place.
type waiter struct {
	granted chan struct{}
}

// New returns a Gate with places places, of which one source holds at most
// perSource at a time. NoLimit, or a number below it, sets no limit.
func New(places, perSource int) *Gate {
	return &Gate{
		sources: map[string]*source{}, turns: list.List{}, mu: sync.Mutex{},
		places: places, perSource: perSource, held: 0,
	}
}

// Enter returns when the source key has a place, with the function that gives
// the place back. The function can run more than one time. Enter returns
// ErrWaitEnded when ctx ends before a place is free. A free place needs no wait,
// so Enter then takes it also with a ctx that ended.
func (g *Gate) Enter(ctx context.Context, key string) (func(), error) {
	s, w, el := g.join(key)

	select {
	case <-w.granted:
		return g.leaver(s), nil
	case <-ctx.Done():
	}

	if g.giveUp(s, w, el) {
		return nil, fmt.Errorf("%w: %w", ErrWaitEnded, ctx.Err())
	}

	// The place was free at once, or it came at the same moment as the end of
	// the wait. The caller has it, so the caller gets it.
	return g.leaver(s), nil
}

// Waiting returns the count of the calls that wait.
func (g *Gate) Waiting() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	n := 0
	for _, s := range g.sources {
		n += s.waiters.Len()
	}

	return n
}

// Held returns the count of the places that are taken.
func (g *Gate) Held() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.held
}

// join adds a waiter for the source key and gives out the free places. A
// waiter that can go at once has its place when join returns.
func (g *Gate) join(key string) (*source, *waiter, *list.Element) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.sources == nil {
		g.sources = map[string]*source{}
	}

	s, ok := g.sources[key]
	if !ok {
		s = &source{turn: nil, key: key, waiters: list.List{}, held: 0}
		g.sources[key] = s
	}

	w := &waiter{granted: make(chan struct{})}
	el := s.waiters.PushBack(w)

	g.settleLocked(s)
	g.grantLocked()

	return s, w, el
}

// giveUp takes the waiter w of s out. It returns false when w has a place
// already.
func (g *Gate) giveUp(s *source, w *waiter, el *list.Element) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	select {
	case <-w.granted:
		return false
	default:
	}

	s.waiters.Remove(el)
	g.settleLocked(s)

	return true
}

// leaver returns the function that gives one place of s back.
func (g *Gate) leaver(s *source) func() {
	var once sync.Once

	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()

			g.held--
			s.held--

			g.settleLocked(s)
			g.grantLocked()
		})
	}
}

// grantLocked gives the free places to the waiters, one for each source in
// turn.
func (g *Gate) grantLocked() {
	for g.places <= NoLimit || g.held < g.places {
		front := g.turns.Front()
		if front == nil {
			return
		}

		s, ok := front.Value.(*source)
		if !ok {
			g.turns.Remove(front)

			continue
		}

		if w, isWaiter := s.waiters.Remove(s.waiters.Front()).(*waiter); isWaiter {
			g.held++
			s.held++

			close(w.granted)
		}

		// The source goes to the end of the turns, or out of them.
		g.turns.MoveToBack(front)
		g.settleLocked(s)
	}
}

// settleLocked puts s into the turns when it has a waiter and can take a place,
// and takes it out when not. It forgets a source with no place and no waiter.
func (g *Gate) settleLocked(s *source) {
	ready := s.waiters.Len() > 0 && (g.perSource <= NoLimit || s.held < g.perSource)

	switch {
	case ready && s.turn == nil:
		s.turn = g.turns.PushBack(s)
	case !ready && s.turn != nil:
		g.turns.Remove(s.turn)
		s.turn = nil
	default:
		// The source has its right place already.
	}

	if s.held == 0 && s.waiters.Len() == 0 {
		delete(g.sources, s.key)
	}
}
