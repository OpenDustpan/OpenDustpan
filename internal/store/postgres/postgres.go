// Package postgres is the PostgreSQL store adapter, built on pgx.
//
// Fenced writes lock the namespace row with FOR SHARE inside the write
// transaction, so a concurrent promotion (which updates that row) waits until
// the write commits or aborts. Migrations run under a transaction-scoped
// advisory lock, so several servers can start at once.
//
// AppliedMigrations reports the rows of schema_migrations ordered by
// version. It is the one place `opendustpan upgrade check` reads, through
// the installation API: only the server opens the database.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/gatestore"
	"opendustpan.org/opendustpan/internal/store/migrate"
	"opendustpan.org/opendustpan/internal/store/pgtransport"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/internal/store/startsignal"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

//go:embed migrations/*.sql
var migrations embed.FS

// migrationLockID is the advisory lock key held while migrating ("odpn" in ASCII).
const migrationLockID int64 = 0x6f64706e

// Store implements namespace.Store, stack.Store and the update-cycle ports
// (stack.UpdateStore, stack.CheckpointStore, stack.EventStore) on PostgreSQL.
type Store struct {
	tlsPolicy tlspolicy.Policy
	starts    startsignal.Hub
	pool      *pgxpool.Pool
	// txs starts the transactions of the API paths and translates their errors.
	txs     guardedPool
	queries *db.Queries
	// gate serves the ports of gate.Store over this store.
	gate *gatestore.Store
	// signInFacts are the values of the configuration that decide who can sign
	// in (see SetSignInFacts). No value is a configuration with no provider and
	// no static value. Read them with facts.
	signInFacts atomic.Pointer[signinpath.Facts]
	// stagingMu guards stagingSchema: one staged restore at a time.
	stagingMu     sync.Mutex
	stagingSchema string
	// keepAccessHook, when set, runs between the live access read and the
	// schema swap of a keep-access restore, inside the swap transaction.
	// Tests set it to prove the live access tables stay locked across that
	// window. Nil in production.
	keepAccessHook func(ctx context.Context, tx pgx.Tx, live string)
	// swapHook, when set, runs in the swap transaction of a restore after
	// the checks and before the first rename. Tests set it to hold a swap
	// open and prove that the claim of the restore stays renewable. Nil in
	// production.
	swapHook func(ctx context.Context)
	// swapAfterKeepHook, when set, runs in the swap transaction after the
	// keeps of the live rows. A non-nil error fails the swap, and the
	// transaction rolls back. Tests set it to prove that a retry of a swap
	// starts again from the staged schema. Nil in production.
	swapAfterKeepHook func(ctx context.Context) error
	// swapBeforeCommitHook, when set, runs in the swap transaction after its
	// last statement and before its commit. A non-nil error fails the swap.
	// Nil in production.
	swapBeforeCommitHook func(ctx context.Context) error
	// swapBeforeLockHook, when set, runs in the swap transaction after
	// the first pass of the copy of the durable operations and steps and
	// before the lock of the control tables. Tests set it to hold a swap open
	// there and prove that the claim of the restore stays renewable through
	// the first pass. Nil in production.
	swapBeforeLockHook func(ctx context.Context)
	// betweenProfileReads, when set, runs once in the next read of a profile
	// revision, between the read of the profile and the read of the revision,
	// inside the snapshot. Tests run a restore swap there. Nil in production.
	// The read takes it with an atomic swap, so a read on another goroutine
	// cannot race the test that sets it.
	betweenProfileReads atomic.Pointer[func()]
	// snapshotBegin is the statement that starts a snapshot read: BEGIN, then
	// the lock that makes the read wait for a restore swap (see inSnapshotTx).
	snapshotBegin string
	// swapSharedBegin is the statement that starts a write that holds the swap
	// lock in shared form: BEGIN, then the lock (see inSwapSharedTx).
	swapSharedBegin string
	// beforeLockDelete, when set, runs in the removal of a manual lock between
	// the read of the lock and the delete, inside the transaction. Tests change
	// the lock there to reach the changed-lock check. Nil in production.
	beforeLockDelete func(ctx context.Context, q *db.Queries) error
	// afterSequenceCheck, when set, runs in sequenceWrite after checkSequence
	// returns and before the mark of the replaced blob. Tests set it to hold a
	// save across a concurrent replacement. Nil in production.
	afterSequenceCheck func(stackID string)
	// stateLockWait, when it is above zero, replaces stateLockTimeout. Tests
	// set it to reach the timeout without a long wait. Zero in production.
	stateLockWait time.Duration
	// binaryVersion is the version of the binary that opens the store. The
	// migration check compares it with the minimum binary version of the
	// schema. Empty counts as a dev build.
	binaryVersion string
	// kind is the installation kind of the command that opens the store.
	// Empty means no check before the migrations.
	kind installation.Kind
	// noMigrate makes Open apply no migration and refuse a database with
	// a pending one.
	noMigrate bool
	// logger records the warnings of the store. It defaults to a discard
	// handler; pass WithLogger to record them.
	logger *slog.Logger
	// tracer, when set, sees every statement, batch, prepare and copy of the
	// pool. Nil in production.
	tracer pgx.QueryTracer
	// failover holds the effective failover settings of the pool.
	failover FailoverSettings
	// guard resets the pool when it holds a connection to a server that
	// refuses writes.
	guard *poolGuard
	// marks holds the connections of the long paths, which the pool resets
	// at their release.
	marks *longMarks
	// reads runs the short catalog reads of the backup and restore code with
	// the bounds of the API paths.
	reads guardedDB
	// exportBound is the bound of the export of a backup. It is backupBound.
	// An internal test sets a shorter one.
	exportBound longBound
	// attemptDeadline gives the attempt deadline of a transaction that can
	// write an item key record. It is secret.AttemptDeadline. An internal test
	// sets a shorter one.
	attemptDeadline func(ctx context.Context, start time.Time) time.Time
	// now gives the current time of the item key attempt code. Tests
	// replace it.
	now func() time.Time
}

// Option tunes Open. Callers that pass none get the defaults.
type Option func(*Store)

// WithTLSPolicy sets the version policy for each host that uses TLS.
func WithTLSPolicy(p tlspolicy.Policy) Option {
	return func(s *Store) { s.tlsPolicy = p }
}

func databaseAddress(host string, port uint16) string {
	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(int(port)))
}

// WithLogger sets the logger of the store. It records warnings and the causes of
// failures that an error of the store hides. The default is a discard logger, so
// the store stays silent unless the caller passes a logger.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Store) {
		if logger != nil {
			s.logger = logger
		}
	}
}

// WithBinaryVersion sets the version of the binary, for example v0.1.0. Open
// refuses a schema whose minimum binary version is above it with a
// *schema.MinimumError. Without it, Open counts as a dev build, which no
// minimum refuses.
func WithBinaryVersion(version string) Option {
	return func(s *Store) { s.binaryVersion = version }
}

// WithInstallationKind sets the installation kind of the command that opens
// the database. When the database already holds a kind, Open compares it with
// kind before it applies a migration, and returns an error that wraps
// installation.ErrKindMismatch without a change when the two differ. A
// database that holds no kind yet passes the check: the claim decides.
func WithInstallationKind(kind installation.Kind) Option {
	return func(s *Store) { s.kind = kind }
}

// WithoutMigrate makes Open check the schema and apply no migration. Open
// then refuses a database with a pending migration with
// schema.ErrMigrationsPending. A command that only writes rows uses it, so
// the server stays the one process that changes the schema.
func WithoutMigrate() Option {
	return func(s *Store) { s.noMigrate = true }
}

// WithQueryTracer makes the pool report each statement, batch, prepare and
// copy to tracer. The tracer may also implement pgx.BatchTracer,
// pgx.PrepareTracer and pgx.CopyFromTracer, and then it sees those too. A
// benchmark of database round trips uses it. Without it, the pool has no
// tracer. The pool pings an idle connection with the protocol layer, which the
// tracer does not see.
func WithQueryTracer(tracer pgx.QueryTracer) Option {
	return func(s *Store) { s.tracer = tracer }
}

var (
	_ namespace.Store = (*Store)(nil)
	_ stack.Store     = (*Store)(nil)
)

// liveSchemaName returns the live schema of a search_path setting: the first
// schema, or public when the setting is empty. The control schema appends
// _control to it, so each live schema keeps its own control tables.
func liveSchemaName(searchPath string) string {
	for part := range strings.SplitSeq(searchPath, ",") {
		if name := strings.Trim(strings.TrimSpace(part), `"`); name != "" {
			return name
		}
	}

	return "public"
}

// maxSchemaName is the largest number of bytes of a name in PostgreSQL.
const maxSchemaName = 63

// errSchemaNameLong reports a live schema with a name that PostgreSQL would cut.
var errSchemaNameLong = fmt.Errorf("the name is longer than %d bytes", maxSchemaName)

// poolConfig parses the database URL into the pool configuration. It checks
// the failover settings of the URL against their allowlist and sets the
// default of each setting that the URL does not name (see
// readFailoverSettings). It also sets the search path of each new connection.
// The other pgxpool settings of the URL stay as the URL gives them.
func poolConfig(url string) (*pgxpool.Config, FailoverSettings, error) {
	plan, err := readFailoverSettings(url)
	if err != nil {
		return nil, FailoverSettings{}, fmt.Errorf("open postgres pool: %w", err)
	}

	// Defense in depth: each command checks the form of the URL before it opens
	// the store. ParseConfig checks it again, because the store does not rely
	// on its caller, and its error holds no part of the URL.
	cfg, err := pgtransport.ParseConfig(url)
	if err != nil {
		return nil, FailoverSettings{}, fmt.Errorf("open postgres pool: %w", err)
	}

	plan.apply(cfg)

	live := liveSchemaName(cfg.ConnConfig.RuntimeParams["search_path"])

	// Defense in depth: pgIdent still doubles the quotes of this name, so a
	// name that this check misses still cannot end the quoted identifier.
	if identErr := checkIdent(live); identErr != nil {
		return nil, FailoverSettings{}, fmt.Errorf(
			"open postgres store: the schema of the search path in the database URL: %w",
			identErr,
		)
	}

	// PostgreSQL cuts a longer name. Two servers could then name one schema with
	// two texts, and their locks would not have the same key.
	if len(live) > maxSchemaName {
		return nil, FailoverSettings{}, fmt.Errorf(
			"open postgres store: the schema of the search path in the database URL: %w", errSchemaNameLong,
		)
	}

	// The search path and the server timeouts are start-up parameters, not
	// a SET after the connect: RESET ALL then goes back to them, so the reset
	// of a released long-path connection keeps them.
	//
	// The key of the server audit lock is a hash of this text (see the query
	// LockServerAuditScope). Another text for the same schema is another key, so
	// servers with the two texts do not wait for each other.
	ctl := live + "_control"
	cfg.ConnConfig.RuntimeParams["search_path"] = pgIdent(live) + ", " + pgIdent(ctl)
	maps.Copy(cfg.ConnConfig.RuntimeParams, serverTimeoutParams())
	cfg.ShouldPing = shouldPing
	recordSessionEnd(&cfg.ConnConfig.Config)

	return cfg, plan.report, nil
}

// closedPool returns the pool of a store that is not open yet.
func closedPool() guardedPool {
	return guardedPool{pool: nil, rt: roundTrip{deadline: 0, watch: nil, readOnlyTx: false, full: nil}}
}

// Open connects to the database at url and migrates it.
func Open(ctx context.Context, url string, opts ...Option) (*Store, error) {
	cfg, failover, err := poolConfig(url)
	if err != nil {
		return nil, err
	}

	s := &Store{
		tlsPolicy:            tlspolicy.Policy{},
		starts:               startsignal.Hub{},
		pool:                 nil,
		txs:                  closedPool(),
		queries:              nil,
		stagingMu:            sync.Mutex{},
		stagingSchema:        "",
		keepAccessHook:       nil,
		swapHook:             nil,
		swapAfterKeepHook:    nil,
		swapBeforeCommitHook: nil,
		swapBeforeLockHook:   nil,
		betweenProfileReads:  atomic.Pointer[func()]{},
		snapshotBegin:        snapshotBeginQuery(liveSchemaName(cfg.ConnConfig.RuntimeParams["search_path"])),
		swapSharedBegin:      swapSharedBeginQuery(liveSchemaName(cfg.ConnConfig.RuntimeParams["search_path"])),
		beforeLockDelete:     nil,
		afterSequenceCheck:   nil,
		stateLockWait:        0,
		exportBound:          backupBound(),
		binaryVersion:        "",
		gate:                 nil,
		signInFacts:          atomic.Pointer[signinpath.Facts]{},
		kind:                 "",
		noMigrate:            false,
		logger:               slog.New(slog.DiscardHandler),
		tracer:               nil,
		failover:             failover,
		guard:                nil,
		marks:                newLongMarks(),
		reads:                guardedDB{inner: nil, rt: closedPool().rt},
		attemptDeadline:      secret.AttemptDeadline,
		now:                  time.Now,
	}

	pool, err := s.openPool(ctx, cfg, opts)
	if err != nil {
		return nil, err
	}

	s.pool = pool
	s.guard = newPoolGuard(pool, s.logger)

	rt := roundTrip{deadline: statementDeadline, watch: s.guard, readOnlyTx: false, full: poolFull(pool)}
	s.txs = guardedPool{pool: pool, rt: rt}
	s.reads = guardedDB{inner: pool, rt: rt}
	s.queries = db.New(s.reads)
	s.gate = gatestore.New(gateRunner{s: s}, gatestore.WithKindReader(s))

	if err := s.migrate(ctx); err != nil {
		// A read-only check can start during the migration: close the guard
		// first, so it does not outlive Open.
		s.guard.close()
		pool.Close()

		return nil, err
	}

	if err := s.installHousekeepingGrants(ctx); err != nil {
		s.guard.close()
		pool.Close()

		return nil, err
	}

	return s, nil
}

// Close drops a live staging schema (best effort) and closes every connection
// in the pool, so no scratch schema survives the handle. A caller that holds
// a context uses CloseContext instead.
func (s *Store) Close() {
	s.CloseContext(context.Background())
}

// CloseContext is Close with the caller's context. The staging cleanup runs
// detached from ctx (context.WithoutCancel), so a canceled context still drops
// the scratch schema.
func (s *Store) CloseContext(ctx context.Context) {
	s.stagingMu.Lock()
	staging := s.stagingSchema
	s.stagingSchema = ""
	s.stagingMu.Unlock()

	if staging != "" {
		// Best-effort cleanup of the scratch schema after Close.
		_ = s.dropStagingSchema(context.WithoutCancel(ctx), staging) //nolint:errcheck // Best-effort cleanup.
	}

	s.guard.close()
	s.pool.Close()
}

// Ping implements namespace.Store. It maps any driver failure to
// ErrUnavailable without driver text.
//
// A ping that answers also checks each idle connection. A connection of the
// old session that the outage killed still looks open, so a ping that used one
// good connection could answer while a later statement met a dead one. A
// failed ping resets the pool, so a connection that was in use during the
// outage does not return to it.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		s.guard.resetAfterFailedPing(ctx)

		return fmt.Errorf("ping postgres database: %w", namespace.ErrUnavailable)
	}

	if !s.idlePing(ctx) {
		s.guard.resetAfterFailedPing(ctx)

		return fmt.Errorf("ping postgres database: %w", namespace.ErrUnavailable)
	}

	return nil
}

// CheckWritable reports whether the database accepts writes. It reads
// pg_is_in_recovery() and transaction_read_only on one connection of the
// pool. It returns false for a server that refuses writes, and then resets the
// pool, at most once in each resetInterval. It returns an error that wraps
// namespace.ErrUnavailable, with no driver text, when the check cannot run.
func (s *Store) CheckWritable(ctx context.Context) (bool, error) {
	return s.guard.checkWritable(ctx)
}

// FailoverSettings returns the effective failover settings of the pool. They
// hold no part of the URL besides the values of the settings.
func (s *Store) FailoverSettings() FailoverSettings {
	out := s.failover
	out.Settings = slices.Clone(s.failover.Settings)

	return out
}

// PoolResets returns how many times the store reset its pool because a
// connection reached a server that refuses writes.
func (s *Store) PoolResets() uint64 {
	return s.guard.resets.Load()
}

// CreateNamespace implements namespace.Store.
func (s *Store) CreateNamespace(ctx context.Context, ns namespace.Namespace) error {
	return s.inTx(ctx, func(q *db.Queries) error {
		return insertNamespaceRow(ctx, q, codec.ToNamespaceRow(ns))
	})
}

// CreateNamespaceRecording implements audit.NamespaceRecorder. It persists ns
// and appends rec in the audit scope of the new namespace in the same
// transaction. A failed append rolls the whole transaction back.
func (s *Store) CreateNamespaceRecording(ctx context.Context, ns namespace.Namespace, rec audit.Conditional) error {
	fence := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}
	if err := checkFencedEntry(fence, rec.Entry); err != nil {
		return err
	}

	return openTx(ctx, s.inTx, func(open auditlock.Open) error {
		if err := insertNamespaceRow(ctx, open.Queries(), codec.ToNamespaceRow(ns)); err != nil {
			return err
		}

		locked, err := auditlock.Fence(ctx, open, fence)
		if err != nil {
			return err
		}

		if _, _, err := appendConditionalAuditEntry(ctx, locked, rec); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
}

// GetNamespace implements namespace.Store.
func (s *Store) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	row, err := s.queries.GetNamespace(ctx, name.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	if err != nil {
		return namespace.Namespace{}, fmt.Errorf("select namespace: %w", err)
	}

	return codec.FromNamespaceRow(codec.NamespaceRow(row)), nil
}

// SetOverridesRecording implements audit.NamespaceRecorder. It replaces the
// override switches of the namespace and appends e with the old and the new
// values in one fenced transaction. The row lock of the namespace orders
// the writes, so no concurrent write can make the entry name a stale value.
func (s *Store) SetOverridesRecording(
	ctx context.Context, name namespace.Name, ov namespace.Overrides, fence namespace.Fence, e audit.Entry,
) error {
	if err := checkFencedEntry(fence, e); err != nil {
		return err
	}

	// Defense in depth: the caller takes the fence from the namespace that it
	// names. This check stays so that a new caller cannot write the switches of
	// one namespace under the fence of another: the fence check of the
	// transaction compares the row of the fence only.
	if err := settingFenceBinds(name, fence); err != nil {
		return err
	}

	return s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		return setOverridesRecording(ctx, locked, name, ov, e)
	})
}

// setOverridesRecording writes ov to the row of the namespace called name and
// appends e with the changes. It writes nothing when the row already holds ov.
func setOverridesRecording(
	ctx context.Context, locked auditlock.Tx, name namespace.Name, ov namespace.Overrides, e audit.Entry,
) error {
	q := locked.Queries()

	row, err := q.GetNamespace(ctx, name.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return namespace.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("select namespace: %w", err)
	}

	old := codec.FromNamespaceRow(codec.NamespaceRow(row)).Overrides
	if old == ov {
		return nil
	}

	n, err := q.SetNamespaceOverrides(ctx, db.SetNamespaceOverridesParams{
		AllowForcedWrites:   ov.Forced,
		AllowUnlockedWrites: ov.Unlocked,
		Name:                name.String(),
	})
	if err != nil {
		return fmt.Errorf("update namespace overrides: %w", err)
	}

	// Defense in depth: the read above found the row, and the transaction
	// locks it. This check relies on neither, and stays so that a write that
	// changed no row never gets an entry.
	if n == 0 {
		return namespace.ErrNotFound
	}

	// The entry is a copy, but its changes share the array of the caller.
	e.Changes = append(slices.Clone(e.Changes), audit.OverrideChanges(old, ov)...)

	if _, err := appendAuditEntry(ctx, locked, e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// ListNamespaces implements namespace.Store.
func (s *Store) ListNamespaces(ctx context.Context) ([]namespace.Namespace, error) {
	rows, err := s.queries.ListNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("select namespaces: %w", err)
	}

	out := make([]namespace.Namespace, 0, len(rows))
	for _, row := range rows {
		out = append(out, codec.FromNamespaceRow(codec.NamespaceRow(row)))
	}

	return out, nil
}

// CreateStack implements stack.Store with a fenced insert. Tags go to the
// stack_tags table, keyed by the new stack ID. The inventory entry is written
// in the same transaction.
func (s *Store) CreateStack(ctx context.Context, st stack.Stack, fence namespace.Fence) error {
	return s.inSharedAppendTx(ctx, fence, func(locked auditlock.Tx) error {
		return createStackRows(ctx, locked, st, causeOfCreate(fence))
	})
}

// CreateStackPlaced implements stack.PlacedStore. The stack, its tags, its
// inventory entry, its membership of the collection and the audit entry of the
// placement share one fenced transaction.
func (s *Store) CreateStackPlaced(
	ctx context.Context, st stack.Stack, p stack.Placement, fence namespace.Fence,
) error {
	// Defense in depth: the service and the handler check the placement too.
	// This check stays so that a new caller of the store cannot make a stack
	// that no collection holds.
	if !p.Complete(st.Ref.Namespace) {
		return collection.ErrNoCollection
	}

	e := p.Entry
	// The entry of the create names the stable ID of the new stack, so that
	// it still names the stack after a rename. The store sets it from the
	// stack that it writes, whatever the caller set.
	e.ObjectID = st.ID.String()

	return s.inLockedFencedAuditedTxWith(ctx, fence, &e, func(locked auditlock.Tx) error {
		q := locked.Queries()

		if err := createStackRows(ctx, locked, st, causeOfEntry(fence, e)); err != nil {
			return err
		}

		if err := setUnitCollection(ctx, q, placementMove(st, p), e); err != nil {
			return placementCollectionError("set placement collection", p.CollectionID, err)
		}

		return nil
	})
}

// placementMove returns the move that puts the new stack st in the collection
// of p: the stack has no collection yet.
func placementMove(st stack.Stack, p stack.Placement) collection.Move {
	return collection.Move{
		Unit: collection.UnitRef{
			Namespace: st.Ref.Namespace, Tool: "pulumi", Name: st.Ref.Project.String() + "/" + st.Ref.Stack.String(),
		},
		From: "", To: p.Collection, ToID: p.CollectionID, EndsLock: false,
	}
}

// createStackRows inserts the stack, its tags and its inventory entry in the
// transaction of q.
func createStackRows(ctx context.Context, locked auditlock.Tx, st stack.Stack, cause unitCause) error {
	q := locked.Queries()

	// Defense in depth: the handler and the service check the tags too. This
	// check stays so that a new caller of the store cannot write a tag value
	// that one dialect refuses or stores in another way than the other
	// dialect does; it does not rely on them.
	if err := stack.CheckTagValues(st.Tags); err != nil {
		return err
	}

	row := codec.ToStackRow(st)

	n, err := q.CreateStack(ctx, db.CreateStackParams(row))
	if err != nil {
		return fmt.Errorf("insert stack: %w", err)
	}

	if n == 0 {
		return stack.ErrAlreadyExists
	}

	if tagsErr := insertStackTags(ctx, q, row.ID, st.Tags); tagsErr != nil {
		return tagsErr
	}

	err = publishStackInventory(
		ctx,
		q,
		st.Ref,
		unitWrite{unitID: row.ID, atMs: row.UpdatedAtMs, kind: inventory.ChangeCreated},
	)
	if err != nil {
		return err
	}

	// The first rule of the new stack commits with the stack, or neither does.
	return writeNewUnitRule(ctx, locked, newUnit{
		At: st.CreatedAt, Namespace: st.Ref.Namespace, Tool: inventoryTool, Name: stackUnitName(st.Ref), ID: row.ID,
		Cause: cause,
	})
}

// GetStack implements stack.Store. One statement reads the stack and its
// tags, so the read needs no transaction.
func (s *Store) GetStack(ctx context.Context, ref stack.Ref) (stack.Stack, error) {
	row, err := s.queries.GetStackWithTags(ctx, db.GetStackWithTagsParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.Stack{}, stack.ErrNotFound
	}

	if err != nil {
		return stack.Stack{}, fmt.Errorf("select stack: %w", readConflict(err))
	}

	// The query builds both arrays from the same rows in the same order, so
	// arrays of two lengths are a corrupt row.
	if len(row.TagNames) != len(row.TagValues) {
		return stack.Stack{}, fmt.Errorf("%w: stack %q has %d tag names and %d tag values",
			codec.ErrCorruptRow, row.ID, len(row.TagNames), len(row.TagValues))
	}

	tags := make(map[string]string, len(row.TagNames))
	for i, name := range row.TagNames {
		tags[name] = row.TagValues[i]
	}

	st := codec.FromStackRow(codec.StackRow{
		Namespace:   row.Namespace,
		Project:     row.Project,
		Name:        row.Name,
		ID:          row.ID,
		Version:     row.Version,
		CreatedAtMs: row.CreatedAtMs,
		UpdatedAtMs: row.UpdatedAtMs,
	}, tags)
	st.NamespaceID = namespace.ID(row.NamespaceID)

	return st, nil
}

// UpdateStackTags implements stack.Store: it replaces every tag row of the
// stack, keyed by its stable ID, and stamps u.UpdatedAt. The inventory entry is
// written in the same transaction, and so is the audit entry u.Entry with one change
// for each tag key that the update adds, removes or changes. An update that
// changes no key appends no entry.
func (s *Store) UpdateStackTags(
	ctx context.Context, ref stack.Ref, u stack.TagUpdate, fence namespace.Fence,
) error {
	// Defense in depth: the service and the handler build a valid entry too;
	// this check stays so that a new caller cannot skip the audit entry.
	if err := checkFencedEntry(fence, u.Entry); err != nil {
		return err
	}

	// Defense in depth: the handler and the service check the tags too. This
	// check stays so that a new caller of the store cannot write a tag value
	// that one dialect refuses or stores in another way than the other
	// dialect does; it does not rely on them.
	if err := stack.CheckTagValues(u.Tags); err != nil {
		return err
	}

	return s.inSharedAppendTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		id, err := q.GetStackID(ctx, db.GetStackIDParams{
			Namespace: ref.Namespace.String(),
			Project:   ref.Project.String(),
			Name:      ref.Stack.String(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return stack.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("select stack ID: %w", err)
		}

		before, err := stackTags(ctx, q, id)
		if err != nil {
			return err
		}

		// Check the entry, with the changes that it will hold, before the first
		// write: a hostile tag key returns audit.ErrInvalidEntry, and no driver
		// error for the key hides it.
		entries, err := tagChangeEntries(u.Entry, id, stack.TagChanges(before, u.Tags))
		if err != nil {
			return err
		}

		if err := replaceStackTags(ctx, locked, id, u, entries); err != nil {
			return err
		}

		return publishStackInventory(
			ctx,
			q,
			ref,
			unitWrite{unitID: id, atMs: codec.Millis(u.UpdatedAt), kind: inventory.ChangeChanged},
		)
	})
}

// stackTags reads the tag rows of one stack ID into a map.
func stackTags(ctx context.Context, q *db.Queries, id string) (map[string]string, error) {
	rows, err := q.GetStackTags(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("select stack tags: %w", err)
	}

	tags := make(map[string]string, len(rows))
	for _, row := range rows {
		tags[row.Name] = row.Value
	}

	return tags, nil
}

// replaceStackTags replaces the tag rows of the stack ID with u.Tags, stamps
// the stack and appends the entries of the update, in the transaction of q.
func replaceStackTags(
	ctx context.Context,
	locked auditlock.Tx,
	id string,
	u stack.TagUpdate,
	entries []audit.Entry,
) error {
	q := locked.Queries()

	if err := q.DeleteStackTags(ctx, id); err != nil {
		return fmt.Errorf("delete stack tags: %w", err)
	}

	touchErr := q.TouchStack(ctx, db.TouchStackParams{
		UpdatedAtMs: codec.Millis(u.UpdatedAt),
		ID:          id,
	})
	if touchErr != nil {
		return fmt.Errorf("stamp stack: %w", touchErr)
	}

	if err := insertStackTags(ctx, q, id, u.Tags); err != nil {
		return err
	}

	for i := range entries {
		if _, err := appendAuditEntry(ctx, locked, entries[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// tagChangeEntries returns the audit entries of a tag update: e with the
// stable stack ID and one batch of changes (stack.TagChangeBatches) each,
// ready to append. It returns no entry when changes is empty. It returns
// audit.ErrInvalidEntry when an entry with its changes fails validation, for
// example for a tag key that holds a line break, a hidden character, invalid
// UTF-8 or too many bytes.
//
// Defense in depth: the service checks the tag names, and the audit package
// checks each change text. This check stays so that a caller of the store
// cannot write a change that no other layer saw.
func tagChangeEntries(e audit.Entry, id string, changes []audit.Change) ([]audit.Entry, error) {
	batches := stack.TagChangeBatches(changes)
	entries := make([]audit.Entry, 0, len(batches))

	for _, batch := range batches {
		entry := e
		entry.ObjectID = id
		entry.Changes = batch

		if err := entry.Validate(); err != nil {
			return nil, fmt.Errorf("audit entry: %w", err)
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

// insertStackTags writes one row per tag, keyed by the stack ID. A nil or
// empty map writes nothing, which clears the tags.
func insertStackTags(ctx context.Context, q *db.Queries, id string, tags map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(tags)) {
		tagErr := q.CreateStackTag(ctx, db.CreateStackTagParams{
			StackID: id,
			Name:    name,
			Value:   tags[name],
		})
		if tagErr != nil {
			return fmt.Errorf("insert stack tag: %w", tagErr)
		}
	}

	return nil
}

// stackNameChangeKey is the audit change key of a stack name.
const stackNameChangeKey = "name"

// RenameStack implements stack.Store. It renames the stack without moving its
// history, checkpoint or events: child rows key on the stable stack ID. The
// inventory keeps one entry for the same stack ID, under the new name, in the
// same transaction. It appends the audit entry e in that transaction, with the
// stable stack ID and the old and the new name. It returns ErrNotFound if no
// live stack has oldRef, and ErrUpdateConflict while a mutating update of the
// stack runs.
func (s *Store) RenameStack(
	ctx context.Context, oldRef stack.Ref, newName stack.Name, fence namespace.Fence, e audit.Entry,
) error {
	if newName == oldRef.Stack {
		// Defense in depth: the service builds a valid entry too; this check
		// stays so that a new caller cannot skip it.
		if err := checkFencedEntry(fence, e); err != nil {
			return err
		}

		return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
			return confirmStackPresent(ctx, q, oldRef)
		})
	}

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		stackID, err := refuseRename(ctx, q, oldRef, newName)
		if err != nil {
			return err
		}

		oldName := oldRef.Stack.String()
		e.ObjectID = stackID
		e.Changes = []audit.Change{{
			Key: stackNameChangeKey, Old: &oldName, New: newName.String(), Layer: "", TakesEffect: "",
		}}

		n, err := q.RenameStack(ctx, db.RenameStackParams{
			Name:      newName.String(),
			Namespace: oldRef.Namespace.String(),
			Project:   oldRef.Project.String(),
			Name_2:    oldRef.Stack.String(),
		})
		if err != nil {
			return fmt.Errorf("rename stack: %w", err)
		}

		if n == 0 {
			return stack.ErrNotFound
		}

		if removeErr := removeStackInventory(ctx, q, oldRef); removeErr != nil {
			return removeErr
		}

		newRef := stack.Ref{Namespace: oldRef.Namespace, Project: oldRef.Project, Stack: newName}
		row, err := q.GetStack(ctx, db.GetStackParams{
			Namespace: newRef.Namespace.String(),
			Project:   newRef.Project.String(),
			Name:      newRef.Stack.String(),
		})
		if err != nil {
			return fmt.Errorf("read renamed stack: %w", err)
		}

		return publishStackInventory(
			ctx,
			q,
			newRef,
			unitWrite{unitID: row.ID, atMs: row.UpdatedAtMs, kind: inventory.ChangeRenamed},
		)
	})
}

// refuseRename returns ErrNotFound when no live stack has oldRef,
// ErrUpdateConflict while a mutating update of the stack runs, and
// ErrAlreadyExists when newName names a stack of the same project. A running
// update addresses the stack by its name. A rename under it would leave the
// update with a name that no stack has: its checkpoint saves would fail and
// the stack would stay locked by the update. On success it returns the stable
// ID of the stack.
func refuseRename(ctx context.Context, q *db.Queries, oldRef stack.Ref, newName stack.Name) (string, error) {
	// The stack lock serializes this check with StartUpdate. Without it, a
	// start could commit between the count and the rename, and the update
	// would run under a name that no stack has.
	locked, err := lockStack(ctx, q, oldRef)
	if errors.Is(err, stack.ErrUpdateNotFound) {
		return "", stack.ErrNotFound
	}

	if err != nil {
		return "", err
	}

	if runErr := refuseRunningStack(ctx, q, locked.ID); runErr != nil {
		return "", runErr
	}

	// The import that the Pulumi CLI does after a rename is a write, which the
	// hold refuses. So the rename is refused first, and no stack stays half
	// renamed.
	holdErr := refuseAnyUnderHold(ctx, q, holdUnitOfStack(oldRef, locked.ID), stack.ErrUpdateConflict)
	if holdErr != nil {
		return "", holdErr
	}

	if takenErr := rejectTakenName(ctx, q, oldRef, newName); takenErr != nil {
		return "", takenErr
	}

	return locked.ID, nil
}

// confirmStackPresent returns nil when ref exists and ErrNotFound otherwise.
// It answers a rename that keeps the current name.
func confirmStackPresent(ctx context.Context, q *db.Queries, ref stack.Ref) error {
	params := db.GetStackParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	}

	_, err := q.GetStack(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("read stack: %w", err)
	}

	return nil
}

// rejectTakenName returns ErrAlreadyExists when newName already names a stack
// of the same project.
func rejectTakenName(ctx context.Context, q *db.Queries, oldRef stack.Ref, newName stack.Name) error {
	params := db.GetStackParams{
		Namespace: oldRef.Namespace.String(),
		Project:   oldRef.Project.String(),
		Name:      newName.String(),
	}

	_, err := q.GetStack(ctx, params)
	if err == nil {
		return stack.ErrAlreadyExists
	}

	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("check new stack name: %w", err)
	}

	return nil
}

// DeleteStack implements stack.Store. It soft-deletes the stack in one fenced
// transaction (ADR 47): it frees the name, keeps the updates, checkpoints,
// events, tags and wrapped data key, and removes the inventory entry. When
// the latest checkpoint manages resources, it returns ErrHasResources and
// changes nothing. It answers from guard, which the service counted outside
// the transaction. A guard naming another checkpoint returns
// ErrConcurrentModification so the service recounts once. It returns
// ErrNotFound if no live stack has ref, and ErrUpdateConflict while a
// mutating update of the stack runs. While a manual lock covers the stack,
// its collection or its namespace, the error also matches manuallock.ErrLocked.
// The stack row is locked before the running check, so a concurrent start
// or save either wins the lock and the delete conflicts, or waits and then
// finds no stack. A concurrent create of an update takes no stack lock. When
// it read the stack before the delete committed, its row stays with the
// deleted stack and never starts, because a start finds the stack by name.
func (s *Store) DeleteStack(
	ctx context.Context,
	ref stack.Ref,
	fence namespace.Fence,
	guard stack.DeleteGuard,
	d inventory.Deletion,
) error {
	// Defense in depth: the transaction checks the audit scope against the
	// fence. A direct caller can still supply a reference in another namespace.
	if ref.Namespace != fence.Namespace {
		return namespace.ErrFenced
	}

	e := d.Entry

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		locked, err := lockStack(ctx, q, ref)
		if errors.Is(err, stack.ErrUpdateNotFound) {
			return stack.ErrNotFound
		}

		if err != nil {
			return err
		}

		if err := refuseStackDeleteUnderLock(ctx, q, ref); err != nil {
			return err
		}

		if err := refuseAnyUnderHold(ctx, q, holdUnitOfStack(ref, locked.ID), stack.ErrUpdateConflict); err != nil {
			return err
		}

		if err := refuseRunningStack(ctx, q, locked.ID); err != nil {
			return err
		}

		if err := refuseResourcedStack(ctx, q, locked.ID, guard); err != nil {
			return err
		}

		source := graph.Unit{Namespace: ref.Namespace, Tool: stack.InventoryTool, ID: locked.ID}
		if err := checkFollowers(ctx, q, &e, source, triggerstore.NormalDelete); err != nil {
			return err
		}

		e.ObjectID = locked.ID

		return softDeleteStack(ctx, q, ref, locked.ID, d)
	})
}

// ForceDeleteStack implements stack.Store. It soft-deletes the stack as
// DeleteStack does, even when the latest checkpoint manages resources. It
// returns ErrNotFound if no live stack has ref, and ErrUpdateConflict while a
// mutating update of the stack runs. While a manual lock covers the stack,
// its collection or its namespace, the error also matches manuallock.ErrLocked.
func (s *Store) ForceDeleteStack(
	ctx context.Context, ref stack.Ref, fence namespace.Fence, d inventory.Deletion,
) error {
	// Defense in depth: the transaction checks the audit scope against the
	// fence. A direct caller can still supply a reference in another namespace.
	if ref.Namespace != fence.Namespace {
		return namespace.ErrFenced
	}

	e := d.Entry

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		locked, err := lockStack(ctx, q, ref)
		if errors.Is(err, stack.ErrUpdateNotFound) {
			return stack.ErrNotFound
		}

		if err != nil {
			return err
		}

		if err := refuseStackDeleteUnderLock(ctx, q, ref); err != nil {
			return err
		}

		if err := refuseAnyUnderHold(ctx, q, holdUnitOfStack(ref, locked.ID), stack.ErrUpdateConflict); err != nil {
			return err
		}

		if err := refuseRunningStack(ctx, q, locked.ID); err != nil {
			return err
		}

		source := graph.Unit{Namespace: ref.Namespace, Tool: stack.InventoryTool, ID: locked.ID}
		if err := checkFollowers(ctx, q, &e, source, triggerstore.ForcedDelete); err != nil {
			return err
		}

		e.ObjectID = locked.ID

		return softDeleteStack(ctx, q, ref, locked.ID, d)
	})
}

// refuseRunningStack returns the error of stack.RunningUpdateConflict, which
// matches ErrUpdateConflict and names the running update when its ID is
// valid, while a mutating update of the stack with stackID runs. The caller
// holds the stack lock.
func refuseRunningStack(ctx context.Context, q *db.Queries, stackID string) error {
	active, err := q.RunningMutatingUpdate(ctx, stackID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read the running update: %w", err)
	}

	return stack.RunningUpdateConflict(active)
}

// refuseResourcedStack returns ErrHasResources when the latest checkpoint of
// the stack with stackID manages resources. It answers from guard, which the
// service counted outside the transaction: a guard naming another checkpoint
// returns ErrConcurrentModification so the service recounts once. It reads
// only the latest row, never a blob. The caller holds the stack lock.
func refuseResourcedStack(
	ctx context.Context, q *db.Queries, stackID string, guard stack.DeleteGuard,
) error {
	row, err := q.GetLatestCheckpoint(ctx, stackID)
	if errors.Is(err, pgx.ErrNoRows) {
		return checkNoCheckpoint(guard)
	}

	if err != nil {
		return fmt.Errorf("read latest checkpoint: %w", err)
	}

	return checkGuard(guard, row.UpdateID, row.Digest)
}

// checkNoCheckpoint answers a delete with no checkpoint row: a guard that
// counted one means a checkpoint landed after the count.
func checkNoCheckpoint(guard stack.DeleteGuard) error {
	if guard.HasCheckpoint {
		return stack.ErrConcurrentModification
	}

	return nil
}

// checkGuard answers a delete of a checkpoint row from the domain count in
// guard: a guard naming another checkpoint means a save landed after the
// count, so the caller recounts once.
func checkGuard(guard stack.DeleteGuard, updateID string, digest []byte) error {
	if !guard.HasCheckpoint || string(guard.UpdateID) != updateID || !equalDigest(guard.Digest, digest) {
		return stack.ErrConcurrentModification
	}

	if guard.HasResources {
		return stack.ErrHasResources
	}

	return nil
}

// equalDigest reports whether digest holds the checkpoint digest column.
func equalDigest(digest [32]byte, column []byte) bool {
	if len(column) != len(digest) {
		return false
	}

	for i := range digest {
		if digest[i] != column[i] {
			return false
		}
	}

	return true
}

// softDeleteStack marks the stack with stackID deleted at the time at (ADR
// 47). It moves the name to deleted_name, so the name is free at once, and
// keeps the updates, checkpoints, events, tags and wrapped data key until the
// final delete. It moves the inventory entry to the deleted units, so the
// stack leaves the live inventory. It returns ErrNotFound when no live stack
// has stackID.
func softDeleteStack(
	ctx context.Context,
	q *db.Queries,
	ref stack.Ref,
	stackID string,
	d inventory.Deletion,
) error {
	n, err := q.SoftDeleteStack(ctx, db.SoftDeleteStackParams{
		DeletedAtMs: pgtype.Int8{Int64: d.Entry.At.UnixMilli(), Valid: true},
		ID:          stackID,
	})
	if err != nil {
		return fmt.Errorf("delete stack: %w", err)
	}

	if n == 0 {
		return stack.ErrNotFound
	}

	return moveStackInventoryToDeleted(ctx, q, ref, stackID, d)
}

// ListStacks implements stack.Store. Tags come from one query for the whole
// namespace, not one query per stack.
func (s *Store) ListStacks(ctx context.Context, filter stack.Filter) ([]stack.Stack, error) {
	var out []stack.Stack

	// One snapshot, so the stacks and their tags come from one state.
	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		out, err = listStacks(ctx, q, filter)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// listStacks is ListStacks on the queries of one snapshot.
func listStacks(ctx context.Context, q *db.Queries, filter stack.Filter) ([]stack.Stack, error) {
	if filter.Project == "" {
		rows, err := q.ListStacksInNamespace(ctx, filter.Namespace.String())
		if err != nil {
			return nil, fmt.Errorf("select stacks: %w", err)
		}

		out := make([]stack.Stack, 0, len(rows))

		if len(rows) == 0 {
			return out, nil
		}

		tags, err := stackTagMap(ctx, q, filter.Namespace.String())
		if err != nil {
			return nil, err
		}

		for _, row := range rows {
			out = append(out, codec.FromStackRow(codec.StackRow{
				Namespace:   row.Namespace,
				Project:     row.Project,
				Name:        row.Name,
				ID:          row.ID,
				Version:     row.Version,
				CreatedAtMs: row.CreatedAtMs,
				UpdatedAtMs: row.UpdatedAtMs,
			}, tags[row.ID]))
		}

		return out, nil
	}

	rows, err := q.ListStacksInProject(ctx, db.ListStacksInProjectParams{
		Namespace: filter.Namespace.String(),
		Project:   filter.Project.String(),
	})
	if err != nil {
		return nil, fmt.Errorf("select stacks: %w", err)
	}

	out := make([]stack.Stack, 0, len(rows))

	if len(rows) == 0 {
		return out, nil
	}

	tags, err := stackTagMap(ctx, q, filter.Namespace.String())
	if err != nil {
		return nil, err
	}

	for _, row := range rows {
		out = append(out, codec.FromStackRow(codec.StackRow{
			Namespace:   row.Namespace,
			Project:     row.Project,
			Name:        row.Name,
			ID:          row.ID,
			Version:     row.Version,
			CreatedAtMs: row.CreatedAtMs,
			UpdatedAtMs: row.UpdatedAtMs,
		}, tags[row.ID]))
	}

	return out, nil
}

// stackTagMap reads every tag row of the namespace in one query, keyed by
// stack ID.
func stackTagMap(ctx context.Context, q *db.Queries, ns string) (map[string]map[string]string, error) {
	rows, err := q.ListStackTagsInNamespace(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("select stack tags: %w", err)
	}

	out := make(map[string]map[string]string, len(rows))

	for _, row := range rows {
		m := out[row.StackID]
		if m == nil {
			m = make(map[string]string)
			out[row.StackID] = m
		}

		m[row.Name] = row.Value
	}

	return out, nil
}

// writeLockClass is the first key of the advisory lock that orders the
// writes against a change of the installation state. Each write transaction
// takes the shared form, and an enter or a leave of maintenance mode takes the
// exclusive form, so an enter waits for the writes in flight. The second key
// is the schema, so two installations in one database do not wait for each
// other ("main" in ASCII).
const writeLockClass int32 = 0x6d61696e

// blobDeleteLockClass is the first key of the advisory lock that orders the
// take of a blob delete lease against the start of the work that the lease
// holds back ("blob" in ASCII). A take transaction takes the shared form
// before it reads the running work, and each transaction that writes a
// running backup row or a checking or applying restore row takes the
// exclusive form before that write. So the take sees every row that the lock
// ordered before it, and the write waits for the take: a take and a start
// cannot interleave, and a deleter that holds a lease never started after the
// work that it must wait for. The second key is the schema, so two
// installations in one database do not wait for each other.
const blobDeleteLockClass int32 = 0x626c6f62

// writeLockSQL takes the shared form of the write lock for this transaction.
const writeLockSQL = `SELECT pg_advisory_xact_lock_shared($1, hashtext(current_schema()))`

// readStateSQL reads the installation state. A later statement than the
// lock, so a READ COMMITTED snapshot cannot be older than the lock: a write
// that waited for an enter reads maintenance mode.
//
// The statement also returns the minimum binary versions that the migrations
// record, so a write of a binary below the minimum fails in its own
// transaction (see minimumsSQL).
const readStateSQL = `SELECT
	(SELECT state FROM installation WHERE id = 1),
	` + minimumsSQL

// minimumsSQL is the column of the read-state statements that returns the
// distinct minimum binary versions that schema_migrations records. Go takes
// the highest one with schema.HighestMinimum, because the comparison of
// versions has rules (pre-release identifiers) that SQL does not have. The
// column is NULL when no migration sets a minimum.
const minimumsSQL = `(SELECT array_agg(DISTINCT min_binary_version) FROM schema_migrations
		WHERE min_binary_version <> '')`

// readStateAndFenceSQL reads the installation state and the failover version
// of the namespace in one statement, and holds the namespace row FOR SHARE so
// a promotion waits until the transaction ends.
const readStateAndFenceSQL = `SELECT
	(SELECT state FROM installation WHERE id = 1),
	(SELECT failover_version FROM namespaces WHERE name = $1 FOR SHARE),
	` + minimumsSQL

// inTx runs fn in a write transaction. It first takes the shared write lock
// and reads the installation state, so a write fails with
// maintenance.ErrInMaintenance on every instance as soon as one instance
// enters maintenance mode, without a wait for a cache. It fails closed: a
// read error fails the write with maintenance.ErrUnavailable. The writes of a
// restore and of the control tables use inControlTx instead.
//
// Never start a checked transaction (inTx, inFencedTx or any helper built on
// them) from inside fn, and never call a Store method that does. The outer
// transaction holds the shared write lock; the inner one asks for it again,
// and it queues behind an enter that waits for the outer one: a deadlock.
// Take the state check once, in the outermost transaction.
func (s *Store) inTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return s.runTx(ctx, fn, func(tx pgx.Tx) error {
		_, err := readWritable(ctx, tx, readStateSQL, nil, s.binaryVersion)

		return err
	})
}

// inControlTx runs fn in a transaction with no installation state check. The
// writes of a restore and of the control tables (the installation state,
// backups, restores, durable operations, schedules, heartbeats and the audit
// chain) must run while the installation is in maintenance mode. The control
// path is for the writes that keep the installation able to enter, leave and
// restore from maintenance mode, and that record what happens. Each caller is
// a write that maintenance mode must not refuse. It does not check the minimum
// binary version either, so only a write that an old binary needs to stop
// cleanly uses it, or a write that records what happened. A write that changes
// domain data or runs work uses inMinimumTx.
//
// Never start a checked transaction (inTx, inFencedTx or any helper built on
// them) from inside fn, and never call a Store method that does. The outer
// transaction holds the shared write lock; the inner one asks for it again,
// and it queues behind an enter that waits for the outer one: a deadlock.
// Take the state check once, in the outermost transaction.
func (s *Store) inControlTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return s.runTx(ctx, fn, nil)
}

// inMinimumTx runs fn in a control transaction that refuses a binary below the
// minimum binary version of the schema. It reads the minimum in the same
// transaction as fn, before fn runs, and it reads no installation state, so
// maintenance mode does not refuse it. A control write that changes domain
// data or runs work uses it, so a worker of an old binary, which a rolling
// deploy leaves running, cannot claim or run an operation. A control write
// that an old binary needs to stop cleanly uses inControlTx.
//
// The same rule about nested transactions as for inControlTx applies.
func (s *Store) inMinimumTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return s.runTx(ctx, fn, func(tx pgx.Tx) error { return s.checkTxMinimum(ctx, tx) })
}

// inSwapSharedTx is inMinimumTx with the swap lock in ACCESS SHARE mode as the
// first lock of the transaction, as a snapshot read takes it. A control write
// of a row that the swap of a restore copies uses it: the swap and the write
// never overlap. A lock on the row or on its table is not enough, because a
// write that waited for it can still name the table that the swap replaced.
//
// The lock goes in the message of BEGIN, so it costs no round trip.
func (s *Store) inSwapSharedTx(ctx context.Context, fn func(q *db.Queries) error) error {
	opts := writeTxOptions()
	opts.BeginQuery = s.swapSharedBegin

	err := pgx.BeginTxFunc(ctx, s.txs, opts, func(tx pgx.Tx) error {
		if err := s.checkTxMinimum(ctx, tx); err != nil {
			return err
		}

		return fn(s.queries.WithTx(tx))
	})
	if err != nil {
		return fmt.Errorf("transaction: %w", err)
	}

	return nil
}

// writeTxOptions returns the options of a write transaction: READ COMMITTED,
// READ WRITE. The transaction pins the level, so a server default of REPEATABLE
// READ does not change it. A write takes a lock first (the shared write lock,
// the namespace row FOR UPDATE or the advisory lock of the scope @server) and
// then reads the rows that it counts or checks. Under READ COMMITTED each later
// statement takes a new snapshot, so a write that waited sees the rows that the
// write before it committed. Under REPEATABLE READ the snapshot is taken before
// the wait, and two writes can both pass a check.
func writeTxOptions() pgx.TxOptions {
	return pgx.TxOptions{
		IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite, DeferrableMode: pgx.NotDeferrable,
		BeginQuery: "", CommitQuery: "",
	}
}

// runTx runs before, when set, and then fn in one transaction at the level of
// writeTxOptions.
func (s *Store) runTx(ctx context.Context, fn func(q *db.Queries) error, before func(tx pgx.Tx) error) error {
	return s.runTxHandle(ctx, func(_ pgx.Tx, q *db.Queries) error { return fn(q) }, before)
}

// runTxHandle is runTx with the transaction handle, for a caller that runs
// statements of its own, such as a savepoint, in the transaction of fn.
func (s *Store) runTxHandle(
	ctx context.Context, fn func(tx pgx.Tx, q *db.Queries) error, before func(tx pgx.Tx) error,
) error {
	return s.runAttemptTx(ctx, nil, func(tx pgx.Tx) error {
		if before != nil {
			if err := before(tx); err != nil {
				return err
			}
		}

		return fn(tx, s.queries.WithTx(tx))
	})
}

// runAttemptTx distinguishes an item key deadline from the hold limit before
// logging a timeout, including one at commit. A write without a key passes nil.
func (s *Store) runAttemptTx(ctx context.Context, attempt *itemKeyAttempt, fn func(pgx.Tx) error) error {
	err := pgx.BeginTxFunc(ctx, s.txs, writeTxOptions(), fn)
	if err != nil {
		err = attempt.attemptError(err)
		s.logHoldLimit(ctx, err)

		return fmt.Errorf("transaction: %w", err)
	}

	return nil
}

// readWritable takes the shared write lock and then reads readSQL in one
// round trip, as two statements. Each statement has its own READ COMMITTED
// snapshot, so the read comes after the lock: a write that waited for an
// enter reads maintenance mode. readSQL returns the installation state in its
// first column and the minimum binary versions of the schema in its last
// column. With fenceName set, it takes the namespace name as its only
// argument and returns the failover version in the second column, which
// readWritable returns (nil for a missing namespace row).
//
// It returns maintenance.ErrInMaintenance in maintenance mode, a
// *schema.MinimumError when binaryVersion is below the highest minimum, and
// maintenance.ErrUnavailable when the state cannot be read, the row is
// missing or the stored value is unknown: a write never passes on a read error.
func readWritable(
	ctx context.Context, tx pgx.Tx, readSQL string, fenceName *string, binaryVersion string,
) (*int64, error) {
	return readWritableOrdered(ctx, tx, writableRead{sql: readSQL, order: "", fenceName: fenceName}, binaryVersion)
}

// writableRead is what readWritableOrdered runs after it takes the write lock: the
// statement order, which can be empty and which takes a lock, then the shared form of the
// write queue of fenceName, when it is set, and then the read sql. Each one takes
// fenceName, when it is set, as its only argument.
type writableRead struct {
	fenceName *string
	sql       string
	order     string
}

// readWritableOrdered is readWritable that takes the lock of read.order before the read,
// in the same round trip. The write fails when that statement fails or takes no lock.
func readWritableOrdered(ctx context.Context, tx pgx.Tx, read writableRead, binaryVersion string) (*int64, error) {
	row, err := read.send(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read installation state postgres database: %w", readStateCause(ctx, err))
	}

	if row.state == nil {
		return nil, fmt.Errorf(
			"read installation state postgres database: row is missing: %w",
			maintenance.ErrUnavailable,
		)
	}

	parsed, err := maintenance.ParseState(*row.state)
	if err != nil {
		return nil, fmt.Errorf("read installation state postgres database: %w", maintenance.ErrUnavailable)
	}

	if parsed == maintenance.StateMaintenance {
		return nil, maintenance.ErrInMaintenance
	}

	if err := checkWriteMinimum(row.minimums, binaryVersion); err != nil {
		return nil, err
	}

	return row.version, nil
}

// readStateCause returns the error that a write reports when its first round trip
// failed with err. A caller that went away while the write waited for a lock says
// nothing about the state. A database that does not answer is not a state that cannot
// be read: the write is temporary, and the client tries it again.
func readStateCause(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("wait for the read: %w", ctxErr)
	}

	// A statement that did not run, or that took no lock, says nothing about the
	// state either.
	if errors.Is(err, errPlaceholders) || errors.Is(err, errNoOrderLock) || errors.Is(err, auditlock.ErrNoQueue) {
		return err
	}

	if unavailable := translate(err); storeerr.Is(unavailable) {
		return unavailable
	}

	return maintenance.ErrUnavailable
}

// errNoOrderLock reports a connection with no search path. The lock that orders the
// appends of a namespace has no key there.
var errNoOrderLock = errors.New("the connection has no search path, so the append has no lock")

// takeOrderLock reads the answer of a statement that takes a lock of a namespace. It
// returns none when the statement took no lock, so no write continues without it.
func takeOrderLock(results pgx.BatchResults, none error) error {
	tag, err := results.Exec()
	if err != nil {
		return fmt.Errorf("lock the namespace: %w", err)
	}

	if tag.RowsAffected() != 1 {
		return none
	}

	return nil
}

// writableRow is the answer of the read of a writableRead.
type writableRow struct {
	state    *string
	version  *int64
	minimums []string
}

// send takes the write lock and runs the statements of r in one round trip.
func (r writableRead) send(ctx context.Context, tx pgx.Tx) (writableRow, error) {
	var (
		batch pgx.Batch
		out   writableRow
	)

	args := []any{}
	if r.fenceName != nil {
		args = append(args, *r.fenceName)
	}

	err := statementOf(writeLockSQL).queue(&batch, writeLockClass)
	if r.order != "" {
		err = errors.Join(err, statementOf(r.order).queue(&batch, args...))
	}

	if r.fenceName != nil {
		err = errors.Join(err, statementOf(auditlock.SharedQueueSQL).queue(&batch, args...))
	}

	err = errors.Join(err, statementOf(r.sql).queue(&batch, args...))
	if err != nil {
		return out, err
	}

	results := sendBatch(ctx, tx, &batch)

	_, lockErr := results.Exec()
	if lockErr == nil && r.order != "" {
		lockErr = takeOrderLock(results, errNoOrderLock)
	}

	if lockErr == nil && r.fenceName != nil {
		lockErr = takeOrderLock(results, auditlock.ErrNoQueue)
	}

	var scanErr error

	if lockErr == nil {
		dest := []any{&out.state, &out.version, &out.minimums}
		if r.fenceName == nil {
			dest = []any{&out.state, &out.minimums}
		}

		scanErr = results.QueryRow().Scan(dest...)
	}

	return out, errors.Join(lockErr, scanErr, results.Close())
}

// checkWriteMinimum fails a write whose binary is below the highest minimum
// binary version that the schema records. It returns the *schema.MinimumError
// as it is, so the API names both versions. A minimum that does not parse
// fails closed with maintenance.ErrUnavailable.
func checkWriteMinimum(minimums []string, binaryVersion string) error {
	err := schema.CheckMinimums(minimums, binaryVersion)
	if err == nil {
		return nil
	}

	if errors.Is(err, schema.ErrBinaryBelowMinimum) {
		return err
	}

	return fmt.Errorf("check schema minimum postgres database: %w", maintenance.ErrUnavailable)
}

// inSnapshotTx runs fn in a REPEATABLE READ, read-only transaction, so each
// read of fn sees one snapshot: a page and its total agree.
//
// The snapshot alone does not protect the read from a restore swap. The read
// names its tables through the search path, and PostgreSQL resolves a name
// with the latest catalog, not with the snapshot. So the transaction first
// takes the swap lock in ACCESS SHARE mode, in the same message as BEGIN and
// before any statement that takes the snapshot (a LOCK statement takes no
// snapshot). The swap takes the same lock in ACCESS EXCLUSIVE mode before it
// touches a live table (see lockSwap). So the read and the swap never overlap:
//
//   - A read that started first holds the lock, and the swap waits for the
//     read to end. The swap holds no live table while it waits, so the read
//     can lock its tables in any order without a deadlock.
//   - A read that starts during the swap waits for the swap to commit, and
//     then takes its snapshot. It sees the committed result of the swap, with
//     the changes that the swap itself made.
//
// A read with one statement needs neither the transaction nor the lock: run
// it on the pool. The SQLite adapter needs no such lock, because its swap
// and its reads hold the same mutex of the store.
func (s *Store) inSnapshotTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return s.inSnapshotConn(ctx, func(tx pgx.Tx) error {
		return fn(s.queries.WithTx(tx))
	})
}

// inSnapshotConn is inSnapshotTx for a read that also runs a hand-written
// statement: fn gets the transaction itself.
func (s *Store) inSnapshotConn(ctx context.Context, fn func(tx pgx.Tx) error) error {
	err := pgx.BeginTxFunc(ctx, s.txs, s.snapshotOptions(), fn)
	if err != nil {
		return fmt.Errorf("snapshot transaction: %w", readConflict(err))
	}

	return nil
}

// snapshotOptions returns the options of a snapshot read: a REPEATABLE READ,
// read-only transaction that takes the swap lock before its snapshot (see
// inSnapshotTx). Every REPEATABLE READ read of the store uses them.
func (s *Store) snapshotOptions() pgx.TxOptions {
	// BeginQuery replaces the isolation and access fields: snapshotBegin
	// starts the same REPEATABLE READ, read-only transaction.
	return pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, DeferrableMode: pgx.NotDeferrable,
		BeginQuery: s.snapshotBegin, CommitQuery: "",
	}
}

// snapshotBeginQuery returns the statement that starts a snapshot read on the
// live schema live: BEGIN, then the swap lock in ACCESS SHARE mode. pgx sends
// a statement with no arguments in the simple protocol, so the two
// statements go in one message and cost no extra round trip. If the lock
// statement fails (for example, the context ends while it waits for a swap),
// pgx closes the connection and does not roll it back. The read fails closed.
func snapshotBeginQuery(live string) string {
	return "BEGIN READ ONLY ISOLATION LEVEL REPEATABLE READ; " + swapShareLockQuery(live)
}

// swapSharedBeginQuery returns the statement that starts a write transaction
// of the level of writeTxOptions on the live schema live: BEGIN, then the swap
// lock in ACCESS SHARE mode, in one message as in snapshotBeginQuery. A failed
// lock ends the connection, and the write fails.
func swapSharedBeginQuery(live string) string {
	return "BEGIN ISOLATION LEVEL READ COMMITTED READ WRITE NOT DEFERRABLE; " + swapShareLockQuery(live)
}

// swapShareLockQuery returns the statement that takes the swap lock of the live
// schema live in ACCESS SHARE mode. It conflicts only with the lock of the swap.
func swapShareLockQuery(live string) string {
	return "LOCK TABLE " + swapLockTable(live) + " IN ACCESS SHARE MODE"
}

// SQLSTATE codes of a transaction that PostgreSQL ended to resolve a
// conflict. The same call can work when the caller tries again.
const (
	deadlockDetected     = "40P01"
	serializationFailure = "40001"
)

// readConflict returns namespace.ErrUnavailable, with no driver text, when err
// is a deadlock or a serialization failure, and err otherwise. Callers report
// namespace.ErrUnavailable as a temporary failure, so the client tries again.
func readConflict(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == deadlockDetected || pgErr.Code == serializationFailure) {
		return fmt.Errorf("read ended by a conflict with another transaction: %w", namespace.ErrUnavailable)
	}

	return err
}

// inFencedTx runs fn in a write transaction that first takes the shared write
// lock, then reads the installation state and the failover version of the
// namespace in one statement and checks both: maintenance mode fails the
// write with maintenance.ErrInMaintenance, and a stale fence with
// namespace.ErrFenced. The namespace row is held FOR SHARE so a promotion
// waits until the transaction ends.
//
// Never start a checked transaction (inTx, inFencedTx or any helper built on
// them) from inside fn, and never call a Store method that does. The outer
// transaction holds the shared write lock; the inner one asks for it again,
// and it queues behind an enter that waits for the outer one: a deadlock.
// Take the state check once, in the outermost transaction.
func (s *Store) inFencedTx(ctx context.Context, fence namespace.Fence, fn func(q *db.Queries) error) error {
	return s.inFencedAttemptTx(ctx, fence, nil, fn)
}

// inFencedAttemptTx is inFencedTx with the item key deadline of the write.
func (s *Store) inFencedAttemptTx(
	ctx context.Context, fence namespace.Fence, attempt *itemKeyAttempt, fn func(q *db.Queries) error,
) error {
	name := fence.Namespace.String()

	return s.runAttemptTx(ctx, attempt, func(tx pgx.Tx) error {
		version, err := readWritable(ctx, tx, readStateAndFenceSQL, &name, s.binaryVersion)
		if err != nil {
			return err
		}

		if version == nil {
			return namespace.ErrNotFound
		}

		if *version != fence.FailoverVersion {
			return namespace.ErrFenced
		}

		return fn(s.queries.WithTx(tx))
	})
}

// openTx runs fn in a transaction of run with the auditlock.Open that an exclusive lock
// of a namespace needs. run is a runner that locks no namespace: inTx, inControlTx or
// inMinimumTx.
func openTx(ctx context.Context, run txRunner, fn func(open auditlock.Open) error) error {
	return run(ctx, func(q *db.Queries) error { return fn(auditlock.NewOpen(q)) })
}

// inSharedAppendTx is inFencedTx for a write that appends audit entries, or can
// append them. It takes the advisory lock that orders the appends of the namespace, and
// then the namespace row FOR SHARE. So it waits for other appends,
// and not for the writes that append nothing. fn must not lock the namespace row FOR
// UPDATE.
func (s *Store) inSharedAppendTx(
	ctx context.Context, fence namespace.Fence, fn func(tx auditlock.Tx) error,
) error {
	var locked auditlock.Tx

	return s.runTx(ctx, func(*db.Queries) error { return fn(locked) }, func(tx pgx.Tx) error {
		var err error

		locked, err = auditlock.Shared(ctx, tx, fence,
			func(ctx context.Context, tx pgx.Tx, ns namespace.Name, order string) (*int64, error) {
				name := ns.String()

				read := writableRead{sql: readStateAndFenceSQL, order: order, fenceName: &name}

				return readWritableOrdered(ctx, tx, read, s.binaryVersion)
			},
		)

		return err
	})
}

// migrationDeadline bounds each round trip of the migration transaction. It
// replaces the statement deadline of the API paths there: the first round
// trip waits for the migration lock while another instance migrates, and a
// migration of a large table can run for minutes.
const migrationDeadline = 15 * time.Minute

func (s *Store) migrate(ctx context.Context) error {
	all, err := migrate.Load(migrations, "migrations")
	if err != nil {
		return err
	}

	starter := guardedPool{pool: s.pool, rt: roundTrip{
		deadline: migrationDeadline, watch: s.guard, readOnlyTx: false, full: poolFull(s.pool),
	}}

	// The migration lock comes before the rows that migrateTx reads. Under READ
	// COMMITTED an instance that waited for the lock sees the migrations of the
	// instance before it, whatever the default of the server is.
	err = pgx.BeginTxFunc(ctx, starter, writeTxOptions(), func(tx pgx.Tx) error {
		if boundErr := setLocalBounds(ctx, tx, migrationBound()); boundErr != nil {
			return boundErr
		}

		return migrateTx(
			ctx,
			tx,
			all,
			migrateRules{binaryVersion: s.binaryVersion, kind: s.kind, noMigrate: s.noMigrate},
		)
	})
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	return nil
}

// migrateRules holds what migrateTx checks the schema against: the version
// of the binary, and whether the caller applies no migration.
type migrateRules struct {
	binaryVersion string
	kind          installation.Kind
	noMigrate     bool
}

// migrateTx checks the schema and applies pending migrations while holding
// the advisory lock. A binary below the minimum binary version of the schema
// gets a *schema.MinimumError and applies nothing. With noMigrate, a pending
// migration gives schema.ErrMigrationsPending and applies nothing.
func migrateTx(ctx context.Context, tx pgx.Tx, all []migrate.Migration, rules migrateRules) error {
	if _, err := statementOf(`SELECT pg_advisory_xact_lock($1)`).exec(ctx, tx, migrationLockID); err != nil {
		return fmt.Errorf("take migration lock: %w", err)
	}

	const createTable = `CREATE TABLE IF NOT EXISTS schema_migrations (
		version BIGINT NOT NULL PRIMARY KEY,
		name    TEXT   NOT NULL
	)`

	if _, err := statementOf(createTable).exec(ctx, tx); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	recorded, err := recordedMigrations(ctx, tx)
	if err != nil {
		return err
	}

	plan, err := checkSchema(ctx, tx, recorded, all, rules.binaryVersion)
	if err != nil {
		return err
	}

	if err := checkKind(ctx, tx, rules.kind); err != nil {
		return err
	}

	if rules.noMigrate && len(plan.Pending) > 0 {
		return fmt.Errorf("%w: %d", schema.ErrMigrationsPending, len(plan.Pending))
	}

	if err := checkInstances(ctx, tx, plan.Pending); err != nil {
		return err
	}

	for _, m := range plan.Pending {
		if err := apply(ctx, tx, m); err != nil {
			return err
		}
	}

	return nil
}

// checkSchema runs the three checks of the recorded migrations: the
// baseline check, migrate.Check and verifyRecorded. Each one refuses a
// database that another build of the schema made, without the others.
func checkSchema(
	ctx context.Context, tx pgx.Tx, recorded []schema.AppliedMigration, all []migrate.Migration, binaryVersion string,
) (migrate.Plan, error) {
	if baselineErr := schema.CheckBaseline(recordedVersions(recorded)); baselineErr != nil {
		return migrate.Plan{}, fmt.Errorf("check schema versions: %w", baselineErr)
	}

	plan, err := migrate.Check(recorded, all, binaryVersion)
	if err != nil {
		return migrate.Plan{}, fmt.Errorf("check schema: %w", err)
	}

	if err := verifyRecorded(ctx, tx, all); err != nil {
		return migrate.Plan{}, fmt.Errorf("check schema: %w", err)
	}

	return plan, nil
}

// checkInstances refuses a pending migration that sets a minimum binary
// version while an instance version row is below it, and names the rows. The
// caller holds the migration lock in tx. Before the migration that adds the
// table, no instance wrote a row, so the check passes. Nothing renews a row,
// so the row of an instance that crashed blocks the migration until an
// administrator deletes it.
func checkInstances(ctx context.Context, tx pgx.Tx, pending []migrate.Migration) error {
	if !slices.ContainsFunc(pending, func(m migrate.Migration) bool { return m.MinBinaryVersion != "" }) {
		return nil
	}

	var present bool
	stmt := statementOf(`SELECT to_regclass('instance_versions') IS NOT NULL`)

	if err := stmt.queryRow(ctx, tx).Scan(&present); err != nil {
		return fmt.Errorf("check instance versions table: %w", err)
	}

	if !present {
		return nil
	}

	rows, err := statementOf(
		`SELECT id, binary_version FROM instance_versions ORDER BY started_at_ms, id`,
	).query(ctx, tx)
	if err != nil {
		return fmt.Errorf("read instance versions: %w", err)
	}

	instances, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (schema.InstanceRow, error) {
		var inst schema.InstanceRow

		if scanErr := row.Scan(&inst.ID, &inst.BinaryVersion); scanErr != nil {
			return inst, fmt.Errorf("scan instance version: %w", scanErr)
		}

		return inst, nil
	})
	if err != nil {
		return fmt.Errorf("read instance versions: %w", err)
	}

	return migrate.CheckInstances(pending, instances)
}

// recordedMigrations returns the rows of schema_migrations, ordered by
// version. The caller holds the migration lock in the same transaction.
func recordedMigrations(ctx context.Context, tx pgx.Tx) ([]schema.AppliedMigration, error) {
	query, err := appliedQuery(ctx, tx)
	if err != nil {
		return nil, err
	}

	rows, err := statementOf(query).query(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read schema versions: %w", err)
	}

	defer rows.Close()

	var out []schema.AppliedMigration

	for rows.Next() {
		var row schema.AppliedMigration
		if err := rows.Scan(&row.Version, &row.Name, &row.MinBinaryVersion, &row.SHA256); err != nil {
			return nil, fmt.Errorf("read schema versions: %w", err)
		}

		out = append(out, row)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read schema versions: %w", err)
	}

	return out, nil
}

// recordedVersions returns the versions of the recorded migrations,
// ordered as recorded, for the baseline check.
func recordedVersions(recorded []schema.AppliedMigration) []int64 {
	versions := make([]int64, 0, len(recorded))

	for _, r := range recorded {
		versions = append(versions, r.Version)
	}

	return versions
}

func apply(ctx context.Context, tx pgx.Tx, m migrate.Migration) error {
	var applied bool

	err := statementOf(
		`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`,
	).queryRow(ctx, tx, m.Version).
		Scan(&applied)
	if err != nil {
		return fmt.Errorf("check migration %s: %w", m.Name, err)
	}

	if applied {
		return nil
	}

	// No arguments, so pgx uses the simple protocol, which allows several statements.
	if _, err := statementOf(m.SQL).exec(ctx, tx); err != nil {
		return fmt.Errorf("apply migration %s: %w", m.Name, err)
	}

	return recordMigration(ctx, tx, m)
}

// hasVersionColumn reports whether schema_migrations in the current schema
// has the column. The baseline adds the min_binary_version and the sha256
// columns, so a version table from before it lacks them.
func hasVersionColumn(ctx context.Context, tx pgx.Tx, column string) (bool, error) {
	var exists bool

	err := statementOf(`SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'schema_migrations'
			AND column_name = $1
	)`).queryRow(ctx, tx, column).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check schema_migrations columns: %w", err)
	}

	return exists, nil
}

// appliedQuery returns the query that reads the rows of schema_migrations
// ordered by version: the version, the name, the minimum binary version and
// the SHA-256. A column that the table lacks reads as the empty value, so the
// schema check refuses a recorded migration with no SHA-256.
func appliedQuery(ctx context.Context, tx pgx.Tx) (string, error) {
	hasMinimum, err := hasVersionColumn(ctx, tx, "min_binary_version")
	if err != nil {
		return "", err
	}

	hasSum, err := hasVersionColumn(ctx, tx, pgColSHA256)
	if err != nil {
		return "", err
	}

	minimum, digest := "''", "''"
	if hasMinimum {
		minimum = "min_binary_version"
	}

	if hasSum {
		digest = pgColSHA256
	}

	return "SELECT version, name, " + minimum + ", " + digest + " FROM schema_migrations ORDER BY version", nil
}

// verifyRecorded refuses the database when it records a version that the
// binary embeds under another name or another SHA-256. It reads the rows
// itself, so a fault in the read of the migration check cannot let a
// changed schema through. The caller holds the migration lock in tx.
//
// Defense in depth: migrate.Check compares the same rows, and the baseline
// check refuses a database from before the baseline; this check stays so
// that a new caller of Check, or a change to it, cannot skip the comparison.
func verifyRecorded(ctx context.Context, tx pgx.Tx, embedded []migrate.Migration) error {
	hasSum, err := hasVersionColumn(ctx, tx, pgColSHA256)
	if err != nil {
		return err
	}

	for _, m := range embedded {
		var present bool

		presentErr := statementOf(
			`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`,
		).queryRow(ctx, tx, m.Version).
			Scan(&present)
		if presentErr != nil {
			return fmt.Errorf("read migration %s: %w", m.Name, presentErr)
		}

		if !present {
			continue
		}

		if !hasSum {
			return fmt.Errorf("%w: the version table records no SHA-256 for migration %s",
				schema.ErrSchemaDiverged, m.Name)
		}

		var name, digest string

		readErr := statementOf(
			`SELECT name, sha256 FROM schema_migrations WHERE version = $1`,
		).queryRow(ctx, tx, m.Version).
			Scan(&name, &digest)
		if readErr != nil {
			return fmt.Errorf("read migration %s: %w", m.Name, readErr)
		}

		// Defense in depth: migrate.Check refuses a value that is not a
		// SHA-256 too; this check stays so that an embedded migration with an
		// empty sum cannot let an empty recorded sum through.
		if !schema.ValidSHA256(digest) {
			return fmt.Errorf("%w: migration %s records the SHA-256 %q, which is not 64 lowercase hex digits",
				schema.ErrSchemaDiverged, m.Name, digest)
		}

		if name != m.Name || digest != m.SHA256 {
			return fmt.Errorf("%w: the database records migration %s with SHA-256 %q, and this binary has %s "+
				"with SHA-256 %s: another build of the schema made the database",
				schema.ErrSchemaDiverged, name, digest, m.Name, m.SHA256)
		}
	}

	return nil
}

// recordMigration records m in schema_migrations in tx, after its SQL ran:
// its version, its name, its minimum binary version and the SHA-256 of its
// SQL. The baseline adds the min_binary_version and the sha256 columns, so a
// version table without them is one from before the baseline. The checks
// refuse such a database before any migration runs, and the record fails too.
func recordMigration(ctx context.Context, tx pgx.Tx, m migrate.Migration) error {
	for _, column := range []string{"min_binary_version", pgColSHA256} {
		exists, err := hasVersionColumn(ctx, tx, column)
		if err != nil {
			return err
		}

		if !exists {
			return fmt.Errorf("record migration %s: %w: schema_migrations has no %s column",
				m.Name, schema.ErrSchemaDiverged, column)
		}
	}

	const record = `INSERT INTO schema_migrations (version, name, min_binary_version, sha256) VALUES ($1, $2, $3, $4)`
	if _, err := statementOf(record).exec(ctx, tx, m.Version, m.Name, m.MinBinaryVersion, m.SHA256); err != nil {
		return fmt.Errorf("record migration %s: %w", m.Name, err)
	}

	return nil
}

// applyOptions applies opts to s, and sets the tracer and the long-mark
// callbacks of s on the pool configuration cfg.
// openPool applies opts, opens the pool of cfg and checks its first
// connection. A failure of the first connection on the TLS version names the
// host that needs a key.
func (s *Store) openPool(ctx context.Context, cfg *pgxpool.Config, opts []Option) (*pgxpool.Pool, error) {
	if err := s.prepare(cfg, opts); err != nil {
		return nil, err
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}

	if err := checkConnection(ctx, pool); err != nil {
		pool.Close()

		return nil, handshakeError(err, s.tlsPolicy, &cfg.ConnConfig.Config)
	}

	return pool, nil
}

// prepare applies opts to s and cfg, then refuses a configuration that can
// fall back to plain text. A host that pgx can reach with TLS and also
// without TLS gets a plain connection when the TLS handshake fails, also on
// the TLS version, with no error.
// Defense in depth: serve, host create-temp-admin and dustpan.OpenStore
// refuse such a URL too; this check stays so that a direct caller of Open
// cannot skip it.
func (s *Store) prepare(cfg *pgxpool.Config, opts []Option) error {
	s.applyOptions(cfg, opts)

	if err := refuseFallback(&cfg.ConnConfig.Config); err != nil {
		return fmt.Errorf("open postgres store: %w", err)
	}

	return nil
}

func (s *Store) applyOptions(cfg *pgxpool.Config, opts []Option) {
	for _, opt := range opts {
		opt(s)
	}

	// Each fallback has its own destination. A plain fallback has no TLS configuration.
	conn := cfg.ConnConfig
	if conn.TLSConfig != nil {
		conn.TLSConfig = conn.TLSConfig.Clone()
		conn.TLSConfig.MinVersion = s.tlsPolicy.MinVersionFor(databaseAddress(conn.Host, conn.Port))
	}
	for _, fallback := range conn.Fallbacks {
		if fallback.TLSConfig != nil {
			fallback.TLSConfig = fallback.TLSConfig.Clone()
			fallback.TLSConfig.MinVersion = s.tlsPolicy.MinVersionFor(databaseAddress(fallback.Host, fallback.Port))
		}
	}

	if s.tracer != nil {
		cfg.ConnConfig.Tracer = s.tracer
	}

	cfg.AfterRelease, cfg.BeforeClose = s.marks.afterRelease, s.marks.beforeClose
}

// idlePing pings each idle connection of the pool and reports whether all of
// them answered. A connection that does not answer is closed by the pool when
// it is released.
func (s *Store) idlePing(ctx context.Context) bool {
	ok := true

	for _, c := range s.pool.AcquireAllIdle(ctx) {
		if err := c.Conn().Ping(ctx); err != nil {
			ok = false
		}

		c.Release()
	}

	return ok
}
