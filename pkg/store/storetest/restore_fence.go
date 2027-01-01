package storetest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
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
			name: "a restore into an empty store knows only the versions of the backup",
			test: testRestoreIntoEmptyStore,
		},
		{
			name: "a restore into an empty store fences the first version of a lost installation",
			test: testRestoreFencesFirstVersionOfLostStore,
		},
		{
			name: "an empty backup fences the first namespace when it removes it",
			test: testEmptyBackupFencesFirstNamespace,
		},
		{
			name: "a restore with no namespace does not let an earlier version come back",
			test: testRestoreAfterEmptyRestore,
		},
		{
			name: "a new namespace with a name that a restore removed gets no earlier version",
			test: testRestoreThenReuseName,
		},
		{name: "a create that a restore overtakes gets no earlier version", test: testCreateAcrossRestore},
		{
			name: "the stored highest version of another installation does not count",
			test: testRestoreIgnoresForeignFloor,
		},
		{name: "a stage refuses a failover version out of range", test: testStageRefusesFailoverVersion},
		{name: "a store restores its own backup at the limit", test: testRestoreOwnBackupAtLimit},
		{name: "a swap with no version left changes nothing", test: testSwapWithNoVersionLeft},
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

	_, stageErr := r.s.StagePortable(t.Context(), b.sink.read, backup.WantOf(b.sum), b.files, StageAs(t, r.s))
	if stageErr != nil {
		t.Fatalf("stage the backup: %v", stageErr)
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

// testRestoreIntoEmptyStore restores into a new store, as after the loss of the
// installation. The stored highest version is lost too, so only the versions of
// the backup count. A version that the lost installation used after the backup
// can come back: nothing in the new store holds it.
func testRestoreIntoEmptyStore(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	lost := newFenceRig(t, newStore)
	newNamespace(t, lost.s, "acme")
	lost.bump(t, 2)
	newNamespace(t, lost.s, "extra")

	b := lost.backup(t)

	r := newFenceRig(t, newStore)
	r.seen = lost.seen
	r.restore(t, b)
	r.wantVersion(t, "acme", 4)
	r.wantVersion(t, "extra", 4)

	lost.bump(t, 1)

	after, err := lost.s.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get the namespace of the lost installation: %v", err)
	}

	if err := r.write(t, after.Fence()); err != nil {
		t.Errorf(
			"write with a version from after the backup: %v. The limit of the decision has changed: correct its text",
			err,
		)
	}
}

// testRestoreFencesFirstVersionOfLostStore restores a backup at version 1 into
// a new store. Most installations never restored, so nearly every old process
// holds version 1. Only the version in the backup keeps that number out.
func testRestoreFencesFirstVersionOfLostStore(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	lost := newFenceRig(t, newStore)
	newNamespace(t, lost.s, "acme")

	b := lost.backup(t)

	lost.see(t)

	r := newFenceRig(t, newStore)
	r.seen = lost.seen
	r.restore(t, b)
	r.wantVersion(t, "acme", 2)
}

// create makes a namespace as the service does, and records nothing.
func (r *fenceRig) create(t *testing.T, name namespace.Name) namespace.Namespace {
	t.Helper()

	ns, err := r.service(t).Create(t.Context(), name)
	if err != nil {
		t.Fatalf("create namespace %q: %v", name, err)
	}

	r.wantVersion(t, name.String(), ns.FailoverVersion)

	return ns
}

func (r *fenceRig) service(t *testing.T) *namespace.Service {
	t.Helper()

	svc, err := namespace.NewService(namespace.Config{Store: r.s, Now: nil, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("make the namespace service: %v", err)
	}

	return svc
}

// testEmptyBackupFencesFirstNamespace starts with no version in either
// database. The second restore removes the only row that holds the name.
// A write from that namespace must fail after the name returns.
func testEmptyBackupFencesFirstNamespace(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	empty := r.backup(t)

	r.restore(t, empty)
	r.create(t, "acme")
	r.wantVersion(t, "acme", 1)

	r.restore(t, empty)
	r.create(t, "acme")
	r.wantVersion(t, "acme", 2)
	r.check(t)
}

// testRestoreAfterEmptyRestore restores a backup with no namespace, makes a
// namespace with another name and then restores the namespace. No live row
// holds an earlier version of the restored namespace.
func testRestoreAfterEmptyRestore(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	empty := r.backup(t)

	newNamespace(t, r.s, "acme")

	b := r.backup(t)

	r.bump(t, 1)
	r.restore(t, empty)
	r.create(t, "unrelated")
	r.restore(t, b)
	r.wantVersion(t, "acme", 4)
}

// testRestoreThenReuseName removes a namespace with a restore and makes a new
// one with the same name.
func testRestoreThenReuseName(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	empty := r.backup(t)

	newNamespace(t, r.s, "acme")
	r.bump(t, 1)
	r.wantVersion(t, "acme", 2)
	r.restore(t, empty)

	low := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: now(), Name: "acme", PrimaryInstallation: "eu-west", FailoverVersion: 2,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	refused, ok := errors.AsType[*namespace.VersionTooLowError](r.s.CreateNamespace(t.Context(), low))
	if !ok || refused.Version != 2 || refused.Least != 3 {
		t.Fatalf("create with a version in use = %+v, want a refusal that names 3", refused)
	}

	if got := mustListNamespaces(t, r.s); len(got) != 0 {
		t.Fatalf("namespaces after the refusal = %+v, want none", got)
	}

	if ns := r.create(t, "acme"); ns.FailoverVersion != 3 {
		t.Errorf("version of the new namespace = %d, want 3", ns.FailoverVersion)
	}

	r.check(t)
}

// testCreateAcrossRestore runs a whole restore after the service chose the
// version of a new namespace and before the store gets it.
func testCreateAcrossRestore(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	empty := r.backup(t)

	newNamespace(t, r.s, "acme")
	r.bump(t, 2)

	tries := 0
	restoreOnce := sync.OnceFunc(func() { r.restore(t, empty) })

	ns, err := r.service(t).CreateWith(t.Context(), "acme",
		func(ctx context.Context, ns namespace.Namespace) error {
			tries++

			restoreOnce()

			return r.s.CreateNamespace(ctx, ns)
		})
	if err != nil {
		t.Fatalf("create across the restore: %v", err)
	}

	if tries != 2 || ns.FailoverVersion != 4 {
		t.Errorf("create = version %d after %d tries, want 4 after 2", ns.FailoverVersion, tries)
	}

	r.wantVersion(t, "acme", ns.FailoverVersion)
	r.check(t)
}

// testRestoreIgnoresForeignFloor restores the backup of a store whose stored
// highest version is above, and then below, the one of the target.
func testRestoreIgnoresForeignFloor(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	for _, tc := range []struct {
		name            string
		foreign, target int
	}{{"higher", 5, 2}, {"lower", 1, 4}} {
		other := newFenceRig(t, newStore)
		for range tc.foreign {
			other.restore(t, other.backup(t))
		}

		r := newFenceRig(t, newStore)
		for range tc.target {
			r.restore(t, r.backup(t))
		}

		r.restore(t, other.backup(t))

		if got, want := r.create(t, "acme").FailoverVersion, int64(tc.target)+1; got != want {
			t.Errorf("%s: first version after the restore = %d, want %d", tc.name, got, want)
		}
	}
}

// setVersion sets the failover version of each live namespace.
func (r *fenceRig) setVersion(t *testing.T, version int64) {
	t.Helper()

	s, ok := r.s.(rawExecer)
	if !ok {
		t.Skip("the store runs no statement for a test")
	}

	query := fmt.Sprintf("UPDATE namespaces SET failover_version = %d", version)
	if err := s.ExecForTest(t.Context(), query); err != nil {
		t.Fatalf("set the failover version: %v", err)
	}
}

// maxBackupVersion is the highest version that a stage accepts from another
// installation.
const maxBackupVersion = int64(1) << 40

func testStageRefusesFailoverVersion(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	newNamespace(t, r.s, "acme")

	good := r.backup(t)

	for _, version := range []int64{math.MaxInt64, math.MaxInt64 - 1, maxBackupVersion + 1, 0, -1} {
		other := newFenceRig(t, newStore)
		newNamespace(t, other.s, "acme")
		other.setVersion(t, version)

		b := other.backup(t)

		_, err := r.s.StagePortable(t.Context(), b.sink.read, backup.WantOf(b.sum), b.files, StageAs(t, r.s))
		if err == nil || !errors.Is(err, backup.ErrCorrupt) ||
			!strings.Contains(err.Error(), strconv.FormatInt(version, 10)) {
			t.Errorf("stage a backup with the version %d = %v, want ErrCorrupt that names it", version, err)
		}
	}

	r.wantVersion(t, "acme", 1)
	r.restore(t, good)
	r.wantVersion(t, "acme", 2)
}

func testRestoreOwnBackupAtLimit(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	other := newFenceRig(t, newStore)
	newNamespace(t, other.s, "acme")
	other.setVersion(t, maxBackupVersion)

	r := newFenceRig(t, newStore)
	r.restore(t, other.backup(t))
	r.wantVersion(t, "acme", maxBackupVersion+1)
	r.restore(t, r.backup(t))
	r.wantVersion(t, "acme", maxBackupVersion+2)
}

func testSwapWithNoVersionLeft(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newFenceRig(t, newStore)
	newNamespace(t, r.s, "acme")

	b := r.backup(t)

	r.setVersion(t, math.MaxInt64)
	r.stage(t, b)

	err := r.s.ApplyStaging(t.Context())
	if err == nil || !strings.Contains(err.Error(), "no failover version is left") ||
		!strings.Contains(err.Error(), strconv.FormatInt(math.MaxInt64, 10)) {
		t.Fatalf("swap at the highest failover version = %v, want exhaustion at %d", err, math.MaxInt64)
	}

	r.wantVersion(t, "acme", math.MaxInt64)
}
