package mfasvc_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// rotateSpy counts the calls of the store method that starts the rotation
// transaction.
type rotateSpy struct {
	*sqlite.Store

	calls *atomic.Int32
}

func (s rotateSpy) RotatePasskey(
	ctx context.Context, personID, oldID string, next mfa.Passkey, e audit.Entry,
) error {
	s.calls.Add(1)

	return s.Store.RotatePasskey(ctx, personID, oldID, next, e)
}

// reachCase is one row of TestBreakGlassRotateReach.
type reachCase struct {
	name string
	// caller seeds the caller and returns its actor.
	caller func(t *testing.T, f *fixture) *mfasvc.Actor
	// auditFails makes each write of a denial entry fail.
	auditFails bool
	// refused is true when the rotation must fail with mfa.ErrOutsideReach.
	refused bool
	// denials is the number of passkey.rotate-refused entries that the store holds.
	denials int
}

// TestBreakGlassRotateReach proves that the rotation of the passkey of a
// break-glass account needs a caller whose reach covers the reach of the
// person: a caller with less reach is refused with mfa.ErrOutsideReach, one
// denial entry and no rotation transaction; a failed write of the denial
// entry still refuses; a caller with enough reach, and the person itself,
// rotate.
func TestBreakGlassRotateReach(t *testing.T) {
	t.Parallel()

	siteAdmin := func(t *testing.T, f *fixture) *mfasvc.Actor {
		t.Helper()

		seedCaller(t, f, "prn-site", "corp:site")
		grantInstallationTo(t, f, "prn-site", access.RoleSiteAdministrator, "grt-site")

		return reachCaller(f, "prn-site", "corp:site")
	}

	lessReach := func(t *testing.T, f *fixture) *mfasvc.Actor {
		t.Helper()

		seedCaller(t, f, "prn-ann", "corp:ann")
		grantInstallationTo(t, f, "prn-ann", access.RoleAccountAdministrator, "grt-ann")

		return reachCaller(f, "prn-ann", "corp:ann")
	}

	rows := []reachCase{
		{name: "a caller with less reach is refused", caller: lessReach, auditFails: false, refused: true, denials: 1},
		{name: "a caller with enough reach rotates", caller: siteAdmin, auditFails: false, refused: false, denials: 0},
		{
			name: "the person rotates the own account",
			caller: func(t *testing.T, f *fixture) *mfasvc.Actor {
				t.Helper()

				return reachCaller(f, glass, glass)
			},
			auditFails: false, refused: false, denials: 0,
		},
		{
			name: "a failed write of the denial entry still refuses", caller: lessReach,
			auditFails: true, refused: true, denials: 0,
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			runReachCase(t, row)
		})
	}
}

// runReachCase runs one row: the account holds the site-administrator role,
// and the store of the service counts the calls of RotatePasskey.
func runReachCase(t *testing.T, row reachCase) {
	t.Helper()

	f := newBreakGlassFixture(t)
	authz, _ := accessPortsOf(t, f)
	grantInstallationTo(t, f, glass, access.RoleSiteAdministrator, "grt-glass")

	a := row.caller(t, f)
	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})

	calls := new(atomic.Int32)

	var auditor mfasvc.Auditor = f.store
	if row.auditFails {
		auditor = failingAuditor{}
	}

	svc := guardedServiceWith(t, mfasvc.Config{
		Store: rotateSpy{
			Store: f.store,
			calls: calls,
		},
		Used:        f.store,
		Principals:  f.store,
		Lanes:       nil,
		RP:          nil,
		Audit:       auditor,
		Now:         f.clock.now,
		Log:         nil,
		Authorizer:  authz,
		Reach:       reachOf(f),
		FreshWindow: testFreshWindow,
	})

	err := svc.RotatePasskey(t.Context(), a, glass, old.ID, newPasskey("new"))

	if got := len(f.entries(t, mfasvc.ActionRotateRefused)); got != row.denials {
		t.Fatalf("passkey.rotate-refused entries = %d, want %d", got, row.denials)
	}

	if !row.refused {
		if err != nil {
			t.Fatalf("rotate = %v, want nil", err)
		}

		if calls.Load() != 1 {
			t.Fatalf("store rotations = %d, want 1", calls.Load())
		}

		return
	}

	if !errors.Is(err, mfa.ErrOutsideReach) {
		t.Fatalf("rotate = %v, want an error that matches mfa.ErrOutsideReach", err)
	}

	if row.auditFails && !errors.Is(err, errAppend) {
		t.Fatalf("rotate = %v, want the error to hold the failed write too", err)
	}

	if calls.Load() != 0 {
		t.Fatalf("store rotations = %d, want 0: no transaction starts on a refusal", calls.Load())
	}

	if row.denials == 1 {
		refusal := oneRefusal(t, f)
		if refusal.Outcome != audit.OutcomeDenied {
			t.Fatalf("refusal outcome = %s, want %s", refusal.Outcome, audit.OutcomeDenied)
		}
	}

	wantGlassUnchanged(t, f, old, mfasvc.ActionPasskeyRotated)
}

// errReachRead is the read error of failingReachPrincipals.
var errReachRead = errors.New("reach read failed")

// errCollectionRead is the read error of failingCollections.
var errCollectionRead = errors.New("collection read failed")

// failingReachPrincipals is the principal port of a reach config that fails
// the read of the principal failID and answers every other read from the
// store.
type failingReachPrincipals struct {
	access.PrincipalNamespaces

	failID string
}

func (p failingReachPrincipals) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	if id == p.failID {
		return principal.Principal{}, errReachRead
	}

	return p.PrincipalNamespaces.GetPrincipal(ctx, id)
}

// unitGrantLookups is the grant port of a reach config that adds one grant of
// the viewer role on the unit of the field unit to the grants of glass.
type unitGrantLookups struct {
	access.GrantLookups

	unit identity.Object
}

func (g unitGrantLookups) GrantsOf(ctx context.Context, subject access.Subject) ([]access.Grant, error) {
	grants, err := g.GrantLookups.GrantsOf(ctx, subject)
	if err != nil {
		return nil, err
	}

	if subject.Kind != access.SubjectPrincipal || subject.ID != glass {
		return grants, nil
	}

	return append(grants, access.Grant{
		ExpiresAt: nil,
		CreatedAt: time.Time{}, Condition: nil, Object: g.unit, ID: "grt-unit", Role: access.RoleViewer,
		CreatedBy: "admin", Subject: subject,
	}), nil
}

// liveUnits is the unit port of a reach config: each unit of units exists.
type liveUnits struct {
	units map[string]identity.Object
}

func (u liveUnits) UnitID(_ context.Context, obj identity.Object) (string, bool, error) {
	return obj.UnitID(), obj.UnitID() != "", nil
}

func (u liveUnits) UnitObjects(_ context.Context, ids []string) (map[string]identity.Object, error) {
	out := map[string]identity.Object{}

	for _, id := range ids {
		if obj, ok := u.units[id]; ok {
			out[id] = obj
		}
	}

	return out, nil
}

// failingCollections is the collection port of a reach config that fails the
// read of the collection of a unit. ReachOf reads only CollectionID, so the
// failure reaches Reach.Covers alone.
type failingCollections struct{}

func (failingCollections) CollectionOf(_ context.Context, _ identity.Object) (string, bool, error) {
	return "", false, errCollectionRead
}

func (failingCollections) CollectionID(_ context.Context, _ identity.Object) (string, bool, error) {
	return "", false, nil
}

// reachFailCase is one row of TestBreakGlassRotateReachFailsClosed.
type reachFailCase struct {
	name string
	// reach returns the reach config of the service.
	reach func(t *testing.T, f *fixture) *access.ReachConfig
	// cause is the error that the refusal must hold.
	cause error
}

// TestBreakGlassRotateReachFailsClosed proves that the rotation fails closed
// when the reach check cannot answer: a failed read of the reach of the
// caller, a failed read of the reach of the person, and a failed compare of
// the reaches each refuse with mfa.ErrOutsideReach and the failure, one
// denial entry, and both passkeys unchanged. The caller holds the
// site-administrator role, so with a working reach check it would rotate.
func TestBreakGlassRotateReachFailsClosed(t *testing.T) {
	t.Parallel()

	rows := []reachFailCase{
		{
			name: "the read of the reach of the caller fails",
			reach: func(_ *testing.T, f *fixture) *access.ReachConfig {
				cfg := reachOf(f)
				cfg.Principals = failingReachPrincipals{PrincipalNamespaces: f.store, failID: "prn-site"}

				return cfg
			},
			cause: errReachRead,
		},
		{
			name: "the read of the reach of the person fails",
			reach: func(_ *testing.T, f *fixture) *access.ReachConfig {
				cfg := reachOf(f)
				cfg.Principals = failingReachPrincipals{PrincipalNamespaces: f.store, failID: glass}

				return cfg
			},
			cause: errReachRead,
		},
		{
			name: "the compare of the reaches fails",
			reach: func(t *testing.T, f *fixture) *access.ReachConfig {
				t.Helper()

				ref, err := identity.UnitObject("pulumi", "acme", "web")
				if err != nil {
					t.Fatalf("unit object: %v", err)
				}

				unit := ref.WithUnitID("unt-web")
				cfg := reachOf(f)
				cfg.Grants = unitGrantLookups{GrantLookups: f.store, unit: unit}
				cfg.Units = liveUnits{units: map[string]identity.Object{"unt-web": unit}}
				cfg.Collections = failingCollections{}

				return cfg
			},
			cause: errCollectionRead,
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			runReachFailCase(t, row)
		})
	}
}

// runReachFailCase runs one row: a site administrator rotates the passkey of
// glass, which holds the site-administrator role, with the reach config of
// the row.
func runReachFailCase(t *testing.T, row reachFailCase) {
	t.Helper()

	f := newBreakGlassFixture(t)
	authz, _ := accessPortsOf(t, f)
	grantInstallationTo(t, f, glass, access.RoleSiteAdministrator, "grt-glass")
	seedCaller(t, f, "prn-site", "corp:site")
	grantInstallationTo(t, f, "prn-site", access.RoleSiteAdministrator, "grt-site")

	old := storedPasskey(t, f, storedPasskeyInput{
		personID: glass, id: "pky-old", body: "old-material", name: "old-key",
	})

	svc := guardedService(t, f, authz, row.reach(t, f))

	err := svc.RotatePasskey(t.Context(), reachCaller(f, "prn-site", "corp:site"), glass, old.ID,
		newPasskey("new"))
	if !errors.Is(err, mfa.ErrOutsideReach) {
		t.Fatalf("rotate = %v, want an error that matches mfa.ErrOutsideReach", err)
	}

	// The cause pins the guard: with the check of the failure removed, the
	// service compares an empty reach and refuses or rotates with no failure.
	if !errors.Is(err, row.cause) {
		t.Fatalf("rotate = %v, want the error to hold %v", err, row.cause)
	}

	refusal := oneRefusal(t, f)

	if refusal.Outcome != audit.OutcomeDenied {
		t.Fatalf("refusal outcome = %s, want %s", refusal.Outcome, audit.OutcomeDenied)
	}

	if changes := refusal.Changes; len(changes) != 1 ||
		changes[0].New != "the reach of the caller does not cover the reach of the person" {
		t.Fatalf("refusal changes = %+v, want the cause of the reach check", changes)
	}

	wantGlassUnchanged(t, f, old, mfasvc.ActionPasskeyRotated)
}
