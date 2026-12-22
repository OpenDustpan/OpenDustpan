package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// keptIDGrant is the grant that the cases of testRestoreKeepAccessComparesIDs
// make on the live namespace acme.
const keptIDGrant = "grt-kept-id"

// keptIDCase is one live state with a namespace acme, and whether a restore
// that keeps the access tables must refuse it.
type keptIDCase struct {
	name string
	// sameID gives the live acme the ID that it has in the backup.
	sameID bool
	// change adds the kept rows to the live store.
	change func(t *testing.T, s RestoreStore, acme namespace.Namespace)
	refuse bool
}

// testRestoreKeepAccessComparesIDs stages a backup with the namespace acme over
// a store whose acme was made on its own. A kept row that names acme refuses
// the check of the area and the swap when the IDs differ, and changes nothing.
// A revoked grant is history, so it refuses nothing and stays revoked.
func testRestoreKeepAccessComparesIDs(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	cases := []keptIDCase{
		{name: "grant, same ID", sameID: true, change: grantKeptID, refuse: false},
		{name: "grant, other ID", sameID: false, change: grantKeptID, refuse: true},
		{name: "revoked grant, other ID", sameID: false, change: revokeKeptID, refuse: false},
		{name: "Git host installation, same ID", sameID: true, change: assignKeptID, refuse: false},
		{name: "Git host installation, other ID", sameID: false, change: assignKeptID, refuse: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runKeptIDCase(t, newStore, &tc)
		})
	}
}

// runKeptIDCase runs one case: the check of the area, then the swap.
func runKeptIDCase(t *testing.T, newStore RestoreFactory, tc *keptIDCase) {
	t.Helper()

	ctx := t.Context()

	var held namespace.Namespace

	r := newStagedRestoreWith(t, newStore, func(t *testing.T, src BackupStore) {
		t.Helper()

		got, err := src.GetNamespace(t.Context(), "acme")
		if err != nil {
			t.Fatalf("get the namespace of the backup: %v", err)
		}

		held = got
	})

	live := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now(), Name: "acme", PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if tc.sameID {
		live.ID = held.ID
	}

	if err := r.dst.CreateNamespace(ctx, live); err != nil {
		t.Fatalf("create the live namespace: %v", err)
	}

	tc.change(t, r.dst, live)

	area := r.stage(t, r.held.Claim.Token)

	if err := r.dst.SetState(ctx, maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	checkErr := r.staging.CheckKeptAccess(ctx, area)

	d := backup.PlainSwap(true)
	d.KeepSettingKeys = backup.KeptSettingKeys()
	_, swapErr := r.staging.ApplyRestoreArea(ctx, r.held.Claim.Step(backup.RestoreStepSwap), area, d)

	after, err := r.dst.GetNamespace(ctx, "acme")
	if err != nil {
		t.Fatalf("get acme after the swap: %v", err)
	}

	if !tc.refuse {
		if checkErr != nil || swapErr != nil {
			t.Fatalf("check = %v, swap = %v, want nil", checkErr, swapErr)
		}

		if after.ID != held.ID {
			t.Fatalf("acme after the swap has the ID %s, want %s of the backup", after.ID, held.ID)
		}

		return
	}

	// The swap makes the check on its own: it does not rely on the first one.
	for call, got := range map[string]error{"check": checkErr, "swap": swapErr} {
		mismatch, ok := errors.AsType[*backup.AccessMismatchError](got)
		if !ok || !errors.Is(got, backup.ErrRestoreAccessMismatch) {
			t.Fatalf("%s = %v, want an AccessMismatchError", call, got)
		}

		want := backup.NamespaceMismatchError{Name: "acme", LiveID: live.ID.String(), BackupID: held.ID.String()}
		if len(mismatch.Namespaces) != 1 || mismatch.Namespaces[0] != want {
			t.Fatalf("%s names %+v, want %+v", call, mismatch.Namespaces, want)
		}
	}

	if after.ID != live.ID {
		t.Fatalf("acme after a refused swap has the ID %s, want %s", after.ID, live.ID)
	}
}

// grantKeptID makes a grant on the live acme.
func grantKeptID(t *testing.T, s RestoreStore, acme namespace.Namespace) {
	t.Helper()

	grants, ok := s.(access.Store)
	if !ok {
		t.Skip("the store keeps no grants")
	}

	g := access.Grant{
		ExpiresAt: nil, CreatedAt: now(), Condition: nil, Object: identity.NamespaceObject(acme.Name), ID: keptIDGrant,
		Role: access.RoleViewer, CreatedBy: "admin", Subject: access.Subject{Kind: access.SubjectGroup, ID: "grp-ops"},
	}

	fence, entry := GrantWrite(t, s, g.Object, now(), "grant:"+keptIDGrant)
	if err := grants.CreateGrant(t.Context(), g, fence, entry, nil); err != nil {
		t.Fatalf("create the live grant: %v", err)
	}
}

// revokeKeptID makes a grant on the live acme and revokes it.
func revokeKeptID(t *testing.T, s RestoreStore, acme namespace.Namespace) {
	t.Helper()

	grantKeptID(t, s, acme)

	grants, ok := s.(access.Store)
	if !ok {
		t.Skip("the store keeps no grants")
	}

	fence, entry := GrantWrite(t, s, identity.NamespaceObject(acme.Name), now(), "grant:"+keptIDGrant)
	if err := grants.RevokeGrant(t.Context(), keptIDGrant, fence, entry, nil); err != nil {
		t.Fatalf("revoke the live grant: %v", err)
	}
}

// assignKeptID gives an installation of the Git host app to the live acme.
func assignKeptID(t *testing.T, s RestoreStore, acme namespace.Namespace) {
	t.Helper()

	ports := keepGitHostStores(s, acme.Name)
	if ports.store == nil {
		t.Skip("the store keeps no Git host installations")
	}

	a := forge.Assignment{
		CreatedAt: now(), UpdatedAt: now(), InstallationID: keepLiveInstallation, Namespace: acme.Name, Version: 1,
	}
	if _, err := ports.store.PutAssignment(
		t.Context(), a, 0, keepGitHostEntry("git-host-installation:assign"),
	); err != nil {
		t.Fatalf("assign the live installation: %v", err)
	}
}
