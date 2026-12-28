package session_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// generationStore is a store whose lookup changes the generations that the
// database answered, as a changed row or a bump between two reads would.
type generationStore struct {
	*sqlite.Store

	sessionGeneration uint64
	storedGeneration  uint64
}

func (g generationStore) GetSessionByDigest(ctx context.Context, d session.Digest) (session.Match, error) {
	m, err := g.Store.GetSessionByDigest(ctx, d)
	if err != nil {
		return m, err
	}

	m.Session.Generation = g.sessionGeneration
	m.Generation = g.storedGeneration

	return m, nil
}

// TestAuthenticateRefusesAnotherGeneration sends hostile generations
// directly to the check of Authenticate, as if the store had passed them: a
// session whose generation is not the stored generation of its owner, and a
// generation that no principal has, never authenticate.
func TestAuthenticateRefusesAnotherGeneration(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name            string
		session, stored uint64
		wantErr         bool
	}{
		{name: "same generation", session: 3, stored: 3, wantErr: false},
		{name: "older session", session: 2, stored: 3, wantErr: true},
		{name: "newer session", session: 4, stored: 3, wantErr: true},
		{name: "zero on both sides", session: 0, stored: 0, wantErr: true},
		{name: "zero session from before the column", session: 0, stored: 1, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newSessionsFixture(t)
			_, secret := f.start(t)

			svc, err := session.NewSessions(session.SessionsConfig{
				Store:     generationStore{Store: f.store, sessionGeneration: tc.session, storedGeneration: tc.stored},
				Providers: nil, Inactivity: nil, Now: f.clock.Now,
			})
			if err != nil {
				t.Fatalf("sessions: %v", err)
			}

			_, err = svc.Authenticate(t.Context(), secret, requestEntry())

			switch {
			case tc.wantErr && !errors.Is(err, session.ErrUnauthenticated):
				t.Fatalf("authenticate = %v, want ErrUnauthenticated", err)
			case tc.wantErr && !errors.Is(err, session.ErrGenerationChanged):
				t.Fatalf("authenticate = %v, want ErrGenerationChanged", err)
			case !tc.wantErr && err != nil:
				t.Fatalf("authenticate = %v, want nil", err)
			default:
			}
		})
	}
}

// forgetfulStore stores each session and answers it with no session generation, as
// a faulty adapter would.
type forgetfulStore struct {
	*sqlite.Store
}

func (f forgetfulStore) CreateSession(
	ctx context.Context, s session.Session, d session.Digest, e audit.Entry,
) (session.Session, error) {
	stored, err := f.Store.CreateSession(ctx, s, d, e)
	stored.Generation = 0

	return stored, err
}

// TestStartRefusesAStoreWithNoGeneration proves that Start gives no session and no
// secret when the store does not answer the session generation.
func TestStartRefusesAStoreWithNoGeneration(t *testing.T) {
	t.Parallel()

	f := newSessionsFixture(t)

	svc, err := session.NewSessions(session.SessionsConfig{
		Store: forgetfulStore{Store: f.store}, Providers: nil, Inactivity: nil, Now: f.clock.Now,
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	sess, secret, err := svc.Start(t.Context(), signInEntry(), startInput(f.clock.Now()))
	if err == nil || sess.ID != "" || secret.Reveal() != (session.Secret{}).Reveal() {
		t.Fatalf("start = %+v, %v; want an error and no session", sess, err)
	}
}
