package session_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestSessionsRenew proves that a renewal returns the session as the store has
// it, that only the new secret works, and that the deadline does not move.
func TestSessionsRenew(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	old, oldSecret := f.start(t)

	if old.Generation != 1 {
		t.Fatalf("generation of the start = %d, want the stored 1", old.Generation)
	}

	bump := signInEntry()
	bump.At, bump.Namespace, bump.Kind, bump.Outcome = f.clock.Now(), audit.ServerScope, audit.KindChange,
		audit.OutcomeSuccess
	bump.Action, bump.Object = session.ActionGenerationBumped, principal.Ref(personID)

	g, err := f.store.BumpGeneration(t.Context(), personID, session.BumpPassword, old.Generation, bump)
	if err != nil {
		t.Fatalf("bump: %v", err)
	}

	f.clock.Add(time.Minute)

	next, secret, err := f.svc.Renew(t.Context(), signInEntry(), old, g)
	if err != nil {
		t.Fatalf("renew: %v", err)
	}

	m, err := f.svc.Authenticate(t.Context(), secret, requestEntry())
	if err != nil {
		t.Fatalf("authenticate the new secret: %v", err)
	}

	if next.ID != old.ID || next.Generation != g || m.Session.Generation != g ||
		!m.Session.CreatedAt.Equal(old.CreatedAt) || !next.CreatedAt.Equal(old.CreatedAt) {
		t.Fatalf(
			"renewed = %+v, stored = %+v; want %s with its start and the generation %d",
			next,
			m.Session,
			old.ID,
			g,
		)
	}

	_, authErr := f.svc.Authenticate(t.Context(), oldSecret, requestEntry())
	if !errors.Is(authErr, session.ErrUnauthenticated) {
		t.Fatalf("authenticate the old secret = %v, want ErrUnauthenticated", authErr)
	}
}

// acceptAll is a store that takes each renewal, so only the check of the
// service can refuse one.
type acceptAll struct{ session.Store }

func (acceptAll) RenewSession(context.Context, session.Session, uint64, session.Digest, audit.Entry) error {
	return nil
}

func TestSessionsRenewRefusesNoGeneration(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)
	old, _ := f.start(t)

	svc, err := session.NewSessions(session.SessionsConfig{
		Store: acceptAll{f.store}, Providers: nil, Inactivity: nil, Now: f.clock.Now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	if _, _, err := svc.Renew(t.Context(), signInEntry(), old, 0); !errors.Is(err, session.ErrInvalid) {
		t.Fatalf("renew with no generation = %v, want ErrInvalid", err)
	}
}

// noRead is a store that cannot read a session back.
type noRead struct{ session.Store }

var errNoRead = errors.New("no read")

func (noRead) GetSession(context.Context, string) (session.Session, error) {
	var none session.Session

	return none, errNoRead
}

// TestStartWithNoReadBackHasGeneration proves the store returns the generation
// at creation, even when the session cannot be read back.
func TestStartWithNoReadBackHasGeneration(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)

	svc, err := session.NewSessions(session.SessionsConfig{
		Store: noRead{f.store}, Providers: nil, Inactivity: nil, Now: f.clock.Now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	sess, _, err := svc.Start(t.Context(), signInEntry(), startInput(f.clock.Now()))
	if err != nil || sess.Generation != 1 {
		t.Fatalf("start = generation %d, %v; want 1 and no error", sess.Generation, err)
	}
}
