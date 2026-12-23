package storetest

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
)

// restoreLostEndCases are the cases of a restore that swapped and whose worker
// could not say so at its end: it stopped, a write failed, or the answer of the
// swap was lost. No row and no audit entry may say that the live data stayed as
// it was.
func restoreLostEndCases() []restoreCase {
	return []restoreCase{
		{
			name: "a holder that stops in each try after the swap says that the database is restored",
			test: testStopsAfterSwap,
		},
		{name: "a lost end write after the swap says that the database is restored", test: testLostEndAfterSwap},
		{
			name: "a lost answer of the swap in the last try says that the database is restored",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testLostSwapAnswer(t, newStore, lostSwap{noRead: false})
			},
		},
		{
			name: "a lost answer of the swap and a failed read say that the state is not known",
			test: func(t *testing.T, newStore RestoreFactory) {
				t.Helper()
				testLostSwapAnswer(t, newStore, lostSwap{noRead: true})
			},
		},
		{
			name: "a swap that commits after the read of the operation says that the database is restored",
			test: testLateSwap,
		},
		{name: "an end that says that the live data did not change is refused after the swap", test: testRefusedEnd},
		{name: "a check whose end fails does not say that the database is restored", test: testLostEndOfCheck},
		{name: "the steps of the guide bring back the data when many live blobs are missing", test: testGuideAfterSwap},
	}
}

// errLostAnswer is the error of a database whose answer is lost.
var errLostAnswer = errors.New("the answer of the database is lost")

// lossyLive is the live store of a worker that loses answers of the database.
type lossyLive struct {
	restoreWorkerStore

	audit interface {
		AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
	}
	// finishes and checks count the calls that fail before they write.
	finishes atomic.Int32
	checks   atomic.Int32
	// swap says that a swap commits and gives an error. lost says that it did.
	swap atomic.Bool
	lost atomic.Bool
}

func newLossyLive(t *testing.T, r *workerRig) *lossyLive {
	t.Helper()

	log, ok := r.st.(interface {
		AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error)
	})
	if !ok {
		t.Fatal("the store has no AppendServer")
	}

	return &lossyLive{
		restoreWorkerStore: r.st, audit: log, finishes: atomic.Int32{}, checks: atomic.Int32{}, swap: atomic.Bool{},
		lost: atomic.Bool{},
	}
}

// AppendServer appends e to the audit log of the store.
func (l *lossyLive) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	out, err := l.audit.AppendServer(ctx, e)
	if err != nil {
		return out, fmt.Errorf("append: %w", err)
	}

	return out, nil
}

// FinishRestore implements backup.RestoreOperations.
func (l *lossyLive) FinishRestore(
	ctx context.Context, f durable.StepFence, end backup.RestoreEnd,
) (backup.RestoreRecord, error) {
	if l.finishes.Add(-1) >= 0 {
		return backup.RestoreRecord{}, errLostAnswer
	}

	row, err := l.restoreWorkerStore.FinishRestore(ctx, f, end)
	if err != nil {
		return row, fmt.Errorf("finish: %w", err)
	}

	return row, nil
}

// CheckBinaryMinimum fails the check step while checks is above zero, so that
// the swap runs in the last try.
func (l *lossyLive) CheckBinaryMinimum(ctx context.Context) error {
	if l.checks.Add(-1) >= 0 {
		return errLostAnswer
	}

	if err := l.restoreWorkerStore.CheckBinaryMinimum(ctx); err != nil {
		return fmt.Errorf("check: %w", err)
	}

	return nil
}

// ApplyRestoreArea implements backup.RestoreStaging.
func (l *lossyLive) ApplyRestoreArea(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, d backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	out, err := l.restoreWorkerStore.ApplyRestoreArea(ctx, f, a, d)
	if err != nil {
		return out, fmt.Errorf("swap: %w", err)
	}

	if l.swap.Load() {
		l.lost.Store(true)

		return out, errLostAnswer
	}

	return out, nil
}

// noReadOps is a durable store whose Get fails after live lost the answer of a
// swap.
type noReadOps struct {
	*stepGate

	live *lossyLive
}

// Get implements durable.Store.
func (n noReadOps) Get(ctx context.Context, id durable.ID) (durable.Operation, error) {
	if n.live.lost.Load() {
		return durable.Operation{}, errLostAnswer
	}

	op, err := n.stepGate.Get(ctx, id)
	if err != nil {
		return op, fmt.Errorf("get: %w", err)
	}

	return op, nil
}

// mustSayRestored proves that row failed, that the data of the backup is live,
// that the text has start and the command that restores the backup next, and that
// no audit entry says that the live data did not change.
func (r *workerRig) mustSayRestored(t *testing.T, row backup.RestoreRecord, start string, next backup.ID) {
	t.Helper()

	if row.State != backup.RestoreFailed {
		t.Fatalf("restore = %q, want failed", row.State)
	}

	if r.hasLater(t) {
		t.Fatal("the live data is the one from before the restore, want the data of the backup")
	}

	command := backup.AfterSwapCommand + next.String() + " "
	if next == "" || !strings.HasPrefix(row.Error, start) || !strings.Contains(row.Error, command) {
		t.Errorf("restore error = %q, want the start %q and the command %q", row.Error, start, command)
	}

	of := "restore " + row.ID.String() + " of backup " + r.backupID.String()
	if n := r.restoreEntries(t, of+" failed before the swap"); n != 0 {
		t.Errorf("audit entries that say that the live data did not change = %d, want 0", n)
	}

	if n := r.restoreEntries(t, of+" failed "); n != 1 {
		t.Errorf("audit entries of the failure = %d, want 1", n)
	}
}

// testStopsAfterSwap stops each holder in the after-apply step until the
// operation ends failed with no end write.
//
// Removal test: remove the check of the swap record from EndedRestoreText.
func testStopsAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	const tries = 40

	r := newWorkerRig(t, newStore)
	first := r.service(
		t,
		workerService{owner: "instance-a", ops: nil, live: nil, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)
	id := r.start(t, first, false, false)

	for i := 0; i < tries && !r.opOf(t, id).State.Terminal(); i++ {
		gate := newStepGate(t, r, backup.RestoreStepAfterApply, gateNone)
		holder := r.service(t, workerService{
			owner: fmt.Sprintf("instance-%d", i), ops: gate, live: nil, maint: nil, blobs: nil, lockWait: 0,
			afterApply: func(ctx context.Context) error {
				gate.crash(ctx)

				return durable.ErrClaimLost
			},
		})

		if err := holder.RunOnce(t.Context()); err != nil && !errors.Is(err, durable.ErrClaimLost) {
			t.Logf("holder %d: %v", i, err)
		}
	}

	row := r.driveToEnd(t, first, id)
	r.mustSayRestored(t, row, "restore stopped with no end: "+backup.AfterSwapText+": ", row.PreBackupID)
}

// testLostEndAfterSwap fails the end write of a restore that failed after its
// swap one time.
//
// Removal test: remove the check of the swap record from EndedRestoreText.
func testLostEndAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	live := newLossyLive(t, r)
	live.finishes.Store(1)

	a := r.service(t, workerService{
		owner: "instance-a", ops: nil, live: live, maint: nil, blobs: nil, lockWait: 0,
		afterApply: func(context.Context) error { return errHookFailed },
	})

	row := r.driveToEnd(t, a, r.start(t, a, false, false))
	r.mustSayRestored(t, row, "restore stopped with no end: "+backup.AfterSwapText+": ", row.PreBackupID)
}

// lostSwap says what is lost next to the answer of the swap.
type lostSwap struct {
	// noRead says that the read of the operation after the swap fails too.
	noRead bool
}

// testLostSwapAnswer commits the swap of the last try and gives an error. With
// lost.noRead, the read of the operation after it fails too.
//
// Removal test: remove the read of the operation from readSwap, or give
// swapNotDone for a read that fails.
func testLostSwapAnswer(t *testing.T, newStore RestoreFactory, lost lostSwap) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	live := newLossyLive(t, r)
	live.checks.Store(durable.DefaultMaxAttempts - 1)
	live.swap.Store(true)

	want := backup.AfterSwapText

	var ops durable.Store
	if lost.noRead {
		ops, want = noReadOps{stepGate: newStepGate(t, r, "", gateNone), live: live}, backup.UnknownSwapText
	}

	a := r.service(
		t,
		workerService{owner: "instance-a", ops: ops, live: live, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	// The backup is good, so a restore of it again is the next step. When the
	// state is not known, only the backup from before the restore is right.
	row := r.driveToEnd(t, a, r.start(t, a, false, false))

	next := r.backupID
	if lost.noRead {
		next = row.PreBackupID
	}

	r.mustSayRestored(t, row, "restore failed: "+want+": ", next)
}

// lateLive gives an error at the swap and keeps the swap for later, as a
// connection does that is lost while the database still commits.
type lateLive struct {
	*lossyLive

	later func() error
}

// ApplyRestoreArea implements backup.RestoreStaging.
func (l *lateLive) ApplyRestoreArea(
	ctx context.Context, f durable.StepFence, a backup.StagingArea, d backup.SwapDecision,
) (backup.KeepAccessResult, error) {
	l.later = func() error {
		_, err := l.lossyLive.ApplyRestoreArea(ctx, f, a, d)

		return err
	}

	return backup.KeepAccessResult{ExpiredUpdateLeases: 0}, errLostAnswer
}

// lateOps is a durable store that reads the operation first, and then lets the
// swap of live commit.
type lateOps struct {
	*stepGate

	live *lateLive
}

// Get implements durable.Store.
func (o lateOps) Get(ctx context.Context, id durable.ID) (durable.Operation, error) {
	op, err := o.stepGate.Get(ctx, id)
	if err != nil {
		return op, fmt.Errorf("get: %w", err)
	}

	if later := o.live.later; later != nil {
		o.live.later = nil

		if err := later(); err != nil {
			return op, fmt.Errorf("late swap: %w", err)
		}
	}

	return op, nil
}

// testLateSwap commits the swap of the last try between the read of the
// operation and the write of the end.
//
// Removal test: remove refuseSwappedEnd from FinishRestore of the store, or the
// second call of finishFailed.
func testLateSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	live := &lateLive{lossyLive: newLossyLive(t, r), later: nil}
	live.checks.Store(durable.DefaultMaxAttempts - 1)

	ops := lateOps{stepGate: newStepGate(t, r, "", gateNone), live: live}
	a := r.service(
		t,
		workerService{owner: "instance-a", ops: ops, live: live, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	row := r.driveToEnd(t, a, r.start(t, a, false, false))
	r.mustSayRestored(t, row, "restore failed: "+backup.AfterSwapText+": ", r.backupID)
}

// testRefusedEnd ends a restore whose swap is recorded with a text that says
// that the live data did not change. The store refuses it and writes nothing.
//
// Removal test: remove refuseSwappedEnd from FinishRestore of the store.
func testRefusedEnd(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	s := newStore(t)
	ops, durableOps := restorePortsOf(t, s).ops, s.DurableOperationsPort()
	id := mustStartRestoreOp(t, ops)
	held := mustClaimRestoreOp(t, durableOps, "instance-a")
	recordSteps(t, durableOps, held, []string{backup.RestoreStepSwap})

	finish := held.Claim.Step(backup.RestoreStepFinish)
	end := backup.RestoreEnd{
		ID: id, State: backup.RestoreFailed, Error: "restore failed", EndedAt: now(), DevReport: nil,
		LeaveMaintenance: false, LiveUnchanged: true,
	}

	if _, err := ops.FinishRestore(t.Context(), finish, end); !errors.Is(err, backup.ErrRestoreLiveChanged) {
		t.Fatalf("end after the swap: error = %v, want ErrRestoreLiveChanged", err)
	}

	if row := mustGetRestore(t, s, id); row.State != backup.RestoreChecking || row.Error != "" {
		t.Fatalf("restore after the refused end = %q %q, want it unchanged", row.State, row.Error)
	}

	mustLackStep(t, durableOps, held.ID, backup.RestoreStepFinish)

	end.LiveUnchanged = false
	if _, err := ops.FinishRestore(t.Context(), finish, end); err != nil {
		t.Fatalf("end that does not say that the live data stayed: %v", err)
	}
}

// testLostEndOfCheck fails each end write of a check until its last try. A
// check records the swap step, but it changes no data.
//
// Removal test: remove the check of CheckOnly from readSwap.
func testLostEndOfCheck(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	live := newLossyLive(t, r)
	live.finishes.Store(durable.DefaultMaxAttempts)

	a := r.service(
		t,
		workerService{owner: "instance-a", ops: nil, live: live, maint: nil, blobs: nil, lockWait: 0, afterApply: nil},
	)

	row := r.driveToEnd(t, a, r.start(t, a, true, false))
	if row.State != backup.RestoreFailed || strings.Contains(row.Error, backup.AfterSwapText) {
		t.Errorf("check = %q %q, want failed with no word on a restored database", row.State, row.Error)
	}

	if !r.hasLater(t) {
		t.Error("the check changed the live data")
	}

	of := "restore " + row.ID.String() + " of backup " + r.backupID.String()
	if n := r.restoreEntries(t, of+" failed before the swap"); n != 1 {
		t.Errorf("audit entries of the failed check = %d, want 1", n)
	}
}

// testGuideAfterSwap does the steps of the guide after a restore that failed
// after its swap, with more missing live blobs than the bound allows and one
// changed object that has no good bytes.
func testGuideAfterSwap(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	r := newWorkerRig(t, newStore)
	small := r.backupID
	keys := r.addBlobs(t, 19)
	big := r.backupID

	// The data from before the failed restore names one of the blobs.
	r.backupID = small
	if row := r.restoreAgain(t); row.State != backup.RestoreSucceeded {
		t.Fatalf("restore of the first backup = %q %q, want succeeded", row.State, row.Error)
	}

	r.backupID = big

	// The changed one is the first key that only the big backup names.
	changed := slices.MinFunc(keys[1:], func(a, b blob.Key) int { return strings.Compare(a.String(), b.String()) })
	row := r.restoreAfterChange(t, func() {
		for _, key := range keys {
			r.deleteLive(t, key)
		}

		putBlob(t, r.target, mustBlobKey(t, "blobs/"+changed.String()), []byte("changed"))
	}, strconv.Quote("blobs/"+changed.String()))

	// The restore copies some blobs at the same time, so it can put good ones
	// back before it stops at the changed one. Without them, the number of the
	// missing blobs is always above the bound.
	for _, key := range keys {
		r.deleteLive(t, key)
	}

	r.mustCheckBoth(t, row, changed)

	// The restore stops at the bound, and the audit log leads to the full list.
	r.backupID = row.PreBackupID
	stopped := r.mustStopAt(t, backup.ErrLiveBlobsMissing)
	list := r.foundList(t, stopped.ID)

	if limit := backup.EffectiveMissingBlobLimit().Count; len(list) <= limit {
		t.Fatalf("the list names %d blobs, want more than the %d of the bound", len(list), limit)
	}

	if left := r.copyGood(t, list); !slices.Equal(left, []string{changed.String()}) {
		t.Fatalf("keys with no good bytes = %q, want only %q", left, changed)
	}

	// A wrong copy at a live key stops the restore, and its delete helps.
	putBlob(t, r.live.Store, changed, []byte("changed"))
	r.mustStopAt(t, backup.ErrLiveBlobsDamaged)
	r.deleteLive(t, changed)

	if last := r.restoreAgain(t); last.State != backup.RestoreSucceeded {
		t.Fatalf("restore after the steps = %q %q, want succeeded", last.State, last.Error)
	}
}

// mustCheckBoth checks the two backups of the failed restore row: the restored
// one names the object changed, and the one from before the restore is good.
func (r *workerRig) mustCheckBoth(t *testing.T, row backup.RestoreRecord, changed blob.Key) {
	t.Helper()

	err := r.backups.Check(t.Context(), row.BackupID)
	if !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(fmt.Sprint(err), changed.String()) {
		t.Fatalf("check of the restored backup = %v, want the changed object", err)
	}

	if err = r.backups.Check(t.Context(), row.PreBackupID); err != nil {
		t.Fatalf("check of the backup from before the restore: %v", err)
	}
}

// copyGood copies each object of list from the backup target to its live key
// when its bytes match the size and the MD5 of the live record. It returns the
// keys that it left out.
func (r *workerRig) copyGood(t *testing.T, list []backup.DamagedBlob) []string {
	t.Helper()

	var left []string

	for _, entry := range list {
		data := readBlob(t, r.target, "blobs/"+entry.Key)
		sum := blob.NewMD5()
		_, _ = sum.Write(data)

		if entry.Sealed || int64(len(data)) != entry.Size || hex.EncodeToString(sum.Sum(nil)) != entry.MD5 {
			left = append(left, entry.Key)

			continue
		}

		putBlob(t, r.live.Store, mustBlobKey(t, entry.Key), data)
	}

	return left
}

// addBlobs makes n more item keys in the live store of the rig, takes the
// backup of the rig again, and returns the keys of all blobs.
func (r *workerRig) addBlobs(t *testing.T, n int) []blob.Key {
	t.Helper()

	source := &ItemKeyBackupRig{Store: r.st, Backups: nil, Restores: nil, Live: r.live.Store}

	ns, err := r.st.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatalf("get namespace acme: %v", err)
	}

	sealer, blobs := itemKeySealerOf(t, source, r.key)
	keys := make([]blob.Key, 0, n+1)
	keys = append(keys, r.seed.liveBlob)

	for i := range n {
		ref := mustItemRef(t, r.seed.liveRef.Scope, fmt.Sprintf("pln-more%d", i))
		keys = append(keys, itemKeyBlobKey(t, blobs, ns.ID, newItemKeyIn(t, source, sealer, ns, ref)))
	}

	r.backupID = backup.ID(ident.NewID("bkp-"))
	if _, err := r.backups.Run(t.Context(), r.backupID); err != nil {
		t.Fatalf("run backup %s: %v", r.backupID, err)
	}

	return keys
}

// mustStopAt restores the backup of the rig and proves that the restore stopped
// before its swap with the text of want.
func (r *workerRig) mustStopAt(t *testing.T, want error) backup.RestoreRecord {
	t.Helper()

	row := r.restoreAgain(t)
	if row.State != backup.RestoreFailed || !strings.Contains(row.Error, want.Error()) ||
		strings.Contains(row.Error, backup.AfterSwapText) {
		t.Fatalf("restore = %q %q, want failed before the swap with %q", row.State, row.Error, want)
	}

	return row
}

// foundList reads the full list of the missing and damaged live blobs of the
// stopped restore id: the audit log names the backup, and its manifest in the
// target holds the list.
func (r *workerRig) foundList(t *testing.T, id backup.RestoreID) []backup.DamagedBlob {
	t.Helper()

	listing, err := r.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	for i := range listing.Entries {
		before, counts, found := strings.Cut(listing.Entries[i].Object, " before restore "+id.String()+" found ")
		if !found {
			continue
		}

		named := *r
		named.backupID = backup.ID(strings.TrimPrefix(before, "backup "))

		var manifest backup.Manifest
		if err := json.Unmarshal(readBlob(t, r.target, named.manifestKey(t).String()), &manifest); err != nil {
			t.Fatalf("decode the manifest: %v", err)
		}

		if want := strconv.Itoa(len(manifest.Damaged)) + " missing and 0 damaged "; !strings.HasPrefix(counts, want) {
			t.Fatalf("the audit entry counts %q, want %q as in the list", counts, want)
		}

		return manifest.Damaged
	}

	t.Fatalf("no audit entry names the backup before restore %s", id)

	return nil
}
