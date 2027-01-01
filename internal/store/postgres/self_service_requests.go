package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// SelfServiceUnits makes the writer of units of one write on the transaction
// tx of the store. The writer is valid only inside that write, and it never
// commits tx or rolls it back.
type SelfServiceUnits func(tx pgx.Tx) selfservice.UnitTx

// SelfServiceRequests returns the store of self-service requests. Each write checks
// the installation state and the fence of its namespace, and appends its audit
// entries in its own transaction. The store calls units one time in each write
// that makes a unit. A nil units takes the writer of this store, which makes the
// units of both tools: only a test gives another one.
func (s *Store) SelfServiceRequests(units SelfServiceUnits) selfservicestore.RequestStore {
	return selfservicestore.NewRequestStore(selfServiceRunner{s: s, units: units})
}

// selfServiceRunner opens the transactions of the store of requests.
type selfServiceRunner struct {
	s     *Store
	units SelfServiceUnits
}

var _ selfservicestore.RequestRunner = selfServiceRunner{s: nil, units: nil}

// Write implements selfservicestore.RequestRunner. It holds the namespace row FOR
// UPDATE from the check of the fence to the commit, so the submits of one
// namespace run one at a time and never both pass a limit.
func (r selfServiceRunner) Write(
	ctx context.Context, fence namespace.Fence, fn func(selfservicestore.RequestTx) error,
) error {
	return r.run(ctx, fence, fn, nil)
}

// WriteUnit implements selfservicestore.RequestRunner. It takes the lock of the
// scope @server before the namespace row, as each create of a unit in a collection
// does, so that the two never wait for each other.
func (r selfServiceRunner) WriteUnit(
	ctx context.Context, fence namespace.Fence, fn func(selfservicestore.RequestTx) error,
) error {
	return r.run(ctx, fence, fn, takeServerAuditLock)
}

// Read implements selfservicestore.RequestRunner.
func (r selfServiceRunner) Read(ctx context.Context, fn func(selfservicestore.RequestTx) error) error {
	return r.s.inSnapshotTx(ctx, func(q *db.Queries) error {
		return fn(&selfServiceTx{
			tx: nil, q: q, units: nil, locked: auditlock.Tx{},
			fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, starts: nil,
		})
	})
}

// run runs fn after first, the locks that come before the namespace row.
func (r selfServiceRunner) run(
	ctx context.Context, fence namespace.Fence, fn func(selfservicestore.RequestTx) error,
	first func(ctx context.Context, q *db.Queries) error,
) error {
	var write selfServiceTx

	err := pgx.BeginTxFunc(ctx, r.s.txs, writeTxOptions(), func(tx pgx.Tx) error {
		if _, err := readWritable(ctx, tx, readStateSQL, nil, r.s.binaryVersion); err != nil {
			return err
		}

		q := r.s.queries.WithTx(tx)

		if first != nil {
			if err := first(ctx, q); err != nil {
				return err
			}
		}

		locked, err := auditlock.Fence(ctx, auditlock.NewOpen(q), fence)
		if err != nil {
			return err
		}

		write = selfServiceTx{
			tx: tx, q: locked.Queries(), units: r.units, locked: locked, fence: fence, starts: nil,
		}

		return fn(&write)
	})
	if err != nil {
		r.s.logHoldLimit(ctx, err)

		return fmt.Errorf("transaction: %w", err)
	}

	r.s.starts.Publish(write.starts...)

	return nil
}

// selfServiceTx is the selfservicestore.RequestTx over one transaction. A read has
// no fence, no writer of units and no audit lock, so it cannot append an entry.
type selfServiceTx struct {
	tx     pgx.Tx
	q      *db.Queries
	units  SelfServiceUnits
	locked auditlock.Tx
	fence  namespace.Fence
	starts []durable.Kind
}

var (
	_ selfservicestore.RequestTx = (*selfServiceTx)(nil)
	_ selfservicestore.UnitTx    = (*selfServiceTx)(nil)
	_ selfservicestore.RestoreTx = restoredSelfServiceTx{selfServiceTx: nil, locks: nil, inFlight: nil}
)

// Now implements selfservicestore.RequestTx.
func (t *selfServiceTx) Now(ctx context.Context) (time.Time, error) {
	return databaseNow(ctx, t.q)
}

// Request implements selfservicestore.RequestTx.
func (t *selfServiceTx) Request(
	ctx context.Context, ref selfservice.RequestRef,
) (selfservicestore.RequestRow, bool, error) {
	var none selfservicestore.RequestRow

	row, err := t.q.GetSelfServiceRequest(ctx, db.GetSelfServiceRequestParams{
		Namespace: ref.Namespace.String(), Blueprint: ref.Blueprint, Name: ref.Name,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select self-service request: %w", err)
	}

	return selfServiceRequestRow(&row), true, nil
}

// FinalJob implements selfservicestore.RequestTx.
func (t *selfServiceTx) FinalJob(ctx context.Context, ns namespace.Name, unitID string) (job.ID, error) {
	row, _, err := unitState(ctx, t.q, ns.String(), unitID)

	return job.ID(row.FinalJob), err
}

// RequestByID implements selfservicestore.RequestTx.
func (t *selfServiceTx) RequestByID(
	ctx context.Context, ns namespace.Name, id string,
) (selfservicestore.RequestRow, bool, error) {
	var none selfservicestore.RequestRow

	row, err := t.q.GetSelfServiceRequestByID(ctx, db.GetSelfServiceRequestByIDParams{
		Namespace: ns.String(), ID: id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select self-service request by its ID: %w", err)
	}

	one := db.GetSelfServiceRequestRow(row)

	return selfServiceRequestRow(&one), true, nil
}

// RequestOfUnit implements selfservicestore.RequestTx.
func (t *selfServiceTx) RequestOfUnit(
	ctx context.Context, u identity.Object,
) (selfservicestore.RequestRow, bool, error) {
	var none selfservicestore.RequestRow

	row, err := t.q.GetSelfServiceRequestOfUnit(ctx, db.GetSelfServiceRequestOfUnitParams{
		Namespace: u.Namespace().String(), UnitTool: u.Tool(), UnitID: u.UnitID(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select self-service request of a unit: %w", err)
	}

	one := db.GetSelfServiceRequestRow(row)

	return selfServiceRequestRow(&one), true, nil
}

// Requests implements selfservicestore.RequestTx.
func (t *selfServiceTx) Requests(
	ctx context.Context, q *selfservicestore.ListQuery,
) ([]selfservicestore.RequestRow, error) {
	states := q.States

	rows, err := t.q.ListSelfServiceRequests(ctx, db.ListSelfServiceRequestsParams{
		Namespace: q.Namespace, Blueprint: q.Blueprint, UnitID: q.UnitID, AfterID: q.After, States: states,
		MaxRows: q.Limit,
	})
	if err != nil {
		return nil, fmt.Errorf("list self-service requests: %w", err)
	}

	out := make([]selfservicestore.RequestRow, 0, len(rows))

	for i := range rows {
		one := db.GetSelfServiceRequestRow(rows[i])
		out = append(out, selfServiceRequestRow(&one))
	}

	return out, nil
}

func selfServiceRequestRow(r *db.GetSelfServiceRequestRow) selfservicestore.RequestRow {
	return selfservicestore.RequestRow{
		Namespace:       r.Namespace,
		UnitCurrentName: r.UnitCurrentName,
		ID:              r.ID,
		Blueprint:       r.Blueprint,
		Name:            r.Name,
		HomeJSON:        r.HomeJson,
		Ensure:          r.Ensure,
		UnitName:        r.UnitName,
		UnitTool:        r.UnitTool,
		UnitID:          r.UnitID,
		UnitRevision:    r.UnitRevision,
		QuotaScopesJSON: r.QuotaScopesJson,
		LastRevision:    r.LastRevision,
		AppliedRevision: r.AppliedRevision,
		Version:         r.Version,
		CreatedAtMs:     r.CreatedAtMs,
		UpdatedAtMs:     r.UpdatedAtMs,
	}
}

// Revision implements selfservicestore.RequestTx.
func (t *selfServiceTx) Revision(
	ctx context.Context, id string, n int64,
) (selfservicestore.RevisionRow, bool, error) {
	var none selfservicestore.RevisionRow

	r, err := t.q.GetSelfServiceRevision(ctx, db.GetSelfServiceRevisionParams{RequestID: id, Number: n})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("select self-service revision: %w", err)
	}

	return selfservicestore.RevisionRow{
		Namespace:        r.Namespace,
		Blueprint:        r.Blueprint,
		Name:             r.Name,
		RequestID:        r.RequestID,
		Number:           r.Number,
		Origin:           r.Origin,
		State:            r.State,
		Operation:        r.Operation,
		BlueprintVersion: r.BlueprintVersion,
		GitCommit:        r.GitCommit,
		JobID:            r.JobID,
		JobVersion:       r.JobVersion,
		SubmittedBy:      r.SubmittedBy,
		Agent:            r.Agent,
		Reason:           r.Reason,
		ReservationID:    r.ReservationID,
		KeyID:            r.KeyID,
		DeadlineAtMs:     r.DeadlineAtMs,
		DocumentJSON:     r.DocumentJson,
		RecordJSON:       r.RecordJson,
		CreatedAtMs:      r.CreatedAtMs,
		UpdatedAtMs:      r.UpdatedAtMs,
	}, true, nil
}

// CountRequests implements selfservicestore.RequestTx.
func (t *selfServiceTx) CountRequests(ctx context.Context, ns namespace.Name) (int64, error) {
	n, err := t.q.CountSelfServiceRequests(ctx, ns.String())
	if err != nil {
		return 0, fmt.Errorf("count self-service requests: %w", err)
	}

	return n, nil
}

// CountInFlight implements selfservicestore.RequestTx.
func (t *selfServiceTx) CountInFlight(ctx context.Context, ns namespace.Name) (int64, error) {
	n, err := t.q.CountSelfServiceRevisionsInFlight(ctx, ns.String())
	if err != nil {
		return 0, fmt.Errorf("count self-service revisions in flight: %w", err)
	}

	return n, nil
}

// ReservationUsed implements selfservicestore.RequestTx.
func (t *selfServiceTx) ReservationUsed(
	ctx context.Context, ns namespace.Name, id quota.ReservationID,
) (bool, error) {
	used, err := t.q.SelfServiceReservationUsed(ctx, db.SelfServiceReservationUsedParams{
		Namespace: ns.String(), ReservationID: string(id),
	})
	if err != nil {
		return false, fmt.Errorf("select revision of a reservation: %w", err)
	}

	return used, nil
}

// VersionExists implements selfservicestore.RequestTx.
func (t *selfServiceTx) VersionExists(
	ctx context.Context, ref selfservice.BlueprintRef, n int64,
) (bool, error) {
	found, err := t.q.SelfServiceVersionExists(ctx, db.SelfServiceVersionExistsParams{
		Namespace: ref.Namespace.String(), Name: ref.Name, Number: n,
	})
	if err != nil {
		return false, fmt.Errorf("select blueprint version of a revision: %w", err)
	}

	return found, nil
}

// UnitExists implements selfservicestore.RequestTx.
func (t *selfServiceTx) UnitExists(ctx context.Context, u identity.Object) (bool, error) {
	found, err := t.q.SelfServiceUnitExists(ctx, db.SelfServiceUnitExistsParams{
		Namespace: u.Namespace().String(), Tool: u.Tool(), UnitID: u.UnitID(),
	})
	if err != nil {
		return false, fmt.Errorf("select unit of a request: %w", err)
	}

	return found, nil
}

// InsertRequest implements selfservicestore.RequestTx.
func (t *selfServiceTx) InsertRequest(ctx context.Context, r *selfservicestore.RequestRow) error {
	err := t.q.InsertSelfServiceRequest(ctx, db.InsertSelfServiceRequestParams{
		Namespace:       r.Namespace,
		ID:              r.ID,
		Blueprint:       r.Blueprint,
		Name:            r.Name,
		HomeJson:        r.HomeJSON,
		Ensure:          r.Ensure,
		UnitName:        r.UnitName,
		UnitTool:        r.UnitTool,
		UnitID:          r.UnitID,
		UnitRevision:    r.UnitRevision,
		QuotaScopesJson: r.QuotaScopesJSON,
		LastRevision:    r.LastRevision,
		AppliedRevision: r.AppliedRevision,
		Version:         r.Version,
		CreatedAtMs:     r.CreatedAtMs,
		UpdatedAtMs:     r.UpdatedAtMs,
	})
	if err != nil {
		return selfServiceWriteError("insert self-service request", err)
	}

	return nil
}

// UpdateRequest implements selfservicestore.RequestTx.
func (t *selfServiceTx) UpdateRequest(ctx context.Context, r *selfservicestore.RequestRow) (bool, error) {
	n, err := t.q.UpdateSelfServiceRequest(ctx, db.UpdateSelfServiceRequestParams{
		Namespace:       r.Namespace,
		ReadVersion:     r.Version - 1,
		ID:              r.ID,
		Ensure:          r.Ensure,
		UnitTool:        r.UnitTool,
		UnitID:          r.UnitID,
		UnitRevision:    r.UnitRevision,
		QuotaScopesJson: r.QuotaScopesJSON,
		LastRevision:    r.LastRevision,
		AppliedRevision: r.AppliedRevision,
		UpdatedAtMs:     r.UpdatedAtMs,
	})
	if err != nil {
		return false, selfServiceWriteError("update self-service request", err)
	}

	return n == 1, nil
}

// InsertRevision implements selfservicestore.RequestTx.
func (t *selfServiceTx) InsertRevision(ctx context.Context, r *selfservicestore.RevisionRow) error {
	err := t.q.InsertSelfServiceRevision(ctx, db.InsertSelfServiceRevisionParams{
		RequestID:        r.RequestID,
		Number:           r.Number,
		Origin:           r.Origin,
		State:            r.State,
		Operation:        r.Operation,
		BlueprintVersion: r.BlueprintVersion,
		GitCommit:        r.GitCommit,
		JobID:            r.JobID,
		JobVersion:       r.JobVersion,
		SubmittedBy:      r.SubmittedBy,
		Agent:            r.Agent,
		Reason:           r.Reason,
		ReservationID:    r.ReservationID,
		KeyID:            r.KeyID,
		DeadlineAtMs:     r.DeadlineAtMs,
		DocumentJson:     r.DocumentJSON,
		RecordJson:       r.RecordJSON,
		CreatedAtMs:      r.CreatedAtMs,
		UpdatedAtMs:      r.UpdatedAtMs,
	})
	if err != nil {
		return selfServiceWriteError("insert self-service revision", err)
	}

	return nil
}

// UpdateRevision implements selfservicestore.RequestTx.
func (t *selfServiceTx) UpdateRevision(ctx context.Context, r *selfservicestore.RevisionRow) (bool, error) {
	n, err := t.q.UpdateSelfServiceRevision(ctx, db.UpdateSelfServiceRevisionParams{
		RequestID:    r.RequestID,
		Number:       r.Number,
		State:        r.State,
		JobID:        r.JobID,
		JobVersion:   r.JobVersion,
		Reason:       r.Reason,
		DeadlineAtMs: r.DeadlineAtMs,
		RecordJson:   r.RecordJSON,
		UpdatedAtMs:  r.UpdatedAtMs,
	})
	if err != nil {
		return false, selfServiceWriteError("update self-service revision", err)
	}

	return n == 1, nil
}

// selfServiceWriteError returns the error of a write of a request or a revision.
// A row that a unique key refuses is a conflict of the domain: a request with
// the same name, a unit of another request or a second revision in flight.
func selfServiceWriteError(what string, err error) error {
	if isUniqueViolation(err) {
		return fmt.Errorf("%s: %w", what, selfservice.ErrConflict)
	}

	return fmt.Errorf("%s: %w", what, err)
}

// Quota implements selfservicestore.RequestTx.
func (t *selfServiceTx) Quota(fn func(q quota.Tx) error) error {
	return fn(&quotaTx{q: t.q, fence: t.fence})
}

// Provision implements selfservicestore.RequestTx.
func (t *selfServiceTx) Provision(ctx context.Context, p *selfservice.Provision) (identity.Object, error) {
	if t.units == nil {
		return selfservicestore.MakeUnit(ctx, t, t.fence, p)
	}

	u, err := t.units(t.tx).Provision(ctx, p)
	if err != nil {
		return identity.Object{}, fmt.Errorf("write the unit: %w", err)
	}

	return u, nil
}

// CreateStack implements selfservicestore.UnitTx.
func (t *selfServiceTx) CreateStack(ctx context.Context, st stack.Stack, m collection.Move, e audit.Entry) error {
	if err := createStackRows(ctx, t.locked, st, causeOfEntry(t.fence, e)); err != nil {
		return err
	}

	return t.place(ctx, m, e)
}

// CreateWorkspace implements selfservicestore.UnitTx.
func (t *selfServiceTx) CreateWorkspace(
	ctx context.Context, w workspace.Workspace, m collection.Move, e audit.Entry,
) error {
	if err := createWorkspaceRows(ctx, t.locked, w, causeOfEntry(t.fence, e)); err != nil {
		return err
	}

	return t.place(ctx, m, e)
}

// Start implements selfservicestore.RequestTx. The runner publishes the kind
// after the commit.
func (t *selfServiceTx) Start(ctx context.Context, req durable.StartRequest) (durable.Operation, error) {
	op, _, err := startOperation(ctx, t.q, req)
	if err != nil {
		return durable.Operation{}, fmt.Errorf("start operation %s: %w", req.Kind, err)
	}

	t.starts = append(t.starts, req.Kind)

	return op, nil
}

// Append implements selfservicestore.RequestTx.
func (t *selfServiceTx) Append(ctx context.Context, e []audit.Entry) error {
	for i := range e {
		if _, err := appendAuditEntry(ctx, t.locked, e[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// restoredSelfServiceTx is the selfservicestore.RestoreTx over the transaction of a
// swap. The restored revisions are in more than one namespace. locks holds the audit
// lock of each one, and inFlight holds the revisions in flight, read one time.
type restoredSelfServiceTx struct {
	*selfServiceTx

	locks    map[namespace.Name]auditlock.Tx
	inFlight []selfservicestore.InFlightRow
}

// Append implements selfservicestore.RequestTx. It refuses an entry of a namespace
// that is not in locks.
func (t restoredSelfServiceTx) Append(ctx context.Context, e []audit.Entry) error {
	for i := range e {
		if _, err := appendAuditEntry(ctx, t.locks[e[i].Namespace], e[i]); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}
	}

	return nil
}

// lockNamespacesInOrder takes the audit lock of each namespace of names one time, in
// the order of their bytes, whatever the order of names is. Two transactions that lock
// their namespaces only with this function, and hold no namespace row before the call,
// cannot deadlock on these rows.
func lockNamespacesInOrder(
	ctx context.Context, open auditlock.Open, names []namespace.Name,
) (map[namespace.Name]auditlock.Tx, error) {
	locks := make(map[namespace.Name]auditlock.Tx, len(names))

	for _, ns := range slices.Compact(slices.Sorted(slices.Values(names))) {
		locked, err := auditlock.Restored(ctx, open, ns)
		if err != nil {
			return nil, fmt.Errorf("lock the namespace of an audit entry: %w", err)
		}

		locks[ns] = locked
	}

	return locks, nil
}

// InFlight implements selfservicestore.RestoreTx.
func (t restoredSelfServiceTx) InFlight(context.Context) ([]selfservicestore.InFlightRow, error) {
	return t.inFlight, nil
}

// restoredInFlight returns the revisions in flight of the restored data.
func restoredInFlight(ctx context.Context, q *db.Queries) ([]selfservicestore.InFlightRow, error) {
	rows, err := q.ListSelfServiceRevisionsInFlight(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the self-service revisions in flight: %w", err)
	}

	out := make([]selfservicestore.InFlightRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, selfservicestore.InFlightRow{
			Ref: selfservice.RequestRef{
				Namespace: namespace.Name(r.Namespace), Blueprint: r.Blueprint, Name: r.Name,
			},
			Number: r.Number, Version: r.Version,
		})
	}

	return out, nil
}

// endRestoredSelfService ends the self-service revisions in flight of the
// restored data, in the transaction of the swap. open reads and writes the
// restored tables. The workers find the started operations with their poll.
func endRestoredSelfService(ctx context.Context, open auditlock.Open, restore backup.RestoreID) error {
	q := open.Queries()

	// The rows are read one time, before the locks, because no other transaction can
	// change them here.
	rows, err := restoredInFlight(ctx, q)
	if err != nil {
		return err
	}

	names := make([]namespace.Name, 0, len(rows))
	for i := range rows {
		names = append(names, rows[i].Ref.Namespace)
	}

	// All locks come before the first append. The swap changed each of these rows before,
	// in this transaction, and no other transaction sees the restored schema yet. So the
	// locks wait for nothing here. The fixed order does not rely on that.
	locks, err := lockNamespacesInOrder(ctx, open, names)
	if err != nil {
		return err
	}

	err = selfservicestore.EndRestored(ctx, restoredSelfServiceTx{
		selfServiceTx: &selfServiceTx{
			tx: nil, q: q, units: nil, locked: auditlock.Tx{},
			fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, starts: nil,
		},
		locks: locks, inFlight: rows,
	}, restore.String())
	if err != nil {
		return fmt.Errorf("self-service: %w", err)
	}

	return nil
}

// selfServiceMarker returns the narrow view of the transaction of locked that a state
// write gets. The transaction checked fence, and holds the lock of the audit appends of
// the namespace. It returns auditlock.ErrNotLocked when locked does not hold that lock.
func selfServiceMarker(locked auditlock.Tx, fence namespace.Fence) (selfservicestore.StateMarker, error) {
	if err := locked.Check(fence.Namespace); err != nil {
		return selfservicestore.StateMarker{}, fmt.Errorf("mark a state write: %w", err)
	}

	return selfservicestore.NewStateMarker(&selfServiceTx{
		tx: nil, q: locked.Queries(), units: nil, locked: locked, fence: fence, starts: nil,
	}, fence), nil
}

// place puts the new unit of m in its collection.
func (t *selfServiceTx) place(ctx context.Context, m collection.Move, e audit.Entry) error {
	err := setUnitCollection(ctx, t.q, m, e)
	if err != nil {
		if errors.Is(err, collection.ErrNotFound) {
			return fmt.Errorf("%w: %s with the ID %s", collection.ErrNotFound, m.To, m.ToID)
		}

		return fmt.Errorf("set the collection of the new unit: %w", err)
	}

	return nil
}
