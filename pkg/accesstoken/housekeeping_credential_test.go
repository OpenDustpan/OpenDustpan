package accesstoken_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// housekeepingRecords returns the seeded record of each housekeeping
// principal, and a planted record whose ID alone looks like one: no API
// makes such a row, but a restore or a row of another version could.
func housekeepingRecords(t *testing.T, f *fixture) []principal.Principal {
	t.Helper()

	var out []principal.Principal

	for _, purpose := range principal.HousekeepingPurposes() {
		p, err := f.store.GetPrincipal(t.Context(), purpose.ID())
		if err != nil {
			t.Fatalf("read the principal of %s: %v", purpose.Name(), err)
		}

		out = append(out, p)
	}

	return append(out, plantServiceRecord(t, f, "prn-housekeeping-planted", "planted-sweep", principal.KindService))
}

// TestCreateRefusesAHousekeepingPrincipal proves the layer of the token
// service: an administrator gets no token of a housekeeping principal, and
// the refusal wraps ErrHousekeepingPrincipal.
func TestCreateRefusesAHousekeepingPrincipal(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)

	for _, rec := range housekeepingRecords(t, &f) {
		in := accesstoken.Input{ExpiresAt: time.Time{}, PrincipalID: rec.ID, Name: "mint"}

		_, _, err := f.svc.Create(t.Context(), admin(), caller(), accesstoken.ScopeService, in)
		if !errors.Is(err, principal.ErrHousekeepingPrincipal) || !errors.Is(err, accesstoken.ErrNoTokenForKind) {
			t.Errorf("%s: Create = %v, want ErrHousekeepingPrincipal and ErrNoTokenForKind", rec.ID, err)
		}

		page, err := f.svc.List(t.Context(), accesstoken.PageRequest{
			PrincipalID: rec.ID, Cursor: "", Filter: accesstoken.FilterAll, Limit: 0,
		})
		if err != nil || page.Total != 0 {
			t.Errorf("%s: tokens = %d, %v; want none", rec.ID, page.Total, err)
		}
	}
}

// TestAuthenticateRefusesATokenOfAHousekeepingPrincipal proves that a token
// row of a housekeeping principal authenticates nothing and returns no
// principal, with the reason of a housekeeping principal.
func TestAuthenticateRefusesATokenOfAHousekeepingPrincipal(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)

	for i, rec := range housekeepingRecords(t, &f) {
		secret := plantServiceTokenWithID(t, &f, rec, "tok-planted-"+string(rune('a'+i)))

		got, err := f.svc.AuthenticateToken(t.Context(), secret.Reveal())
		if !errors.Is(err, identity.ErrUnauthenticated) || !errors.Is(err, principal.ErrHousekeepingPrincipal) {
			t.Errorf("%s: AuthenticateToken = %v, want ErrUnauthenticated and ErrHousekeepingPrincipal", rec.ID, err)
		}

		refusal, ok := errors.AsType[*accesstoken.RefusalError](err)
		if !ok || refusal.Reason != accesstoken.ReasonHousekeeping {
			t.Errorf("%s: refusal = %v, want the reason %q", rec.ID, err, accesstoken.ReasonHousekeeping)
		}

		if got.Subject != "" || got.Admin || got.TokenID != "" {
			t.Errorf("%s: AuthenticateToken returned the principal %+v with an error", rec.ID, got)
		}
	}
}

// TestRotateRefusesATokenOfAHousekeepingPrincipal proves that a planted token
// of a housekeeping principal cannot be rotated into a new one.
func TestRotateRefusesATokenOfAHousekeepingPrincipal(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	rec := housekeepingRecords(t, &f)[0]
	plantServiceTokenWithID(t, &f, rec, "tok-planted")

	_, _, err := f.svc.Rotate(t.Context(), admin(), caller(), accesstoken.RotateInput{
		OldEndsAt: nil, ExpiresAt: time.Time{}, ID: "tok-planted", Scope: accesstoken.ScopeService,
	})
	if !errors.Is(err, accesstoken.ErrNoTokenForKind) || !errors.Is(err, principal.ErrHousekeepingPrincipal) {
		t.Fatalf("Rotate = %v, want ErrNoTokenForKind and ErrHousekeepingPrincipal", err)
	}
}
