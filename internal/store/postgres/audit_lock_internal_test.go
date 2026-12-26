package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// raceWriters is the number of writes of each kind that a race test starts at
// the same time.
const raceWriters = 8

// errRaceNoGrant reports an expiry that did not end one grant.
var errRaceNoGrant = errors.New("the expiry did not end one grant")

// lockedForTest returns the audit lock of ns over the pool of s, for a test of
// one statement. The lock ends with its statement.
func lockedForTest(t *testing.T, s *Store, ns namespace.Name) auditlock.Tx {
	t.Helper()

	locked, err := auditlock.Namespace(t.Context(), s.queries, ns)
	if err != nil {
		t.Fatalf("lock %s: %v", ns, err)
	}

	return locked
}

// auditRace is one kind of write. prepare makes what the write i needs, and
// returns the write. Each write appends one audit entry in acme.
type auditRace struct {
	prepare func(t *testing.T, fx *changeOrderFixture, f namespace.Fence, i int) func(ctx context.Context) error
	name    string
}

func auditRaces() []auditRace {
	return []auditRace{
		{name: "create a change order", prepare: raceCreateOrder},
		{name: "close a change order", prepare: raceCloseOrder},
		{name: "replace the tags of a stack", prepare: raceStackTags},
		{name: "end an expired grant", prepare: raceExpireGrant},
		{name: "create a stack with a sharing rule", prepare: raceCreateStack},
		{name: "create a workspace with a sharing rule", prepare: raceCreateWorkspace},
	}
}

// TestAuditedWritesAtTheSameTime runs writes of one kind next to changes of
// stack tags in the same namespace. Each write succeeds and has its entry:
// no two appends take one sequence.
func TestAuditedWritesAtTheSameTime(t *testing.T) {
	t.Parallel()

	for _, race := range auditRaces() {
		t.Run(race.name, func(t *testing.T) {
			t.Parallel()

			fx := newChangeOrderFixture(openChangeOrderStore(t))
			f := fx.MakeNamespace(t, "acme")
			coExec(t, fx.Store, `UPDATE namespaces SET output_sharing_default = 'namespace' WHERE name = 'acme'`)

			writes := make([]func(ctx context.Context) error, 0, 2*raceWriters)
			for i := range raceWriters {
				writes = append(writes, race.prepare(t, fx, f, i), raceStackTags(t, fx, f, raceWriters+i))
			}

			before := len(fx.AuditEntries(t, "acme"))

			if err := runAtOnce(t, writes); err != nil {
				t.Fatalf("writes at the same time: %v", err)
			}

			if got := len(fx.AuditEntries(t, "acme")) - before; got != len(writes) {
				t.Fatalf("audit entries = %d more, want one for each of %d writes", got, len(writes))
			}
		})
	}
}

// AuditRaceWritesForTest returns n writes of each kind of auditRaces in the
// namespace acme with the fence f. Each write appends one audit entry.
func AuditRaceWritesForTest(t *testing.T, s *Store, f namespace.Fence, n int) []func(ctx context.Context) error {
	t.Helper()

	fx := newChangeOrderFixture(s)
	coExec(t, s, `UPDATE namespaces SET output_sharing_default = 'namespace' WHERE name = 'acme'`)

	races := auditRaces()
	writes := make([]func(ctx context.Context) error, 0, len(races)*n)

	for k, race := range races {
		for i := range n {
			writes = append(writes, race.prepare(t, fx, f, k*n+i))
		}
	}

	return writes
}

// SharedNamespaceForTest is a transaction that holds the shared lock of a
// namespace, as a write that appends no audit entry does.
type SharedNamespaceForTest struct{ tx pgx.Tx }

// ShareNamespaceForTest takes the shared lock of the namespace ns. The lock ends
// with Release or with the test.
func ShareNamespaceForTest(t *testing.T, s *Store, ns namespace.Name) SharedNamespaceForTest {
	t.Helper()

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, tx) })

	if _, err = tx.Exec(t.Context(), "SELECT 1 FROM namespaces WHERE name = $1 FOR SHARE", ns.String()); err != nil {
		t.Fatalf("share the namespace: %v", err)
	}

	return SharedNamespaceForTest{tx: tx}
}

// WaitForWaiter waits until another session waits for the lock. It fails the test
// when the write of done answers first.
func (n SharedNamespaceForTest) WaitForWaiter(t *testing.T, done <-chan error) {
	t.Helper()

	waitForWaiter(t, n.tx, done)
}

// Release ends the shared lock.
func (n SharedNamespaceForTest) Release(t *testing.T) {
	t.Helper()

	if err := n.tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// waitForWaiter waits until another session waits for a lock of tx. It fails the
// test when done has an answer first. Each round trip is the pause between two asks.
func waitForWaiter(t *testing.T, tx pgx.Tx, done <-chan error) {
	t.Helper()

	const ask = `SELECT count(*) FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))`

	for {
		if _, err := tx.Exec(t.Context(), `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatalf("clear the activity snapshot: %v", err)
		}

		var waiting int
		if err := tx.QueryRow(t.Context(), ask).Scan(&waiting); err != nil {
			t.Fatalf("ask for the lock waiters: %v", err)
		}

		if waiting > 0 {
			return
		}

		select {
		case err := <-done:
			t.Fatalf("the write did not wait for the lock: it returned %v", err)
		default:
		}
	}
}

// AuditCountForTest returns the number of audit entries of ns.
func AuditCountForTest(t *testing.T, s *Store, ns namespace.Name) int {
	t.Helper()

	return len(changeOrderEntries(t, s, ns))
}

// RunAtOnceForTest is runAtOnce for the tests of the package postgres_test.
func RunAtOnceForTest(t *testing.T, writes []func(ctx context.Context) error) error {
	t.Helper()

	return runAtOnce(t, writes)
}

// runAtOnce starts every write at the same time and joins their errors.
func runAtOnce(t *testing.T, writes []func(ctx context.Context) error) error {
	t.Helper()

	var wg sync.WaitGroup

	start, errs := make(chan struct{}), make([]error, len(writes))
	ctx := context.WithoutCancel(t.Context())

	for i, write := range writes {
		wg.Go(func() {
			<-start

			errs[i] = write(ctx)
		})
	}

	close(start)
	wg.Wait()

	return errors.Join(errs...)
}

func raceActor() changeorder.Actor {
	return changeorder.Actor{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Agent: ""}
}

func raceOrder(t *testing.T, fx *changeOrderFixture, i int) changeorder.Order {
	t.Helper()

	o, err := changeorder.NewOrder(changeorder.Input{
		Namespace: "acme", Title: fmt.Sprintf("Order %d", i), Description: "", Creator: raceActor(),
		Units: []identity.Object{fx.AddUnit(t, "acme", "pulumi", fmt.Sprintf("net-%d", i))},
	}, time.UnixMilli(1_800_000_000_000))
	if err != nil {
		t.Fatalf("NewOrder: %v", err)
	}

	return o
}

func raceCreateOrder(
	t *testing.T, fx *changeOrderFixture, f namespace.Fence, i int,
) func(ctx context.Context) error {
	t.Helper()

	o := raceOrder(t, fx, i)

	return func(ctx context.Context) error {
		_, err := fx.CreateChangeOrder(ctx, o, changeorder.Fenced{Fence: f, Entries: coEntry("test:create")})

		return err
	}
}

func raceCloseOrder(
	t *testing.T, fx *changeOrderFixture, f namespace.Fence, i int,
) func(ctx context.Context) error {
	t.Helper()

	o := raceOrder(t, fx, i)

	_, err := fx.CreateChangeOrder(t.Context(), o, changeorder.Fenced{Fence: f, Entries: coEntry("test:create")})
	if err != nil {
		t.Fatalf("CreateChangeOrder: %v", err)
	}

	end := changeorder.Closure{By: raceActor(), Reason: "Done.", At: time.UnixMilli(1_800_000_001_000)}

	return func(ctx context.Context) error {
		_, err := fx.CloseChangeOrder(ctx, o.ID(), end, 1, changeorder.Fenced{Fence: f, Entries: coEntry("test:close")})

		return err
	}
}

func raceStack(i int) stack.Stack {
	ref := stack.Ref{Namespace: "acme", Project: "web", Stack: stack.Name(fmt.Sprintf("s%d", i))}

	at := time.UnixMilli(1_800_000_000_000).UTC()

	return stack.Stack{
		NamespaceID: "", CreatedAt: at, UpdatedAt: at, Tags: map[string]string{}, Ref: ref,
		ID: stack.ID(fmt.Sprintf("stk-race-%d", i)), Version: 0,
	}
}

func raceCreateStack(
	t *testing.T, fx *changeOrderFixture, f namespace.Fence, i int,
) func(ctx context.Context) error {
	t.Helper()

	st := raceStack(i)

	return func(ctx context.Context) error { return fx.CreateStack(ctx, st, f) }
}

func raceStackTags(
	t *testing.T, fx *changeOrderFixture, f namespace.Fence, i int,
) func(ctx context.Context) error {
	t.Helper()

	st := raceStack(i)
	if err := fx.CreateStack(t.Context(), st, f); err != nil {
		t.Fatalf("CreateStack: %v", err)
	}

	u := stack.TagUpdate{
		Tags: map[string]string{
			"team": "a",
		},
		UpdatedAt: time.UnixMilli(1_800_000_001_000),
		Entry:     coEntry("unit:manage")[0],
	}

	return func(ctx context.Context) error { return fx.UpdateStackTags(ctx, st.Ref, u, f) }
}

// raceExpireGrant returns a write that ends one expired grant.
func raceExpireGrant(
	t *testing.T, fx *changeOrderFixture, f namespace.Fence, i int,
) func(ctx context.Context) error {
	t.Helper()

	id := fmt.Sprintf("grt-%d", i)
	coExec(t, fx.Store, `INSERT INTO grants
(id, subject, subject_kind, subject_id, role, object, target, object_kind, namespace, created_at_ms, expires_at_ms)
VALUES ($1, $2, 'principal', $2, 'reader', 'namespace:acme', '', 'namespace', 'acme', 1, 2)`, id, "prn-"+id)

	return func(ctx context.Context) error {
		ids, err := fx.ExpireGrants(
			ctx,
			f,
			time.UnixMilli(1_800_000_000_000),
			1,
			coEntry(string(identity.ActionServerExpireGrants))[0],
		)
		if err == nil && len(ids) != 1 {
			return errRaceNoGrant
		}

		return err
	}
}

func raceCreateWorkspace(
	t *testing.T, fx *changeOrderFixture, f namespace.Fence, i int,
) func(ctx context.Context) error {
	t.Helper()

	w := newCreateLockWorkspace("acme", fmt.Sprintf("w%d", i))

	return func(ctx context.Context) error { return fx.CreateWorkspace(ctx, w, f) }
}

// TestAppendNeedsTheLockOfItsNamespace sends an entry to the append with each
// transaction that does not hold the lock of the namespace of the entry.
func TestAppendNeedsTheLockOfItsNamespace(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	fx.MakeNamespace(t, "acme")
	fx.MakeNamespace(t, "other")

	entry := coEntry("test:append")[0]
	txs := map[string]lockedTx{
		"no lock":                       auditlock.Tx{},
		"the lock of another namespace": lockedForTest(t, fx.Store, "other"),
		"the lock of @server":           serverAuditTx{q: fx.queries},
		"no lock of @server":            serverAuditTx{q: nil},
	}

	for name, tx := range txs {
		if _, err := appendEntry(t.Context(), tx, entry); !errors.Is(err, auditlock.ErrNotLocked) {
			t.Errorf("appendEntry with %s = %v, want auditlock.ErrNotLocked", name, err)
		}

		if err := insertAuditEntry(t.Context(), tx, entry, hashLink); !errors.Is(err, auditlock.ErrNotLocked) {
			t.Errorf("insertAuditEntry with %s = %v, want auditlock.ErrNotLocked", name, err)
		}
	}

	if got := len(fx.AuditEntries(t, "acme")); got != 0 {
		t.Fatalf("audit entries = %d, want none", got)
	}
}

// TestAuditLockRefusals checks the answer of each function that takes the lock,
// for a missing namespace and for a stale fence.
func TestAuditLockRefusals(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")
	ctx, q := t.Context(), fx.queries

	fence := func(f namespace.Fence) error {
		_, err := auditlock.Fence(ctx, q, f)

		return err
	}
	existing := func(ns namespace.Name) error {
		_, err := auditlock.Existing(ctx, q, ns)

		return err
	}

	cases := []struct {
		got, want error
		name      string
	}{
		{name: "the current fence", got: fence(f), want: nil},
		{
			name: "a stale fence",
			got:  fence(namespace.Fence{Namespace: "acme", FailoverVersion: 9}),
			want: namespace.ErrFenced,
		},
		{
			name: "the fence of a missing namespace",
			got:  fence(namespace.Fence{Namespace: "ghost", FailoverVersion: 1}),
			want: namespace.ErrNotFound,
		},
		{name: "an existing namespace", got: existing("acme"), want: nil},
		{name: "a missing namespace", got: existing("ghost"), want: namespace.ErrNotFound},
	}
	for _, tc := range cases {
		if !errors.Is(tc.got, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}

	// The audit log of a namespace can stay after the namespace.
	if err := lockedForTest(t, fx.Store, "ghost").Check("ghost"); err != nil {
		t.Errorf("Namespace of a missing namespace = %v, want a lock", err)
	}
}

// TestFenceWithRefusals gives FenceWith each answer of its read that is not the
// version of the fence. Each one is refused and gives no lock.
func TestFenceWithRefusals(t *testing.T) {
	t.Parallel()

	errRead := errors.New("read failed")
	stale := int64(8)

	cases := []struct {
		version *int64
		err     error
		want    error
		name    string
	}{
		{name: "a missing namespace", version: nil, err: nil, want: namespace.ErrNotFound},
		{name: "a stale fence", version: &stale, err: nil, want: namespace.ErrFenced},
		{name: "a failed read", version: nil, err: errRead, want: errRead},
	}
	for _, tc := range cases {
		locked, err := auditlock.FenceWith(
			t.Context(), db.New(nil), namespace.Fence{Namespace: "acme", FailoverVersion: 7},
			func(context.Context, string, namespace.Name) (*int64, error) { return tc.version, tc.err },
		)
		if !errors.Is(err, tc.want) {
			t.Errorf("FenceWith of %s = %v, want %v", tc.name, err, tc.want)
		}

		if err = locked.Check("acme"); !errors.Is(err, auditlock.ErrNotLocked) {
			t.Errorf("the lock of %s = %v, want auditlock.ErrNotLocked", tc.name, err)
		}
	}
}

// TestFinalStateNeedsTheAuditLock sends a final state version and the end of a
// job to the store with no lock, when no job waits and the job has no claim. Each
// one fails, so a write that forgets the lock fails in every test that reaches it.
func TestFinalStateNeedsTheAuditLock(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	fx.MakeNamespace(t, "acme")

	v := jobstore.FinalVersion{UnitID: "unit-1", VersionID: "sv-1", Commit: "", Job: "", At: time.UnixMilli(1)}

	if err := closeAwaitingState(t.Context(), auditlock.Tx{}, "acme", v); !errors.Is(err, auditlock.ErrNotLocked) {
		t.Errorf("closeAwaitingState with no lock = %v, want auditlock.ErrNotLocked", err)
	}

	why := claimEnd{at: time.UnixMilli(1), cause: workspace.ClaimEndedByJob}
	_, err := endJobClaims(t.Context(), auditlock.Tx{}, "acme", "job-1", why)
	if !errors.Is(err, auditlock.ErrNotLocked) {
		t.Errorf("endJobClaims with no lock = %v, want auditlock.ErrNotLocked", err)
	}
}

// TestAuditLockWaitsForTheHolder checks that two transactions cannot hold the
// lock of one namespace: the second one waits, and its statement timeout ends it.
func TestAuditLockWaitsForTheHolder(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")

	first, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, first) })

	if _, err = auditlock.Fence(t.Context(), db.New(first), f); err != nil {
		t.Fatalf("first lock: %v", err)
	}

	second, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, second) })

	if _, err = second.Exec(t.Context(), `SET LOCAL lock_timeout = '200ms'`); err != nil {
		t.Fatalf("set the lock timeout: %v", err)
	}

	if _, err = auditlock.Fence(t.Context(), db.New(second), f); err == nil {
		t.Fatal("the second transaction got the lock, want a wait")
	}
}
