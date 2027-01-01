package postgres

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestRestoreRefusesANamespaceBelowTheFloor proves that the swap of a restore
// on PostgreSQL checks the floor of each namespace. The live namespace holds
// two working break-glass accounts. The staged data takes the passkey of one
// of them, so the namespace holds one working account after the swap. The
// installation holds no break-glass account on either side, so only the
// namespace check can refuse the swap. The apply fails with
// ErrNoWorkingBreakGlass, and the live data keeps both accounts.
func TestRestoreRefusesANamespaceBelowTheFloor(t *testing.T) {
	t.Parallel()

	s := openAt(t, membershipURL(t), "")
	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()

	team := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: "restore-floor-team", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(ctx, team); err != nil {
		t.Fatalf("create namespace %q: %v", team.Name, err)
	}

	seedNamespaceWorkingBreakGlass(t, s, team, "prn-floor-team-1")
	seedNamespaceWorkingBreakGlass(t, s, team, "prn-floor-team-2")

	staged := storetest.StageRestoreArea(t, s)

	staging, err := areaSchema(staged.Area)
	if err != nil {
		t.Fatalf("staging schema of the area: %v", err)
	}

	statement := "DELETE FROM " + stagingTable(staging, "passkeys") + " WHERE principal_id = $1"
	if _, execErr := s.pool.Exec(ctx, statement, "prn-floor-team-2"); execErr != nil {
		t.Fatalf("remove the staged passkey of prn-floor-team-2: %v", execErr)
	}

	_, applyErr := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(false))
	if !errors.Is(applyErr, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("apply of a namespace below the floor = %v, want an error that matches %v",
			applyErr, principal.ErrNoWorkingBreakGlass)
	}

	checkLiveSchemaInUse(t, s, staged, staging)

	n, err := s.CountWorkingBreakGlassInNamespace(ctx, team.Name, at.Add(time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("live working count of %q after the refused apply = %d, %v; want 2", team.Name, n, err)
	}
}

// TestWorkingBreakGlassCountInNamespace proves that the namespace count of
// PostgreSQL gives only the working accounts of the given namespace, while
// another namespace holds more, and that an empty namespace is refused.
func TestWorkingBreakGlassCountInNamespace(t *testing.T) {
	t.Parallel()

	s := openAt(t, membershipURL(t), "")
	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()

	var small, large namespace.Namespace

	for name, target := range map[namespace.Name]*namespace.Namespace{"count-small": &small, "count-large": &large} {
		*target = namespace.Namespace{
			ID: namespace.NewID(), CreatedAt: at, Name: name, PrimaryInstallation: "eu-west",
			FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		}
		if err := s.CreateNamespace(ctx, *target); err != nil {
			t.Fatalf("create namespace %q: %v", name, err)
		}
	}

	seedNamespaceWorkingBreakGlass(t, s, small, "prn-count-small-1")
	seedNamespaceWorkingBreakGlass(t, s, large, "prn-count-large-1")
	seedNamespaceWorkingBreakGlass(t, s, large, "prn-count-large-2")
	seedNamespaceWorkingBreakGlass(t, s, large, "prn-count-large-3")

	now := at.Add(time.Hour)

	for ns, want := range map[namespace.Name]int64{small.Name: 1, large.Name: 3} {
		got, err := s.CountWorkingBreakGlassInNamespace(ctx, ns, now)
		if err != nil || got != want {
			t.Fatalf("working count of %q = %d, %v; want %d", ns, got, err, want)
		}
	}

	if _, err := s.CountWorkingBreakGlassInNamespace(ctx, "", now); !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("working count of an empty namespace = %v, want %v", err, principal.ErrInvalid)
	}
}

// seedNamespaceWorkingBreakGlass stores a working break-glass account of ns:
// an enabled local person of ns with a passkey and an administrator grant on
// the object of ns.
func seedNamespaceWorkingBreakGlass(t *testing.T, s *Store, ns namespace.Namespace, id string) {
	t.Helper()

	ctx := t.Context()
	at := ns.CreatedAt

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
		ID: id, Subject: id + "@example.com", DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: ns.Name, GroupCount: 0, BreakGlass: true,
	}

	change := storetest.ServerChange(at, "principal:"+id)
	change.Namespace = ns.Name

	if err := s.CreateNamespacePrincipal(ctx, p, ns.Fence(), change); err != nil {
		t.Fatalf("create break-glass principal %q of %q: %v", id, ns.Name, err)
	}

	passkey := mfa.Passkey{
		CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + id, PersonID: id, Name: "key-" + id,
		CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if _, err := s.AddPasskey(ctx, passkey, 0, storetest.ServerChange(at, "passkey:pky-"+id)); err != nil {
		t.Fatalf("add passkey of %q: %v", id, err)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.NamespaceObject(ns.Name), ID: "grt-" + id,
		Role: access.RoleAdmin, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}

	grantChange := storetest.ServerChange(at, "grant:grt-"+id)
	grantChange.Namespace = ns.Name

	if err := s.CreateGrant(ctx, grant, ns.Fence(), grantChange, nil); err != nil {
		t.Fatalf("create grant of %q: %v", id, err)
	}
}
