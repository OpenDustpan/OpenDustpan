package servertest_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// restoreTempPrefix is the start of each temporary key that the copy of a
// restore writes in the live blob store.
const restoreTempPrefix = "restore-tmp/"

// copyGate is the live blob store of a cluster. It holds the first write of a
// temporary key of a restore until the context of the write ends, so a test
// stops the holder of a restore inside its copy.
type copyGate struct {
	blob.Store

	once    sync.Once
	entered chan struct{}
}

// Put holds the first write of a temporary key, then writes through.
func (g *copyGate) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	first := false

	if strings.HasPrefix(key.String(), restoreTempPrefix) {
		g.once.Do(func() { first = true })
	}

	if first {
		close(g.entered)
		<-ctx.Done()

		return fmt.Errorf("hold the copy: %w", ctx.Err())
	}

	return g.Store.Put(ctx, key, r)
}

// takeoverRig is a cluster with one api server and two workers. Its live blob
// store lacks one blob of the backup, and the workspace later is not in the
// backup.
type takeoverRig struct {
	c        *servertest.Cluster
	gate     *copyGate
	blobs    *blobfs.Store
	backupID string
}

// newTakeoverRig starts the cluster, takes the backup, and then changes the
// live data. Server 0 has no worker, so a test never kills the server that
// answers its requests.
func newTakeoverRig(t *testing.T) *takeoverRig {
	t.Helper()

	target, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	api, err := dustpan.ParseComponents("api")
	if err != nil {
		t.Fatal(err)
	}

	gate := &copyGate{Store: blobs, once: sync.Once{}, entered: make(chan struct{})}
	sets := []dustpan.Components{api, dustpan.AllComponents(), dustpan.AllComponents()}
	c := servertest.StartSplit(t, sets, dustpan.WithBackupTarget(target, "test"), dustpan.WithBlobStore(gate),
		dustpan.WithOperationLease(restartLease))

	if status, body := c.Do(t, 0, http.MethodPost, "/api/server/namespaces", `{"name":"acme"}`); status !=
		http.StatusCreated {
		t.Fatalf("create namespace: status %d, body %s", status, body)
	}

	for _, name := range []string{"w1", "w2"} {
		writeWorkspace(t, c, name)
	}

	id := startBackup(t, c, 0)
	if got := waitBackup(t, c, 0, id, restoreLimit); got.State != string(backup.StateSucceeded) {
		t.Fatalf("backup ended %q (%s), want succeeded", got.State, got.Error)
	}

	r := &takeoverRig{c: c, gate: gate, blobs: blobs, backupID: id}
	r.deleteStateBlob(t)
	writeWorkspace(t, c, "later")

	return r
}

// deleteStateBlob deletes one state blob of the live store, so that the copy
// of a restore has a blob to write.
func (r *takeoverRig) deleteStateBlob(t *testing.T) {
	t.Helper()

	page, err := r.blobs.ListPage(t.Context(), blob.PageRequest{Prefix: "namespaces/", After: "", Limit: 1000})
	if err != nil {
		t.Fatalf("list the live blobs: %v", err)
	}

	for _, obj := range page.Objects {
		if !strings.Contains(obj.Key.String(), "/tofu/") {
			continue
		}

		if err := r.blobs.Delete(t.Context(), obj.Key); err != nil {
			t.Fatalf("delete %s: %v", obj.Key, err)
		}

		return
	}

	t.Fatal("the live store holds no state blob")
}

// operation returns the only restore operation of the cluster.
func (r *takeoverRig) operation(t *testing.T) durable.Operation {
	t.Helper()

	ops, err := r.c.Operations(t, 0).
		List(t.Context(), durable.Filter{Kind: backup.RestoreOperationKind, States: nil, Limit: 0})
	if err != nil || len(ops) != 1 {
		t.Fatalf("restore operations = %d, err %v, want 1", len(ops), err)
	}

	return ops[0]
}

// killHolder kills the server that holds the claim of the restore, and proves
// that the restore stopped inside step: the step before it is recorded, and
// step is not. It returns the claim of the killed holder.
func (r *takeoverRig) killHolder(t *testing.T, step, before string) durable.Claim {
	t.Helper()

	held := r.operation(t)

	victim := -1

	for i := 1; i <= 2; i++ {
		if held.Claim.Owner == servertest.InstanceID(i) {
			victim = i
		}
	}

	if held.State != durable.StateRunning || victim < 0 {
		t.Fatalf("restore operation = %s with owner %q, want running on a worker", held.State, held.Claim.Owner)
	}

	r.c.Kill(t, victim)

	dead := r.operation(t)
	if _, done := dead.Step(before); !done {
		t.Fatalf("step %q is not recorded at the kill, want the holder in step %q", before, step)
	}

	if _, done := dead.Step(step); done {
		t.Fatalf("step %q is recorded at the kill, want the holder inside it", step)
	}

	return held.Claim
}

// mustTakenOver waits for the end of the restore id and proves that another
// server ended it: a new attempt after an expiry of the claim, the data of
// the backup with each blob, and no area or temporary key that stays.
func (r *takeoverRig) mustTakenOver(t *testing.T, id string, dead durable.Claim) {
	t.Helper()

	if got := waitRestoreEnd(t, r.c, id); got.State != string(backup.RestoreSucceeded) {
		t.Fatalf("restore ended %q (%s) after the takeover, want succeeded", got.State, got.Error)
	}

	op := r.endedOperation(t)
	if op.State != durable.StateSucceeded || op.Expiries < 1 || op.Attempt < 2 {
		t.Fatalf("operation = %s, %d expiries, attempt %d; want succeeded after a takeover from %q",
			op.State, op.Expiries, op.Attempt, dead.Owner)
	}

	for _, name := range []string{"w1", "w2"} {
		status, body := tofuDo(t, r.c, http.MethodGet, "/tofu/state/acme/"+name, "")
		if status != http.StatusOK || !strings.Contains(body, `"lineage":"`+name+`"`) {
			t.Fatalf("read state %s after the restore: status %d, body %.200s", name, status, body)
		}
	}

	if _, body := tofuDo(t, r.c, http.MethodGet, "/tofu/state/acme/later", ""); strings.Contains(body, `"lineage"`) {
		t.Fatalf("the workspace later has a state after the restore, want the data of the backup: %.200s", body)
	}

	page, err := r.blobs.ListPage(t.Context(), blob.PageRequest{Prefix: restoreTempPrefix, After: "", Limit: 10})
	if err != nil || len(page.Objects) != 0 {
		t.Fatalf("temporary keys after the restore = %v, err %v, want none", page.Objects, err)
	}

	r.mustNoSchemas(t, id)
}

// endedOperation returns the restore operation once it ended. The runner
// completes it just after the finish write.
func (r *takeoverRig) endedOperation(t *testing.T) durable.Operation {
	t.Helper()

	deadline := time.Now().Add(takeoverDeadline)

	for {
		op := r.operation(t)
		if op.State.Terminal() || time.Now().After(deadline) {
			return op
		}

		select {
		case <-t.Context().Done():
			t.Fatalf("wait for the restore operation: %v", t.Context().Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// connect opens a connection of the test to the database of the cluster.
func (r *takeoverRig) connect(t *testing.T) *pgx.Conn {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), r.c.SchemaURL())
	if err != nil {
		t.Fatal("connect to the test database")
	}

	t.Cleanup(func() {
		if err := conn.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Error("close the connection of the test")
		}
	})

	return conn
}

// mustNoSchemas proves that no staging schema and no schema of old data of the
// restore id stays.
func (r *takeoverRig) mustNoSchemas(t *testing.T, id string) {
	t.Helper()

	var n int

	err := r.connect(t).QueryRow(t.Context(),
		"SELECT count(*) FROM pg_namespace WHERE starts_with(nspname, 'restore_') AND strpos(nspname, $1) > 0",
		strings.TrimPrefix(id, "rst-")).Scan(&n)
	if err != nil || n != 0 {
		t.Fatalf("schemas of restore %s after its end = %d, err %v, want none", id, n, err)
	}
}

// holdSwap holds the swap lock as a long snapshot read does, and returns the
// function that releases it.
func (r *takeoverRig) holdSwap(t *testing.T) func() {
	t.Helper()

	u, err := url.Parse(r.c.SchemaURL())
	if err != nil {
		t.Fatal("parse the schema URL")
	}

	tx, err := r.connect(t).Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the long read: %v", err)
	}

	lock := pgx.Identifier{u.Query().Get("search_path") + "_control", "maintenance_revocations"}.Sanitize()
	if _, err := tx.Exec(t.Context(), "LOCK TABLE "+lock+" IN ACCESS SHARE MODE"); err != nil {
		t.Fatalf("hold the swap lock: %v", err)
	}

	return func() {
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatalf("release the swap lock: %v", err)
		}
	}
}

// waitSwapQueued waits until the swap of a server waits for the swap lock, in
// its open transaction.
func (r *takeoverRig) waitSwapQueued(t *testing.T) {
	t.Helper()

	u, err := url.Parse(r.c.SchemaURL())
	if err != nil {
		t.Fatal("parse the schema URL")
	}

	conn := r.connect(t)
	deadline := time.Now().Add(takeoverDeadline)

	for time.Now().Before(deadline) {
		var n int

		err := conn.QueryRow(t.Context(),
			"SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()"+
				" AND starts_with(query, 'LOCK TABLE') AND strpos(query, $1) > 0",
			u.Query().Get("search_path")).Scan(&n)
		if err != nil {
			t.Fatalf("read the waiting sessions: %v", err)
		}

		if n > 0 {
			return
		}

		select {
		case <-t.Context().Done():
			t.Fatalf("wait for the swap: %v", t.Context().Err())
		case <-time.After(10 * time.Millisecond):
		}
	}

	t.Fatalf("no swap waits for the lock; the operation is %+v", r.operation(t))
}

// TestRestoreTakeoverAfterKillInCopy proves that another instance ends a
// restore whose holder died while it copied a blob into the live store.
func TestRestoreTakeoverAfterKillInCopy(t *testing.T) {
	t.Parallel()

	r := newTakeoverRig(t)
	id := startRestore(t, r.c, r.backupID)

	select {
	case <-r.gate.entered:
	case <-time.After(takeoverDeadline):
		t.Fatalf("the restore did not reach its copy; the operation is %+v", r.operation(t))
	}

	dead := r.killHolder(t, backup.RestoreStepCopyBlobs, backup.RestoreStepPreBackup)
	r.mustTakenOver(t, id, dead)
}

// TestRestoreTakeoverAfterKillInSwap proves that another instance ends a
// restore whose holder died inside its open swap transaction. The swap of the
// dead holder rolls back, so the live data stays until the swap of the other
// instance.
func TestRestoreTakeoverAfterKillInSwap(t *testing.T) {
	t.Parallel()

	r := newTakeoverRig(t)

	// The first copy of this restore must go through: only the swap is held.
	r.gate.once.Do(func() {})

	release := r.holdSwap(t)
	id := startRestore(t, r.c, r.backupID)
	r.waitSwapQueued(t)

	dead := r.killHolder(t, backup.RestoreStepSwap, backup.RestoreStepCopyBlobs)

	release()
	r.mustTakenOver(t, id, dead)
}
