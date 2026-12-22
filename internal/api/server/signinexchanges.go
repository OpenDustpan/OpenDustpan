package server

import (
	"fmt"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// The limits of the token requests of the sign-in callbacks.
const (
	// maxExchanges is how many token requests to one identity provider run at
	// once.
	maxExchanges = 64
	// maxUsedStates bounds the memory of the used states. The entry that came
	// first goes first. The budget of each address still applies to a state that
	// went too early, and the identity provider accepts its code once.
	maxUsedStates = 100_000
)

// exchanges limits the token requests that the callbacks of this server cause:
// one for each state, and maxExchanges at once for each provider. It is in memory
// only, because no table holds the state of a sign-in. So each server of an
// installation counts by itself, and a restart forgets the used states.
type exchanges struct {
	used    map[session.Digest]struct{}
	running map[string]int
	order   []usedState
	mu      sync.Mutex
}

// usedState is one used state and the time at which its sign-in request ends.
type usedState struct {
	expiresAt time.Time
	digest    session.Digest
}

// newExchanges returns an exchanges that has seen no state.
func newExchanges() *exchanges {
	return &exchanges{
		used: map[session.Digest]struct{}{}, running: map[string]int{}, order: nil, mu: sync.Mutex{},
	}
}

// begin takes a place at the provider for the state with the digest of p, and
// returns the function that gives the place back. It returns session.ErrReplay
// for a state that a callback used before, and session.ErrMethodUnavailable when
// maxExchanges token requests to the provider run. The state is not used then. A nil
// p gives session.ErrRequestBinding.
func (e *exchanges) begin(p *session.PendingRedirect, now time.Time) (func(), error) {
	// Defense in depth: parseCallback gives each callback that it accepts a request.
	// This check stays so that a new caller cannot pass a callback without one.
	if p == nil {
		return nil, fmt.Errorf("%w: the callback has no sign-in request", session.ErrRequestBinding)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	e.forget(now)

	if _, ok := e.used[p.StateDigest]; ok {
		return nil, fmt.Errorf("%w: a callback used this state before", session.ErrReplay)
	}

	if e.running[p.ProviderID] >= maxExchanges {
		return nil, fmt.Errorf("%w: %d token requests to the provider run now", session.ErrMethodUnavailable,
			maxExchanges)
	}

	e.used[p.StateDigest] = struct{}{}
	e.order = append(e.order, usedState{expiresAt: p.StartedAt.Add(session.RequestLifetime), digest: p.StateDigest})
	e.running[p.ProviderID]++

	return func() { e.end(p.ProviderID) }, nil
}

// end gives back one place at the provider id.
func (e *exchanges) end(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.running[id]--
	if e.running[id] <= 0 {
		delete(e.running, id)
	}
}

// forget drops the states at the front that ended at now, and the first ones over
// the limit. A state that ended does not open any more, so it needs no entry.
func (e *exchanges) forget(now time.Time) {
	n := 0
	for n < len(e.order) && (len(e.order)-n >= maxUsedStates || !e.order[n].expiresAt.After(now)) {
		delete(e.used, e.order[n].digest)

		n++
	}

	e.order = e.order[n:]
}
