package storetest

import (
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// restoreFenceCase is one case of the failover versions after a restore.
type restoreFenceCase struct {
	test func(t *testing.T, newStore RestoreFactory)
	name string
}

// restoreFenceCases returns the cases that prove that no restore gives a
// namespace a failover version that a write from before the restore can hold.
func restoreFenceCases() []restoreFenceCase {
	return []restoreFenceCase{
		{name: "a second restore of one backup fences the writes after the first", test: testRestoreTwiceFences},
		{
			name: "a second restore of one backup that keeps access fences the writes after the first",
			test: testRestoreTwiceKeepingAccessFences,
		},
		{name: "an undo of a restore fences the writes of before and after the restore", test: testRestoreUndoFences},
		{name: "a restore passes a live failover version above the backup", test: testRestorePassesLiveVersion},
		{name: "the swap step passes a live failover version above the backup", test: testRestoreAreaPassesLiveVersion},
		{
			name: "a restore passes the failover version of a live namespace that the backup does not hold",
			test: testRestorePassesVersionOfRemovedNamespace,
		},
		{
			name: "a namespace that one restore removes and the next brings back gets no earlier version",
			test: testRestoreBringsBackRemovedNamespace,
		},
		{
			name: "a restore with no live namespace adds one to each version of the backup",
			test: testRestoreWithNoLiveNamespace,
		},
	}
}

// fenceRig is one store that the case exports and restores into itself.
type fenceRig struct {
	s PortableRestoreStore
	// seen holds each fence that a client could read before the last restore.
	seen []namespace.Fence
	// writes counts the stacks that the rig tried to make, for their names.
	writes int
}

func newFenceRig(t *testing.T, newStore RestoreFactory) *fenceRig {
	t.Helper()

	s, ok := newStore(t).(PortableRestoreStore)
	if !ok {
		t.Skip("the store has no portable export and stage")
	}

	return &fenceRig{s: s, seen: nil, writes: 0}
}

// see records the current fence of each live namespace.
func (r *fenceRig) see(t *testing.T) {
	t.Helper()

	for _, ns := range mustListNamespaces(t, r.s) {
		r.seen = append(r.seen, ns.Fence())
	}
}

// bump raises the failover version of each live namespace n times, and
// records each fence on the way.
func (r *fenceRig) bump(t *testing.T, n int) {
	t.Helper()

	for range n {
		r.see(t)

		if _, err := r.s.BumpFailoverVersions(t.Context()); err != nil {
			t.Fatalf("bump failover versions: %v", err)
		}
	}
}

// fenceBackup is one backup of the store of a fenceRig. A case can restore it
// more than one time.
type fenceBackup struct {
	sink  *portableSink
	files []backup.PortableFile
	sum   backup.Summary
}

func (r *fenceRig) backup(t *testing.T) fenceBackup {
	t.Helper()

	sink, sum, files := exportPortable(t, r.s)

	return fenceBackup{sink: sink, files: files, sum: sum}
}

// stage records the fences of the live namespaces and stages b.
func (r *fenceRig) stage(t *testing.T, b fenceBackup) {
	t.Helper()

	r.see(t)

	if _, err := r.s.StagePortable(t.Context(), b.sink.read, b.sum, b.files, StageAs(t, r.s)); err != nil {
		t.Fatalf("stage the backup: %v", err)
	}
}

// restore restores b and checks the fences.
func (r *fenceRig) restore(t *testing.T, b fenceBackup) {
	t.Helper()

	r.stage(t, b)

	if err := r.s.ApplyStaging(t.Context()); err != nil {
		t.Fatalf("apply staging area: %v", err)
	}

	r.check(t)
}

// check fails the test when a write with a fence from before the restore
// succeeds, or when a write with a current fence does not.
func (r *fenceRig) check(t *testing.T) {
	t.Helper()

	live := map[namespace.Name]bool{}

	for _, ns := range mustListNamespaces(t, r.s) {
		live[ns.Name] = true

		if err := r.write(t, ns.Fence()); err != nil {
			t.Errorf("write in %q with the current version %d: %v", ns.Name, ns.FailoverVersion, err)
		}
	}

	for _, stale := range r.seen {
		if !live[stale.Namespace] {
			continue
		}

		if err := r.write(t, stale); !errors.Is(err, namespace.ErrFenced) {
			t.Errorf("write in %q with the version %d from before the restore: err = %v, want ErrFenced",
				stale.Namespace, stale.FailoverVersion, err)
		}
	}
}

// write makes a stack with the fence f.
func (r *fenceRig) write(t *testing.T, f namespace.Fence) error {
	t.Helper()

	r.writes++

	return r.s.CreateStack(t.Context(), newStack(f.Namespace, "web", fmt.Sprintf("s%d", r.writes)), f)
}

// wantVersion fails the test when the namespace name does not have the
// failover version want.
func (r *fenceRig) wantVersion(t *testing.T, name string, want int64) {
	t.Helper()

	got, err := r.s.GetNamespace(t.Context(), namespace.Name(name))
	if err != nil {
		t.Fatalf("get namespace %q: %v", name, err)
	}

	if got.FailoverVersion != want {
		t.Errorf("failover version of %q = %d, want %d", name, got.FailoverVersion, want)
	}
}

func testRestoreTwiceFences(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	newNamespace(t, r.s, "acme")
	b := r.backup(t)

	r.restore(t, b)
	r.wantVersion(t, "acme", 2)
	r.restore(t, b)
	r.wantVersion(t, "acme", 3)
}

func testRestoreTwiceKeepingAccessFences(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)

	keeper, ok := r.s.(backup.AccessKeepingApplier)
	if !ok {
		t.Skip("the store does not keep the access tables")
	}

	newNamespace(t, r.s, "acme")
	b := r.backup(t)

	for _, want := range []int64{2, 3} {
		r.stage(t, b)

		if _, err := keeper.ApplyStagingKeepingAccess(t.Context()); err != nil {
			t.Fatalf("apply the staging area and keep the access tables: %v", err)
		}

		r.check(t)
		r.wantVersion(t, "acme", want)
	}
}

func testRestoreUndoFences(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	newNamespace(t, r.s, "acme")
	old := r.backup(t)

	r.bump(t, 1)

	before := r.backup(t)

	r.restore(t, old)
	r.wantVersion(t, "acme", 3)
	r.restore(t, before)
	r.wantVersion(t, "acme", 4)
}

func testRestorePassesLiveVersion(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	newNamespace(t, r.s, "acme")
	b := r.backup(t)

	r.bump(t, 4)
	r.restore(t, b)
	r.wantVersion(t, "acme", 6)
}

// testRestoreAreaPassesLiveVersion runs the swap step of a restore that runs
// as a durable operation. That swap keeps the old live data for its cleanup.
func testRestoreAreaPassesLiveVersion(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)

	s, ok := r.s.(StagedAreaStore)
	if !ok {
		t.Skip("the store does not implement the restore operation ports")
	}

	newNamespace(t, r.s, "acme")

	x := StageRestoreArea(t, s)

	pre := x.Swap
	pre.Step = backup.RestoreStepPreBackup

	if err := s.MarkRestoreApplying(t.Context(), pre, x.ID, "bkp-pre", nil); err != nil {
		t.Fatalf("mark applying: %v", err)
	}

	r.bump(t, 4)
	r.see(t)

	if _, err := s.ApplyRestoreArea(t.Context(), x.Swap, x.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("apply restore area: %v", err)
	}

	r.wantVersion(t, "acme", 6)

	if err := s.SetState(t.Context(), maintenance.StateNormal); err != nil {
		t.Fatalf("leave maintenance mode: %v", err)
	}

	r.check(t)
}

// testRestorePassesVersionOfRemovedNamespace restores a backup that does not
// hold the live namespace with the highest version. The number of that
// namespace must stay below each version after the restore, because the row
// that held it is gone. An undo then brings the namespace back.
func testRestorePassesVersionOfRemovedNamespace(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)

	other := newFenceRig(t, newStore)
	newNamespace(t, other.s, "acme")
	b := other.backup(t)

	newNamespace(t, r.s, "extra")
	r.bump(t, 4)

	before := r.backup(t)

	r.restore(t, b)
	r.wantVersion(t, "acme", 6)
	r.restore(t, before)
	r.wantVersion(t, "extra", 7)
}

// testRestoreBringsBackRemovedNamespace removes a namespace with a restore of
// an old backup, then brings it back with a backup from before the removal.
// The live row of the namespace is gone at the second restore, so only the
// versions of the other live namespaces can tell which numbers are used.
func testRestoreBringsBackRemovedNamespace(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	newNamespace(t, r.s, "acme")
	without := r.backup(t)

	newNamespace(t, r.s, "extra")

	with := r.backup(t)

	r.bump(t, 2)
	r.restore(t, without)
	r.wantVersion(t, "acme", 4)

	if got := mustListNamespaces(t, r.s); len(got) != 1 {
		t.Fatalf("namespaces after the restore = %+v, want only acme", got)
	}

	r.restore(t, with)
	r.wantVersion(t, "acme", 5)
	r.wantVersion(t, "extra", 5)
}

// testRestoreWithNoLiveNamespace restores into a store with no namespace. No
// live version can raise the result, so the versions of the backup decide.
func testRestoreWithNoLiveNamespace(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	other := newFenceRig(t, newStore)
	newNamespace(t, other.s, "acme")
	other.bump(t, 2)
	newNamespace(t, other.s, "extra")

	b := other.backup(t)

	r := newFenceRig(t, newStore)
	r.restore(t, b)
	r.wantVersion(t, "acme", 4)
	r.wantVersion(t, "extra", 2)
}
