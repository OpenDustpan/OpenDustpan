package mfasvc

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// glassCountPause is the time from a failed assertion to the write of its count.
// The failures of that time have one run of writes, with one write for each failure
// up to the alert.
const glassCountPause = time.Second

// glassFailures holds the failed assertions that have no count in the store yet.
// The request of a failed assertion only leaves its failure here. So its answer
// does not wait for the count, and its time does not tell that the passkey is one
// of a break-glass account. RunGlassFailures writes the counts with one connection
// of the store, however many bad responses a person with a stolen credential ID
// sends.
type glassFailures struct {
	waiting map[string]*joinedFailures
	// wake has a value when a failure waits.
	wake chan struct{}
	mu   sync.Mutex
}

// joinedFailures is the failures of one person that wait. base is the audit entry
// of the last one.
type joinedFailures struct {
	base  audit.Entry
	count int
}

// newGlassFailures returns the failures of a process that has none.
func newGlassFailures() *glassFailures {
	return &glassFailures{waiting: map[string]*joinedFailures{}, wake: make(chan struct{}, 1), mu: sync.Mutex{}}
}

// join adds one failure of the person personID.
//
// The rule of the count stops at authgate.BreakGlassAlertLimit, whatever the count
// was before. So more failures than that change nothing, and join drops them.
func (g *glassFailures) join(personID string, base audit.Entry) {
	g.mu.Lock()
	defer g.mu.Unlock()

	f := g.waiting[personID]
	if f == nil {
		f = new(joinedFailures)
		g.waiting[personID] = f
	}

	f.base, f.count = base, min(f.count+1, authgate.BreakGlassAlertLimit)

	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// take returns the failures that wait, and forgets them.
func (g *glassFailures) take() map[string]*joinedFailures {
	g.mu.Lock()
	defer g.mu.Unlock()

	out := g.waiting
	g.waiting = map[string]*joinedFailures{}

	return out
}

// noteFailure leaves a failed assertion for the passkey key to the count of the
// break-glass accounts.
func (s *Service) noteFailure(base audit.Entry, key *mfa.Passkey) {
	if s.watch != nil {
		s.failures.join(key.PersonID, base)
	}
}

// RunGlassFailures writes the counts of the failed assertions until ctx is done.
// The caller then calls CountGlassFailures for the rest.
func (s *Service) RunGlassFailures(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.failures.wake:
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(glassCountPause):
		}

		// A stop of the server cannot keep the failures that this run took out of
		// the count.
		s.CountGlassFailures(context.WithoutCancel(ctx))
	}
}

// CountGlassFailures writes the counts of the failed assertions that wait, in
// denyTimeout at most, so that it cannot hold a stop of the server. A count that
// cannot be written is logged and lost: it never changed the answer of the
// sign-in, which was refused already.
func (s *Service) CountGlassFailures(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, denyTimeout)
	defer cancel()

	for personID, f := range s.failures.take() {
		s.countFailures(ctx, personID, f)
	}
}

// countFailures writes the failures f of the person personID to the count, when
// the person is a break-glass account.
func (s *Service) countFailures(ctx context.Context, personID string, f *joinedFailures) {
	p, err := s.watch.principals.GetPrincipal(ctx, personID)
	if err != nil {
		s.log.WarnContext(ctx, "the person of a failed assertion cannot be read", slog.String("error", err.Error()))

		return
	}

	if !p.BreakGlass {
		return
	}

	for range f.count {
		_, err = s.watch.counter.AddNameFailure(ctx, authgate.NameFailure{
			Events: s.breakGlassEvents(
				f.base,
				principal.Ref(p.ID),
			),
			Scope: authgate.ScopeBreakGlass,
			Name:  p.ID,
			Sub:   "",
			Rule:  authgate.BreakGlassRule(),
		})
		if errors.Is(err, authgate.ErrNameLocked) {
			// The alert is out, and no failure counts until its hour ends.
			return
		}

		if err != nil {
			s.log.ErrorContext(ctx, "the failed assertions for a break-glass account were not counted",
				slog.String("error", err.Error()))

			return
		}
	}
}
