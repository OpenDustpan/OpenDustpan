package storetest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// RestoreShredStore is what the cases of the removed content need: a store
// that restores, the fixture that seeds a job with a log and a plan, and the
// tombstones.
type RestoreShredStore interface {
	PortableRestoreStore
	TableDumper
	shredSweep
	job.RedactionStore
	secret.ItemKeyIndex
	shredSeeds
	shredRecords
}

// shredSweep is what the retention sweep needs.
type shredSweep interface {
	inventory.BlobPurges
	inventory.ExpiredDeleted
	inventory.SweepLocker
}

// shredSeeds is the fixture that seeds and reads a job, its logs and its plan.
type shredSeeds interface {
	SeedJob(t *testing.T, ns namespace.Name, id job.ID, versions []job.LogRef)
	SeedProxyLog(t *testing.T, ns namespace.Name, id job.ID, version job.LogRef)
	SeedPlan(t *testing.T, ns namespace.Name, id job.ID, state job.State, plan job.PlanRef)
	PlanRecord(t *testing.T, ns namespace.Name, id string) job.PlanRef
	Job(t *testing.T, id job.ID) job.Job
	ExecForTest(ctx context.Context, query string, args ...any) error
}

// shredRecords reads and writes the records of the removed content.
type shredRecords interface {
	AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
	AppendTombstone(
		ctx context.Context, t history.Tombstone, targets []string, fence namespace.Fence,
	) (history.Tombstone, error)
	TombstoneOf(ctx context.Context, unit history.Unit) (history.Tombstone, error)
	RedactionOf(ctx context.Context, item history.ItemRef) (history.Redaction, error)
}

// Each seed of the shred cases has the shape that the job suite uses.
var _ jobtest.RedactionStoreFixture = RestoreShredStore(nil)

// shredJob is the job of the cases.
const shredJob job.ID = "job-shred-1"

const (
	shredLogOld = "jlv-shred-1"
	shredLogNew = "jlv-shred-2"
	shredPlan   = "pln-shred-1"
	shredTarget = "dir:/var/backups"
	// foreignNamespace is the ID of a namespace that no store of a case holds.
	foreignNamespace = "ns-00000000000000000000"
)

// RunRestoreShreds proves that a restore of a backup from before a purge or a
// redaction does not bring the removed content back.
func RunRestoreShreds(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	for _, tc := range shredRestoreCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore)
		})
	}
}

// shredUnit is one unit of a tool that a case creates, deletes and purges.
type shredUnit struct {
	unit   history.Unit
	remove func() error
	// removeAs deletes the unit with the fence of a namespace.
	removeAs func(fence namespace.Fence) error
	// purge purges the unit with the fence of a namespace. A restore makes a new
	// fence.
	purge   func(fence namespace.Fence) error
	missing func() error
	gone    error
}

func newShredStack(t *testing.T, s RestoreShredStore, ns namespace.Namespace, name string) shredUnit {
	t.Helper()

	st := newStack(ns.Name, "web", name)
	mustDo(t, "create the stack", s.CreateStack(t.Context(), st, ns.Fence()))

	return stackShredUnit(t, s, st.Ref, st.ID, ns.Fence())
}

// stackShredUnit returns the stack id with the name ref in s.
func stackShredUnit(
	t *testing.T, s RestoreShredStore, ref stack.Ref, id stack.ID, fence namespace.Fence,
) shredUnit {
	t.Helper()

	remove := func(f namespace.Fence) error {
		return s.DeleteStack(t.Context(), ref, f, stack.EmptyGuard(),
			inventory.Deletion{Entry: deleteEntry(ref.Namespace), PurgeAfter: purgeAt()})
	}

	return shredUnit{
		unit:     history.Unit{Namespace: ref.Namespace, Tool: stack.InventoryTool, ID: id.String()},
		remove:   func() error { return remove(fence) },
		removeAs: remove,
		purge: func(fence namespace.Fence) error {
			return s.PurgeStack(t.Context(), id, fence, time.Time{}, lifecycleEntry(ref.Namespace, "unit:purge"))
		},
		missing: func() error {
			_, err := s.GetStack(t.Context(), ref)

			return err
		},
		gone: stack.ErrNotFound,
	}
}

// newShredWorkspace creates a locked workspace: the lock of the backup must not
// stop the purge.
func newShredWorkspace(t *testing.T, s RestoreShredStore, ns namespace.Namespace, name string) shredUnit {
	t.Helper()

	w := createTestWorkspace(t, s, ns, name)
	lockTestWorkspace(t, s, ns, w, "alice")

	return workspaceShredUnit(t, s, w.Ref, w.ID, ns)
}

// workspaceShredUnit returns the workspace id with the name ref in s.
func workspaceShredUnit(
	t *testing.T, s RestoreShredStore, ref workspace.Ref, id workspace.ID, ns namespace.Namespace,
) shredUnit {
	t.Helper()

	remove := func(f namespace.Fence) error {
		current := ns
		current.FailoverVersion = f.FailoverVersion
		unlockTestWorkspace(t, s, current, ref)

		checked, err := workspace.NewCheckedState(id, "", workspace.ResourcesNone)
		if err != nil {
			return err
		}

		return s.DeleteWorkspace(t.Context(), ref,
			workspace.DeleteGuard{State: checked, Mode: workspace.DeleteSafe}, f,
			inventory.Deletion{Entry: workspaceDeleteEntry(ref.Namespace), PurgeAfter: purgeAt()})
	}

	return shredUnit{
		unit:     history.Unit{Namespace: ref.Namespace, Tool: workspace.InventoryTool, ID: id.String()},
		remove:   func() error { return remove(ns.Fence()) },
		removeAs: remove,
		purge: func(fence namespace.Fence) error {
			return s.PurgeWorkspace(t.Context(), id, fence, time.Time{}, lifecycleEntry(ref.Namespace, "unit:purge"))
		},
		missing: func() error {
			_, err := s.GetWorkspace(t.Context(), ref)

			return err
		},
		gone: workspace.ErrNotFound,
	}
}

// addShredKey stores a data key of the unit, so that a purge has a child row.
func addShredKey(t *testing.T, s RestoreShredStore, ns namespace.Namespace, u history.Unit) secret.Scope {
	t.Helper()

	scope, err := secret.NewScope(ns.Name, u.ID)
	mustDo(t, "make the scope", err)

	_, err = s.CreateKey(t.Context(), secret.WrappedKey{
		CreatedAt: now(), Scope: scope, WrapperID: "kek-1", Ciphertext: []byte("wrapped-" + u.ID),
	}, ns.Fence())
	mustDo(t, "create the key", err)

	return scope
}

// checkShredEntries wants exactly the entries of removed content that want
// names, each as an action and an object ID.
func checkShredEntries(t *testing.T, s RestoreShredStore, want ...string) {
	t.Helper()

	entries, err := s.AuditEntries(t.Context(), audit.ServerScope)
	mustDo(t, "read the audit log of the server", err)

	var got []string

	actions := []string{backup.ActionPurgedAgain, backup.ActionRedactedAgain, backup.ActionShredStopped}
	for i := range entries {
		if slices.Contains(actions, entries[i].Action) {
			got = append(got, entries[i].Action+" "+entries[i].ObjectID)
		}
	}

	slices.Sort(got)
	slices.Sort(want)

	if !slices.Equal(got, want) {
		t.Errorf("audit entries of removed content = %q, want %q", got, want)
	}
}

// testPurgeStoresTombstone checks the record of a purge: the unit, the person,
// the hash of the audit entry, and one target for each name that a backup used.
func testPurgeStoresTombstone(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	s := newStore(t)
	ns := newNamespace(t, s, "acme")
	seedBackupRecord(t, s)
	seedBackupRecord(t, s)

	units := []shredUnit{newShredStack(t, s, ns, "gone"), newShredWorkspace(t, s, ns, "gone")}
	for i, u := range units {
		if _, err := s.TombstoneOf(t.Context(), u.unit); !errors.Is(err, history.ErrTombstoneNotFound) {
			t.Fatalf("tombstone before the purge = %v, want ErrTombstoneNotFound", err)
		}

		mustDo(t, "delete the unit", u.remove())
		mustDo(t, "purge the unit", u.purge(ns.Fence()))

		got, err := s.TombstoneOf(t.Context(), u.unit)
		mustDo(t, "read the tombstone", err)

		entries, err := s.AuditEntries(t.Context(), ns.Name)
		mustDo(t, "read the audit log", err)
		if entries == nil {
			t.Fatal("the audit entries of the namespace are nil")
		}

		at := slices.IndexFunc(entries, func(e audit.Entry) bool { return e.Hash == got.AuditHash })
		if at < 0 || entries[at].Action != "unit:purge" || entries[at].ObjectID != u.unit.ID {
			t.Errorf("unit %d: the tombstone names the audit hash %q, want the hash of the purge", i, got.AuditHash)
		}

		if got.By.Subject != "alice@example.com" || len(got.Prefixes) != 1 {
			t.Errorf("tombstone = %+v, want the person and one prefix", got)
		}

		if len(got.Targets) != 2 || got.Targets[0].Target != history.LiveTarget ||
			got.Targets[1].Target != shredTarget {
			t.Errorf("targets = %+v, want the live store and one row for %s", got.Targets, shredTarget)
		}
	}
}

// testTombstoneTwice checks that a unit keeps its first tombstone, and that a
// stale fence stores nothing.
func testTombstoneTwice(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	s := newStore(t)
	ns := newNamespace(t, s, "acme")
	first := newShredTombstone(ns)

	stale := ns.Fence()
	stale.FailoverVersion--

	if _, err := s.AppendTombstone(t.Context(), first, nil, stale); !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("append with a stale fence = %v, want ErrFenced", err)
	}

	stored, err := s.AppendTombstone(t.Context(), first, []string{shredTarget}, ns.Fence())
	mustDo(t, "append the tombstone", err)

	if len(stored.Targets) != 2 {
		t.Errorf("targets = %+v, want two", stored.Targets)
	}

	second := newShredTombstone(ns)

	got, err := s.AppendTombstone(t.Context(), second, nil, ns.Fence())
	if !errors.Is(err, history.ErrPurged) || got.ID != first.ID {
		t.Errorf("second append = %s, %v, want the first tombstone and ErrPurged", got.ID, err)
	}
}

func newShredTombstone(ns namespace.Namespace) history.Tombstone {
	return history.Tombstone{
		At: now(), Unit: history.Unit{Namespace: ns.Name, Tool: stack.InventoryTool, ID: "stk-shred"},
		ID: history.NewTombstoneID(), By: history.Actor{Subject: "ana", TokenID: "", JobID: ""},
		AuditHash: "", ItemKeys: nil, Prefixes: []string{"namespaces/x/pulumi/stk-shred/"}, Targets: nil,
	}
}

// testTombstoneHostile checks that no hostile value reaches a row.
func testTombstoneHostile(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	s := newStore(t)
	ns := newNamespace(t, s, "acme")
	valid := newShredTombstone(ns)

	cases := []struct {
		change  func(tomb *history.Tombstone)
		name    string
		targets []string
	}{
		{name: "an ID without the prefix", change: func(x *history.Tombstone) { x.ID = "red-1" }, targets: nil},
		{name: "no person", change: func(x *history.Tombstone) { x.By.Subject = "" }, targets: nil},
		{name: "no prefix", change: func(x *history.Tombstone) { x.Prefixes = nil }, targets: nil},
		{name: "a prefix that leaves the unit", change: func(x *history.Tombstone) {
			x.Prefixes = []string{"namespaces/x/../"}
		}, targets: nil},
		{name: "the live store as a backup target", change: func(*history.Tombstone) {}, targets: []string{"@live"}},
		{name: "a target twice", change: func(*history.Tombstone) {}, targets: []string{"dir:/a", "dir:/a"}},
		{name: "an empty target", change: func(*history.Tombstone) {}, targets: []string{""}},
	}
	for _, tc := range cases {
		bad := valid
		tc.change(&bad)

		if _, err := s.AppendTombstone(t.Context(), bad, tc.targets, ns.Fence()); err == nil {
			t.Errorf("%s: the store accepted the tombstone", tc.name)
		}
	}

	if _, err := s.TombstoneOf(t.Context(), valid.Unit); !errors.Is(err, history.ErrTombstoneNotFound) {
		t.Errorf("tombstone after the refusals = %v, want ErrTombstoneNotFound", err)
	}
}

// testRestorePurgesAgain purges units after the backup and restores it. The
// backup holds one unit of each tool as live and one as deleted.
func testRestorePurgesAgain(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		ns := newNamespace(t, s, "acme")
		live := []shredUnit{newShredStack(t, s, ns, "live"), newShredWorkspace(t, s, ns, "live")}
		deleted := []shredUnit{newShredStack(t, s, ns, "deleted"), newShredWorkspace(t, s, ns, "deleted")}
		kept := []shredUnit{newShredStack(t, s, ns, "kept"), newShredWorkspace(t, s, ns, "kept")}
		all := slices.Concat(live, deleted)

		scopes := make([]secret.Scope, 0, len(all))
		want := make([]string, 0, len(all))

		for _, u := range all {
			scopes = append(scopes, addShredKey(t, s, ns, u.unit))
			want = append(want, backup.ActionPurgedAgain+" "+u.unit.ID)
		}

		for _, u := range deleted {
			mustDo(t, "delete before the backup", u.remove())
		}

		var before map[string]history.Tombstone

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			for _, u := range live {
				mustDo(t, "delete after the backup", u.remove())
			}

			before = purgeAll(t, s, ns, all)
		})

		fence := mustGetNamespace(t, s, ns.Name).Fence()

		for i, u := range all {
			checkUnitPurged(t, s, u, fence)
			checkTombstoneKept(t, s, before[u.unit.ID])

			if _, err := s.GetKey(t.Context(), scopes[i]); !errors.Is(err, secret.ErrKeyNotFound) {
				t.Errorf("data key of %s after the restore = %v, want ErrKeyNotFound", u.unit.ID, err)
			}
		}

		for _, u := range kept {
			mustDo(t, "read a unit that nobody purged", u.missing())
		}

		checkShredEntries(t, s, want...)
	})
}

// purgeAll purges units and returns the tombstone of each one by its unit ID.
func purgeAll(
	t *testing.T, s RestoreShredStore, ns namespace.Namespace, units []shredUnit,
) map[string]history.Tombstone {
	t.Helper()

	out := make(map[string]history.Tombstone, len(units))

	for _, u := range units {
		mustDo(t, "purge", u.purge(ns.Fence()))

		tomb, err := s.TombstoneOf(t.Context(), u.unit)
		mustDo(t, "read the tombstone", err)

		out[u.unit.ID] = tomb
	}

	return out
}

// checkUnitPurged wants that the store holds u neither as live nor as deleted,
// and that it deletes the blobs that the restore copied back.
func checkUnitPurged(t *testing.T, s RestoreShredStore, u shredUnit, fence namespace.Fence) {
	t.Helper()

	if err := u.missing(); !errors.Is(err, u.gone) {
		t.Errorf("read of the purged unit %s after the restore = %v, want %v", u.unit.ID, err, u.gone)
	}

	if err := u.purge(fence); !errors.Is(err, u.gone) {
		t.Errorf("the unit %s is still deleted after the restore: purge = %v, want %v", u.unit.ID, err, u.gone)
	}

	if n := len(blobPurgesOf(t, s, u.unit.Tool, u.unit.ID)); n != 1 {
		t.Errorf("blob purges of %s = %d, want 1: the restore copied the blobs back", u.unit.ID, n)
	}
}

// checkTombstoneKept wants the tombstone from before the restore.
func checkTombstoneKept(t *testing.T, s RestoreShredStore, before history.Tombstone) {
	t.Helper()

	tomb, err := s.TombstoneOf(t.Context(), before.Unit)
	if err != nil || tomb.ID != before.ID || len(tomb.Targets) != len(before.Targets) {
		t.Errorf("tombstone after the restore = %+v, %v, want %+v", tomb, err, before)
	}
}

// shredLog returns a closed log version with a key of its own.
func shredLog(id, replaces string) job.LogRef {
	at := now()

	return job.LogRef{
		ID: id, ItemKey: secret.NewItemKeyID(), Version: 1, Chunks: 1, SHA256: "a1", Size: 1, CreatedAt: at,
		ClosedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		ReplacedBy: "", Matches: 0, Replaces: replaces,
	}
}

// shredItemUnit is the unit of the seeded jobs.
func shredItemUnit(ns namespace.Name) history.Unit {
	return history.Unit{Namespace: ns, Tool: workspace.InventoryTool, ID: "unt-store"}
}

func shredItemKey(t *testing.T, s RestoreShredStore, item history.ItemRef) (secret.ItemKey, error) {
	t.Helper()

	ref, err := item.KeyRef()
	mustDo(t, "make the key reference", err)

	return s.GetItemKey(t.Context(), ref)
}

// redactForShred redacts item and returns the record.
func redactForShred(
	t *testing.T, s RestoreShredStore, ns namespace.Namespace, item history.ItemRef,
) history.Redaction {
	t.Helper()

	r, err := tryRedact(t, s, ns, item)
	mustDo(t, "redact the item", err)

	return r
}

// tryRedact redacts item with the cause request and returns the record or the
// error of the store.
func tryRedact(
	t *testing.T, s RestoreShredStore, ns namespace.Namespace, item history.ItemRef,
) (history.Redaction, error) {
	t.Helper()

	return tryRedactCause(t, s, ns, item, history.CauseRequest)
}

// tryRedactCause redacts item with cause and returns the record or the error of
// the store.
func tryRedactCause(
	t *testing.T, s RestoreShredStore, ns namespace.Namespace, item history.ItemRef, cause history.Cause,
) (history.Redaction, error) {
	t.Helper()

	key, err := shredItemKey(t, s, item)
	mustDo(t, "read the item key", err)

	e := lifecycleEntry(ns.Name, "unit:redact")
	e.ObjectID = item.Unit.ID

	reason := "a secret"
	if cause == history.CauseRetention {
		reason = history.RetentionReason
	}

	return s.RedactItem(t.Context(), history.Redaction{
		At: now().Add(time.Hour), Item: item, ID: history.NewRedactionID(),
		By: history.Actor{Subject: e.Subject, TokenID: "", JobID: ""}, Reason: reason, Cause: cause,
		ItemKey: key.ID, AuditHash: "", Blobs: nil, Targets: nil, KeyBlobs: nil,
	}, []string{shredTarget}, e, ns.Fence())
}

// checkItemRedacted wants that nobody can read the item and that its record
// is the one from before the restore.
func checkItemRedacted(t *testing.T, s RestoreShredStore, r history.Redaction) {
	t.Helper()

	got, err := s.RedactionOf(t.Context(), r.Item)
	mustDo(t, "read the restored redaction", err)
	if got.ID != r.ID || got.AuditHash != r.AuditHash || got.Reason != r.Reason {
		t.Errorf("wrong redaction for %s after the restore: got %s, want %s", r.Item.Item, got.ID, r.ID)
	}

	if _, err := shredItemKey(t, s, r.Item); !errors.Is(err, secret.ErrShredded) {
		t.Errorf("item key of %s after the restore = %v, want ErrShredded", r.Item.Item, err)
	}
}

// testRestoreRedactsLogAgain redacts one of two old log versions after the
// backup and one before it, and restores the backup.
func testRestoreRedactsLogAgain(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		const newest = "jlv-shred-3"

		s := newStore(t)
		ns := newNamespace(t, s, "acme")
		s.SeedJob(t, ns.Name, shredJob, []job.LogRef{
			shredLog(shredLogOld, ""), shredLog(shredLogNew, shredLogOld), shredLog(newest, shredLogNew),
		})

		unit := shredItemUnit(ns.Name)
		early := redactForShred(t, s, ns, job.LogItem(unit, shredLogOld))

		var late history.Redaction

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			late = redactForShred(t, s, ns, job.LogItem(unit, shredLogNew))
		})

		checkItemRedacted(t, s, early)
		checkItemRedacted(t, s, late)

		j := s.Job(t, shredJob)
		if v := job.LogVersionOf(&j, shredLogNew); v == nil || !v.RedactedAt.Equal(late.At) {
			t.Errorf("log version after the restore = %+v, want the redaction time %v", v, late.At)
		}

		if _, err := shredItemKey(t, s, job.LogItem(unit, newest)); err != nil {
			t.Errorf("item key of the log that nobody redacted = %v", err)
		}

		// Only the redaction that the backup does not hold is applied again.
		checkShredEntries(t, s, backup.ActionRedactedAgain+" "+shredLogNew)
	})
}

// testRestoreRedactsReplacedLog redacts a log version that a clean copy
// replaced after the backup. The backup holds only the version with the
// secret, as the current one.
func testRestoreRedactsReplacedLog(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		ns := newNamespace(t, s, "acme")
		s.SeedJob(t, ns.Name, shredJob, []job.LogRef{shredLog(shredLogOld, "")})

		var r history.Redaction

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			next := shredLog(shredLogNew, shredLogOld)
			ref, err := job.LogItem(shredItemUnit(ns.Name), next.ID).KeyRef()
			mustDo(t, "make the key reference", err)

			mustDo(t, "replace the log", replaceShredLog(t, s, ns, next, ref))

			r = redactForShred(t, s, ns, job.LogItem(shredItemUnit(ns.Name), shredLogOld))
		})

		checkItemRedacted(t, s, r)
		checkShredEntries(t, s, backup.ActionRedactedAgain+" "+shredLogOld)
	})
}

// testRestoreRedactsProxyLogAgain redacts the proxy log of a phase after the
// backup and restores it. A proxy log has no step and no later version.
func testRestoreRedactsProxyLogAgain(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		ns := newNamespace(t, s, "acme")
		s.SeedProxyLog(t, ns.Name, shredJob, shredLog(shredLogOld, ""))

		var r history.Redaction

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			// The current version of a log, and a proxy log, is redacted at the
			// end of its retention period, not by a request.
			var err error
			r, err = tryRedactCause(t, s, ns, job.LogItem(shredItemUnit(ns.Name), shredLogOld), history.CauseRetention)
			mustDo(t, "redact the proxy log", err)
		})

		checkItemRedacted(t, s, r)

		j := s.Job(t, shredJob)
		if v := job.LogVersionOf(&j, shredLogOld); v == nil || !v.RedactedAt.Equal(r.At) {
			t.Errorf("proxy log after the restore = %+v, want the redaction time %v", v, r.At)
		}

		checkShredEntries(t, s, backup.ActionRedactedAgain+" "+shredLogOld)
	})
}

// testRestoreRedactsPlanAgain redacts a plan after the backup and restores it.
func testRestoreRedactsPlanAgain(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		ns := newNamespace(t, s, "acme")
		at := now()
		part := job.PlanPart{
			Kind: job.OutputPlanDisplay, Size: 1, SHA256: strings.Repeat("a1", 32), Secret: false, StoredSize: 2,
			StoredMD5: "00000000000000000000000000000000",
		}
		s.SeedPlan(t, ns.Name, shredJob, job.StateSucceeded, job.PlanRef{
			ID: shredPlan, ItemKey: secret.NewItemKeyID(), StateVersion: "sv-1", Parts: []job.PlanPart{part},
			CreatedAt: at, ExpiresAt: history.ExpiresAt(at, history.DefaultRetention), RedactedAt: time.Time{},
		})

		var r history.Redaction

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			r = redactForShred(t, s, ns, job.PlanItem(shredItemUnit(ns.Name), shredPlan))
		})

		checkItemRedacted(t, s, r)

		if row := s.PlanRecord(t, ns.Name, shredPlan); !row.RedactedAt.Equal(r.At) {
			t.Errorf("plan row after the restore = %v, want the redaction time %v", row.RedactedAt, r.At)
		}

		j := s.Job(t, shredJob)
		if p := j.Phases[0].Plan; p == nil || !p.RedactedAt.Equal(r.At) {
			t.Errorf("plan of the job after the restore = %+v, want the redaction time %v", p, r.At)
		}

		checkShredEntries(t, s, backup.ActionRedactedAgain+" "+shredPlan)
	})
}

// testRestoreKeepsShredProgress proves that the record before the swap wins
// over the same record of the backup: a done target of a backup stays done. The
// target of the live store is pending again, because the restore can copy blobs
// into that store.
func testRestoreKeepsShredProgress(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		ns := newNamespace(t, s, "acme")
		seedBackupRecord(t, s)
		s.SeedJob(t, ns.Name, shredJob, []job.LogRef{shredLog(shredLogOld, ""), shredLog(shredLogNew, shredLogOld)})

		red := redactForShred(t, s, ns, job.LogItem(shredItemUnit(ns.Name), shredLogOld))
		u := newShredStack(t, s, ns, "gone")
		mustDo(t, "delete the stack", u.remove())
		mustDo(t, "purge the stack", u.purge(ns.Fence()))

		tomb, err := s.TombstoneOf(t.Context(), u.unit)
		mustDo(t, "read the tombstone", err)

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() { finishShreds(t, s) })

		gotTomb, err := s.TombstoneOf(t.Context(), u.unit)
		mustDo(t, "read the tombstone", err)

		gotRed, err := s.RedactionOf(t.Context(), red.Item)
		mustDo(t, "read the redaction", err)

		if gotTomb.ID != tomb.ID || gotTomb.AuditHash != tomb.AuditHash || gotTomb.By != tomb.By ||
			gotRed.ID != red.ID || gotRed.AuditHash != red.AuditHash || gotRed.Reason != red.Reason {
			t.Errorf("records after the restore = %+v and %+v, want %+v and %+v", gotTomb, gotRed, tomb, red)
		}

		checkShredStates(t, gotTomb.Targets, history.ShredPending, history.ShredDone)
		checkShredStates(t, gotRed.Targets, history.ShredPending, history.ShredDone)
		checkShredEntries(t, s)
	})
}

// finishShreds sets each shred target done.
func finishShreds(t *testing.T, s RestoreShredStore) {
	t.Helper()

	mustDo(t, "finish the tombstone targets", s.ExecForTest(t.Context(),
		"UPDATE tombstone_targets SET state = 'done', done_at_ms = 5"))
	mustDo(t, "finish the redaction targets", s.ExecForTest(t.Context(),
		"UPDATE redaction_targets SET state = 'done', done_at_ms = 5, next_try_at_ms = 0, reason = '',"+
			" failures = 0, try_id = ''"))
}

// checkShredStates wants one target for each state, in order.
func checkShredStates(t *testing.T, targets []history.ShredTarget, want ...history.ShredState) {
	t.Helper()

	got := make([]history.ShredState, 0, len(targets))
	for i := range targets {
		got = append(got, targets[i].State)
	}

	if !slices.Equal(got, want) {
		t.Errorf("states of the targets %+v = %q, want %q", targets, got, want)
	}
}

// testRestoreStopsOnHostileShreds changes a record of the backup and restores
// it. The check before the swap must refuse it, name the record and leave the
// live data as it is.
func testRestoreStopsOnHostileShreds(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	const (
		tombPrefixes = "UPDATE tombstones SET prefixes = "
		redBlobs     = "UPDATE redactions SET blob_keys = "
	)

	// says is a part of the error text, for a value that more than one check
	// refuses.
	cases := []struct{ name, change, names, says string }{
		{
			name:   "the prefix of another unit",
			change: tombPrefixes + `REPLACE(prefixes, 'stk-', 'stk-x')`,
			names:  "tmb-", says: "",
		},
		{
			name:   "the prefix of another namespace",
			change: tombPrefixes + `REPLACE(prefixes, 'ns-', 'ns-x')`,
			names:  "tmb-", says: "",
		},
		{name: "every item key", change: tombPrefixes + `'["namespaces/"]'`, names: "tmb-", says: ""},
		{name: "a parent directory", change: tombPrefixes + `'["pulumi/../"]'`, names: "tmb-", says: ""},
		{
			name: "a unit that the backup holds",
			change: "UPDATE tombstones SET unit_id = (SELECT id FROM stacks)," +
				" prefixes = REPLACE(prefixes, unit_id, (SELECT id FROM stacks))",
			names: "tmb-", says: "",
		},
		{
			name:   "an owner of an unknown kind",
			change: "UPDATE tombstones SET owner_kind = 'other'",
			names:  "tmb-",
			says:   "",
		},
		{
			name:   "the item key of another unit",
			change: `UPDATE tombstones SET item_key_ids = (SELECT '["' || MIN(id) || '"]' FROM item_keys)`,
			names:  "tmb-", says: "",
		},
		{
			name:   "a blank actor in a tombstone",
			change: "UPDATE tombstones SET actor_subject = ' '",
			names:  "tmb-", says: "",
		},
		{
			name:   "a blank actor in a redaction",
			change: "UPDATE redactions SET actor_subject = ' '",
			names:  "rdx-", says: "",
		},
		{
			name:   "a reason that is empty in a redaction",
			change: "UPDATE redactions SET reason = ' '",
			names:  "rdx-",
			says:   "",
		},
		{
			name:   "the item key of another item",
			change: "UPDATE item_keys SET item = 'jlv-other' WHERE item = 'jlv-shred-1'",
			names:  "rdx-", says: "",
		},
		{
			name:   "an item key that still works",
			change: "UPDATE item_keys SET shredded_at_ms = 0 WHERE item = 'jlv-shred-1'",
			names:  "rdx-", says: "",
		},
		{
			name: "a target name with a line break", names: "tmb-", says: "",
			change: "UPDATE tombstone_targets SET ref = 'dir:/a\nb' WHERE kind = 'backup'",
		},
		{
			name: "a target name of a redaction that is too long", names: "rdx-", says: "",
			change: "UPDATE redaction_targets SET ref = '" + strings.Repeat("a", 513) + "' WHERE kind = 'backup'",
		},
		{
			name: "an error text that is too long", names: "tmb-", says: "last_error is longer than",
			change: "UPDATE tombstone_targets SET last_error = '" + strings.Repeat("a", 4097) + "'",
		},
		{
			name: "a list of prefixes that is too long", names: "tmb-", says: "prefixes is longer than",
			change: tombPrefixes + "'" + strings.Repeat("a", 1<<20+1) + "'",
		},
		{
			name: "a list of item keys that is too long", names: "tmb-", says: "item_key_ids is longer than",
			change: "UPDATE tombstones SET item_key_ids = '" + strings.Repeat("a", 1<<20+1) + "'",
		},
		{
			name: "a list of blob keys that is too long", names: "rdx-", says: "blob_keys is longer than",
			change: redBlobs + "'" + strings.Repeat("a", 32<<20+1) + "'",
		},
		{
			name:   "a long prefix in the error",
			change: tombPrefixes + `'["pulumi/` + strings.Repeat("a", 9000) + `/"]'`,
			names:  "tmb-",
			says:   "",
		},
		{
			name:   "the blob of a stack",
			change: redBlobs + `'["pulumi/stk-1/upd-1/checkpoint-1"]'`,
			names:  "rdx-",
			says:   "",
		},
		{
			name:   "the blob of another log",
			change: redBlobs + `'["job/job-shred-1/log/jlv-shred-2/00000000-a"]'`, names: "rdx-", says: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			src, dst := newStore(t), newStore(t)
			seedShredRecords(t, src)
			mustDo(t, "change the record", src.ExecForTest(t.Context(), tc.change))

			live := newNamespace(t, dst, "live")
			sink, sum, files := exportPortable(t, src)

			_, err := dst.StagePortable(t.Context(), sink.read, backup.WantOf(sum), files, StageAs(t, dst))
			if !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), `"`+tc.names) ||
				!strings.Contains(err.Error(), tc.says) {
				t.Errorf("stage = %v, want ErrCorrupt that names the record %s and says %q", err, tc.names, tc.says)
			}

			const longest = 1000
			if err != nil && len(err.Error()) > longest {
				t.Errorf("the error has %d bytes, want %d at most", len(err.Error()), longest)
			}

			if got := mustGetNamespace(t, dst, live.Name); got != live {
				t.Errorf("live namespace after the refusal = %+v, want %+v", got, live)
			}
		})
	}
}

// seedShredRecords stores one purged stack, one live stack, one redacted log
// version and its next version, and returns the purged unit and the redaction.
func seedShredRecords(t *testing.T, s RestoreShredStore) (shredUnit, history.Redaction) {
	t.Helper()

	ns := newNamespace(t, s, "acme")
	seedBackupRecord(t, s)
	s.SeedJob(t, ns.Name, shredJob, []job.LogRef{shredLog(shredLogOld, ""), shredLog(shredLogNew, shredLogOld)})

	red := redactForShred(t, s, ns, job.LogItem(shredItemUnit(ns.Name), shredLogOld))
	u := newShredStack(t, s, ns, "gone")
	mustDo(t, "delete the stack", u.remove())
	mustDo(t, "purge the stack", u.purge(ns.Fence()))
	newShredStack(t, s, ns, "live")

	return u, red
}

// testRestoreForeignRecords restores the records of another installation. A
// record that names content which the restored data holds, or a unit that the
// backup does not hold any more, keeps its targets, and the live one is
// pending. A record that names a namespace which the restored data does not hold
// keeps no target, so that nothing deletes a blob for it.
func testRestoreForeignRecords(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		src, dst := newStore(t), newStore(t)
		u, red := seedShredRecords(t, src)
		finishShreds(t, src)
		mustDo(t, "name the blob of the log", src.ExecForTest(t.Context(),
			`UPDATE redactions SET blob_keys = '["job/job-shred-1/log/jlv-shred-1/00000000-a"]'`))

		foreign := "tmb-foreign"
		mustDo(t, "add a record of an unknown namespace", src.ExecForTest(t.Context(),
			"INSERT INTO tombstones (id, namespace_id, namespace_name, owner_kind, tool, unit_id, actor_subject,"+
				" actor_token_id, actor_job_id, audit_hash, item_key_ids, prefixes, purged_at_ms)"+
				" SELECT 'tmb-foreign', '"+foreignNamespace+"', 'other', owner_kind, tool, unit_id, actor_subject, '', '', '', '[]',"+
				" REPLACE(prefixes, namespace_id, '"+foreignNamespace+"'), purged_at_ms FROM tombstones"))
		mustDo(t, "add its target", src.ExecForTest(t.Context(),
			"INSERT INTO tombstone_targets (tombstone_id, ordinal, kind, ref, state)"+
				" VALUES ('tmb-foreign', 0, 'live', '@live', 'pending')"))

		restoreKind(t, swapStores{src: src, dst: dst}, kind, func() {})

		tomb, err := dst.TombstoneOf(t.Context(), u.unit)
		mustDo(t, "read the tombstone", err)
		checkShredStates(t, tomb.Targets, history.ShredPending, history.ShredDone)

		got, err := dst.RedactionOf(t.Context(), red.Item)
		mustDo(t, "read the redaction", err)
		checkShredStates(t, got.Targets, history.ShredPending, history.ShredDone)

		rows := dumpTable(t, dst, "tombstone_targets")
		if slices.ContainsFunc(rows, func(row string) bool { return strings.Contains(row, foreign) }) {
			t.Errorf("targets after the restore = %q, want none of %s", rows, foreign)
		}

		rows = dumpTable(t, dst, "tombstones")
		if !slices.ContainsFunc(rows, func(row string) bool { return strings.Contains(row, foreign) }) {
			t.Errorf("tombstones after the restore = %q, want the record %s", rows, foreign)
		}

		checkShredEntries(t, dst, backup.ActionShredStopped+" "+foreign)
	})
}

// testRestoreKeepsUnitOfForeignTombstone restores a tombstone that names a unit
// which this installation holds and never purged. Its blobs must stay.
func testRestoreKeepsUnitOfForeignTombstone(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		s := newStore(t)
		ns := newNamespace(t, s, "acme")
		u := newShredStack(t, s, ns, "gone")

		// The backup holds the tombstone and not the stack. The data before the
		// restore holds the stack and no tombstone.
		mustDo(t, "delete the stack", u.remove())
		mustDo(t, "purge the stack", u.purge(ns.Fence()))

		tomb, err := s.TombstoneOf(t.Context(), u.unit)
		mustDo(t, "read the tombstone", err)

		restoreKind(t, swapStores{src: s, dst: s}, kind, func() {
			mustDo(t, "drop the targets", s.ExecForTest(t.Context(), "DELETE FROM tombstone_targets"))
			mustDo(t, "drop the tombstone", s.ExecForTest(t.Context(), "DELETE FROM tombstones"))

			st := newStack(ns.Name, "web", "gone")
			st.ID = stack.ID(u.unit.ID)
			mustDo(t, "create the stack", s.CreateStack(t.Context(), st, ns.Fence()))
		})

		got, err := s.TombstoneOf(t.Context(), u.unit)
		if err != nil || len(got.Targets) != 0 {
			t.Errorf("tombstone after the restore = %+v, %v, want the record with no target", got, err)
		}

		checkShredEntries(t, s, backup.ActionShredStopped+" "+string(tomb.ID))
	})
}

// testRestoreShredsElsewhere restores a backup into an installation that has
// no records. It keeps the records of the backup and removes nothing.
func testRestoreShredsElsewhere(t *testing.T, newStore func(t *testing.T) RestoreShredStore) {
	t.Helper()

	forEachRestoreKind(t, func(t *testing.T, kind RestoreKind) {
		t.Helper()

		src, dst := newStore(t), newStore(t)
		ns := newNamespace(t, src, "acme")
		gone := newShredStack(t, src, ns, "gone")
		late := newShredStack(t, src, ns, "late")

		mustDo(t, "delete the stack", gone.remove())
		mustDo(t, "purge the stack", gone.purge(ns.Fence()))

		restoreKind(t, swapStores{src: src, dst: dst}, kind, func() {
			mustDo(t, "delete a stack after the backup", late.remove())
			mustDo(t, "purge a stack after the backup", late.purge(ns.Fence()))
		})

		if _, err := dst.TombstoneOf(t.Context(), gone.unit); err != nil {
			t.Errorf("tombstone of the backup in the other installation = %v", err)
		}

		// The other installation cannot know of the later purge.
		if _, err := dst.TombstoneOf(t.Context(), late.unit); !errors.Is(err, history.ErrTombstoneNotFound) {
			t.Errorf("tombstone of the later purge = %v, want ErrTombstoneNotFound", err)
		}

		checkShredEntries(t, dst)
	})
}

// replaceShredLog reserves and commits the version next of the seeded job, as
// a repair with a clean copy does.
func replaceShredLog(
	t *testing.T, s RestoreShredStore, ns namespace.Namespace, next job.LogRef, ref secret.ItemRef,
) error {
	t.Helper()

	// The store checks the attempt deadline on its own clock.
	at := time.Now().UTC().Truncate(time.Millisecond)

	key, err := secret.NewPreparedItemKey(secret.ItemKey{
		CreatedAt: at, ShreddedAt: time.Time{}, Ref: ref, ID: next.ItemKey, WrapperID: "builtin-1",
		Blob: secret.ItemKeyBlobInfo{MD5: [16]byte{2}, Size: 1, Version: 1, Attempt: "abcdefghij0123456789"},
	}, at, at.Add(secret.ItemKeyAttemptDeadline))
	if err != nil {
		return err
	}

	_, err = s.ReserveLogVersion(t.Context(), job.LogVersionReserve{
		Namespace: ns.Name, Fence: ns.Fence(), Job: shredJob, From: next.Replaces, ID: next.ID, Key: key,
	})
	if err != nil {
		return err
	}

	_, err = s.CommitLogVersion(t.Context(), job.LogVersionCommit{
		Namespace: ns.Name, Fence: ns.Fence(), Job: shredJob, From: next.Replaces, Next: next,
		Chunks: []job.ChunkRow{{
			SHA256: "a1", Size: 1, Confirmed: true, BlobKey: "job/" + string(shredJob) + "/log/x",
		}},
		Stored: []blob.Digest{{Size: 1, MD5: [16]byte{1}}},
	})

	return err
}

func dumpTable(t *testing.T, s TableDumper, table string) []string {
	t.Helper()

	rows, err := s.DumpTable(t.Context(), table)
	mustDo(t, "read the table "+table, err)

	return rows
}

type shredRestoreCase struct {
	test func(t *testing.T, newStore func(t *testing.T) RestoreShredStore)
	name string
}

func shredRestoreCases() []shredRestoreCase {
	return []shredRestoreCase{
		{name: "a purge stores a tombstone with one row for each target", test: testPurgeStoresTombstone},
		{name: "a second tombstone of a unit is refused", test: testTombstoneTwice},
		{name: "a tombstone with a hostile value is refused", test: testTombstoneHostile},
		{name: "a restore purges a purged unit again", test: testRestorePurgesAgain},
		{name: "a restore redacts a redacted log version again", test: testRestoreRedactsLogAgain},
		{
			name: "a restore redacts a replaced log that the backup holds as current",
			test: testRestoreRedactsReplacedLog,
		},
		{name: "a restore redacts a redacted proxy log again", test: testRestoreRedactsProxyLogAgain},
		{name: "a restore redacts a redacted plan again", test: testRestoreRedactsPlanAgain},
		{name: "a restore keeps the progress of the shred targets", test: testRestoreKeepsShredProgress},
		{name: "a restore into another installation keeps the records of the backup", test: testRestoreShredsElsewhere},
		{name: "a hostile record stops the restore before the swap", test: testRestoreStopsOnHostileShreds},
		{name: "a record of content that is not there deletes nothing", test: testRestoreForeignRecords},
		{
			name: "a record of a unit that nobody purged here deletes nothing",
			test: testRestoreKeepsUnitOfForeignTombstone,
		},
		{name: "the way back from a foreign backup keeps the content", test: testRestoreForeignAndBack},
		{name: "a redaction of an item that is readable here is stopped", test: testRestoreForeignRedaction},
		{name: "content that was removed here stays removed after two restores", test: testRestoreRemovedTwice},
		{
			name: "a restore keeps the blob purge of a unit that only the live data knew",
			test: testRestoreKeepsBlobPurges,
		},
		{name: "a removal and its shred targets are one transaction", test: testRemovalStoresTargets},
	}
}
