package storetest

import (
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// VersionHistoryStore is every port that the version history suite
// exercises: the claim finalize ports, to write versions with and without a
// claim, and the read port inventory.VersionReader.
type VersionHistoryStore interface {
	ClaimFinalizeStore
	inventory.VersionReader
}

// VersionHistoryFactory returns a fresh, empty store for one subtest.
type VersionHistoryFactory func(t *testing.T) VersionHistoryStore

// versionHistoryLimit is the page size that the port promises.
const versionHistoryLimit = 100

// RunVersionHistory executes the conformance suite of
// inventory.VersionReader against stores produced by newStore.
func RunVersionHistory(t *testing.T, newStore VersionHistoryFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s VersionHistoryStore)
		name string
	}{
		{
			name: "a finalized version lists its parent, base, claim and job; a pending one does not",
			test: testHistoryRecords,
		},
		{name: "a unit of another namespace or a missing unit has an empty history", test: testHistoryNamespace},
		{name: "the history holds only the versions finalized at or before at", test: testHistoryAt},
		{name: "the history lists the newest 100 versions, newest first", test: testHistoryOrderLimit},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// historyWorld is a locked workspace of the namespace acme with the finalized
// versions that a case wrote, oldest first.
type historyWorld struct {
	ns       namespace.Namespace
	ws       workspace.Workspace
	versions []workspace.StateVersion
}

// newHistoryWorld creates the namespace name with one locked workspace and
// finalizes n plain versions in it, one second apart.
func newHistoryWorld(t *testing.T, s VersionHistoryStore, name string, n int) historyWorld {
	t.Helper()

	ns := newWorkspaceNamespace(t, s, name)
	w := lockTestWorkspace(t, s, ns, createTestWorkspace(t, s, ns, "network"), "alice")
	world := historyWorld{ns: ns, ws: w, versions: nil}

	for i := range n {
		world.finalizePlain(t, s, i)
	}

	return world
}

// finalizePlain creates and finalizes the plain version of index i, with the
// serial i+1 and the finalize time i+1 seconds after now.
func (w *historyWorld) finalizePlain(t *testing.T, s VersionHistoryStore, i int) {
	t.Helper()

	content := "v" + strconv.Itoa(i)
	in := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", content, int64(i+1)))
	sv := finalizedVersion(createPendingVersion(t, s, w.ns, in), historyTime(i), content)

	if err := finalizeRecorded(t, s, w.ns.Fence(), sv); err != nil {
		t.Fatalf("finalize version %d: %v", i, err)
	}

	w.versions = append(w.versions, sv)
}

// historyTime is the finalize time of the version of index i.
func historyTime(i int) time.Time {
	return now().Add(time.Duration(i+1) * time.Second)
}

// far is a time after every version of the suite.
func far() time.Time {
	return now().Add(24 * time.Hour)
}

// readHistory reads the history of unit in ns through at.
func readHistory(
	t *testing.T, s VersionHistoryStore, ns namespace.Name, unit workspace.ID, at time.Time,
) []inventory.VersionRecord {
	t.Helper()

	records, err := s.VersionHistory(t.Context(), ns, unit.String(), at)
	if err != nil {
		t.Fatalf("version history of %s in %s: %v", unit, ns, err)
	}

	return records
}

// testHistoryRecords proves the fields of each record: a plain version has
// its parent and no claim; a version under a claim has its parent, the base,
// the claim of its job and the strict case of that claim. A pending version is not listed.
func testHistoryRecords(t *testing.T, s VersionHistoryStore) {
	t.Helper()

	w := newHistoryWorld(t, s, "acme", 1)
	fence := w.ns.Fence()
	first := w.versions[0]

	insertJobClaim(t, s, fence, w.ws.ID, jobClaim{
		id: "clm-a", job: "job-a", base: first.ID, lease: time.Time{}, strict: workspace.StrictDataSource,
	})

	in := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", "v-claim", 2))
	in.Origin = identity.StateOrigin{Job: "job-a", Commit: ""}
	claimed := finalizedVersion(createPendingVersion(t, s, w.ns, in), historyTime(1), "v-claim")
	commit := workspace.ClaimFinalize{
		Expect: first.ID, ClaimID: "clm-a", Now: historyTime(1), Addresses: nil, AllAddresses: false,
	}

	if err := finalizeForClaim(t, s, fence, claimed, commit); err != nil {
		t.Fatalf("finalize under the claim: %v", err)
	}

	pending := newPendingVersion(t, w.ws, w.ws.Lock.ID, stateInput("lin-1", "v-pending", 3))
	createPendingVersion(t, s, w.ns, pending)

	got := readHistory(t, s, w.ns.Name, w.ws.ID, far())
	if len(got) != 2 {
		t.Fatalf("history = %+v, want the claimed version and the first version", got)
	}

	want := []inventory.VersionRecord{
		{
			VersionID: claimed.ID.String(), ParentVersionID: first.ID.String(), BaseVersionID: first.ID.String(),
			ClaimID: "clm-a", JobID: "job-a", StrictCase: "data-source", FinalizedAtMs: historyTime(1).UnixMilli(),
		},
		{
			VersionID: first.ID.String(), ParentVersionID: "", BaseVersionID: "",
			ClaimID: "", JobID: "", StrictCase: "", FinalizedAtMs: historyTime(0).UnixMilli(),
		},
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("record %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// testHistoryNamespace proves the namespace containment of the read: the ID
// of a workspace of another namespace, read under this namespace, has an
// empty history, and so has a unit that does not exist.
func testHistoryNamespace(t *testing.T, s VersionHistoryStore) {
	t.Helper()

	acme := newHistoryWorld(t, s, "acme", 2)
	other := newHistoryWorld(t, s, "other", 2)

	for _, tc := range []struct {
		ns   namespace.Name
		unit workspace.ID
	}{
		{ns: acme.ns.Name, unit: other.ws.ID},
		{ns: other.ns.Name, unit: acme.ws.ID},
		{ns: acme.ns.Name, unit: "ws-missing"},
		{ns: "missing", unit: acme.ws.ID},
	} {
		if got := readHistory(t, s, tc.ns, tc.unit, far()); len(got) != 0 {
			t.Fatalf("history of %s in %s = %+v, want empty", tc.unit, tc.ns, got)
		}
	}

	if got := readHistory(t, s, acme.ns.Name, acme.ws.ID, far()); len(got) != 2 {
		t.Fatalf("history of the own unit = %+v, want 2 versions", got)
	}
}

// testHistoryAt proves the at bound: a version finalized at the bound is
// listed, a later one is not, and a time before the first version gives no record.
func testHistoryAt(t *testing.T, s VersionHistoryStore) {
	t.Helper()

	w := newHistoryWorld(t, s, "acme", 3)

	got := readHistory(t, s, w.ns.Name, w.ws.ID, historyTime(1))
	if len(got) != 2 || got[0].VersionID != w.versions[1].ID.String() || got[1].VersionID != w.versions[0].ID.String() {
		t.Fatalf("history at the second version = %+v, want the second and the first", got)
	}

	if got = readHistory(t, s, w.ns.Name, w.ws.ID, historyTime(0).Add(-time.Millisecond)); len(got) != 0 {
		t.Fatalf("history before the first version = %+v, want empty", got)
	}
}

// testHistoryOrderLimit proves the order and the limit: of 101 versions, the
// newest 100 are listed, newest first, and the oldest is not.
func testHistoryOrderLimit(t *testing.T, s VersionHistoryStore) {
	t.Helper()

	w := newHistoryWorld(t, s, "acme", versionHistoryLimit+1)

	got := readHistory(t, s, w.ns.Name, w.ws.ID, far())
	if len(got) != versionHistoryLimit {
		t.Fatalf("history holds %d versions, want %d", len(got), versionHistoryLimit)
	}

	for i := range got {
		want := w.versions[versionHistoryLimit-i]
		if got[i].VersionID != want.ID.String() {
			t.Fatalf("record %d = %s, want %s", i, got[i].VersionID, want.ID)
		}
	}
}
