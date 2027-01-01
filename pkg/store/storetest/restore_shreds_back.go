package storetest

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// shredPlanJob is the job of the plan of a shredWorld.
const shredPlanJob job.ID = "job-shred-2"

// shredExport is one portable backup that a case restores more than once.
type shredExport struct {
	sink  *portableSink
	sum   backup.Summary
	files []backup.PortableFile
}

func exportShreds(t *testing.T, s RestoreShredStore) shredExport {
	t.Helper()

	sink, sum, files := exportPortable(t, s)

	return shredExport{sink: sink, sum: sum, files: files}
}

func (e shredExport) restore(t *testing.T, s RestoreShredStore, kind RestoreKind) {
	t.Helper()

	if _, err := s.StagePortable(t.Context(), e.sink.read, backup.WantOf(e.sum), e.files, StageAs(t, s)); err != nil {
		t.Fatalf("stage portable backup: %v", err)
	}

	ApplyStagedAs(t, s, kind)
}

// shredWorld is the content of the cases that restore more than once: a stack,
// a workspace, a log version and a plan. Two stores that restored one export
// hold the same content with the same IDs.
type shredWorld struct {
	units []shredUnit
	items []history.ItemRef
}

func seedShredWorld(t *testing.T, s RestoreShredStore) shredWorld {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	seedBackupRecord(t, s)
	s.SeedJob(t, ns.Name, shredJob, []job.LogRef{shredLog(shredLogOld, ""), shredLog(shredLogNew, shredLogOld)})

	at := now()
	s.SeedPlan(t, ns.Name, shredPlanJob, job.StateSucceeded, job.PlanRef{
		ID: shredPlan, ItemKey: secret.NewItemKeyID(), StateVersion: "sv-1", Parts: []job.PlanPart{{
			Kind: job.OutputPlanDisplay, Size: 1, SHA256: strings.Repeat("a1", 32), Secret: false, StoredSize: 2,
			StoredMD5: "00000000000000000000000000000000",
		}},
		CreatedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
	})

	unit := shredItemUnit(ns.Name)

	return shredWorld{
		units: []shredUnit{newShredStack(t, s, ns, "u"), newShredWorkspace(t, s, ns, "u")},
		items: []history.ItemRef{job.LogItem(unit, shredLogOld), job.PlanItem(unit, shredPlan)},
	}
}

// in returns the world of w in the store s, which holds the same IDs.
func (w shredWorld) in(t *testing.T, s RestoreShredStore) shredWorld {
	t.Helper()

	ns := mustGetNamespace(t, s, "acme")
	st := stack.Ref{Namespace: ns.Name, Project: "web", Stack: "u"}
	ws := workspace.Ref{Namespace: ns.Name, Name: "u"}

	return shredWorld{
		units: []shredUnit{
			stackShredUnit(t, s, st, stack.ID(w.units[0].unit.ID), ns.Fence()),
			workspaceShredUnit(t, s, ws, workspace.ID(w.units[1].unit.ID), ns),
		},
		items: w.items,
	}
}

// remove purges each unit and redacts each item, with the present fence.
func (w shredWorld) remove(t *testing.T, s RestoreShredStore) {
	t.Helper()

	ns := mustGetNamespace(t, s, "acme")

	for _, u := range w.units {
		mustDo(t, "delete "+u.unit.ID, u.removeAs(ns.Fence()))
		mustDo(t, "purge "+u.unit.ID, u.purge(ns.Fence()))
	}

	for _, item := range w.items {
		redactForShred(t, s, ns, item)
	}
}

// stopped returns the ID of the record of each unit and item, and wants that
// no record has a shred target.
func (w shredWorld) stopped(t *testing.T, s RestoreShredStore) []string {
	t.Helper()

	ids, acting := w.records(t, s)
	if acting != 0 {
		t.Errorf("%d of the records %q have targets, want none", acting, ids)
	}

	return ids
}

// acting returns the ID of the record of each unit and item, and wants that
// each record has a shred target.
func (w shredWorld) acting(t *testing.T, s RestoreShredStore) []string {
	t.Helper()

	ids, acting := w.records(t, s)
	if acting != len(ids) {
		t.Errorf("%d of the records %q have targets, want all", acting, ids)
	}

	return ids
}

// records returns the ID of the record of each unit and item, and the count of
// the records with a shred target.
func (w shredWorld) records(t *testing.T, s RestoreShredStore) ([]string, int) {
	t.Helper()

	ids := make([]string, 0, len(w.units)+len(w.items))
	acting := 0

	for _, u := range w.units {
		tomb, err := s.TombstoneOf(t.Context(), u.unit)
		mustDo(t, "read the tombstone of "+u.unit.ID, err)

		ids = append(ids, string(tomb.ID))
		acting += min(len(tomb.Targets), 1)
	}

	for _, item := range w.items {
		red, err := s.RedactionOf(t.Context(), item)
		mustDo(t, "read the redaction of "+item.Item, err)

		ids = append(ids, string(red.ID))
		acting += min(len(red.Targets), 1)
	}

	return ids, acting
}

// checkReadable wants that each unit and each item is there, and that nothing
// deletes the blobs of a unit.
func (w shredWorld) checkReadable(t *testing.T, s RestoreShredStore) {
	t.Helper()

	for _, u := range w.units {
		if err := u.missing(); err != nil {
			t.Errorf("read of %s = %v, want the unit", u.unit.ID, err)
		}

		if n := len(blobPurgesOf(t, s, u.unit.Tool, u.unit.ID)); n != 0 {
			t.Errorf("blob purges of %s = %d, want none", u.unit.ID, n)
		}
	}

	for _, item := range w.items {
		if _, err := shredItemKey(t, s, item); err != nil {
			t.Errorf("item key of %s = %v, want a key that works", item.Item, err)
		}
	}

	j := s.Job(t, shredJob)
	if v := job.LogVersionOf(&j, shredLogOld); v == nil || !v.RedactedAt.IsZero() {
		t.Errorf("log version = %+v, want no redaction time", v)
	}

	if row := s.PlanRecord(t, "acme", shredPlan); !row.RedactedAt.IsZero() {
		t.Errorf("redaction time of the plan = %v, want none", row.RedactedAt)
	}
}

// checkRemoved wants that nobody can read a unit or an item.
func (w shredWorld) checkRemoved(t *testing.T, s RestoreShredStore) {
	t.Helper()

	fence := mustGetNamespace(t, s, "acme").Fence()
	for _, u := range w.units {
		checkUnitPurged(t, s, u, fence)
	}

	for _, item := range w.items {
		if _, err := shredItemKey(t, s, item); !errors.Is(err, secret.ErrShredded) {
			t.Errorf("item key of %s = %v, want ErrShredded", item.Item, err)
		}
	}
}

// stopEntries returns the entries that name each record as stopped.
func stopEntries(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, backup.ActionShredStopped+" "+id)
	}

	return out
}

// testRestoreForeignAndBack restores a backup of another installation that
// removed content which is live here, and then the backup from before that
// restore. The content must be readable again, also after the next restore. A
// real removal after that must work, and it must hold.
func testRestoreForeignAndBack(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		other, here := newStore(t), newStore(t)
		there := seedShredWorld(t, other)
		exportShreds(t, other).restore(t, here, kind)
		there.remove(t, other)

		foreign, own := exportShreds(t, other), exportShreds(t, here)
		w := there.in(t, here)

		foreign.restore(t, here, kind)

		stopped := w.stopped(t, here)
		checkShredEntries(t, here, stopEntries(stopped)...)
		w.checkStopNames(t, here)
		checkStopReason(t, here, "did not remove the content", len(stopped))
		w.checkSweepKeeps(t, here)

		own.restore(t, here, kind)
		w.checkReadable(t, here)
		w.stopped(t, here)
		// The audit log came back from the backup, so it has the entries of this
		// restore only.
		checkShredEntries(t, here, stopEntries(stopped)...)

		// The foreign backup does not get another chance on the way back.
		foreign.restore(t, here, kind)
		w.stopped(t, here)
		checkShredEntries(t, here, stopEntries(stopped)...)
		own.restore(t, here, kind)
		w.checkReadable(t, here)

		// A backup that holds the stopped records and the content restores. In a
		// new installation too, which names each of them.
		stoppedExport := exportShreds(t, here)
		stoppedExport.restore(t, here, kind)
		w.checkReadable(t, here)

		next := newStore(t)
		stoppedExport.restore(t, next, kind)
		w.in(t, next).checkReadable(t, next)
		// The backup brought the entries of the restore before it too.
		checkShredEntries(t, next, slices.Repeat(stopEntries(stopped), 2)...)
		// Neither restore compared these records with the content.
		checkStopReason(t, next, "has no shred target", 2*len(stopped))

		// A real removal takes the place of a stopped record.
		w.remove(t, here)

		if got := w.acting(t, here); slices.ContainsFunc(got, func(id string) bool {
			return slices.Contains(stopped, id)
		}) {
			t.Errorf("records of the real removal = %q, want none of %q", got, stopped)
		}

		own.restore(t, here, kind)
		w.checkRemoved(t, here)

		checkSweepDeletes := func(s RestoreShredStore) {
			if left := w.sweepUnits(t, s); len(left) != 0 {
				t.Errorf("units with blobs after the sweep = %v, want none", left)
			}
		}

		// The blob purge of a real purge comes along to a new installation.
		removed, fresh := exportShreds(t, here), newStore(t)
		removed.restore(t, fresh, kind)
		checkSweepDeletes(fresh)
		checkSweepDeletes(here)
	})
}

// checkStopNames wants that the entries of the stopped records name each unit
// and each item.
func (w shredWorld) checkStopNames(t *testing.T, s RestoreShredStore) {
	t.Helper()

	entries, err := s.AuditEntries(t.Context(), audit.ServerScope)
	mustDo(t, "read the audit log of the server", err)

	names := make([]string, 0, len(w.units)+len(w.items))
	for _, u := range w.units {
		names = append(names, " of "+u.unit.Tool+" unit "+u.unit.ID+" of namespace acme")
	}

	for _, item := range w.items {
		names = append(names, " of "+string(item.Kind)+" "+item.Item+" of "+item.Unit.Tool+" unit "+item.Unit.ID+
			" of namespace acme")
	}

	for _, name := range names {
		if !slices.ContainsFunc(entries, func(e audit.Entry) bool {
			return e.Action == backup.ActionShredStopped && strings.HasSuffix(e.Object, name)
		}) {
			t.Errorf("no entry %s ends with %q", backup.ActionShredStopped, name)
		}
	}
}

// checkStopReason wants that count entries of the stopped records have reason.
func checkStopReason(t *testing.T, s RestoreShredStore, reason string, count int) {
	t.Helper()

	entries, err := s.AuditEntries(t.Context(), audit.ServerScope)
	mustDo(t, "read the audit log of the server", err)

	got := 0

	for i := range entries {
		if entries[i].Action == backup.ActionShredStopped && strings.Contains(entries[i].Reason, reason) {
			got++
		}
	}

	if got != count {
		t.Errorf("entries with the reason %q = %d, want %d", reason, got, count)
	}
}

// sweptBlobs is the tool of a retention sweep. It holds the units with blobs.
type sweptBlobs struct{ units map[string]bool }

// PurgeExpired implements inventory.SweepTool.
func (sweptBlobs) PurgeExpired(context.Context, namespace.Name, string, time.Time, audit.Entry) error {
	return nil
}

// DeletePurgedBlobs implements inventory.SweepTool.
func (b sweptBlobs) DeletePurgedBlobs(_ context.Context, _ namespace.ID, unitID string) error {
	delete(b.units, unitID)

	return nil
}

// sweepUnits runs the retention sweep after the grace time of the blob purges,
// and returns the units of w that still have their blobs.
func (w shredWorld) sweepUnits(t *testing.T, s RestoreShredStore) map[string]bool {
	t.Helper()

	blobs := sweptBlobs{units: map[string]bool{}}
	tools := map[string]inventory.SweepTool{}

	for _, u := range w.units {
		blobs.units[u.unit.ID] = true
		tools[u.unit.Tool] = blobs
	}

	sweeper, err := inventory.NewSweeper(inventory.SweeperConfig{
		Expired: s, BlobPurges: s, Lock: s, Tools: tools, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return time.Now().Add(2 * inventory.BlobPurgeGrace) },
	})
	mustDo(t, "make the sweep", err)
	if sweeper == nil {
		t.Fatal("the inventory sweeper is nil")
	}

	result, err := sweeper.Sweep(t.Context(), lifecycleEntry(audit.ServerScope, "retention:sweep"))
	if err != nil || result.Failed != 0 {
		t.Errorf("sweep = %+v, %v, want no failure", result, err)
	}

	return blobs.units
}

// checkSweepKeeps wants that the retention sweep deletes no blob of a unit.
func (w shredWorld) checkSweepKeeps(t *testing.T, s RestoreShredStore) {
	t.Helper()

	if left := w.sweepUnits(t, s); len(left) != len(w.units) {
		t.Errorf("units with blobs after the sweep = %v, want all %d", left, len(w.units))
	}
}

// testRestoreForeignRedaction restores redactions of another installation. Each
// one names an item or an item key that this installation can read, not both.
// One of the two is enough to stop it.
func testRestoreForeignRedaction(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	for name, change := range map[string]string{
		"the same item with another key": "UPDATE item_keys SET id = 'x' || id",
		"the same key of another item":   "UPDATE item_keys SET item = 'x' || item",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
				t.Helper()

				other, here := newStore(t), newStore(t)
				w := seedShredWorld(t, other)
				exportShreds(t, other).restore(t, here, kind)
				w.remove(t, other)
				mustDo(t, "change the keys", here.ExecForTest(t.Context(), change))

				exportShreds(t, other).restore(t, here, kind)

				for _, item := range w.items {
					red, err := here.RedactionOf(t.Context(), item)
					if err != nil || len(red.Targets) != 0 {
						t.Errorf("redaction of %s = %+v, %v, want the record with no target", item.Item, red, err)
					}
				}
			})
		})
	}
}

// testRestoreRemovedTwice removes content and restores a backup that holds it
// and that has no record: an old backup of this installation, and the backup of
// another one. The content stays removed, also after a second restore.
func testRestoreRemovedTwice(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	t.Run("an old backup", func(t *testing.T) {
		t.Parallel()

		forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
			t.Helper()

			here := newStore(t)
			w := seedShredWorld(t, here)
			checkRemovedTwice(t, here, w, exportShreds(t, here), kind)
		})
	})

	t.Run("a backup of another installation", func(t *testing.T) {
		t.Parallel()

		forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
			t.Helper()

			other, here := newStore(t), newStore(t)
			there := seedShredWorld(t, other)
			source := exportShreds(t, other)
			source.restore(t, here, kind)
			checkRemovedTwice(t, here, there.in(t, here), source, kind)
		})
	})
}

// checkRemovedTwice removes w in s and restores source two times.
func checkRemovedTwice(t *testing.T, s RestoreShredStore, w shredWorld, source shredExport, kind RestoreKind) {
	t.Helper()

	w.remove(t, s)
	records := w.acting(t, s)

	for range 2 {
		source.restore(t, s, kind)
		w.checkRemoved(t, s)

		if got := w.acting(t, s); !slices.Equal(got, records) {
			t.Errorf("records after the restore = %q, want %q", got, records)
		}
	}
}

// testRestoreKeepsBlobPurges makes and purges units after the backup. The
// backup does not know them, so the restore must keep their blob purges.
func testRestoreKeepsBlobPurges(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		ns := newNamespace(t, s, "acme")

		var units []shredUnit

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			units = []shredUnit{newShredStack(t, s, ns, "late"), newShredWorkspace(t, s, ns, "late")}
			for _, u := range units {
				mustDo(t, "delete", u.remove())
				mustDo(t, "purge", u.purge(ns.Fence()))
			}
		})

		for _, u := range units {
			if n := len(blobPurgesOf(t, s, u.unit.Tool, u.unit.ID)); n != 1 {
				t.Errorf("blob purges of %s = %d, want 1: its blobs would stay for ever", u.unit.ID, n)
			}
		}

		checkShredEntries(t, s)
	})
}

// testRemovalStoresTargets proves that each writer of a record stores the shred
// targets in its transaction: when insertion of a target fails, nothing changes. A
// record without targets would not hold in a restore.
func testRemovalStoresTargets(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	s := newStore(t)
	w := seedShredWorld(t, s)
	ns := mustGetNamespace(t, s, "acme")

	for _, u := range w.units {
		mustDo(t, "delete "+u.unit.ID, u.removeAs(ns.Fence()))
	}

	renameTargetOrdinals(t, s, "", "hidden_")

	for i, err := range w.tryRemove(t, s, ns) {
		if err == nil {
			t.Errorf("removal %d with no ordinal for its targets = nil, want an error", i)
		}
	}

	if _, err := s.AppendTombstone(t.Context(), newShredTombstone(ns), nil, ns.Fence()); err == nil {
		t.Error("append of a tombstone with no ordinal for its targets = nil, want an error")
	}

	renameTargetOrdinals(t, s, "hidden_", "")

	for _, table := range []string{"tombstones", "redactions"} {
		if rows := dumpTable(t, s, table); len(rows) != 0 {
			t.Errorf("%s after the errors = %q, want none", table, rows)
		}
	}

	for _, item := range w.items {
		_, err := shredItemKey(t, s, item)
		mustDo(t, "read the item key of "+item.Item+" after the error", err)
	}

	for _, err := range w.tryRemove(t, s, ns) {
		mustDo(t, "remove the content", err)
	}

	w.acting(t, s)
}

// tryRemove purges each deleted unit, redacts each item, and returns the error
// of each call.
func (w shredWorld) tryRemove(t *testing.T, s RestoreShredStore, ns namespace.Namespace) []error {
	t.Helper()

	errs := make([]error, 0, len(w.units)+len(w.items))
	for _, u := range w.units {
		errs = append(errs, u.purge(ns.Fence()))
	}

	for _, item := range w.items {
		_, err := tryRedact(t, s, ns, item)
		errs = append(errs, err)
	}

	return errs
}

// Hide only the ordinal so that the check for earlier targets still runs
// and the insert of the record succeeds before the target insert fails.
func renameTargetOrdinals(t *testing.T, s RestoreShredStore, from, to string) {
	t.Helper()

	for _, table := range []string{"tombstone_targets", "redaction_targets"} {
		mustDo(t, "rename "+table,
			s.ExecForTest(t.Context(), "ALTER TABLE "+table+" RENAME COLUMN "+from+"ordinal TO "+to+"ordinal"))
	}
}
