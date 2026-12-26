package session_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// endedByTime authenticates secret with a service over store and inactivity, after
// the time elapsed. It returns the error of time, or the zero value for another
// refusal. It fails the test when the session authenticates.
func (f sessionsFixture) endedByTime(
	t *testing.T, store session.Store, inactivity session.InactivityRule, secret session.Secret, elapsed time.Duration,
) session.EndedByTimeError {
	t.Helper()

	svc, err := session.NewSessions(session.SessionsConfig{
		Store: store, Providers: nil, Inactivity: inactivity, Now: f.clock.Now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	f.clock.Add(elapsed)

	m, err := svc.Authenticate(t.Context(), secret, requestEntry())
	if !errors.Is(err, session.ErrUnauthenticated) || m.Session.ID != "" {
		t.Fatalf("authenticate = session %q, %v; want none and ErrUnauthenticated", m.Session.ID, err)
	}

	ended, _ := errors.AsType[session.EndedByTimeError](err)

	return ended
}

// TestTimeGivesEndedByTimeError proves that each time limit gives the error with its
// status and the subject of the owner.
func TestTimeGivesEndedByTimeError(t *testing.T) {
	t.Parallel()

	for want, elapsed := range map[session.Status]time.Duration{
		session.StatusIdle:    session.DefaultIdle,
		session.StatusExpired: session.DefaultMaxLength,
	} {
		f := newSessionsFixture(t)
		_, secret := f.start(t)

		if got := f.endedByTime(t, f.store, nil, secret, elapsed); got.Status != want || got.Subject != "corp:alice" {
			t.Errorf("after %s: %+v, want the status %s of corp:alice", elapsed, got, want)
		}
	}
}

// serviceOwner is a store whose sessions belong to a service principal.
type serviceOwner struct{ session.Store }

// GetSessionByDigest returns the session with an owner of the kind service.
func (s serviceOwner) GetSessionByDigest(ctx context.Context, d session.Digest) (session.Match, error) {
	m, err := s.Store.GetSessionByDigest(ctx, d)
	m.Owner.Kind = principal.KindService

	return m, err
}

// TestOtherEndsGiveNoEndedByTimeError proves that a session past its time never names
// the time when something else ended it too: a sign-out, a disabled owner, another
// generation, a session with no generation, an owner that is not a person or an
// inactive account.
func TestOtherEndsGiveNoEndedByTimeError(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	sess, signedOut := f.start(t)
	_, secret := f.start(t)

	if err := f.svc.SignOut(t.Context(), signInEntry(), personID, sess.ID); err != nil {
		t.Fatalf("sign out: %v", err)
	}

	var (
		nobody   session.Owner
		noPolicy session.AccountPolicy
		none     session.EndedByTimeError
	)

	inactive := &fixedInactivity{inactive: true, mu: sync.Mutex{}, last: nobody, policy: noPolicy}
	otherGeneration := generationStore{Store: f.store, sessionGeneration: 1, storedGeneration: 2}

	f.clock.Add(session.DefaultMaxLength)

	if got := f.endedByTime(t, f.store, nil, signedOut, 0); got != none {
		t.Errorf("signed out: %+v, want no error of time", got)
	}

	if got := f.endedByTime(t, disabledOwner{f.store}, nil, secret, 0); got != none {
		t.Errorf("disabled owner: %+v, want no error of time", got)
	}

	if got := f.endedByTime(t, otherGeneration, nil, secret, 0); got != none {
		t.Errorf("other generation: %+v, want no error of time", got)
	}

	noGeneration := generationStore{Store: f.store, sessionGeneration: 0, storedGeneration: 0}
	if got := f.endedByTime(t, noGeneration, nil, secret, 0); got != none {
		t.Errorf("no generation: %+v, want no error of time", got)
	}

	if got := f.endedByTime(t, serviceOwner{f.store}, nil, secret, 0); got != none {
		t.Errorf("service principal: %+v, want no error of time", got)
	}

	if got := f.endedByTime(t, f.store, inactive, secret, 0); got != none {
		t.Errorf("inactive account: %+v, want no error of time", got)
	}
}
