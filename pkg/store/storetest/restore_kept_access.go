package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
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
		{name: "deleted principal, same ID", sameID: true, change: deleteKeptID, refuse: false},
		{name: "deleted principal, other ID", sameID: false, change: deleteKeptID, refuse: true},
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

	var held namespace.Namespace

	r := newStagedRestoreWith(t, newStore, func(t *testing.T, src BackupStore) {
		t.Helper()

		held = mustNamespace(t, src, "acme")
	})

	live := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now(), Name: "acme", PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if tc.sameID {
		live.ID = held.ID
	}

	if err := r.dst.CreateNamespace(t.Context(), live); err != nil {
		t.Fatalf("create the live namespace: %v", err)
	}

	tc.change(t, r.dst, live)

	got := checkAndSwapKept(t, r)
	after := mustNamespace(t, r.dst, "acme")

	if tc.refuse {
		// The swap makes the check on its own: it does not rely on the first.
		want := backup.NamespaceMismatchError{Name: "acme", LiveID: live.ID.String(), BackupID: held.ID.String()}
		mustNameMismatch(t, "check", got.check, want)
		mustNameMismatch(t, "swap", got.swap, want)

		if after.ID != live.ID {
			t.Fatalf("acme after a refused swap has the ID %s, want %s", after.ID, live.ID)
		}

		return
	}

	if got.check != nil || got.swap != nil {
		t.Fatalf("check = %v, swap = %v, want nil", got.check, got.swap)
	}

	if after.ID != held.ID {
		t.Fatalf("acme after the swap has the ID %s, want %s of the backup", after.ID, held.ID)
	}
}

// keptAnswers holds the error of the check of the area and of the swap.
type keptAnswers struct {
	check, swap error
}

// checkAndSwapKept stages the backup of r, checks the area, and then swaps it
// in and keeps the access tables.
func checkAndSwapKept(t *testing.T, r *stagedRestore) keptAnswers {
	t.Helper()

	ctx := t.Context()
	area := r.stage(t, r.held.Claim.Token)

	if err := r.dst.SetState(ctx, maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	checkErr := r.staging.CheckKeptAccess(ctx, area)

	d := backup.PlainSwap(true)
	d.KeepSettingKeys = backup.KeptSettingKeys()
	_, swapErr := r.staging.ApplyRestoreArea(ctx, r.held.Claim.Step(backup.RestoreStepSwap), area, d)

	return keptAnswers{check: checkErr, swap: swapErr}
}

// mustNamespace returns the namespace name of s.
func mustNamespace(t *testing.T, s namespace.Store, name namespace.Name) namespace.Namespace {
	t.Helper()

	ns, err := s.GetNamespace(t.Context(), name)
	if err != nil {
		t.Fatalf("get the namespace %s: %v", name, err)
	}

	return ns
}

// mustNameMismatch fails unless err, the answer of call, names only want.
func mustNameMismatch(t *testing.T, call string, err error, want backup.NamespaceMismatchError) {
	t.Helper()

	mismatch, ok := errors.AsType[*backup.AccessMismatchError](err)
	if !ok || !errors.Is(err, backup.ErrRestoreAccessMismatch) {
		t.Fatalf("%s = %v, want an AccessMismatchError", call, err)
	}

	if len(mismatch.Namespaces) != 1 || mismatch.Namespaces[0] != want {
		t.Fatalf("%s names %+v, want %+v", call, mismatch.Namespaces, want)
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

// deleteKeptID makes a service principal of the live acme and deletes it. The
// store keeps its row.
func deleteKeptID(t *testing.T, s RestoreStore, acme namespace.Namespace) {
	t.Helper()

	principals, ok := s.(principal.Store)
	if !ok {
		t.Skip("the store keeps no principals")
	}

	p := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{}, ID: "prn-kept-id", Subject: "kept-id",
		DisplayName: "", Kind: principal.KindService, Source: principal.SourceLocal, Namespace: acme.Name,
		GroupCount: 0, BreakGlass: false,
	})

	err := principals.CreateNamespacePrincipal(t.Context(), p, acme.Fence(), gateEntry(acme.Name, "principal:create"))
	if err != nil {
		t.Fatalf("create the live principal: %v", err)
	}

	err = principals.DeleteNamespacePrincipal(t.Context(), p.ID, acme.Fence(), gateEntry(acme.Name, "principal:delete"))
	if err != nil {
		t.Fatalf("delete the live principal: %v", err)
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
	_, err := ports.store.PutAssignment(t.Context(), a, 0, keepGitHostEntry("git-host-installation:assign"))
	if err != nil {
		t.Fatalf("assign the live installation: %v", err)
	}
}
