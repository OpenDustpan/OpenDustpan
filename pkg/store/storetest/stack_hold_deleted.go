package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

type deletedStackAdapter interface {
	CommitDeletedStackForTest(
		ctx context.Context,
		in *changehold.Release,
		owner namespace.ID,
		deletedAt time.Time,
	) error
	HoldCommitFaultForTest(t *testing.T) func()
}

type deletedStackRelease struct {
	request changehold.Release
	owner   namespace.ID
	deleted time.Time
	store   deletedStackAdapter
	world   ChangeHoldWorld
	gone    stack.Stack
}

func (c *deletedStackRelease) commit(ctx context.Context) error {
	return c.store.CommitDeletedStackForTest(ctx, &c.request, c.owner, c.deleted)
}

func testDeletedStackHolds(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()
	for name, check := range map[string]func(*testing.T, *deletedStackRelease){
		"release and restore": checkDeletedStackRestore,
		"reused name":         checkReusedStack,
		"update and journal":  checkDeletedStackWriter,
		"running claim":       checkDeletedStackClaim,
	} {
		t.Run("deleted stack/"+name, func(t *testing.T) {
			t.Parallel()
			c := newDeletedStackRelease(t, newWorld(t))
			check(t, c)
		})
	}
}

func newDeletedStackRelease(t *testing.T, w ChangeHoldWorld) *deletedStackRelease {
	t.Helper()
	f := newFixture(t, w.Updates)
	return deletedStackWithGuard(t, w, f, stack.EmptyGuard())
}

func deletedStackWithGuard(t *testing.T, w ChangeHoldWorld, f fixture, guard stack.DeleteGuard) *deletedStackRelease {
	t.Helper()
	s, ok := w.Updates.(deletedStackAdapter)
	if !ok {
		t.Fatal("missing deleted stack adapter")
	}
	gone := deleteFixtureStackWith(t, f, guard)
	ns, err := w.Updates.GetNamespace(t.Context(), f.ref.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	d, err := w.Updates.GetDeletedUnit(t.Context(), ns.Name, stack.InventoryTool, gone.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	unit, err := identity.UnitObject(d.Tool, d.Namespace, d.Name)
	if err != nil {
		t.Fatal(err)
	}

	w.Exec(t, OpenHoldStatement(gone.ID.String()))
	w.Exec(t, "UPDATE change_holds SET namespace_id=(SELECT id FROM namespaces WHERE name='acme'),tool='pulumi'")
	var in changehold.Release
	in.Unit = unit.WithUnitID(gone.ID.String())
	in.Fence = ns.Fence()
	in.Principal.Kind, in.Principal.Subject = identity.KindPerson, "admin"
	in.By.Channel = audit.ChannelAPI
	in.Request = changehold.ReleaseRequest{Jobs: []string{lostJob}, Reason: releaseReason}

	return &deletedStackRelease{store: s, world: w, gone: gone, request: in, owner: ns.ID, deleted: d.DeletedAt}
}

func checkDeletedStackRestore(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	checkDeletedStackIdentity(t, c)
	ctx := t.Context()
	s := c.world.Updates
	fence := c.request.Fence
	restore := func() error {
		_, err := s.RestoreStack(ctx, c.gone.ID, "", fence, lifecycleEntry(fence.Namespace, "unit:restore"))
		return err
	}
	count := len(listReleaseEntries(t, c.world.Workspaces, fence.Namespace))
	disarm := c.store.HoldCommitFaultForTest(t)
	err := c.commit(ctx)
	disarm()
	if err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("missing audit failure: %v", err)
	}
	if len(listReleaseEntries(t, c.world.Workspaces, fence.Namespace)) != count {
		t.Fatal("audit changed on rollback")
	}
	if err = restore(); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("hold did not survive rollback: %v", err)
	}
	if err = c.commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err = c.commit(ctx); !errors.Is(err, changehold.ErrNone) {
		t.Fatalf("repeat release: %v", err)
	}
	checkDeletedStackAudit(t, c, count)
	if err = restore(); err != nil {
		t.Fatal(err)
	}
	if got := mustStackID(t, s, c.gone.Ref); got != c.gone.ID {
		t.Fatalf("restored ID: %v", got)
	}
	if err = c.commit(ctx); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("stale authorization after restore: %v", err)
	}
}

func checkDeletedStackAudit(t *testing.T, c *deletedStackRelease, count int) {
	t.Helper()
	entries := listReleaseEntries(t, c.world.Workspaces, c.request.Fence.Namespace)
	if len(entries) != count+1 || entries[0].ObjectID != c.gone.ID.String() || entries[0].Reason != releaseReason ||
		entries[0].Subject != "admin" || entries[0].Action != string(identity.ActionUnitWriteForced) {
		t.Fatalf("release audit: %+v", entries)
	}
}

func checkDeletedStackIdentity(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		change func(*deletedStackRelease)
		want   error
	}{
		{"stale fence", func(x *deletedStackRelease) { x.request.Fence.FailoverVersion++ }, namespace.ErrFenced},
		{"other owner", func(x *deletedStackRelease) { x.owner = namespace.NewID() }, stack.ErrNotFound},
		{"other id", func(x *deletedStackRelease) { x.request.Unit = x.request.Unit.WithUnitID("stk-other") }, stack.ErrNotFound},
		{"other deletion", func(x *deletedStackRelease) { x.deleted = x.deleted.Add(time.Second) }, stack.ErrNotFound},
		{"other job", func(x *deletedStackRelease) { x.request.Request.Jobs = []string{"job-other"} }, changehold.ErrChanged},
		{"missing actor", func(x *deletedStackRelease) { x.request.Principal.Subject = "" }, identity.ErrUnauthenticated},
	} {
		x := *c
		tc.change(&x)
		if err := x.commit(t.Context()); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
	c.world.Exec(t, "UPDATE change_holds SET tool='opentofu'")
	if err := c.commit(t.Context()); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("foreign holds: %v", err)
	}
	c.world.Exec(t, "UPDATE change_holds SET tool='pulumi'")
}

func checkReusedStack(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	ref := c.gone.Ref
	other := newStack(ref.Namespace, ref.Project.String(), ref.Stack.String())
	if err := c.world.Updates.CreateStack(t.Context(), other, c.request.Fence); err != nil {
		t.Fatal(err)
	}
	if err := c.commit(t.Context()); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("reused name: %v", err)
	}
	if got := mustStackID(t, c.world.Updates, ref); got != other.ID {
		t.Fatalf("replacement ID: %s", got)
	}
}

func checkDeletedStackClaim(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	c.world.Exec(t, liveHoldStatements(c.gone.ID.String(), lostJob, c.world.EmptyBytes, 2)[0])
	if err := c.commit(t.Context()); !errors.Is(err, changehold.ErrInUse) {
		t.Fatalf("new operation claim: %v", err)
	}
}

func checkDeletedStackWriter(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	c.world.Exec(t, fmt.Sprintf(`INSERT INTO updates(stack_id,id,kind,dry_run,status,version,revision,
 lease_digest,lease_expires_at_ms,created_at_ms,started_at_ms,ended_at_ms)
 SELECT id,'up-1','update',false,'running',1,2,%s,9999999999999,1,2,0 FROM stacks`, c.world.EmptyBytes))
	if err := c.commit(t.Context()); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("unexpected writer: %v", err)
	}
	c.world.Exec(t, "UPDATE updates SET status='failed',ended_at_ms=3,lease_expires_at_ms=0")
	c.world.Exec(t, fmt.Sprintf(`INSERT INTO update_journal(stack_id,update_id,arrival,blob_key,sha256,md5,size,
 lowest_sequence,sequence_ids,operation_ids)
 SELECT id,'up-1',0,'journal',%s,%s,0,0,'[]','[]' FROM stacks`, c.world.EmptyBytes, c.world.EmptyBytes))
	if err := c.commit(t.Context()); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("journal batch: %v", err)
	}
}

func checkHistoricalStackRelease(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()
	w := restoredStackWorld(t, src)
	f := newFixture(t, w.Updates)
	first := finishWithDeployment(t, f, "u1", resourcedDeployment)
	f.end(t, f.run(t, f.ref, "failed", mutating()), stack.StatusFailed)
	f.end(t, f.run(t, f.ref, "canceled", mutating()), stack.StatusCanceled)
	latest := finishWithDeployment(t, f, "u2", emptyDeployment)
	want, err := f.s.LatestCheckpoint(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := f.s.CheckpointByVersion(t.Context(), f.ref, first.Version)
	if err != nil {
		t.Fatal(err)
	}
	c := deletedStackWithGuard(t, w, f, countedGuard(latest, emptyDeployment))
	restoreHistoricalStack(t, src, dst, c)
	f.s = c.world.Updates
	checkInvalidHistoricalWriters(t, c)
	checkHistoricalClaim(t, c)
	checkDeletedStackRestore(t, c)
	assertCheckpoint(t, f, f.ref, want)
	assertCheckpointVersion(t, f, f.ref, first.Version, prior)
}

func checkInvalidHistoricalWriters(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	// Put the damaged writer behind the first 128 IDs. A history API that
	// only returns mutating updates, or only reads one page, is insufficient.
	c.world.Exec(t, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<128)
 INSERT INTO updates(stack_id,id,kind,dry_run,status,version,revision,
 lease_digest,lease_expires_at_ms,created_at_ms,started_at_ms,ended_at_ms)
 SELECT stack_id,'preview-'||CAST(n.i AS TEXT),'preview',true,status,0,revision,
 lease_digest,0,created_at_ms,started_at_ms,ended_at_ms FROM updates CROSS JOIN n WHERE id='u1'`)
	for _, tc := range []struct{ damage, repair string }{
		{"status='other'", "status='succeeded'"},
		{"status='not started'", "status='succeeded'"},
		{"kind='other'", "kind='update'"},
		{"lease_expires_at_ms=1", "lease_expires_at_ms=0"},
		{"ended_at_ms=0", fmt.Sprintf("ended_at_ms=%d", now().Add(time.Minute).UnixMilli())},
		{"journal_version=1", "journal_version=0"},
		{"job_claim=7", "job_claim=0"},
	} {
		c.world.Exec(t, "UPDATE updates SET "+tc.damage+" WHERE id='u1'")
		if err := c.commit(t.Context()); !errors.Is(err, stack.ErrNotFound) {
			t.Fatalf("writer %s: %v", tc.damage, err)
		}
		c.world.Exec(t, "UPDATE updates SET "+tc.repair+" WHERE id='u1'")
	}
}

func restoredStackWorld(t *testing.T, x ChangeHoldRestoreWorld) ChangeHoldWorld {
	t.Helper()
	var w ChangeHoldWorld
	s, ok := x.Workspaces.(UpdatesStore)
	if !ok {
		t.Fatal("missing updates adapter")
	}
	w.Workspaces, w.Updates, w.Exec = x.Workspaces, s, x.Exec
	return w
}

func restoreHistoricalStack(t *testing.T, src, dst ChangeHoldRestoreWorld, c *deletedStackRelease) {
	t.Helper()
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
	c.world = restoredStackWorld(t, dst)
	s, ok := c.world.Updates.(deletedStackAdapter)
	if !ok {
		t.Fatal("missing deleted stack adapter")
	}
	c.store = s
	ns, err := c.world.Updates.GetNamespace(t.Context(), c.gone.Ref.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	c.request.Fence = ns.Fence()
}

func checkHistoricalClaim(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	c.world.Exec(t, `UPDATE updates SET job_id='job-old',job_operation='op-old',job_claim=3,job_fence=1 WHERE id='u1'`)
	c.world.Exec(t, `INSERT INTO durable_operations (id,start_key,kind,input,version,state,attempt,last_error,
 claim_owner,claim_token,claim_expires_at_ms,cancel_requested,not_before_ms,created_at_ms,updated_at_ms)
 SELECT 'op-old','op-old','job',lease_digest,1,'running',1,'','runner',3,9999999999999,false,1,1,1
 FROM updates WHERE id='u1'`)
	if err := c.commit(t.Context()); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("historical job still claimed: %v", err)
	}
	c.world.Exec(
		t,
		`UPDATE durable_operations SET state='succeeded',claim_owner=NULL,claim_expires_at_ms=NULL WHERE id='op-old'`,
	)
}

// A terminal update can have negotiated journaling but sent no batches.
// A built journal instead leaves a checkpoint and a close marker.
func checkDeletedJournals(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()
	w := restoredStackWorld(t, src)
	f := newFixture(t, w.Updates)
	f.end(t, f.runJournaled(t, f.ref, "empty"), stack.StatusCanceled)
	u := f.create(t, f.ref, "built", mutating())
	u.JournalVersion = 2
	u = f.start(t, u)
	row := journalRow(t, f.s, u, 1, 1)
	if _, err := f.s.PutJournalRow(t.Context(), row, f.fence); err != nil {
		t.Fatal(err)
	}
	cp := f.checkpoint(t, u, 0, emptyDeployment)
	keys, err := f.s.PutBuiltCheckpoint(t.Context(), cp, f.fence)
	if err != nil || len(keys) != 1 || keys[0] != row.BlobKey {
		t.Fatalf("close journal: keys %v, error %v", keys, err)
	}
	f.end(t, u, stack.StatusSucceeded)
	want, err := f.s.LatestCheckpoint(t.Context(), f.ref)
	if err != nil {
		t.Fatal(err)
	}
	c := deletedStackWithGuard(t, w, f, countedGuard(u, emptyDeployment))
	restoreHistoricalStack(t, src, dst, c)
	checkDamagedJournals(t, c)
	checkDeletedStackRestore(t, c)
	f.s = c.world.Updates
	assertCheckpoint(t, f, f.ref, want)
}

func checkDamagedJournals(t *testing.T, c *deletedStackRelease) {
	t.Helper()
	for _, tc := range []struct{ id, damage, repair string }{
		{"empty", "journal_records_changed=true", "journal_records_changed=false"},
		{"empty", "journal_closed=true", "journal_closed=false"},
		{"built", "journal_version=3", "journal_version=2"},
		{"built", "journal_closed=false", "journal_closed=true"},
	} {
		c.world.Exec(t, "UPDATE updates SET "+tc.damage+" WHERE id='"+tc.id+"'")
		if err := c.commit(t.Context()); !errors.Is(err, stack.ErrNotFound) {
			t.Fatalf("damaged journal %s: %v", tc.damage, err)
		}
		c.world.Exec(t, "UPDATE updates SET "+tc.repair+" WHERE id='"+tc.id+"'")
	}
	c.world.Exec(t, `INSERT INTO update_journal_refusals(stack_id,update_id,arrival,sequence_ids,status,reason)
 SELECT stack_id,id,1,'[1]',400,'incomplete' FROM updates WHERE id='empty'`)
	if err := c.commit(t.Context()); !errors.Is(err, stack.ErrNotFound) {
		t.Fatalf("journal refusal: %v", err)
	}
	c.world.Exec(t, "DELETE FROM update_journal_refusals WHERE update_id='empty'")
}
