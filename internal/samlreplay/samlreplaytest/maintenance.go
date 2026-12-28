package samlreplaytest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// MaintenanceStore is the store that RunInMaintenance needs: the
// ports of the one-use records of a sign-in and the installation state port.
type MaintenanceStore interface {
	session.TicketStore
	samlreplay.Store
	maintenance.Store
}

// RunInMaintenance checks that a use of a ticket or of an assertion fails in
// maintenance mode and writes no record. A restore replaces the tables in that
// mode, so a use could get lost, and the ticket or the assertion would work again.
func RunInMaintenance(t *testing.T, newStore func(t *testing.T) MaintenanceStore) {
	t.Helper()

	s := newStore(t)
	ctx := t.Context()
	at := suiteStart()

	uses := []struct {
		run  func() error
		name string
	}{
		{name: "use ticket", run: func() error {
			return s.UseTicket(ctx, suiteProvider, session.TicketDigest{1}, at, at.Add(time.Minute))
		}},
		{name: "use assertion", run: func() error {
			return s.UseAssertion(ctx, suiteProvider, samlreplay.Digest{1}, at, at.Add(time.Minute))
		}},
	}

	if err := s.SetState(ctx, maintenance.StateMaintenance); err != nil {
		t.Fatalf("set installation state to maintenance: %v", err)
	}

	for _, u := range uses {
		if err := u.run(); !errors.Is(err, maintenance.ErrInMaintenance) {
			t.Fatalf("%s in maintenance mode: err = %v, want ErrInMaintenance", u.name, err)
		}
	}

	if err := s.SetState(ctx, maintenance.StateNormal); err != nil {
		t.Fatalf("set installation state to normal: %v", err)
	}

	// The refused use wrote no record, so the first use after it passes.
	for _, u := range uses {
		if err := u.run(); err != nil {
			t.Fatalf("%s after maintenance mode: %v", u.name, err)
		}
	}
}
