package storetest

import (
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// breakGlassSeeder is every port that a case needs to store a working
// break-glass account: the person, the passkey and the grant.
type breakGlassSeeder interface {
	principal.Store
	mfa.PasskeyStore
	access.GrantStore
}

// BreakGlassWriteStore is every port that the cases of the break-glass floor
// for the other writes use.
type BreakGlassWriteStore interface {
	breakGlassSeeder
	principal.NamespaceRecordStore
	namespace.Store
	principal.WorkingBreakGlassCounter
	audit.Store
}

// BreakGlassWriteFactory returns a fresh, empty store for one subtest.
type BreakGlassWriteFactory func(t *testing.T) BreakGlassWriteStore

// RunBreakGlassOtherWrites executes the cases of the working break-glass floor
// for the revoke of a grant. The revoke of a grant that makes a break-glass
// account work is refused with principal.ErrNoWorkingBreakGlass when it lowers
// the count below principal.FloorWorkingPaths. A revoke that does not lower the
// count is never refused, so that an installation below the floor can recover.
func RunBreakGlassOtherWrites(t *testing.T, newStore BreakGlassWriteFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s BreakGlassWriteStore)
		name string
	}{
		{name: "a revoke that leaves one working account is refused", test: testRevokeLeavesOneRefused},
		{name: "a revoke that leaves two working accounts passes", test: testRevokeLeavesTwoPasses},
		{name: "a revoke that does not lower the count passes below the floor", test: testRevokeKeepsCountBelowFloor},
		{name: "a revoke of a grant of another person never counts", test: testRevokeOtherGrantNeverCounts},
		{name: "two parallel revokes store one when they would leave one", test: testRevokeParallelStoresOne},
		{name: "a revoke in a namespace that leaves one working account is refused", test: testNamespaceRevokeRefused},
		{name: "a revoke in a namespace that leaves two working accounts passes", test: testNamespaceRevokePasses},
		{
			name: "a refused revoke in a namespace leaves the count of another namespace",
			test: testNamespaceRevokeLeavesOther,
		},
		{name: "the only live passkey of a working account stays", test: testRemoveOnlyPasskeyRefused},
		{name: "one of two live passkeys goes and the count stays", test: testRemoveOneOfTwoPasskeys},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// workingCount returns the installation count of working break-glass accounts
// and fails the test when the count fails.
func workingCount(t *testing.T, s principal.WorkingBreakGlassCounter) int64 {
	t.Helper()

	n, err := s.CountWorkingBreakGlass(t.Context(), now())
	if err != nil {
		t.Fatalf("count the working break-glass accounts: %v", err)
	}

	return n
}

// revokeBreakGlassGrant ends the grant of the account id on the installation.
func revokeBreakGlassGrant(t *testing.T, s access.GrantStore, id string) error {
	t.Helper()

	return s.RevokeGrant(t.Context(), "grt-"+id, revNoFence(), ServerChange(now(), "grant:grt-"+id), nil)
}

// wantNoWorkingBreakGlass fails the test unless err is the refusal of the floor.
func wantNoWorkingBreakGlass(t *testing.T, what string, err error) {
	t.Helper()

	if !errors.Is(err, principal.ErrNoWorkingBreakGlass) {
		t.Fatalf("%s = %v; want principal.ErrNoWorkingBreakGlass", what, err)
	}
}

// wantGrantCurrent fails the test unless the grant of id is current.
func wantGrantCurrent(t *testing.T, s access.GrantStore, id string, current bool) {
	t.Helper()

	_, err := s.GetGrant(t.Context(), "grt-"+id)

	switch {
	case current && err != nil:
		t.Fatalf("get grant of %q = %v; want the grant to stay current", id, err)
	case !current && !errors.Is(err, access.ErrNotFound):
		t.Fatalf("get grant of %q = %v; want access.ErrNotFound", id, err)
	default:
		// The grant is in the wanted state.
	}
}

func testRevokeLeavesOneRefused(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedWorkingBreakGlass(t, s, "prn-bg-1")
	seedWorkingBreakGlass(t, s, "prn-bg-2")

	wantNoWorkingBreakGlass(t, "revoke leaves one", revokeBreakGlassGrant(t, s, "prn-bg-1"))

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after a refused revoke = %d, want 2", got)
	}

	wantGrantCurrent(t, s, "prn-bg-1", true)
}

func testRevokeLeavesTwoPasses(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	for _, id := range []string{"prn-bg-1", "prn-bg-2", "prn-bg-3"} {
		seedWorkingBreakGlass(t, s, id)
	}

	if err := revokeBreakGlassGrant(t, s, "prn-bg-1"); err != nil {
		t.Fatalf("revoke with two accounts left = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the revoke = %d, want 2", got)
	}

	wantGrantCurrent(t, s, "prn-bg-1", false)
}

// seedBreakGlassWithoutPasskey stores a break-glass account that holds the
// grant of the installation and no passkey, so that it does not work.
func seedBreakGlassWithoutPasskey(t *testing.T, s breakGlassSeeder, id string) {
	t.Helper()

	storeAdministrator(t, s, id, true)
}

func testRevokeKeepsCountBelowFloor(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	// One working account is below the floor. The account that does not work
	// leaves the count as it is when its grant ends, so the revoke passes.
	seedWorkingBreakGlass(t, s, "prn-bg-1")
	seedBreakGlassWithoutPasskey(t, s, "prn-bg-2")

	if err := revokeBreakGlassGrant(t, s, "prn-bg-2"); err != nil {
		t.Fatalf("revoke that keeps the count = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 1 {
		t.Fatalf("working accounts after the revoke = %d, want 1", got)
	}
}

func testRevokeOtherGrantNeverCounts(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	// One working account: the count is below the floor before the write.
	seedWorkingBreakGlass(t, s, "prn-bg-1")
	seedPlainAdministrator(t, s, "prn-ops")

	if err := revokeBreakGlassGrant(t, s, "prn-ops"); err != nil {
		t.Fatalf("revoke of a grant of a person that is no break-glass account = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 1 {
		t.Fatalf("working accounts after the revoke = %d, want 1", got)
	}
}

func testRevokeParallelStoresOne(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	ids := []string{"prn-bg-1", "prn-bg-2", "prn-bg-3"}
	for _, id := range ids {
		seedWorkingBreakGlass(t, s, id)
	}

	results := make([]error, 2)

	var wg sync.WaitGroup

	start := make(chan struct{})

	for i := range results {
		wg.Go(func() {
			<-start

			results[i] = revokeBreakGlassGrant(t, s, ids[i])
		})
	}

	close(start)
	wg.Wait()

	refused := 0

	for _, err := range results {
		switch {
		case err == nil:
		case errors.Is(err, principal.ErrNoWorkingBreakGlass):
			refused++
		default:
			t.Fatalf("parallel revoke = %v, want nil or principal.ErrNoWorkingBreakGlass", err)
		}
	}

	if refused != 1 {
		t.Fatalf("parallel revokes of two of three accounts: %d refused (%v), want exactly one", refused, results)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the parallel revokes = %d, want 2", got)
	}
}

// seedPlainAdministrator stores a person that is no break-glass account and
// that holds the site-administrator grant of the installation. The person can
// sign in, so the guard of the last site administrator never refuses a write
// of the case.
func seedPlainAdministrator(t *testing.T, s breakGlassSeeder, id string) {
	t.Helper()

	facts, ok := s.(interface{ SetSignInFacts(facts signinpath.Facts) })
	if !ok {
		t.Fatal("the store takes no facts of the sign-in")
	}

	facts.SetSignInFacts(signinpath.NewFacts([]string{"example"}, nil))

	storeAdministrator(t, s, id, false)
}

// storeAdministrator stores a person with the site-administrator grant of the
// installation, with no passkey.
func storeAdministrator(t *testing.T, s breakGlassSeeder, id string, breakGlass bool) {
	t.Helper()

	ctx := t.Context()

	p := principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{},
		ID: id, Subject: "example:" + id, DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: breakGlass,
	}

	if err := s.CreatePrincipal(ctx, p, ServerChange(now(), "principal:"+id)); err != nil {
		t.Fatalf("create principal %q: %v", id, err)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: now(), Condition: nil, Object: identity.ServerObject(), ID: "grt-" + id,
		Role: access.RoleSiteAdministrator, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}

	err := s.CreateGrant(ctx, grant, namespace.Fence{Namespace: "", FailoverVersion: 0},
		ServerChange(now(), "grant:grt-"+id), nil)
	if err != nil {
		t.Fatalf("create grant of %q: %v", id, err)
	}
}

// addSecondPasskey stores a second live passkey for the account id.
func addSecondPasskey(t *testing.T, s breakGlassSeeder, id string) {
	t.Helper()

	passkey := mfa.Passkey{
		CreatedAt: now(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-two-" + id, PersonID: id, Name: "second-" + id,
		CredentialID: []byte("credential-2-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if _, err := s.AddPasskey(t.Context(), passkey, 0, ServerChange(now(), "passkey:"+passkey.ID)); err != nil {
		t.Fatalf("add second passkey of %q: %v", id, err)
	}
}

// removePasskey removes the passkey pkyID of the account id.
func removePasskey(t *testing.T, s breakGlassSeeder, id, pkyID string) error {
	t.Helper()

	_, err := s.RemovePasskey(t.Context(), id, pkyID, 0, ServerChange(now(), "passkey:"+pkyID))

	return err
}

// testRemoveOnlyPasskeyRefused proves that the removal of the only live
// passkey of a working account is refused with mfa.ErrLastCredential, so the
// removal of a passkey never lowers the working count. It passes on main
// and stays as a regression case.
func testRemoveOnlyPasskeyRefused(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedWorkingBreakGlass(t, s, "prn-bg-1")
	seedWorkingBreakGlass(t, s, "prn-bg-2")

	if err := removePasskey(t, s, "prn-bg-1", "pky-prn-bg-1"); !errors.Is(err, mfa.ErrLastCredential) {
		t.Fatalf("remove the only live passkey = %v, want mfa.ErrLastCredential", err)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the refused removal = %d, want 2", got)
	}
}

// testRemoveOneOfTwoPasskeys proves that the removal of one of two live
// passkeys passes and leaves the working count as it was.
func testRemoveOneOfTwoPasskeys(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedWorkingBreakGlass(t, s, "prn-bg-1")
	seedWorkingBreakGlass(t, s, "prn-bg-2")
	addSecondPasskey(t, s, "prn-bg-1")

	if err := removePasskey(t, s, "prn-bg-1", "pky-prn-bg-1"); err != nil {
		t.Fatalf("remove one of two live passkeys = %v, want nil", err)
	}

	if got := workingCount(t, s); got != 2 {
		t.Fatalf("working accounts after the removal = %d, want 2", got)
	}
}

// seedNamespaceBreakGlass stores a working break-glass account of the
// namespace ns: the person of ns, one live passkey and the admin grant on ns.
func seedNamespaceBreakGlass(t *testing.T, s BreakGlassWriteStore, ns namespace.Name, id string) {
	t.Helper()

	ctx := t.Context()

	p := principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{},
		ID: id, Subject: "example:" + id, DisplayName: id, Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: ns, GroupCount: 0, BreakGlass: true,
	}

	ensureNamespace(t, s, ns)

	fence := namespace.Fence{Namespace: ns, FailoverVersion: 1}

	entry := revEntryIn(ns, principal.Ref(id), now())
	if err := s.CreateNamespacePrincipal(ctx, p, fence, entry); err != nil {
		t.Fatalf("create principal %q of %q: %v", id, ns, err)
	}

	passkey := mfa.Passkey{
		CreatedAt: now(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{},
		ID: "pky-" + id, PersonID: id, Name: "key-" + id,
		CredentialID: []byte("credential-" + id), PublicKey: mfatest.ValidPublicKey(),
		Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}

	if _, err := s.AddPasskey(ctx, passkey, 0, ServerChange(now(), "passkey:pky-"+id)); err != nil {
		t.Fatalf("add passkey of %q: %v", id, err)
	}

	grant := access.Grant{
		ExpiresAt: nil,
		CreatedAt: now(), Condition: nil, Object: identity.NamespaceObject(ns), ID: "grt-" + id,
		Role: access.RoleAdmin, CreatedBy: "admin",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: id},
	}

	err := s.CreateGrant(ctx, grant, fence, inNamespace(ns, ServerChange(now(), "grant:grt-"+id)), nil)
	if err != nil {
		t.Fatalf("create grant of %q in %q: %v", id, ns, err)
	}
}

// revokeNamespaceGrant ends the admin grant of the account id on the
// namespace ns.
func revokeNamespaceGrant(t *testing.T, s access.GrantStore, ns namespace.Name, id string) error {
	t.Helper()

	return s.RevokeGrant(t.Context(), "grt-"+id, namespace.Fence{Namespace: ns, FailoverVersion: 1},
		inNamespace(ns, ServerChange(now(), "grant:grt-"+id)), nil)
}

// inNamespace puts the audit entry e in the namespace ns.
func inNamespace(ns namespace.Name, e audit.Entry) audit.Entry {
	e.Namespace = ns

	return e
}

// namespaceCount returns the count of working break-glass accounts of ns.
func namespaceCount(t *testing.T, s principal.WorkingBreakGlassCounter, ns namespace.Name) int64 {
	t.Helper()

	n, err := s.CountWorkingBreakGlassInNamespace(t.Context(), ns, now())
	if err != nil {
		t.Fatalf("count the working accounts of %q: %v", ns, err)
	}

	return n
}

// testNamespaceRevokeRefused proves that the guard reads the scope of the
// grant: the revoke of one of two namespace admin grants is refused, and the
// grant stays current. A guard that counted the installation would see no
// change and let the revoke pass.
func testNamespaceRevokeRefused(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-2")

	wantNoWorkingBreakGlass(t, "namespace revoke leaves one", revokeNamespaceGrant(t, s, "team-a", "prn-a-1"))

	if got := namespaceCount(t, s, "team-a"); got != 2 {
		t.Fatalf("working accounts of team-a after a refused revoke = %d, want 2", got)
	}

	wantGrantCurrent(t, s, "prn-a-1", true)
}

// testNamespaceRevokePasses proves that the revoke of one of three namespace
// admin grants passes and the count falls to two.
func testNamespaceRevokePasses(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-2")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-3")

	if err := revokeNamespaceGrant(t, s, "team-a", "prn-a-1"); err != nil {
		t.Fatalf("namespace revoke that leaves two = %v, want nil", err)
	}

	if got := namespaceCount(t, s, "team-a"); got != 2 {
		t.Fatalf("working accounts of team-a = %d, want 2", got)
	}

	wantGrantCurrent(t, s, "prn-a-1", false)
}

// testNamespaceRevokeLeavesOther proves that a revoke in one namespace does
// not read the other: namespace team-b holds one working account, below the
// floor, and its count stays one when the revoke in team-a is refused. The
// revoke in team-a is refused because of team-a, not because of team-b.
func testNamespaceRevokeLeavesOther(t *testing.T, s BreakGlassWriteStore) {
	t.Helper()

	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-1")
	seedNamespaceBreakGlass(t, s, "team-a", "prn-a-2")
	seedNamespaceBreakGlass(t, s, "team-b", "prn-b-1")

	wantNoWorkingBreakGlass(t, "revoke in team-a", revokeNamespaceGrant(t, s, "team-a", "prn-a-1"))

	if got := namespaceCount(t, s, "team-b"); got != 1 {
		t.Fatalf("working accounts of team-b after a refused revoke in team-a = %d, want 1", got)
	}

	if got := namespaceCount(t, s, "team-a"); got != 2 {
		t.Fatalf("working accounts of team-a = %d, want 2", got)
	}

	wantGrantCurrent(t, s, "prn-b-1", true)
}

// ensureNamespace creates the namespace name when it does not exist.
func ensureNamespace(t *testing.T, s namespace.Store, name namespace.Name) {
	t.Helper()

	n := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now(), Name: name, PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), n); err != nil && !errors.Is(err, namespace.ErrAlreadyExists) {
		t.Fatalf("create namespace %q: %v", name, err)
	}
}
