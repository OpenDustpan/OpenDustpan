package postgres_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
)

// TestBreakGlassSweepExemptionRefusesEntryOutsideServerScope proves that the
// PostgreSQL sweep checks the exemption record that the entry function
// returns: an entry of a namespace scope is refused with
// audit.ErrInvalidEntry, the transaction rolls back, the break-glass account
// stays enabled, and no scope gets an entry. The test sends the entry
// function straight to the store, so the service does not build the entry.
func TestBreakGlassSweepExemptionRefusesEntryOutsideServerScope(t *testing.T) {
	t.Parallel()

	f := newPostgresSweepFixture(t)
	bg := f.seed(t)
	before := f.serverEntryCount(t)

	sweepEntry := accesstoken.SweepEntry()
	res, err := f.store.SweepInactive(t.Context(),
		accesstoken.Sweep{Inactivity: time.Hour, Tokens: false, Accounts: true},
		func(at time.Time, object string) audit.Entry {
			e := sweepEntry
			e.At = at
			e.Namespace = "team-a"
			e.Kind = audit.KindChange
			e.Outcome = audit.OutcomeSuccess
			e.Object = object

			return e
		})
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("sweep with an exemption record of a namespace = %+v, %v; want audit.ErrInvalidEntry", res, err)
	}

	stored, getErr := f.principals.GetPrincipal(t.Context(), bg.ID)
	if getErr != nil || !stored.DisabledAt.IsZero() {
		t.Fatalf("break-glass account after the refused sweep = %+v, %v; want it enabled", stored, getErr)
	}

	if after := f.serverEntryCount(t); after != before {
		t.Fatalf("server audit entries after the refused sweep = %d, want %d", after, before)
	}

	listing, listErr := f.store.List(t.Context(), "team-a", audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if listErr != nil || len(listing.Entries) != 0 {
		t.Fatalf("team-a entries after the refused sweep = %+v, %v; want none", listing.Entries, listErr)
	}
}
