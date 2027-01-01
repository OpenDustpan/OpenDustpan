package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// raceWriters is the number of writes of each kind that a race test starts at
// the same time.
const raceWriters = 8

// errQueueHeld reports a waiting append that holds the write queue.
var errQueueHeld = errors.New("the waiting append holds the write queue")

// errRaceNoGrant reports an expiry that did not end one grant.
var errRaceNoGrant = errors.New("the expiry did not end one grant")

// lockedForTest returns the audit lock of ns over the pool of s, for a test of
// one statement. The lock ends with its statement.
func lockedForTest(t *testing.T, s *Store, ns namespace.Name) auditlock.Tx {
	t.Helper()

	locked, err := auditlock.Namespace(t.Context(), auditlock.NewOpen(s.queries), ns)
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

// ShareNamespaceForTest holds the shared lock of the namespace ns until the test
// ends, as a write that appends no audit entry does.
func ShareNamespaceForTest(t *testing.T, s *Store, ns namespace.Name) {
	t.Helper()

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, tx) })

	if _, err = tx.Exec(t.Context(), "SELECT 1 FROM namespaces WHERE name = $1 FOR SHARE", ns.String()); err != nil {
		t.Fatalf("share the namespace: %v", err)
	}
}

// waitForBlockedWrite waits until a session of the database of s waits for a lock.
// Each test has its own database. It fails the test when done has an answer first.
// Each round trip is the pause between two asks.
func waitForBlockedWrite(t *testing.T, s *Store, done <-chan error) {
	t.Helper()

	const ask = `SELECT count(*) FROM pg_stat_activity
		WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0`

	for {
		var waiting int
		if err := s.pool.QueryRow(t.Context(), ask).Scan(&waiting); err != nil {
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
		"the lock of @server":           serverAuditTx{q: fx.queries, open: auditlock.Open{}},
		"no lock of @server":            serverAuditTx{q: nil, open: auditlock.Open{}},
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
		_, err := auditlock.Fence(ctx, auditlock.NewOpen(q), f)

		return err
	}
	existing := func(ns namespace.Name) error {
		_, err := auditlock.Existing(ctx, auditlock.NewOpen(q), ns)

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

// TestSharedRefusals gives Shared each answer of its lock function that is not the
// version of the fence. Each one is refused and gives no lock.
func TestSharedRefusals(t *testing.T) {
	t.Parallel()

	stale := int64(8)

	cases := []struct {
		version *int64
		err     error
		want    error
		name    string
	}{
		{name: "a missing namespace", version: nil, err: nil, want: namespace.ErrNotFound},
		{name: "a stale fence", version: &stale, err: nil, want: namespace.ErrFenced},
		{name: "a failed read", version: nil, err: namespace.ErrUnavailable, want: namespace.ErrUnavailable},
	}
	for _, tc := range cases {
		locked, err := auditlock.Shared(
			t.Context(), nil, namespace.Fence{Namespace: "acme", FailoverVersion: 7},
			func(context.Context, pgx.Tx, namespace.Name, string) (*int64, error) { return tc.version, tc.err },
		)
		if !errors.Is(err, tc.want) {
			t.Errorf("Shared of %s = %v, want %v", tc.name, err, tc.want)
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

// TestAuditLockWaitsForTheHolder checks that two transactions cannot hold the lock
// of one namespace, for each pair of the exclusive form and the shared form: the
// second one waits until the first one ends.
func TestAuditLockWaitsForTheHolder(t *testing.T) {
	t.Parallel()

	exclusive := func(ctx context.Context, s *Store, f namespace.Fence, fn func(auditlock.Tx) error) error {
		return s.inFencedUpdateTx(ctx, f, fn)
	}
	shared := func(ctx context.Context, s *Store, f namespace.Fence, fn func(auditlock.Tx) error) error {
		return s.inSharedAppendTx(ctx, f, fn)
	}

	type form func(ctx context.Context, s *Store, f namespace.Fence, fn func(auditlock.Tx) error) error

	cases := []struct {
		first, second form
		name          string
	}{
		{name: "shared and shared", first: shared, second: shared},
		{name: "shared and exclusive", first: shared, second: exclusive},
		{name: "exclusive and shared", first: exclusive, second: shared},
		{name: "exclusive and exclusive", first: exclusive, second: exclusive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fx := newChangeOrderFixture(openChangeOrderStore(t))
			f := fx.MakeNamespace(t, "acme")
			second := make(chan error, 1)

			err := tc.first(t.Context(), fx.Store, f, func(locked auditlock.Tx) error {
				go func() {
					second <- tc.second(t.Context(), fx.Store, f, func(next auditlock.Tx) error { return next.Check("acme") })
				}()

				waitForBlockedWrite(t, fx.Store, second)

				return locked.Check("acme")
			})
			if err != nil {
				t.Fatalf("the first write = %v", err)
			}

			if err = <-second; err != nil {
				t.Fatalf("the second write = %v", err)
			}
		})
	}
}

// TestSharedAppendOfAnotherNamespace checks that the lock is one for each namespace.
func TestSharedAppendOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	acme, beta := fx.MakeNamespace(t, "acme"), fx.MakeNamespace(t, "beta")

	err := fx.inSharedAppendTx(t.Context(), acme, func(auditlock.Tx) error {
		return fx.inSharedAppendTx(t.Context(), beta, func(locked auditlock.Tx) error { return locked.Check("beta") })
	})
	if err != nil {
		t.Fatalf("append in beta next to acme = %v", err)
	}
}

// TestOrderStatementWithoutALock runs a statement that fails, and one that takes no
// lock, in the place of the one that orders the appends. The write does not go on.
func TestOrderStatementWithoutALock(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	fx.MakeNamespace(t, "acme")

	name := "acme"

	cases := []struct {
		want  error
		name  string
		order string
	}{
		{name: "fails", order: "SELECT 1 / (length($1::text) - 4)", want: maintenance.ErrUnavailable},
		{name: "takes no lock", order: "SELECT 1 WHERE $1::text = 'other'", want: errNoOrderLock},
		{name: "has two arguments", order: "SELECT $1::text, $2::text", want: errPlaceholders},
	}
	for _, tc := range cases {
		tx, err := fx.pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin: %v", err)
		}

		// The error comes from the read. The commit of a failed transaction fails too,
		// and it must not be the only stop.
		read := writableRead{sql: readStateAndFenceSQL, order: tc.order, fenceName: &name}

		_, err = readWritableOrdered(t.Context(), tx, read, fx.binaryVersion)
		rollbackTestTx(t, tx)

		if !errors.Is(err, tc.want) {
			t.Errorf("a write whose order statement %s = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestAppendWithoutASearchPath empties the search path of the transaction. The lock has
// no key there, so the append is refused.
func TestAppendWithoutASearchPath(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")

	tx, err := fx.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, tx) })

	if _, err = tx.Exec(t.Context(), "SELECT set_config('search_path', '', true)"); err != nil {
		t.Fatalf("empty the search path: %v", err)
	}

	_, err = auditlock.Shared(t.Context(), tx, f,
		func(ctx context.Context, tx pgx.Tx, ns namespace.Name, order string) (*int64, error) {
			name := ns.String()
			read := writableRead{
				sql:       "SELECT 'normal'::text, 1::bigint, '{}'::text[] WHERE $1::text <> ''",
				order:     order,
				fenceName: &name,
			}

			return readWritableOrdered(ctx, tx, read, fx.binaryVersion)
		},
	)
	if !errors.Is(err, errNoOrderLock) {
		t.Fatalf("an append with no search path = %v, want errNoOrderLock", err)
	}
}

// TestWaitingAppendHoldsNoNamespaceRow lets an append wait for another one. The first
// one can still lock the row of the namespace with no wait for the second one: a queue
// of appends does not hold up an exclusive writer.
func TestWaitingAppendHoldsNoNamespaceRow(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")
	second := make(chan error, 1)

	err := fx.runTxHandle(t.Context(), func(tx pgx.Tx, _ *db.Queries) error {
		go func() {
			second <- fx.inSharedAppendTx(t.Context(), f, func(next auditlock.Tx) error { return next.Check("acme") })
		}()

		waitForBlockedWrite(t, fx.Store, second)

		_, err := tx.Exec(t.Context(), "SELECT 1 FROM namespaces WHERE name = 'acme' FOR UPDATE NOWAIT")
		if err != nil {
			return fmt.Errorf("lock the namespace row next to the waiting append: %w", err)
		}

		// The waiting append has no place in the write queue either, so this transaction
		// can take the queue alone.
		_, rest, _ := strings.Cut(auditlock.SharedQueueSQL, "WITH held AS MATERIALIZED (")
		take, _, _ := strings.Cut(rest, ")\nSELECT (CASE")
		alone := strings.Replace(take, "pg_advisory_xact_lock_shared", "pg_try_advisory_xact_lock", 1)

		var free string
		if err = tx.QueryRow(t.Context(), alone, "acme").Scan(&free); err != nil || free != "true" {
			return fmt.Errorf(
				"take the write queue next to the waiting append: %q, %w",
				free,
				errors.Join(errQueueHeld, err),
			)
		}

		return nil
	}, func(tx pgx.Tx) error {
		_, err := auditlock.Shared(t.Context(), tx, f,
			func(ctx context.Context, tx pgx.Tx, ns namespace.Name, order string) (*int64, error) {
				name := ns.String()
				read := writableRead{sql: readStateAndFenceSQL, order: order, fenceName: &name}

				return readWritableOrdered(ctx, tx, read, fx.binaryVersion)
			},
		)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if err = <-second; err != nil {
		t.Fatalf("the waiting append = %v", err)
	}
}

// TestCanceledWaitKeepsItsCause cancels a write while it waits for the lock of
// another append. The error names the cancel and not the installation state.
func TestCanceledWaitKeepsItsCause(t *testing.T) {
	t.Parallel()

	fx := newChangeOrderFixture(openChangeOrderStore(t))
	f := fx.MakeNamespace(t, "acme")

	err := fx.inSharedAppendTx(t.Context(), f, func(auditlock.Tx) error {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		second := make(chan error, 1)

		go func() { second <- fx.inSharedAppendTx(ctx, f, func(auditlock.Tx) error { return nil }) }()

		waitForBlockedWrite(t, fx.Store, second)
		cancel()

		if err := <-second; !errors.Is(err, context.Canceled) {
			t.Errorf("a canceled wait = %v, want context.Canceled", err)
		}

		return nil
	})
	if err != nil {
		t.Fatalf("the first write = %v", err)
	}
}
