package storetest

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// StoredHold is the end of one stored hold, as the suite compares it.
type StoredHold struct {
	Job         string
	NamespaceID string
	OpenCode    string
	EndKind     string
}

// ChangeHoldRestoreWorld is one store of the restore suite of the change holds.
type ChangeHoldRestoreWorld struct {
	JobBackup

	Workspaces WorkspaceStore
	// Exec runs one SQL statement with no check of a port. After a restore it
	// reads the restored data.
	Exec func(t *testing.T, statement string)
	// Holds returns each stored hold, in the order of the job.
	Holds func(t *testing.T) []StoredHold
}

// The end columns of a hold row of the suite: opened_at_ms, open_code,
// ended_at_ms, and the columns of the end.
const (
	holdRuns      = "NULL, '', NULL, '', '', ''"
	holdIsOpen    = "3, 'lease-ended', NULL, '', '', ''"
	holdReleased  = "3, 'lease-ended', 4, 'released', 'user:omar', 'checked'"
	holdConfirmed = "NULL, '', 4, 'confirmed', '', ''"
)

// restoreHoldRow returns the statement that stores a hold of the job jobID on the
// unit unitID with the columns end.
func restoreHoldRow(unitID, jobID, end string) string {
	return "INSERT INTO change_holds (unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token, " +
		"started_at_ms, opened_at_ms, open_code, ended_at_ms, end_kind, ended_by, end_reason) VALUES ('" + unitID +
		"', 'end-not-confirmed', '" + jobID + "', 1, 'ns-old', 'opentofu', 'op-1', 1, 1, " + end + ")"
}

// RunChangeHoldRestore proves how a restore merges the holds of the backup with
// the holds of the installation, for a swap that keeps the access tables and for
// one that replaces them.
func RunChangeHoldRestore(t *testing.T, newPair func(t *testing.T) (ChangeHoldRestoreWorld, ChangeHoldRestoreWorld)) {
	t.Helper()

	for name, test := range holdRestoreCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src, dst := newPair(t)
			test(t, src, dst)
		})
	}

	t.Run("a swap that replaces the access tables merges the holds", func(t *testing.T) {
		t.Parallel()

		src, dst := newPair(t)
		stageHoldMerge(t, src, dst)

		if err := dst.Store.ApplyStaging(t.Context()); err != nil {
			t.Fatalf("apply the staged backup: %v", err)
		}

		checkMergedHolds(t, dst)
	})

	t.Run("a swap that keeps the access tables merges the holds and names the units", func(t *testing.T) {
		t.Parallel()

		src, dst := newPair(t)
		unitID := stageHoldMerge(t, src, dst)

		keeper, ok := storeAs[backup.AccessKeepingApplier](dst.Store)
		if !ok {
			t.Fatal("the store cannot keep the access tables")
		}

		result, err := keeper.ApplyStagingKeepingAccess(t.Context())
		if err != nil || !slices.Equal(result.HeldUnits, []string{unitID}) {
			t.Fatalf("apply = held units %v, %v; want only %s", result.HeldUnits, err, unitID)
		}

		checkMergedHolds(t, dst)
	})

	t.Run("a hold of a stack gets the namespace of the restored stack", func(t *testing.T) {
		t.Parallel()

		src, dst := newPair(t)
		testHoldOfRestoredStack(t, src, dst)
	})

	t.Run("release a deleted workspace", func(t *testing.T) {
		t.Parallel()
		src, dst := newPair(t)
		testReleaseDeletedWorkspace(t, src, dst)
	})
	t.Run("deleted workspace encrypted override", func(t *testing.T) {
		t.Parallel()
		src, _ := newPair(t)
		testDeletedWorkspaceState(t, src)
	})

	t.Run("a hold stays with the deleted workspace when another takes its name", func(t *testing.T) {
		t.Parallel()

		src, dst := newPair(t)
		testHoldOfDeletedWorkspace(t, src, dst)
	})

	t.Run("recover an unknown opening", func(t *testing.T) {
		t.Parallel()
		src, dst := newPair(t)
		testUnknownHoldRecovery(t, src, dst)
	})

	for name, row := range map[string]func(unitID string) string{
		"an unknown code": func(unitID string) string {
			return restoreHoldRow(unitID, "job-1", "3, 'no-such-code', NULL, '', '', ''")
		},
		"a unit ID of an unknown form": func(string) string {
			return restoreHoldRow("ws.1", "job-1", holdIsOpen)
		},
	} {
		t.Run("a damaged hold makes the backup corrupt/"+name, func(t *testing.T) {
			t.Parallel()

			src, dst := newPair(t)
			src.Exec(t, row(seedRestoreUnit(t, src)))

			files, sum, descs := PortableFiles(t, src.Store)

			_, err := dst.Store.StagePortable(
				t.Context(),
				PortableOpener(files),
				backup.WantOf(sum),
				descs,
				StageAs(t, dst.Store),
			)
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("stage a damaged hold = %v, want backup.ErrCorrupt", err)
			}
		})
	}
}

// A backup can predate an undelete and the job that left the hold.
// The swap must leave the deleted unit addressable by ID for release.
func testHoldOfDeletedWorkspace(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()

	ns := newWorkspaceNamespace(t, src.Workspaces, "acme")
	gone := deleteTestWorkspace(t, src.Workspaces, ns)
	replacement := createTestWorkspace(t, src.Workspaces, ns, "network")
	id := gone.ID.String()

	files, sum, descs := PortableFiles(t, src.Store)
	dst.Exec(t, restoreHoldRow(id, "job-1", holdIsOpen))

	_, err := dst.Store.StagePortable(
		t.Context(),
		PortableOpener(files),
		backup.WantOf(sum),
		descs,
		StageAs(t, dst.Store),
	)
	if err != nil {
		t.Fatalf("stage the portable backup: %v", err)
	}

	keeper, ok := storeAs[backup.AccessKeepingApplier](dst.Store)
	if !ok {
		t.Fatal("the store cannot keep the access tables")
	}

	result, err := keeper.ApplyStagingKeepingAccess(t.Context())
	if err != nil || !slices.Equal(result.HeldUnits, []string{id}) {
		t.Fatalf("apply = held units %v, %v, want only %s", result.HeldUnits, err, id)
	}

	owner, err := dst.Workspaces.GetNamespace(t.Context(), ns.Name)
	if err != nil {
		t.Fatalf("get the restored namespace: %v", err)
	}

	want := []StoredHold{{Job: "job-1", NamespaceID: owner.ID.String(), OpenCode: "lease-ended", EndKind: ""}}
	if got := dst.Holds(t); !slices.Equal(got, want) {
		t.Fatalf("holds after the restore = %+v, want %+v", got, want)
	}

	checkDeletedHoldIdentity(t, dst, owner.Name, id)
	c := deletedRelease(t, dst, owner, gone)
	if err = c.commit(t.Context()); !errors.Is(err, workspace.ErrNotFound) {
		t.Fatalf("reused name: %v", err)
	}

	_, err = dst.Workspaces.RestoreWorkspace(
		t.Context(), gone.ID, "restored", owner.Fence(), lifecycleEntry(owner.Name, "unit:restore"),
	)
	if !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("undelete under a free name = %v, want changehold.ErrHeld", err)
	}

	live, err := dst.Workspaces.GetWorkspace(t.Context(), replacement.Ref)
	if err != nil || live.ID != replacement.ID {
		t.Fatalf("live workspace = %v, %v, want %v", live.ID, err, replacement.ID)
	}

	w := ChangeHoldWorld{
		Workspaces: dst.Workspaces, Updates: nil, Claims: nil, Exec: dst.Exec, EmptyBytes: "", CountHolds: nil,
	}
	if err := saveWithLock(t, w, owner, live, "lock-new"); err != nil {
		t.Fatalf("lock the replacement: %v", err)
	}
}

// checkDeletedHoldIdentity reads the object used for authorization after the swap.
func checkDeletedHoldIdentity(t *testing.T, dst ChangeHoldRestoreWorld, ns namespace.Name, id string) {
	t.Helper()

	reader, ok := storeAs[inventory.DeletedReader](dst.Store)
	if !ok {
		t.Fatal("the store cannot read deleted units")
	}

	entry, err := reader.GetDeletedUnit(t.Context(), ns, "opentofu", id)
	if err != nil || entry.UnitID != id || entry.Name != "network" || entry.Namespace != ns ||
		entry.Tool != "opentofu" {
		t.Fatalf("deleted workspace %s after the swap = %+v, %v", id, entry, err)
	}
}

// testHoldOfRestoredStack proves that a hold of the installation on a stack that
// the backup has too gets the ID of the restored namespace.
func testHoldOfRestoredStack(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()

	fence, err := src.Domain.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	unit, err := src.Domain.CreateUnit(t.Context(), fence, "pulumi", "network/prod")
	if err != nil {
		t.Fatalf("create unit: %v", err)
	}

	files, sum, descs := PortableFiles(t, src.Store)
	dst.Exec(t, restoreHoldRow(unit.UnitID(), "job-1", holdIsOpen))

	_, err = dst.Store.StagePortable(
		t.Context(),
		PortableOpener(files),
		backup.WantOf(sum),
		descs,
		StageAs(t, dst.Store),
	)
	if err != nil {
		t.Fatalf("stage the portable backup: %v", err)
	}

	if applyErr := dst.Store.ApplyStaging(t.Context()); applyErr != nil {
		t.Fatalf("apply the staged backup: %v", applyErr)
	}

	ns, err := dst.Workspaces.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get the restored namespace: %v", err)
	}

	want := []StoredHold{{Job: "job-1", NamespaceID: ns.ID.String(), OpenCode: "lease-ended", EndKind: ""}}
	if got := dst.Holds(t); !slices.Equal(got, want) {
		t.Fatalf("holds after the restore = %+v, want %+v", got, want)
	}
}

// seedRestoreUnit makes the namespace and the workspace of the suite in w, and
// returns the ID of the workspace.
func seedRestoreUnit(t *testing.T, w ChangeHoldRestoreWorld) string {
	t.Helper()

	fence, err := w.Domain.CreateNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	unit, err := w.Domain.CreateUnit(t.Context(), fence, "opentofu", "network")
	if err != nil {
		t.Fatalf("create unit: %v", err)
	}

	return unit.UnitID()
}

// stageHoldMerge stores holds in src and in dst, stages a backup of src in dst,
// and returns the ID of the unit of the backup.
func stageHoldMerge(t *testing.T, src, dst ChangeHoldRestoreWorld) string {
	t.Helper()

	unitID := seedRestoreUnit(t, src)

	// The first part of the name of a job says what the installation has.
	for _, row := range []struct{ job, end string }{
		{"job-confirmed", holdIsOpen},
		{"job-none", holdRuns},
		{"job-open", holdRuns},
		{"job-released", holdIsOpen},
		{"job-runs", holdReleased},
	} {
		src.Exec(t, restoreHoldRow(unitID, row.job, row.end))
	}

	files, sum, descs := PortableFiles(t, src.Store)

	for _, row := range []struct{ unit, job, end string }{
		{unitID, "job-confirmed", holdConfirmed},
		{unitID, "job-open", holdIsOpen},
		{unitID, "job-released", holdReleased},
		{unitID, "job-runs", holdRuns},
		{"ws-not-in-backup", "job-unknown-unit", holdIsOpen},
	} {
		dst.Exec(t, restoreHoldRow(row.unit, row.job, row.end))
	}

	_, err := dst.Store.StagePortable(
		t.Context(),
		PortableOpener(files),
		backup.WantOf(sum),
		descs,
		StageAs(t, dst.Store),
	)
	if err != nil {
		t.Fatalf("stage the portable backup: %v", err)
	}

	return unitID
}

// checkMergedHolds checks each hold after the restore, and that the unit refuses
// a new lock.
func checkMergedHolds(t *testing.T, dst ChangeHoldRestoreWorld) {
	t.Helper()

	ns, err := dst.Workspaces.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get the restored namespace: %v", err)
	}

	id := ns.ID.String()
	want := []StoredHold{
		{Job: "job-confirmed", NamespaceID: id, OpenCode: "", EndKind: "confirmed"},
		{Job: "job-none", NamespaceID: "ns-old", OpenCode: "restored", EndKind: ""},
		{Job: "job-open", NamespaceID: id, OpenCode: "lease-ended", EndKind: ""},
		{Job: "job-released", NamespaceID: id, OpenCode: "lease-ended", EndKind: "released"},
		{Job: "job-runs", NamespaceID: id, OpenCode: "restored", EndKind: ""},
		{Job: "job-unknown-unit", NamespaceID: "ns-old", OpenCode: "lease-ended", EndKind: ""},
	}

	if got := dst.Holds(t); !slices.Equal(got, want) {
		t.Fatalf("holds after the restore =\n%+v\nwant\n%+v", got, want)
	}

	ws, err := dst.Workspaces.GetWorkspace(t.Context(), workspace.Ref{
		Namespace: ns.Name, Name: mustWorkspaceName(t, "network"),
	})
	if err != nil {
		t.Fatalf("get the restored workspace: %v", err)
	}

	w := ChangeHoldWorld{
		Workspaces: dst.Workspaces, Updates: nil, Claims: nil, Exec: dst.Exec, EmptyBytes: "", CountHolds: nil,
	}
	if err := saveWithLock(t, w, ns, ws, "lock-new"); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("lock after the restore = %v, want changehold.ErrHeld", err)
	}
}

// testHoldResultMerge uses the same primary key with distinct attempts.
// The live row wins as a whole, including the absence of a signed result.
func testHoldResultMerge(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()
	id := seedRestoreUnit(t, src)
	for _, name := range []string{"job-newer", "job-empty", "job-backup"} {
		src.Exec(t, restoreHoldRow(id, name, holdIsOpen))
	}
	src.Exec(t, "UPDATE change_holds SET open_code = 'lease-lost-reported', accepted_outcome = 'failed'")
	for _, name := range []string{"job-newer", "job-empty"} {
		dst.Exec(t, restoreHoldRow(id, name, holdIsOpen))
	}
	dst.Exec(t, "UPDATE change_holds SET operation_id = 'op-2', claim_token = 2, open_code = 'restored'")
	dst.Exec(t, "UPDATE change_holds SET accepted_outcome = 'succeeded' WHERE job_id = 'job-newer'")

	files, sum, descs := PortableFiles(t, src.Store)
	_, err := dst.Store.StagePortable(
		t.Context(),
		PortableOpener(files),
		backup.WantOf(sum),
		descs,
		StageAs(t, dst.Store),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err = dst.Store.ApplyStaging(t.Context()); err != nil {
		t.Fatal(err)
	}

	reader, ok := dst.Jobs.(changehold.JobReader)
	if !ok {
		t.Fatal("the job store cannot read the opening")
	}

	for _, tc := range []struct {
		name    string
		code    changehold.OpenCode
		outcome string
	}{
		{"job-newer", changehold.OpenRestored, "succeeded"},
		{"job-empty", changehold.OpenRestored, ""},
		{"job-backup", changehold.OpenLeaseLost, "failed"},
	} {
		got, readErr := reader.JobChangeHold(t.Context(), id, tc.name)
		if readErr != nil || got.Reason != tc.code || got.AcceptedOutcome != tc.outcome {
			t.Errorf("restored %s = %+v, %v, want %s and %q", tc.name, got, readErr, tc.code, tc.outcome)
		}
	}
}

func holdRestoreCases() map[string]func(*testing.T, ChangeHoldRestoreWorld, ChangeHoldRestoreWorld) {
	return map[string]func(*testing.T, ChangeHoldRestoreWorld, ChangeHoldRestoreWorld){
		"opening records survive a swap and its retry":                 testRestoreOpenings,
		"deleted stack with journals":                                  checkDeletedJournals,
		"deleted stack with history":                                   checkHistoricalStackRelease,
		"an accepted result follows its own attempt through the merge": testHoldResultMerge,
	}
}
