package sessiontest

import (
	"context"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// renewal is a renewal of the session ses-1 of prn-1 with the generation g.
type renewal struct {
	ID          string
	PrincipalID string
	Generation  uint64
}

// renewalOf returns a renewal of the session ses-1 of prn-1 with the generation g.
func renewalOf(g uint64) renewal {
	return renewal{ID: "ses-1", PrincipalID: "prn-1", Generation: g}
}

// renew sends the renewal r with the digest d and the entry e to the store.
func renew(ctx context.Context, s Store, r renewal, d int, e audit.Entry) error {
	var target session.Session

	target.ID, target.PrincipalID = r.ID, r.PrincipalID

	return s.RenewSession(ctx, target, r.Generation, digest(d), e)
}

// renewableSession makes the session ses-1 of prn-1 with the digest 1 and the
// generation 1, and bumps the generation of prn-1 to 2.
func renewableSession(t *testing.T, s Store) session.Session {
	t.Helper()

	mustPerson(t, s, "prn-1")

	ss := newSession("ses-1", "prn-1", at(5))
	mustSession(t, s, ss, digest(1))

	g, err := s.BumpGeneration(t.Context(), "prn-1", session.BumpPassword, 1, bumpEntry("prn-1", at(6)))
	if err != nil || g != 2 {
		t.Fatalf("bump = %d, %v; want 2", g, err)
	}

	return ss
}

// wantNotRenewed fails unless ses-1 still has the generation 1 and its first
// secret.
func wantNotRenewed(t *testing.T, s Store, what string) {
	t.Helper()

	m, err := s.GetSessionByDigest(t.Context(), digest(1))
	if err != nil || m.Session.ID != "ses-1" || m.Session.Generation != 1 {
		t.Fatalf("%s: session of the first secret = %s, generation %d, %v; want ses-1 unchanged",
			what, m.Session.ID, m.Session.Generation, err)
	}
}

// testRenew proves that a renewal changes the secret and the generation and
// nothing else, so that no deadline of the session moves.
func testRenew(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()
	ss := renewableSession(t, s)

	if err := renew(ctx, s, renewalOf(2), 2, entry("ses-1", at(7))); err != nil {
		t.Fatalf("renew: %v", err)
	}

	m, err := s.GetSessionByDigest(ctx, digest(2))
	if err != nil {
		t.Fatalf("lookup of the new secret: %v", err)
	}

	equalSession(t, m.Session, ss)

	if m.Session.Generation != 2 || m.Generation != 2 {
		t.Fatalf("generations after a renewal = %d and %d, want 2 and 2", m.Session.Generation, m.Generation)
	}

	_, err = s.GetSessionByDigest(ctx, digest(1))
	wantErr(t, "lookup of the old secret", err, session.ErrNotFound)
	wantErr(t, "second renewal with one generation",
		renew(ctx, s, renewalOf(2), 3, entry("ses-1", at(8))), session.ErrGenerationChanged)
}

// testRenewRefusals sends each renewal that no change of a credential makes
// straight to the store. Each one changes nothing.
func testRenewRefusals(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	renewableSession(t, s)
	mustPerson(t, s, "prn-2")
	mustSession(t, s, newSession("ses-2", "prn-2", at(5)), digest(5))

	// prn-2 has the generation of the renewals, so only the owner of the
	// session can refuse one of them for prn-2.
	if _, err := s.BumpGeneration(ctx, "prn-2", session.BumpPassword, 1, bumpEntry("prn-2", at(6))); err != nil {
		t.Fatalf("bump prn-2: %v", err)
	}

	cases := []struct {
		want  error
		name  string
		r     renewal
		entry audit.Entry
		d     int
	}{
		{name: "no generation", r: renewalOf(0), d: 2, entry: entry("ses-1", at(7)), want: session.ErrInvalid},
		{
			name: "no session", r: renewal{ID: "", PrincipalID: "prn-1", Generation: 2}, d: 2,
			entry: entry("ses-1", at(7)), want: session.ErrInvalid,
		},
		{
			name: "unknown session", r: renewal{ID: "ses-9", PrincipalID: "prn-1", Generation: 2}, d: 2,
			entry: entry("ses-9", at(7)), want: session.ErrNotFound,
		},
		{
			name: "session of another person", r: renewal{ID: "ses-1", PrincipalID: "prn-2", Generation: 2},
			d: 2, entry: entry("ses-1", at(7)), want: session.ErrNotFound,
		},
		{
			name: "generation of no change", r: renewalOf(1), d: 2, entry: entry("ses-1", at(7)),
			want: session.ErrGenerationChanged,
		},
		{
			name: "generation after the stored one", r: renewalOf(3), d: 2, entry: entry("ses-1", at(7)),
			want: session.ErrGenerationChanged,
		},
		{
			name: "secret of another session", r: renewalOf(2), d: 5, entry: entry("ses-1", at(7)),
			want: session.ErrAlreadyExists,
		},
		{
			name: "entry that the audit log refuses", r: renewalOf(2), d: 2, entry: refused("ses-1", at(7)),
			want: audit.ErrInvalidEntry,
		},
	}

	for i := range cases {
		tc := &cases[i]
		wantErr(t, tc.name, renew(ctx, s, tc.r, tc.d, tc.entry), tc.want)
		wantNotRenewed(t, s, tc.name)
	}
}

// testRenewEnded proves that a sign-out that commits before the renewal wins:
// the session stays ended.
func testRenewEnded(t *testing.T, s Store) {
	t.Helper()

	ctx := t.Context()

	renewableSession(t, s)

	if err := s.EndSession(ctx, "ses-1", session.ReasonSignOut, entry("ses-1", at(7))); err != nil {
		t.Fatalf("end: %v", err)
	}

	wantErr(t, "renewal of an ended session",
		renew(ctx, s, renewalOf(2), 2, entry("ses-1", at(8))), session.ErrEnded)
	wantNotRenewed(t, s, "after the refused renewal")
}

// testRenewDisabled proves that a renewal does not bring back the session of a
// disabled person.
func testRenewDisabled(t *testing.T, s Store) {
	t.Helper()

	old := testNow().Add(-3 * sweepPeriod)

	mustPrincipalAt(t, s, "prn-1", principal.KindPerson, old)
	mustSession(t, s, newSession("ses-1", "prn-1", old), digest(1))

	if _, err := s.BumpGeneration(t.Context(), "prn-1", session.BumpPassword, 1, bumpEntry("prn-1", old)); err != nil {
		t.Fatalf("bump: %v", err)
	}

	if res := mustSweep(t, s); !slices.Equal(res.Principals, []string{"prn-1"}) {
		t.Fatalf("sweep disabled %v, want [prn-1]", res.Principals)
	}

	wantErr(t, "renewal for a disabled person",
		renew(t.Context(), s, renewalOf(2), 2, entry("ses-1", at(8))), session.ErrPrincipalDisabled)
	wantNotRenewed(t, s, "after the refused renewal")
}
