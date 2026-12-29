package server

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/session"
)

// The limits of the token requests of the sign-in callbacks.
const (
	// maxExchanges is how many token requests to one identity provider run at
	// once.
	maxExchanges = 64
	// exchangeWait is how long a callback waits for a place when maxExchanges
	// token requests run.
	exchangeWait = 3 * time.Second
	// exchangeRetryAfter is the wait that the answer names when no place came
	// free.
	exchangeRetryAfter = 5 * time.Second
	// maxUsedStates bounds the memory of the used states. The entry that came
	// first goes first. The budget of each address still applies to a state that
	// went too early, and the identity provider accepts its code once.
	maxUsedStates = 100_000
)

// ExchangeLimit is what the limit of the token requests did to a callback.
type ExchangeLimit string

// The values of ExchangeLimit.
const (
	// ExchangeWaited is a callback that had to wait for a place.
	ExchangeWaited ExchangeLimit = "waited"
	// ExchangeRefused is a callback that got no place.
	ExchangeRefused ExchangeLimit = "refused"
)

// errProviderBusy reports a callback that got no place at the provider.
var errProviderBusy = fmt.Errorf("%w: %d token requests to the provider run now", session.ErrMethodUnavailable,
	maxExchanges)

// errSignInBusy is the answer to errProviderBusy.
var errSignInBusy = &codedError{
	status: http.StatusServiceUnavailable, code: errcode.SignInProviderBusy, args: nil,
	message: "too many sign-ins wait for the identity provider: start the sign-in again in 5 seconds",
}

// exchanges limits the token requests that the callbacks of this server cause:
// one for each state, and maxExchanges at once for each provider. It is in memory
// only, because no table holds the state of a sign-in. So each server of an
// installation counts by itself, and a restart forgets the used states.
type exchanges struct {
	used map[session.Digest]struct{}
	// places holds one full slot for each token request that runs, by the ID of
	// the provider. Only a configured provider gets here, so the map stays small.
	places map[string]chan struct{}
	// onLimit is called for each callback that waits or that gets no place.
	onLimit func(ExchangeLimit)
	order   []usedState
	mu      sync.Mutex
}

// usedState is one used state and the time at which its sign-in request ends.
type usedState struct {
	expiresAt time.Time
	digest    session.Digest
}

// newExchanges returns an exchanges that has seen no state. A nil onLimit means
// no call.
func newExchanges(onLimit func(ExchangeLimit)) *exchanges {
	if onLimit == nil {
		onLimit = func(ExchangeLimit) {}
	}

	return &exchanges{
		used: map[session.Digest]struct{}{}, places: map[string]chan struct{}{}, onLimit: onLimit, order: nil,
		mu: sync.Mutex{},
	}
}

// begin uses the state of the request p and takes a place at its provider. It
// returns the function that gives the place back. When maxExchanges token requests
// run, it waits exchangeWait for a place. The callbacks that wait get their places in
// the order in which they came.
//
// It returns session.ErrReplay for a state that a callback used before,
// session.ErrRequestBinding for a nil p and for a request that ended at now, and
// errProviderBusy when no place came free. It returns session.ErrMethodUnavailable
// when ctx ends. The state is used in the last two cases too.
func (e *exchanges) begin(ctx context.Context, p *session.PendingRedirect, now time.Time) (func(), error) {
	// Defense in depth: parseCallback gives each callback that it accepts a request.
	// This check stays so that a new caller cannot pass a callback without one.
	if p == nil {
		return nil, fmt.Errorf("%w: the callback has no sign-in request", session.ErrRequestBinding)
	}

	place, err := e.use(p, now)
	if err != nil {
		return nil, err
	}

	end := func() { <-place }

	select {
	case place <- struct{}{}:
		return end, nil
	default:
		e.onLimit(ExchangeWaited)
	}

	timer := time.NewTimer(exchangeWait)
	defer timer.Stop()

	select {
	case place <- struct{}{}:
		return end, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: wait for a token request: %w", session.ErrMethodUnavailable, ctx.Err())
	case <-timer.C:
		e.onLimit(ExchangeRefused)

		return nil, errProviderBusy
	}
}

// use records the state of p, and returns the places of its provider.
func (e *exchanges) use(p *session.PendingRedirect, now time.Time) (chan struct{}, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	// The cookie opened a moment ago, and the request can end since then. An
	// ended request has no entry any more, so it must not pass as a new one.
	expiresAt := p.StartedAt.Add(session.RequestLifetime)
	if !expiresAt.After(now) {
		return nil, fmt.Errorf("%w: the sign-in request expired", session.ErrRequestBinding)
	}

	e.forget(now)

	if _, ok := e.used[p.StateDigest]; ok {
		return nil, fmt.Errorf("%w: a callback used this state before", session.ErrReplay)
	}

	e.used[p.StateDigest] = struct{}{}
	e.order = append(e.order, usedState{expiresAt: expiresAt, digest: p.StateDigest})

	place, ok := e.places[p.ProviderID]
	if !ok {
		place = make(chan struct{}, maxExchanges)
		e.places[p.ProviderID] = place
	}

	return place, nil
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
