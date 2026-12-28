package dustpan

import (
	"bytes"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinchallenge"
	"opendustpan.org/opendustpan/internal/sqlitetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestPruneSignInRequestsOnce proves that the server deletes the sign-in
// requests that expired, and keeps the others.
func TestPruneSignInRequestsOnce(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	var offset atomic.Int64

	start := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return start.Add(time.Duration(offset.Load())) }

	sessions, err := session.NewSessions(
		session.SessionsConfig{Store: st, Providers: nil, Inactivity: nil, Now: now},
	)
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	for range 2 {
		state, stateErr := session.NewSecret()
		if stateErr != nil {
			t.Fatalf("state: %v", stateErr)
		}

		begin := session.Begin{
			State: state, Method: session.MethodOIDC, Provider: "corp", Nonce: "n-0S6_WzA2Mj-rG7k3QpL",
			Verifier: "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk", ReturnPath: "/", MaxAge: 0, HasMaxAge: false,
		}
		if beginErr := sessions.BeginRequest(t.Context(), begin); beginErr != nil {
			t.Fatalf("begin: %v", beginErr)
		}
	}

	log := &bytes.Buffer{}
	srv := sweepChainServer(t, log, nil, nil, nil)
	srv.signInRequests = sessions

	srv.pruneSignInRequestsOnce(t.Context())

	if strings.Contains(log.String(), "pruned") {
		t.Fatalf("prune before the lifetime logged %q, want no prune", log.String())
	}

	offset.Store(int64(session.RequestLifetime))
	srv.pruneSignInRequestsOnce(t.Context())

	if !strings.Contains(log.String(), "pruned the expired sign-in requests") ||
		!strings.Contains(log.String(), "requests=2") {
		t.Fatalf("log = %q, want a prune of 2 requests", log.String())
	}
}

// TestPruneUsedSignInResponses proves that the same step deletes the ended
// records of used sign-in responses, and keeps the others.
func TestPruneUsedSignInResponses(t *testing.T) {
	t.Parallel()

	st, err := sqlite.Open(t.Context(), sqlitetest.Path(t))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	at := time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)

	sessions, err := session.NewSessions(session.SessionsConfig{
		Store: st, Providers: nil, Inactivity: nil, Now: func() time.Time { return at },
	})
	if err != nil {
		t.Fatalf("sessions: %v", err)
	}

	ended, kept := session.TicketDigest{1}, session.TicketDigest{2}
	use := func(d session.TicketDigest, usedAt time.Time) error {
		return st.UseTicket(t.Context(), signinchallenge.Records, d, usedAt, usedAt.Add(time.Minute))
	}

	if err := errors.Join(use(ended, at.Add(-time.Hour)), use(kept, at)); err != nil {
		t.Fatalf("use of the responses: %v", err)
	}

	log := &bytes.Buffer{}
	srv := sweepChainServer(t, log, nil, nil, nil)
	srv.signInRequests, srv.usedTickets = sessions, &usedTicketStore{TicketStore: st}
	srv.now = sessions.Now
	srv.pruneSignInRequestsOnce(t.Context())

	if !strings.Contains(log.String(), "pruned the used sign-in responses") ||
		!strings.Contains(log.String(), "tickets=1") {
		t.Fatalf("log = %q, want a prune of 1 record", log.String())
	}

	if err := use(kept, at); !errors.Is(err, session.ErrReplay) {
		t.Fatalf("second use after the prune: err = %v, want ErrReplay", err)
	}
}

// TestNewServerPrunesTheUsedSignInResponses proves that NewServer wires the
// store of the used responses into the prune step.
func TestNewServerPrunesTheUsedSignInResponses(t *testing.T) {
	t.Parallel()

	w := newWiredSignIn(t, nil)
	past := w.clock.Now().Add(-time.Hour)

	err := w.store.UseTicket(
		t.Context(), signinchallenge.Records, session.TicketDigest{1}, past, past.Add(time.Minute),
	)
	if err != nil {
		t.Fatalf("use of a response: %v", err)
	}

	w.srv.pruneSignInRequestsOnce(t.Context())

	n, err := w.store.PruneTickets(t.Context(), w.clock.Now())
	if err != nil || n != 0 {
		t.Fatalf("records after the prune of the server = %d, %v, want 0", n, err)
	}
}
