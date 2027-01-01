package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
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
// on SQLite checks the floor of each namespace. The live namespace holds two
// working break-glass accounts. The staged data takes the passkey of one of
// them, so the namespace holds one working account after the swap. The
// installation holds two working break-glass accounts on both sides, so the
// installation check passes and only the namespace check can refuse the swap.
// The apply fails with ErrNoWorkingBreakGlass, and the live data keeps both
// namespace accounts.
func TestRestoreRefusesANamespaceBelowTheFloor(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	at := time.UnixMilli(1_700_000_000_000).UTC()
	later := at.Add(time.Hour)

	s := openNamespaceFloorStore(t)

	team := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: at, Name: "restore-floor-team", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if createErr := s.CreateNamespace(ctx, team); createErr != nil {
		t.Fatalf("create namespace %q: %v", team.Name, createErr)
	}

	seedInstallationWorkingBreakGlass(t, s, at, "prn-floor-site-1")
	seedInstallationWorkingBreakGlass(t, s, at, "prn-floor-site-2")
	seedNamespaceWorkingBreakGlass(t, s, team, "prn-floor-team-1")
	seedNamespaceWorkingBreakGlass(t, s, team, "prn-floor-team-2")

	requireLiveFloorCounts(t, s, team.Name, later, "before the apply")

	staged := storetest.StageRestoreArea(t, s)
	removeStagedPasskey(t, s, staged.Area, "prn-floor-team-2")

	_, applyErr := s.ApplyRestoreArea(ctx, staged.Swap, staged.Area, backup.PlainSwap(false))
	if !errors.Is(applyErr, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("apply of a namespace below the floor = %v, want an error that matches %v",
			applyErr, principal.ErrNoWorkingBreakGlass)
	}

	requireLiveFloorCounts(t, s, team.Name, later, "after the refused apply")

	for _, id := range []string{"prn-floor-team-1", "prn-floor-team-2"} {
		if _, getErr := s.GetPrincipal(ctx, id); getErr != nil {
			t.Fatalf("live principal %q after the refused apply: %v", id, getErr)
		}
	}
}

// openNamespaceFloorStore opens a fresh store with the baseline schema.
func openNamespaceFloorStore(t *testing.T) *Store {
	t.Helper()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	return s
}

// requireLiveFloorCounts fails when the live data does not hold two working
// break-glass accounts in the installation and two in the namespace ns at the
// time at. when names the moment of the check in the failure.
func requireLiveFloorCounts(t *testing.T, s *Store, ns namespace.Name, at time.Time, when string) {
	t.Helper()

	if n, err := s.CountWorkingBreakGlass(t.Context(), at); err != nil || n != 2 {
		t.Fatalf("live installation working count %s = %d, %v; want 2", when, n, err)
	}

	if n, err := s.CountWorkingBreakGlassInNamespace(t.Context(), ns, at); err != nil || n != 2 {
		t.Fatalf("live working count of %q %s = %d, %v; want 2", ns, when, n, err)
	}
}

// removeStagedPasskey deletes the passkey of the person id from the staged
// file of the area a, so the staged data holds one working account less.
func removeStagedPasskey(t *testing.T, s *Store, a backup.StagingArea, id string) {
	t.Helper()

	path, err := s.areaPath(a)
	if err != nil {
		t.Fatalf("path of the staging area: %v", err)
	}

	conn, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open the staged file: %v", err)
	}

	res, execErr := conn.ExecContext(t.Context(), `DELETE FROM passkeys WHERE principal_id = ?`, id)
	if execErr != nil {
		t.Fatalf("remove the staged passkey of %q: %v", id, execErr)
	}

	if n, rowsErr := res.RowsAffected(); rowsErr != nil || n != 1 {
		t.Fatalf("staged passkeys removed for %q = %d, %v; want 1", id, n, rowsErr)
	}

	if closeErr := conn.Close(); closeErr != nil {
		t.Fatalf("close the staged file: %v", closeErr)
	}
}

// seedInstallationWorkingBreakGlass stores a working break-glass account of
// the installation: an enabled local person with a passkey and a
// site-administrator grant on the installation.
func seedInstallationWorkingBreakGlass(t *testing.T, s *Store, at time.Time, id string) {
	t.Helper()

	ctx := t.Context()

	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{},
		ID: id, Subject: id + "@example.com", DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: true,
	}

	if err := s.CreatePrincipal(ctx, p, storetest.ServerChange(at, "principal:"+id)); err != nil {
		t.Fatalf("create installation break-glass principal %q: %v", id, err)
	}

	addWorkingPasskey(t, s, at, id)

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-" + id,
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}

	err := s.CreateGrant(ctx, grant, namespace.Fence{Namespace: "", FailoverVersion: 0},
		storetest.ServerChange(at, "grant:grt-"+id), nil)
	if err != nil {
		t.Fatalf("create installation grant of %q: %v", id, err)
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

	addWorkingPasskey(t, s, at, id)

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

// addWorkingPasskey adds a passkey that is not suspended to the person id.
func addWorkingPasskey(t *testing.T, s *Store, at time.Time, id string) {
	t.Helper()

	passkey := mfa.Passkey{
		CreatedAt: at, LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + id, PersonID: id, Name: "key-" + id,
		CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if _, err := s.AddPasskey(t.Context(), passkey, 0, storetest.ServerChange(at, "passkey:pky-"+id)); err != nil {
		t.Fatalf("add passkey of %q: %v", id, err)
	}
}
