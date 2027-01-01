package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/internal/store/unmanagedstore"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// scanIDPrefix starts the ID of a sweep. The ID is the key of the durable
// operation of a cloud sweep, and that key is unique in the installation.
const scanIDPrefix = "scn-"

// UnmanagedScans returns the store of sweep targets and sweeps. Each write
// checks the installation state and the fence of its namespace, and appends its
// audit entry in its own transaction.
func (s *Store) UnmanagedScans() *UnmanagedScans {
	return &UnmanagedScans{s: s}
}

// UnmanagedScans is unmanaged.ScanStore over the database of a Store.
type UnmanagedScans struct {
	s *Store
}

var _ unmanaged.ScanStore = (*UnmanagedScans)(nil)

// CreateTarget implements unmanaged.ScanStore.
func (u *UnmanagedScans) CreateTarget(
	ctx context.Context, t unmanaged.Target, fence namespace.Fence, e audit.Entry,
) error {
	if err := checkTargetWrite(t, fence); err != nil {
		return err
	}

	return u.s.inFencedEntryTx(ctx, fence, &e, func(q *db.Queries) error {
		nsID, err := unmanagedNamespaceID(ctx, q, fence)
		if err != nil {
			return err
		}

		poolID, err := sweepPoolID(ctx, q, nsID, t.Pool)
		if err != nil {
			return err
		}

		// The ID is new, and a caller cannot choose it: a sweep matches its
		// target by this ID.
		t.ID = ident.NewID(unmanaged.TargetIDPrefix)

		row, err := unmanagedstore.EncodeTarget(t, t.Pool)
		if err != nil {
			return err
		}

		n, err := q.InsertUnmanagedTarget(ctx, db.InsertUnmanagedTargetParams{
			ID: row.ID, NamespaceID: nsID, Name: t.Name, PoolID: poolID, ScopesJson: row.ScopesJSON,
			CommandJson: row.CommandJSON, EveryMs: row.EveryMs, TimeoutMs: row.TimeoutMs, Enabled: row.Enabled,
		})
		if err != nil {
			return storeerr.Step("insert sweep target", err)
		}

		if n == 0 {
			return fmt.Errorf("%w: target %q of %s", unmanaged.ErrAlreadyExists, t.Name, t.Namespace)
		}

		// The transaction holds the namespace row FOR UPDATE, so the count is
		// exact: no other target of the namespace is written between the insert
		// and the commit.
		count, err := q.CountUnmanagedTargets(ctx, nsID)
		if err != nil {
			return storeerr.Step("count sweep targets", err)
		}

		if count > unmanaged.MaxTargets {
			return fmt.Errorf("%w: %s has %d sweep targets", unmanaged.ErrLimit, t.Namespace, unmanaged.MaxTargets)
		}

		return nil
	})
}

// UpdateTarget implements unmanaged.ScanStore.
func (u *UnmanagedScans) UpdateTarget(
	ctx context.Context, t unmanaged.Target, fence namespace.Fence, e audit.Entry,
) error {
	if err := checkTargetWrite(t, fence); err != nil {
		return err
	}

	return u.s.inFencedEntryTx(ctx, fence, &e, func(q *db.Queries) error {
		nsID, err := unmanagedNamespaceID(ctx, q, fence)
		if err != nil {
			return err
		}

		if _, targetErr := unmanagedTargetRow(ctx, q, nsID, t.Name); targetErr != nil {
			return targetErr
		}

		poolID, err := sweepPoolID(ctx, q, nsID, t.Pool)
		if err != nil {
			return err
		}

		row, err := unmanagedstore.EncodeTarget(t, t.Pool)
		if err != nil {
			return err
		}

		n, err := q.UpdateUnmanagedTarget(ctx, db.UpdateUnmanagedTargetParams{
			PoolID: poolID, ScopesJson: row.ScopesJSON, CommandJson: row.CommandJSON, EveryMs: row.EveryMs,
			TimeoutMs: row.TimeoutMs, Enabled: row.Enabled, NamespaceID: nsID, Name: t.Name,
		})
		if err != nil {
			return storeerr.Step("update sweep target", err)
		}

		if n == 0 {
			return fmt.Errorf("%w: target %q of %s", unmanaged.ErrNotFound, t.Name, t.Namespace)
		}

		return nil
	})
}

// DeleteTarget implements unmanaged.ScanStore.
func (u *UnmanagedScans) DeleteTarget(
	ctx context.Context, ns namespace.Name, name string, fence namespace.Fence, e audit.Entry,
) error {
	// Defense in depth: the service checks the names of a request too, and the
	// queries below bind them as placeholders. This check stays so that a new
	// caller cannot send a malformed name to SQL. It does not rely on the
	// service or on the placeholders.
	if err := unmanaged.CheckTargetName(ns, name); err != nil {
		return err
	}

	// Defense in depth: the fence check below compares the namespace of the
	// fence with the namespace row. This check stays so that a delete in one
	// namespace cannot run under the fence of another namespace. It does not
	// rely on the service.
	if ns != fence.Namespace {
		return fmt.Errorf("%w: target names %q, fence names %q", namespace.ErrFenced, ns, fence.Namespace)
	}

	return u.s.inFencedEntryTx(ctx, fence, &e, func(q *db.Queries) error {
		nsID, err := unmanagedNamespaceID(ctx, q, fence)
		if err != nil {
			return err
		}

		targetID, err := q.DeleteUnmanagedTarget(ctx, db.DeleteUnmanagedTargetParams{NamespaceID: nsID, Name: name})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: target %q of %s", unmanaged.ErrNotFound, name, ns)
		}

		if err != nil {
			return storeerr.Step("delete sweep target", err)
		}

		// The sweeps of the target that did not end are canceled now, with the
		// time of the entry that this transaction appends. A sweep in the match
		// keeps its status: the match ends on its own.
		_, err = q.CancelUnmanagedScansOfTarget(ctx, db.CancelUnmanagedScansOfTargetParams{
			EndedAtMs: codec.Millis(e.At), NamespaceID: nsID, TargetID: targetID,
		})
		if err != nil {
			return storeerr.Step("cancel the sweeps of the target", err)
		}

		return nil
	})
}

// Targets implements unmanaged.ScanStore. A row that fails its checks fails
// the read. A target whose pool belongs to another namespace is left out of
// the result: the read query joins the pool by namespace, so StartScan gives
// ErrNotFound for it, and CreateTarget of the same name gives ErrAlreadyExists.
func (u *UnmanagedScans) Targets(ctx context.Context, ns namespace.Name) ([]unmanaged.Target, error) {
	rows, err := u.s.queries.ListUnmanagedTargets(ctx, ns.String())
	if err != nil {
		return nil, storeerr.Step("select sweep targets", err)
	}

	out := make([]unmanaged.Target, 0, len(rows))

	for _, row := range rows {
		t, tErr := unmanagedstore.Target(ns, unmanagedstore.TargetRow{
			ID: row.ID, Namespace: row.Namespace, Name: row.Name, Pool: row.PoolName, ScopesJSON: row.ScopesJson,
			CommandJSON: row.CommandJson, EveryMs: row.EveryMs, TimeoutMs: row.TimeoutMs, Enabled: row.Enabled,
		})
		if tErr != nil {
			return nil, tErr
		}

		out = append(out, t)
	}

	return out, nil
}

// StartScan implements unmanaged.ScanStore.
func (u *UnmanagedScans) StartScan(
	ctx context.Context, s unmanaged.Scan, fence namespace.Fence, e audit.Entry,
) (unmanaged.Scan, error) {
	// Defense in depth: the service builds the sweep from checked input, the
	// queries bind each value as a placeholder, and the schema allows two
	// kinds only. This check stays so that a new caller cannot store an
	// unknown kind or a malformed name, and so that sweepPoolOf never reads
	// an unknown kind as a state check. It does not rely on the service, the
	// placeholders or the schema.
	if err := s.CheckStart(); err != nil {
		return unmanaged.Scan{}, err
	}

	// Defense in depth: the fence check below compares the namespace of the
	// fence with the namespace row. This check stays so that a sweep of one
	// namespace cannot start under the fence of another namespace. It does not
	// rely on the service.
	if s.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: sweep names %q, fence names %q",
			namespace.ErrFenced, s.Namespace, fence.Namespace)
	}

	var out unmanaged.Scan
	var kind durable.Kind

	err := u.s.inFencedEntryTx(ctx, fence, &e, func(q *db.Queries) error {
		started, err := startScan(ctx, q, fence, s, &kind)
		out = started

		return err
	})
	if err != nil {
		return unmanaged.Scan{}, err
	}

	if kind != "" {
		u.s.starts.Publish(kind)
	}
	return out, nil
}

// startScan stores s as queued in the transaction of q and starts the durable
// operation that runs a cloud sweep. It returns the stored sweep.
func startScan(
	ctx context.Context, q *db.Queries, fence namespace.Fence, s unmanaged.Scan, kind *durable.Kind,
) (unmanaged.Scan, error) {
	nsID, err := unmanagedNamespaceID(ctx, q, fence)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	route, err := sweepPoolOf(ctx, q, nsID, s)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	// The sweep stores the stable ID of the target that it matched by name just
	// now, and the value of a caller is dropped. A state check has no target.
	s.TargetID = route.targetID

	err = checkScanIdle(ctx, q, nsID, s)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	seq, err := q.NextUnmanagedScanSeq(ctx, nsID)
	if err != nil {
		return unmanaged.Scan{}, storeerr.Step("select the next sweep sequence number", err)
	}

	// The ID is new, so it is the key of the durable operation of a cloud
	// sweep below, and that operation is new too.
	s.ID, s.Status = ident.NewID(scanIDPrefix), unmanaged.ScanQueued

	err = insertScan(ctx, q, nsID, s, seq)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	if route.pool == "" {
		return s, nil
	}

	if err := startSweepOperation(ctx, q, s, route.pool); err != nil {
		return unmanaged.Scan{}, err
	}
	*kind = runner.SweepKind(route.pool)
	return s, nil
}

// sweepRoute is where a sweep runs: the ID of the runner pool of its target and
// the stable ID of the target. Both are empty for a state check.
type sweepRoute struct {
	pool     string
	targetID string
}

// sweepPoolOf returns the ID of the runner pool and the stable ID of the target
// of s, or "" for both for a state check, which reads the index in the server.
// It returns ErrNotFound for a target that is not there, and ErrInvalidTarget
// for a pool that does not run sweeps or that belongs to another namespace.
func sweepPoolOf(ctx context.Context, q *db.Queries, nsID string, s unmanaged.Scan) (sweepRoute, error) {
	if s.Kind != unmanaged.ScanCloud {
		return sweepRoute{pool: "", targetID: ""}, nil
	}

	target, err := unmanagedTargetRow(ctx, q, nsID, s.Target)
	if err != nil {
		return sweepRoute{pool: "", targetID: ""}, err
	}

	if err := checkTargetPool(target, nsID, s.Target); err != nil {
		return sweepRoute{pool: "", targetID: ""}, err
	}

	return sweepRoute{pool: target.PoolID, targetID: target.ID}, nil
}

// checkTargetPool returns ErrInvalidTarget when the pool of the target row
// belongs to another namespace or does not run sweeps.
func checkTargetPool(row db.GetUnmanagedTargetRow, nsID, target string) error {
	// Defense in depth: the read query joins the pool by namespace too; this
	// check stays so that a damaged row cannot start a sweep on a pool of
	// another namespace.
	if row.PoolNamespaceID != nsID {
		return fmt.Errorf("%w: the pool of target %q belongs to another namespace",
			unmanaged.ErrInvalidTarget, target)
	}

	// Defense in depth: the purpose of a pool is set when the pool is made and
	// never changes, so a stored target names a sweep pool. This check stays so
	// that a row of a restore cannot start a sweep on a pool that applies
	// changes.
	if row.Purpose != string(runner.PurposeSweeps) {
		return fmt.Errorf("%w: the pool of target %q runs %s, not sweeps",
			unmanaged.ErrInvalidTarget, target, row.Purpose)
	}

	return nil
}

// checkScanIdle refuses a start while the target of s has a sweep of the same
// kind that did not end.
func checkScanIdle(ctx context.Context, q *db.Queries, nsID string, s unmanaged.Scan) error {
	busy, err := q.CountOpenUnmanagedScansOfTarget(ctx, db.CountOpenUnmanagedScansOfTargetParams{
		NamespaceID: nsID, TargetID: s.TargetID, Kind: string(s.Kind),
	})
	if err != nil {
		return storeerr.Step("count the sweeps of the target that did not end", err)
	}

	if busy > 0 {
		return fmt.Errorf("%w: target %q of %s", unmanaged.ErrScanBusy, s.Target, s.Namespace)
	}

	return nil
}

// insertScan stores s with the sequence number seq.
func insertScan(ctx context.Context, q *db.Queries, nsID string, s unmanaged.Scan, seq int64) error {
	row, err := unmanagedstore.EncodeScan(s, seq)
	if err != nil {
		return err
	}

	err = q.InsertUnmanagedScan(ctx, db.InsertUnmanagedScanParams{
		ID:          row.ID,
		NamespaceID: nsID,
		Seq:         row.Seq,
		Target:      row.Target,
		TargetID:    row.TargetID,
		Kind:        row.Kind,
		Status:      row.Status,
		StartedBy:   row.StartedBy,
		Reason:      row.Reason,
		ScopesJson:  row.ScopesJSON,
		CountsJson:  row.CountsJSON,
		ReportKey:   row.ReportKey,
		CreatedAtMs: row.CreatedAtMs,
		EndedAtMs:   row.EndedAtMs,
	})
	if err != nil {
		return storeerr.Step("insert sweep", err)
	}

	return nil
}

// startSweepOperation starts the durable operation that a runner of the pool of
// the target of s claims. It runs in the transaction that stores the sweep, so
// a cloud sweep is never stored without the operation that runs it.
func startSweepOperation(ctx context.Context, q *db.Queries, s unmanaged.Scan, pool string) error {
	_, created, err := startOperation(ctx, q, durable.StartRequest{
		Key: s.ID, Kind: runner.SweepKind(pool), Version: runner.SweepAssignmentVersion, Input: nil,
	})
	if err != nil {
		return err
	}

	if !created {
		return fmt.Errorf("start the operation of sweep %q: %w", s.ID, durable.ErrKeyConflict)
	}

	return nil
}

// AdvanceScan implements unmanaged.ScanStore. A status in the middle of the
// life of a sweep appends no entry: the sweep ends once, and the entry of its
// end holds its counts.
func (u *UnmanagedScans) AdvanceScan(
	ctx context.Context, a unmanaged.ScanAdvance, fence namespace.Fence, e audit.Entry,
) (unmanaged.Scan, error) {
	// Defense in depth: the service and the runner protocol check the sweep ID
	// and the event too, the queries bind them as placeholders, and NextScan
	// refuses an unknown event later. This check stays so that a new caller
	// cannot send a malformed ID or event to SQL. It does not rely on the
	// service, the placeholders or NextScan.
	if err := unmanaged.CheckAdvance(a); err != nil {
		return unmanaged.Scan{}, err
	}

	// Defense in depth: the fence check below compares the namespace of the
	// fence with the namespace row. This check stays so that a sweep of one
	// namespace cannot advance under the fence of another namespace. It does
	// not rely on the service.
	if a.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: sweep names %q, fence names %q",
			namespace.ErrFenced, a.Namespace, fence.Namespace)
	}

	if err := checkEntry(e, fence); err != nil {
		return unmanaged.Scan{}, err
	}

	var out unmanaged.Scan

	err := fencedOnMissing(u.s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		next, err := advanceScan(ctx, locked, fence, scanAdvance{
			ns: a.Namespace, id: a.ID, ev: a.Event, upd: a.Update, e: e,
		})
		out = next

		return err
	}))
	if err != nil {
		return unmanaged.Scan{}, err
	}

	return out, nil
}

// CompleteScan implements unmanaged.ScanStore. It ends the claim and the sweep
// of c in one transaction: a failure rolls back the key, the claim and the
// state.
func (u *UnmanagedScans) CompleteScan(
	ctx context.Context, c unmanaged.ScanCompletion, fence namespace.Fence, e audit.Entry,
) (unmanaged.Scan, error) {
	// Defense in depth: the report store checks the completion too, the
	// queries bind its fields as placeholders, and NextScan refuses an unknown
	// event later. This check stays so that a new caller cannot send a
	// malformed claim, event or key. It does not rely on the report store, the
	// placeholders or NextScan.
	if err := unmanaged.CheckCompletion(c); err != nil {
		return unmanaged.Scan{}, err
	}

	// Defense in depth: the fence check below compares the namespace of the
	// fence with the namespace row. This check stays so that a sweep of one
	// namespace cannot complete under the fence of another namespace. It does
	// not rely on the report store.
	if c.Namespace != fence.Namespace {
		return unmanaged.Scan{}, fmt.Errorf("%w: sweep names %q, fence names %q",
			namespace.ErrFenced, c.Namespace, fence.Namespace)
	}

	if err := checkEntry(e, fence); err != nil {
		return unmanaged.Scan{}, err
	}

	var out unmanaged.Scan

	err := fencedOnMissing(u.s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		next, err := completeScan(ctx, locked, fence, c, e)
		out = next

		return err
	}))
	if err != nil {
		return unmanaged.Scan{}, err
	}

	return out, nil
}

// completeScan applies the completion c to its sweep, stores its report key
// and ends the durable claim of the sweep, in the transaction of q. It appends
// e.
func completeScan(
	ctx context.Context, locked auditlock.Tx, fence namespace.Fence, c unmanaged.ScanCompletion, e audit.Entry,
) (unmanaged.Scan, error) {
	q := locked.Queries()

	nsID, err := unmanagedNamespaceID(ctx, q, fence)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	s, _, err := storedScan(ctx, q, c.Namespace, c.ID)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	to, err := unmanaged.NextScan(s.Kind, s.Status, c.Event)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	claim, end, err := completionClaim(ctx, q, c)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	err = endClaim(ctx, q, claim, end)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	s.Status = to
	if to.Terminal() {
		s.EndedAt = e.At
	}

	reportKey := completionUpdate(&s, c)
	err = saveScan(ctx, q, scanWrite{nsID: nsID, id: c.ID, s: s, reportKey: reportKey})
	if err != nil {
		return unmanaged.Scan{}, err
	}

	// The entry of a completion is appended for each end event, also when the
	// uploaded report moves the sweep to the match and not to an end status.
	_, err = appendAuditEntry(ctx, locked, e)
	if err != nil {
		return unmanaged.Scan{}, fmt.Errorf("append audit entry: %w", err)
	}

	return s, nil
}

// completionClaim returns the claim of the durable operation of the sweep of c
// and the end rule of c. It returns durable.ErrClaimLost when the operation is
// not there or the claim names another operation.
func completionClaim(
	ctx context.Context, q *db.Queries, c unmanaged.ScanCompletion,
) (durable.Claim, endRule, error) {
	op, err := q.GetDurableOperationByKey(ctx, c.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return durable.Claim{}, nil,
			fmt.Errorf("%w: sweep %q of %s", durable.ErrClaimLost, c.ID, c.Namespace)
	}

	if err != nil {
		return durable.Claim{}, nil, storeerr.Step("select the operation of the sweep", err)
	}

	// Authorization at the point of use: the claim must name the operation of
	// this sweep, not another operation that happens to hold the same token.
	// The claim of a sweep is the durable operation whose start key is the
	// sweep ID.
	if c.Claim.Operation != durable.ID(op.ID) {
		return durable.Claim{}, nil, fmt.Errorf("%w: the claim names another operation", durable.ErrClaimLost)
	}

	// Defense in depth: the report store of the SDK refuses an expired claim
	// before it writes a blob, and endClaim checks the stored expiry; this check
	// stays so that a caller that skips both cannot complete a sweep under a
	// claim that expired on the clock of the store, or that has no expiry. It
	// does not rely on either layer.
	now, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return durable.Claim{}, nil, storeerr.Step("read the clock of the store", err)
	}

	// The stored lease is the lease that holds the claim. The copy of the
	// caller is a copy: a caller that presents a fresh copy of a lease that
	// ended in the store must not complete the sweep. The check of the copy
	// stays too, so that a caller with no expiry in its claim is refused.
	// Defense in depth: endClaim checks the stored lease again; this check does
	// not rely on it.
	if !op.ClaimExpiresAtMs.Valid || op.ClaimExpiresAtMs.Int64 <= now || c.Claim.ExpiresAt.UnixMilli() <= now {
		return durable.Claim{}, nil, fmt.Errorf("%w: the claim expired", durable.ErrClaimLost)
	}

	claim := durable.Claim{
		Operation: durable.ID(op.ID), Owner: c.Claim.Owner, Token: c.Claim.Token,
		ExpiresAt: c.Claim.ExpiresAt,
	}

	if c.Event == unmanaged.ScanEventFail {
		return claim, failEnd(durable.Failure{Message: c.Update.Reason, Final: true, RetryAfter: 0}), nil
	}

	return claim, completeEnd, nil
}

// completionUpdate applies the update of c to s, and returns the report key
// that the sweep stores.
func completionUpdate(s *unmanaged.Scan, c unmanaged.ScanCompletion) string {
	if c.Update.Scopes != nil {
		s.Scopes = slices.Clone(c.Update.Scopes)
	}

	if c.Update.Counts != nil {
		s.Counts = *c.Update.Counts
	}

	if c.Update.Reason != "" {
		s.Reason = c.Update.Reason
	}

	if c.Event == unmanaged.ScanEventUploaded {
		return c.ReportKey
	}

	return ""
}

// scanAdvance is one advance of a sweep: the sweep, the event, the update of
// the event, and the entry that the end of the sweep appends.
type scanAdvance struct {
	ns  namespace.Name
	id  string
	ev  unmanaged.ScanEvent
	upd unmanaged.ScanUpdate
	e   audit.Entry
}

// advanceScan applies the event of a with its update to the sweep, and appends
// the entry for dispatch, claim, release, and when the new status ends the
// sweep. It returns the new sweep.
func advanceScan(
	ctx context.Context, locked auditlock.Tx, fence namespace.Fence, a scanAdvance,
) (unmanaged.Scan, error) {
	q := locked.Queries()

	nsID, err := unmanagedNamespaceID(ctx, q, fence)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	s, reportKey, err := storedScan(ctx, q, a.ns, a.id)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	to, err := unmanaged.NextScan(s.Kind, s.Status, a.ev)
	if err != nil {
		return unmanaged.Scan{}, err
	}

	s.Status = to
	applyScanUpdate(&s, a.upd)

	if to.Terminal() {
		s.EndedAt = a.e.At
	}

	err = saveScan(ctx, q, scanWrite{nsID: nsID, id: a.id, s: s, reportKey: reportKey})
	if err != nil {
		return unmanaged.Scan{}, err
	}

	// Append an audit entry for each state move: dispatch, claim, release, and
	// the terminal events (uploaded, matched, fail, cancel, expire).
	if a.ev == unmanaged.ScanEventDispatch || a.ev == unmanaged.ScanEventClaim ||
		a.ev == unmanaged.ScanEventRelease || to.Terminal() {
		_, err = appendAuditEntry(ctx, locked, a.e)
		if err != nil {
			return unmanaged.Scan{}, fmt.Errorf("append audit entry: %w", err)
		}
	}

	return s, nil
}

// applyScanUpdate writes the fields that upd names to s. An empty field of upd
// keeps the value of s.
func applyScanUpdate(s *unmanaged.Scan, upd unmanaged.ScanUpdate) {
	if upd.Scopes != nil {
		s.Scopes = slices.Clone(upd.Scopes)
	}

	if upd.Counts != nil {
		s.Counts = *upd.Counts
	}

	if upd.Reason != "" {
		s.Reason = upd.Reason
	}
}

// storedScan returns the sweep id of ns and the report key that it names. It
// returns ErrNotFound for a sweep that is not there, and ErrCorrupt for a row
// that fails its checks.
func storedScan(
	ctx context.Context, q *db.Queries, ns namespace.Name, id string,
) (unmanaged.Scan, string, error) {
	row, err := q.GetUnmanagedScan(ctx, db.GetUnmanagedScanParams{Namespace: ns.String(), ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return unmanaged.Scan{}, "", fmt.Errorf("%w: sweep %q of %s", unmanaged.ErrNotFound, id, ns)
	}

	if err != nil {
		return unmanaged.Scan{}, "", storeerr.Step("select sweep", err)
	}

	s, err := unmanagedstore.Scan(ns, scanRowOfGet(row))
	if err != nil {
		return unmanaged.Scan{}, "", err
	}

	return s, row.ReportKey, nil
}

// scanWrite is one write of a sweep row: the sweep, the namespace and the
// report key that it names.
type scanWrite struct {
	nsID      string
	id        string
	s         unmanaged.Scan
	reportKey string
}

// saveScan writes the status, the reason, the scopes, the counts, the report
// key and the end of the sweep of w.
func saveScan(ctx context.Context, q *db.Queries, w scanWrite) error {
	scopes, err := unmanagedstore.EncodeReportScopes(w.s.Scopes)
	if err != nil {
		return err
	}

	counts, err := unmanagedstore.EncodeCounts(w.s.Counts)
	if err != nil {
		return err
	}

	err = q.UpdateUnmanagedScan(ctx, db.UpdateUnmanagedScanParams{
		Status: string(w.s.Status), Reason: w.s.Reason, ScopesJson: scopes, CountsJson: counts,
		ReportKey: w.reportKey, EndedAtMs: codec.Millis(w.s.EndedAt), NamespaceID: w.nsID, ID: w.id,
	})
	if err != nil {
		return storeerr.Step("update sweep", err)
	}

	return nil
}

// Scan implements unmanaged.ScanStore. A row that fails its checks fails the
// read, so a damaged sweep never reads as a sweep that does not exist.
func (u *UnmanagedScans) Scan(ctx context.Context, ns namespace.Name, id string) (unmanaged.Scan, error) {
	row, err := u.s.queries.GetUnmanagedScan(ctx, db.GetUnmanagedScanParams{Namespace: ns.String(), ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return unmanaged.Scan{}, fmt.Errorf("%w: sweep %q of %s", unmanaged.ErrNotFound, id, ns)
	}

	if err != nil {
		return unmanaged.Scan{}, storeerr.Step("select sweep", err)
	}

	return unmanagedstore.Scan(ns, scanRowOfGet(row))
}

// ScanReportKey implements unmanaged.ScanStore. A sweep without a report and a
// sweep that is not there give the empty string. A row that fails its checks
// fails the read.
func (u *UnmanagedScans) ScanReportKey(ctx context.Context, ns namespace.Name, id string) (string, error) {
	row, err := u.s.queries.GetUnmanagedScan(ctx, db.GetUnmanagedScanParams{Namespace: ns.String(), ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", storeerr.Step("select sweep", err)
	}

	if _, err := unmanagedstore.Scan(ns, scanRowOfGet(row)); err != nil {
		return "", err
	}

	return row.ReportKey, nil
}

// Scans implements unmanaged.ScanStore. A row that fails its checks fails the
// read.
func (u *UnmanagedScans) Scans(
	ctx context.Context, ns namespace.Name, target, after string, limit int,
) ([]unmanaged.Scan, error) {
	if limit < 1 || limit > unmanaged.MaxPage {
		return nil, fmt.Errorf("%w: page size %d", unmanaged.ErrLimit, limit)
	}

	rows, err := u.s.queries.ListUnmanagedScans(ctx, db.ListUnmanagedScansParams{
		Namespace: ns.String(), Target: target, After: after, PageSize: int32(limit),
	})
	if err != nil {
		return nil, storeerr.Step("select sweeps", err)
	}

	out := make([]unmanaged.Scan, 0, len(rows))

	for i := range rows {
		s, sErr := unmanagedstore.Scan(ns, scanRowOfList(rows[i]))
		if sErr != nil {
			return nil, sErr
		}

		out = append(out, s)
	}

	return out, nil
}

// scanRowOfGet returns the row of a sweep that GetUnmanagedScan read.
func scanRowOfGet(row db.GetUnmanagedScanRow) unmanagedstore.ScanRow {
	return unmanagedstore.ScanRow{
		ID: row.ID, Namespace: row.Namespace, Seq: row.Seq, Target: row.Target, TargetID: row.TargetID, Kind: row.Kind,
		Status: row.Status, StartedBy: row.StartedBy, Reason: row.Reason, ScopesJSON: row.ScopesJson,
		CountsJSON: row.CountsJson, ReportKey: row.ReportKey, CreatedAtMs: row.CreatedAtMs, EndedAtMs: row.EndedAtMs,
	}
}

// scanRowOfList returns the row of a sweep that ListUnmanagedScans read.
func scanRowOfList(row db.ListUnmanagedScansRow) unmanagedstore.ScanRow {
	return unmanagedstore.ScanRow{
		ID: row.ID, Namespace: row.Namespace, Seq: row.Seq, Target: row.Target, TargetID: row.TargetID, Kind: row.Kind,
		Status: row.Status, StartedBy: row.StartedBy, Reason: row.Reason, ScopesJSON: row.ScopesJson,
		CountsJSON: row.CountsJson, ReportKey: row.ReportKey, CreatedAtMs: row.CreatedAtMs, EndedAtMs: row.EndedAtMs,
	}
}

// checkTargetWrite validates t and checks that it belongs to the namespace of
// fence.
func checkTargetWrite(t unmanaged.Target, fence namespace.Fence) error {
	if err := t.Validate(); err != nil {
		return fmt.Errorf("write sweep target: %w", err)
	}

	// Defense in depth: the fence check below compares the namespace of the
	// fence with the namespace row. This check stays so that a target of one
	// namespace cannot be written under the fence of another namespace. It does
	// not rely on the service.
	if t.Namespace != fence.Namespace {
		return fmt.Errorf("%w: target names %q, fence names %q", namespace.ErrFenced, t.Namespace, fence.Namespace)
	}

	return nil
}

// inFencedEntryTx runs fn and appends e to the chain of the namespace of fence
// in one fenced transaction, so the change and its entry commit together, or
// neither does. It checks that e names the namespace of the fence. The caller
// builds the other fields of e, and the store keeps them as they are.
//
// It does not call audit.Entry.Validate: the sweep port appends the entry that
// the caller builds, and such an entry can name no object. The other audited
// writes of this package use inFencedAuditedTx, which validates the entry
// first.
func (s *Store) inFencedEntryTx(
	ctx context.Context, fence namespace.Fence, e *audit.Entry, fn func(q *db.Queries) error,
) error {
	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	return fencedOnMissing(s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		if err := fn(q); err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, locked, *e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	}))
}

// fencedOnMissing turns the error of a namespace with no row, or a deleted
// one, into namespace.ErrFenced: the port of the sweep store returns that
// error for every fence that names no live namespace.
func fencedOnMissing(err error) error {
	if errors.Is(err, namespace.ErrNotFound) {
		return fmt.Errorf("%w: %w", namespace.ErrFenced, err)
	}

	return err
}

// checkEntry returns audit.ErrInvalidEntry when e names another namespace than
// fence.
func checkEntry(e audit.Entry, fence namespace.Fence) error {
	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e.Namespace, fence.Namespace)
	}

	return nil
}

// unmanagedNamespaceID returns the ID of the namespace of fence, in the
// transaction of q. It returns namespace.ErrNotFound for a namespace that is
// not there.
func unmanagedNamespaceID(ctx context.Context, q *db.Queries, fence namespace.Fence) (string, error) {
	nsID, err := q.GetNamespaceID(ctx, fence.Namespace.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return "", namespace.ErrNotFound
	}

	if err != nil {
		return "", storeerr.Step("select namespace ID", err)
	}

	return nsID, nil
}

// unmanagedTargetRow returns the stored pool of the sweep target name of the
// namespace nsID. It returns ErrNotFound for a target that is not there.
func unmanagedTargetRow(ctx context.Context, q *db.Queries, nsID, name string) (db.GetUnmanagedTargetRow, error) {
	row, err := q.GetUnmanagedTarget(ctx, db.GetUnmanagedTargetParams{NamespaceID: nsID, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GetUnmanagedTargetRow{}, fmt.Errorf("%w: sweep target %q", unmanaged.ErrNotFound, name)
	}

	if err != nil {
		return db.GetUnmanagedTargetRow{}, storeerr.Step("select sweep target", err)
	}

	return row, nil
}

// sweepPoolID returns the ID of the runner pool named pool in the namespace
// nsID. It returns ErrInvalidTarget for a pool that is not there, or that does
// not run sweeps.
func sweepPoolID(ctx context.Context, q *db.Queries, nsID, pool string) (string, error) {
	row, err := q.GetRunnerPoolByName(ctx, db.GetRunnerPoolByNameParams{NamespaceID: nsID, Name: pool})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: the namespace has no runner pool %q", unmanaged.ErrInvalidTarget, pool)
	}

	if err != nil {
		return "", storeerr.Step("select runner pool by name", err)
	}

	if row.Purpose != string(runner.PurposeSweeps) {
		return "", fmt.Errorf("%w: pool %q runs %s", unmanaged.ErrInvalidTarget, pool, row.Purpose)
	}

	return row.ID, nil
}
