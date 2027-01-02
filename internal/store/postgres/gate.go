package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/gatestore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var _ gate.Store = (*Store)(nil)

// Gates implements gate.Store.
func (s *Store) Gates() gate.Objects[gate.Gate] { return s.gate.Gates() }

// AccessLimits implements gate.Store.
func (s *Store) AccessLimits() gate.CheckedObjects[gate.AccessLimit] { return s.gate.AccessLimits() }

// ApprovalRules implements gate.Store.
func (s *Store) ApprovalRules() gate.Objects[gate.ApprovalRule] { return s.gate.ApprovalRules() }

// OwnershipRules implements gate.Store.
func (s *Store) OwnershipRules() gate.ReplaceObjects[gate.OwnershipRule] {
	return s.gate.OwnershipRules()
}

// PathSets implements gate.Store.
func (s *Store) PathSets() gate.Objects[gate.PathSet] { return s.gate.PathSets() }

// Settings implements gate.Store.
//
//nolint:ireturn // The method implements gate.Store, which returns the port.
func (s *Store) Settings() gate.Settings { return s.gate.Settings() }

// Records implements gate.Store.
//
//nolint:ireturn // The method implements gate.Store, which returns the port.
func (s *Store) Records() gate.Records { return s.gate.Records() }

var _ gate.BreakGlassStore = (*Store)(nil)

// IssueBreakGlassPass implements gate.BreakGlassStore.
func (s *Store) IssueBreakGlassPass(
	ctx context.Context, pass gate.BreakGlassPass, fence namespace.Fence, e audit.Entry,
) error {
	return s.gate.IssueBreakGlassPass(ctx, pass, fence, e)
}

// UseBreakGlassPass implements gate.BreakGlassStore.
func (s *Store) UseBreakGlassPass(
	ctx context.Context, key gate.BreakGlassKey, rec gate.Record, fence namespace.Fence,
	check func(gate.BreakGlassPass) error,
) (gate.BreakGlassPass, error) {
	return s.gate.UseBreakGlassPass(ctx, key, rec, fence, check)
}

// ObjectID implements gate.Store.
func (s *Store) ObjectID(ctx context.Context, scope gate.Scope) (string, error) {
	return s.gate.ObjectID(ctx, scope)
}

// Snapshot implements gate.Store.
func (s *Store) Snapshot(ctx context.Context, scopes []gate.Scope) (gate.Config, error) {
	return s.gate.Snapshot(ctx, scopes)
}

// HasAccessLimits implements gate.Store.
func (s *Store) HasAccessLimits(ctx context.Context) (bool, error) {
	return s.gate.HasAccessLimits(ctx)
}

// gateRunner opens the transactions of the gate store. Every write of the
// configuration takes the advisory lock of the scope @server first, as the
// other audited changes do, so a check across scopes cannot race another
// write. The lock comes before the namespace row, so the lock order cannot
// deadlock.
type gateRunner struct {
	s *Store
}

var _ gatestore.Runner = gateRunner{s: nil}

// Write implements gatestore.Runner.
func (r gateRunner) Write(
	ctx context.Context, scope gate.Scope, fence namespace.Fence, e audit.Entry, fn func(gatestore.Tx) (any, error),
) error {
	var result any

	run := func(q *db.Queries) error {
		var err error

		result, err = fn(newGateTx(q))

		return err
	}

	last := func(q *db.Queries) error {
		if result == nil {
			return nil
		}

		return finishCompletion(ctx, q, result)
	}

	if scope.Level() == gate.LevelInstallation {
		return r.s.inAuditedTxThen(ctx, &e, func(tx serverAuditTx) error { return run(tx.q) }, last)
	}

	return r.s.inLockedFencedAuditedTxThen(ctx, fence, &e, run, last)
}

// HasKind implements gatestore.Runner.
func (r gateRunner) HasKind(ctx context.Context, kind string) (bool, error) {
	found, err := r.s.queries.HasGateObjectOfKind(ctx, kind)
	if err != nil {
		return false, fmt.Errorf("select whether a gate object of the kind exists: %w", err)
	}

	return found, nil
}

// WriteCounted implements gatestore.Runner.
func (r gateRunner) WriteCounted(
	ctx context.Context, scope gate.Scope, fence namespace.Fence, e audit.Entry,
	fn func(gatestore.Tx) (int64, error),
) error {
	e, run, err := gatestore.CountedWrite(e, fn)
	if err != nil {
		return err
	}

	return r.Write(ctx, scope, fence, e, func(tx gatestore.Tx) (any, error) { return nil, run(tx) })
}

// WriteRecord implements gatestore.Runner.
func (r gateRunner) WriteRecord(
	ctx context.Context, ns namespace.Name, fence namespace.Fence, fn func(gatestore.Tx) error,
) error {
	run := func(q *db.Queries) error { return fn(newGateTx(q)) }

	if ns == audit.ServerScope {
		return r.s.inTx(ctx, run)
	}

	return r.s.inFencedTx(ctx, fence, run)
}

// Read implements gatestore.Runner.
func (r gateRunner) Read(ctx context.Context, fn func(gatestore.Tx) error) error {
	return r.s.inSnapshotTx(ctx, func(q *db.Queries) error { return fn(newGateTx(q)) })
}

// gateTx reads and writes the gate rows of one transaction.
type gateTx struct {
	q   *db.Queries
	ids map[namespace.Name]string
	// units holds the stable unit ID of each unit scope key that the
	// transaction resolved, and refs holds the unit of each namespace ID and
	// unit ID.
	units map[string]string
	refs  map[unitKey]unitRef
}

// unitKey is the key of the cache of the units of a transaction: the ID of
// the namespace that the lookup named, and the stable ID of the unit.
type unitKey struct {
	nsID   string
	unitID string
}

var _ gatestore.Tx = (*gateTx)(nil)

func newGateTx(q *db.Queries) *gateTx {
	return &gateTx{q: q, ids: map[namespace.Name]string{}, units: map[string]string{}, refs: map[unitKey]unitRef{}}
}

func (t *gateTx) ScopeExists(ctx context.Context, scope gate.Scope) (bool, error) {
	_, ok, err := t.rowScopeOf(ctx, scope)

	return ok, err
}

// ObjectID implements gatestore.Tx.
func (t *gateTx) ObjectID(ctx context.Context, scope gate.Scope) (string, bool, error) {
	if scope.Level() == gate.LevelUnit {
		id, ok, err := t.unitID(ctx, scope)
		if err != nil {
			return "", false, fmt.Errorf("%w: read the unit ID", gate.ErrUnavailable)
		}

		return id, ok, nil
	}

	if scope.Level() != gate.LevelCollection {
		return "", false, fmt.Errorf("%w: %s is not a collection scope or a unit scope", gate.ErrInvalid, scope)
	}

	row, err := t.q.GetCollection(ctx, db.GetCollectionParams{
		Namespace: scope.Namespace().String(), NameKey: scope.Collection(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("%w: read the collection ID", gate.ErrUnavailable)
	}

	return row.ID, true, nil
}

func (t *gateTx) Get(ctx context.Context, scope gate.Scope, kind, id string) (gatestore.Row, bool, error) {
	rs, ok, err := t.rowScopeOf(ctx, scope)
	if err != nil || !ok {
		return noRow(), false, err
	}

	row, err := t.q.GetGateObject(ctx, db.GetGateObjectParams{
		NamespaceID: rs.nsID, ScopeKey: rs.key, Kind: kind, ID: id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return noRow(), false, nil
	}

	if err != nil {
		return gatestore.Row{}, false, fmt.Errorf("select gate object: %w", err)
	}

	return gatestore.Row{Kind: kind, ID: id, Version: row.Version, Body: row.Body}, true, nil
}

func (t *gateTx) List(ctx context.Context, scope gate.Scope, kind string) ([]gatestore.Row, error) {
	rs, ok, err := t.rowScopeOf(ctx, scope)
	if err != nil || !ok {
		return nil, err
	}

	rows, err := t.q.ListGateObjects(
		ctx,
		db.ListGateObjectsParams{NamespaceID: rs.nsID, ScopeKey: rs.key, Kind: kind},
	)
	if err != nil {
		return nil, fmt.Errorf("select gate objects: %w", err)
	}

	out := make([]gatestore.Row, len(rows))
	for i, r := range rows {
		out[i] = gatestore.Row{Kind: kind, ID: r.ID, Version: r.Version, Body: r.Body}
	}

	return out, nil
}

func (t *gateTx) ListEveryScope(ctx context.Context, kind string) ([]gatestore.Located, error) {
	rows, err := t.q.ListGateObjectsOfKind(ctx, kind)
	if err != nil {
		return nil, fmt.Errorf("select gate objects of kind: %w", err)
	}

	out := make([]gatestore.Located, len(rows))
	for i, r := range rows {
		name, kerr := t.locatedKey(ctx, r.NamespaceID, r.ScopeKey, r.UnitID)
		if kerr != nil {
			return nil, kerr
		}

		out[i] = gatestore.Located{
			ScopeKey: name.key,
			Label:    name.label,
			Row:      gatestore.Row{Kind: kind, ID: r.ID, Version: r.Version, Body: r.Body},
		}
	}

	return out, nil
}

// ListScopes reads all scopes with one statement, so the count of round trips
// does not grow with the count of scopes.
//
// Defense in depth: the statement matches the ID of the namespace too. A scope
// key holds the name of its namespace or the ID of its unit already. The match
// does not rely on that: a key that repeats never reads another namespace.
func (t *gateTx) ListScopes(ctx context.Context, scopes []gate.Scope) ([][]gatestore.Row, error) {
	var arg db.ListGateObjectsOfScopesParams

	for i, scope := range scopes {
		rs, ok, err := t.rowScopeOf(ctx, scope)
		if err != nil {
			return nil, err
		}

		if ok {
			arg.Positions = append(arg.Positions, int64(i))
			arg.NamespaceIds = append(arg.NamespaceIds, rs.nsID)
			arg.ScopeKeys = append(arg.ScopeKeys, rs.key)
		}
	}

	out := make([][]gatestore.Row, len(scopes))

	if len(arg.Positions) == 0 {
		return out, nil
	}

	rows, err := t.q.ListGateObjectsOfScopes(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("select gate objects of scopes: %w", err)
	}

	for _, r := range rows {
		out[r.Position] = append(
			out[r.Position],
			gatestore.Row{Kind: r.Kind, ID: r.ID, Version: r.Version, Body: r.Body},
		)
	}

	return out, nil
}

func (t *gateTx) Count(ctx context.Context, scope gate.Scope, kind string) (int, error) {
	rs, ok, err := t.rowScopeOf(ctx, scope)
	if err != nil || !ok {
		return 0, err
	}

	n, err := t.q.CountGateObjects(ctx, db.CountGateObjectsParams{NamespaceID: rs.nsID, ScopeKey: rs.key, Kind: kind})
	if err != nil {
		return 0, fmt.Errorf("count gate objects: %w", err)
	}

	return int(n), nil
}

func (t *gateTx) Insert(ctx context.Context, scope gate.Scope, row gatestore.Row, at time.Time) error {
	rs, err := t.writeScopeOf(ctx, scope)
	if err != nil {
		return err
	}

	err = t.q.InsertGateObject(ctx, db.InsertGateObjectParams{
		NamespaceID: rs.nsID, ScopeKey: rs.key, Kind: row.Kind, ID: row.ID, Level: string(scope.Level()),
		UnitID: rs.unitID, Version: row.Version, Body: row.Body, UpdatedAtMs: at.UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("insert gate object: %w", err)
	}

	return nil
}

func (t *gateTx) Update(
	ctx context.Context,
	scope gate.Scope,
	row gatestore.Row,
	prev int64,
	at time.Time,
) (bool, error) {
	rs, err := t.writeScopeOf(ctx, scope)
	if err != nil {
		return false, err
	}

	n, err := t.q.UpdateGateObject(ctx, db.UpdateGateObjectParams{
		Version: row.Version, Body: row.Body, UpdatedAtMs: at.UnixMilli(), NamespaceID: rs.nsID, ScopeKey: rs.key,
		Kind: row.Kind, ID: row.ID, PrevVersion: prev,
	})
	if err != nil {
		return false, fmt.Errorf("update gate object: %w", err)
	}

	return n == 1, nil
}

func (t *gateTx) Delete(ctx context.Context, scope gate.Scope, kind, id string, prev int64) (bool, error) {
	rs, err := t.writeScopeOf(ctx, scope)
	if err != nil {
		return false, err
	}

	n, err := t.q.DeleteGateObject(ctx, db.DeleteGateObjectParams{
		NamespaceID: rs.nsID, ScopeKey: rs.key, Kind: kind, ID: id, PrevVersion: prev,
	})
	if err != nil {
		return false, fmt.Errorf("delete gate object: %w", err)
	}

	return n == 1, nil
}

func (t *gateTx) SetReferences(ctx context.Context, scope gate.Scope, kind, id string, refs []gatestore.Ref) error {
	rs, err := t.writeScopeOf(ctx, scope)
	if err != nil {
		return err
	}

	err = t.q.DeleteGateReferences(ctx, db.DeleteGateReferencesParams{
		NamespaceID: rs.nsID, ScopeKey: rs.key, OwnerKind: kind, OwnerID: id,
	})
	if err != nil {
		return fmt.Errorf("delete gate references: %w", err)
	}

	for _, ref := range refs {
		err = t.q.InsertGateReference(ctx, db.InsertGateReferenceParams{
			RefKind: ref.Kind, RefID: ref.ID, NamespaceID: rs.nsID, ScopeKey: rs.key, OwnerKind: kind, OwnerID: id,
		})
		if err != nil {
			return fmt.Errorf("insert gate reference: %w", err)
		}
	}

	return nil
}

func (t *gateTx) Narrower(ctx context.Context, scope gate.Scope, kind, id string) ([]gatestore.Located, error) {
	rs, ok, err := t.rowScopeOf(ctx, scope)
	if err != nil || !ok {
		return nil, err
	}

	rows, err := t.q.ListNarrowerGateObjects(ctx, db.ListNarrowerGateObjectsParams{
		Kind: kind, ID: id, Level: string(scope.Level()), NamespaceID: rs.nsID, ScopeKey: rs.key,
		CollectionKey: scope.Collection(),
	})
	if err != nil {
		return nil, fmt.Errorf("select narrower gate objects: %w", err)
	}

	out := make([]gatestore.Located, len(rows))
	for i, r := range rows {
		name, kerr := t.locatedKey(ctx, r.NamespaceID, r.ScopeKey, r.UnitID)
		if kerr != nil {
			return nil, kerr
		}

		out[i] = gatestore.Located{
			ScopeKey: name.key,
			Label:    name.label,
			Row:      gatestore.Row{Kind: kind, ID: id, Version: r.Version, Body: r.Body},
		}
	}

	return out, nil
}

func (t *gateTx) Referrers(ctx context.Context, scope gate.Scope, ref gatestore.Ref) ([]gatestore.Located, error) {
	rs, ok, err := t.rowScopeOf(ctx, scope)
	if err != nil || !ok {
		return nil, err
	}

	rows, err := t.q.ListGateReferrers(ctx, db.ListGateReferrersParams{
		RefKind: ref.Kind, RefID: ref.ID, Level: string(scope.Level()), NamespaceID: rs.nsID, ScopeKey: rs.key,
		CollectionKey: scope.Collection(),
	})
	if err != nil {
		return nil, fmt.Errorf("select gate referrers: %w", err)
	}

	out := make([]gatestore.Located, len(rows))
	for i, r := range rows {
		name, kerr := t.locatedKey(ctx, r.NamespaceID, r.ScopeKey, r.UnitID)
		if kerr != nil {
			return nil, kerr
		}

		out[i] = gatestore.Located{
			ScopeKey: name.key,
			Label:    name.label,
			Row:      gatestore.Row{Kind: r.Kind, ID: r.ID, Version: r.Version, Body: r.Body},
		}
	}

	return out, nil
}

func (t *gateTx) UnitCollection(ctx context.Context, scope gate.Scope) (string, bool, error) {
	rs, ok, err := t.rowScopeOf(ctx, scope)
	if err != nil || !ok || rs.unitID == "" {
		return "", false, err
	}

	key, err := t.q.GateUnitCollection(
		ctx,
		db.GateUnitCollectionParams{NamespaceID: rs.nsID, UnitID: rs.unitID},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("select unit collection: %w", err)
	}

	return key, true, nil
}

func (t *gateTx) InsertPass(ctx context.Context, ns namespace.Name, p gatestore.PassRow) (bool, error) {
	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil {
		return false, err
	}

	if !ok || ns == audit.ServerScope {
		return false, namespace.ErrNotFound
	}

	rows, err := t.q.InsertGateBreakGlassPass(ctx, db.InsertGateBreakGlassPassParams{
		ID: p.ID, NamespaceID: nsID, Holder: p.Holder, UnitID: p.UnitID, OperationKind: p.Kind,
		RecordID: p.Record, Reason: p.Reason, IssuedAtMs: p.IssuedAtMs,
		ExpiresAtMs: p.IssuedAtMs + gate.BreakGlassPassWindow.Milliseconds(), FinalGates: p.FinalGates,
		UnansweredGates: p.Unanswered,
	})
	if isUniqueViolation(err) {
		return false, fmt.Errorf("%w: the break-glass pass ID %s is used", gate.ErrConflict, p.ID)
	}

	if err != nil {
		return false, fmt.Errorf("insert break-glass pass: %w", err)
	}

	return rows == 1, nil
}

func (t *gateTx) UsePass(ctx context.Context, ns namespace.Name, u gatestore.PassUse) (gatestore.PassRow, bool, error) {
	var none gatestore.PassRow

	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil || !ok || ns == audit.ServerScope {
		return none, false, err
	}

	row, err := t.q.UseGateBreakGlassPass(ctx, db.UseGateBreakGlassPassParams{
		UsedAtMs: u.AtMs, UsedRecordID: u.Record, ID: u.ID, NamespaceID: nsID, Holder: u.Holder, UnitID: u.UnitID,
		OperationKind: u.Kind, WindowStartMs: u.AtMs, WindowEndMs: u.AtMs,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("use break-glass pass: %w", err)
	}

	return gatestore.PassRow{
		ID: row.ID, Holder: row.Holder, UnitID: row.UnitID, Kind: row.OperationKind, Record: row.RecordID,
		Reason: row.Reason, IssuedAtMs: row.IssuedAtMs, FinalGates: row.FinalGates,
		Unanswered: row.UnansweredGates,
	}, true, nil
}

func (t *gateTx) RecordExists(ctx context.Context, id string) (bool, error) {
	_, err := t.q.GetGateRecordByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("select gate record: %w", err)
	}

	return true, nil
}

func (t *gateTx) InsertRecord(ctx context.Context, ns namespace.Name, r gatestore.RecordRow) error {
	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil {
		return err
	}

	if !ok {
		return namespace.ErrNotFound
	}

	err = t.q.InsertGateRecord(ctx, db.InsertGateRecordParams{
		ID: r.ID, NamespaceID: nsID, Point: r.Point, ChangeKind: r.ChangeKind, ChangeID: r.ChangeID, AtMs: r.AtMs,
		LastAtMs: r.LastAtMs, Count: r.Count, RefusalKey: r.RefusalKey, Body: r.Body,
	})
	if isUniqueViolation(err) {
		return fmt.Errorf("%w: the record ID %s is used", gate.ErrConflict, r.ID)
	}

	if err != nil {
		return fmt.Errorf("insert gate record: %w", err)
	}

	return nil
}

func (t *gateTx) InsertNewRecord(ctx context.Context, ns namespace.Name, r gatestore.RecordRow) (bool, error) {
	// Defense in depth: the record check of the port refuses an empty name,
	// and the caller sends a record of the installation to InsertRecord. This
	// check stays so that a new caller cannot store a record with no
	// namespace through this statement.
	if ns == "" || ns == audit.ServerScope {
		return false, fmt.Errorf("%w: a record of a namespace needs the name of a namespace", gate.ErrInvalid)
	}

	n, err := t.q.InsertGateRecordInNamespace(ctx, db.InsertGateRecordInNamespaceParams{
		ID: r.ID, Point: r.Point, ChangeKind: r.ChangeKind, ChangeID: r.ChangeID, AtMs: r.AtMs, LastAtMs: r.LastAtMs,
		Count: r.Count, RefusalKey: r.RefusalKey, Body: r.Body, Namespace: ns.String(),
	})
	if isUniqueViolation(err) {
		return false, fmt.Errorf("%w: the record ID %s is used", gate.ErrConflict, r.ID)
	}

	if err != nil {
		return false, fmt.Errorf("insert gate record: %w", err)
	}

	return n == 1, nil
}

func (t *gateTx) Record(ctx context.Context, ns namespace.Name, id string) (string, bool, error) {
	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil || !ok {
		return "", false, err
	}

	body, err := t.q.GetGateRecord(ctx, db.GetGateRecordParams{ID: id, NamespaceID: nsID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("select gate record: %w", err)
	}

	return body, true, nil
}

func (t *gateTx) RecordsByChange(ctx context.Context, ns namespace.Name, kind, id string) ([]string, error) {
	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil || !ok {
		return nil, err
	}

	bodies, err := t.q.ListGateRecordsByChange(ctx, db.ListGateRecordsByChangeParams{
		NamespaceID: nsID, ChangeKind: kind, ChangeID: id,
	})
	if err != nil {
		return nil, fmt.Errorf("select gate records of a change: %w", err)
	}

	return bodies, nil
}

func (t *gateTx) QueryRecords(ctx context.Context, ns namespace.Name, w gatestore.Window) ([]string, error) {
	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil || !ok {
		return nil, err
	}

	bodies, err := t.q.QueryGateRecords(ctx, db.QueryGateRecordsParams{
		NamespaceID: nsID, Point: w.Point, FromMs: w.From.UnixMilli(), ToMs: w.To.UnixMilli(),
		MaxRows: int32(w.Limit), //nolint:gosec // The port checks 1 to gate.MaxSimulateRecords.
	})
	if err != nil {
		return nil, fmt.Errorf("select gate records: %w", err)
	}

	return bodies, nil
}

func (t *gateTx) PruneRecords(
	ctx context.Context, ns namespace.Name, point string, cutoff time.Time, batch int,
) ([]string, error) {
	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil || !ok {
		return nil, err
	}

	ids, err := t.q.PruneGateRecords(ctx, db.PruneGateRecordsParams{
		NamespaceID: nsID, Point: point, CutoffMs: cutoff.UnixMilli(), MaxRows: clampInt32(batch),
	})
	if err != nil {
		return nil, fmt.Errorf("delete gate records: %w", err)
	}

	return ids, nil
}

func (t *gateTx) FindRefusal(
	ctx context.Context, ns namespace.Name, key string, since time.Time,
) (gatestore.RecordRow, bool, error) {
	nsID, ok, err := t.namespaceID(ctx, ns)
	if err != nil || !ok {
		return noRecordRow(), false, err
	}

	if err = t.q.LockGateRefusal(ctx, nsID+":"+key); err != nil {
		return noRecordRow(), false, fmt.Errorf("lock gate refusal: %w", err)
	}

	row, err := t.q.FindGateRefusal(ctx, db.FindGateRefusalParams{
		NamespaceID: nsID, RefusalKey: key, SinceMs: since.UnixMilli(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return noRecordRow(), false, nil
	}

	if err != nil {
		return noRecordRow(), false, fmt.Errorf("select gate refusal: %w", err)
	}

	return gatestore.RecordRow{
		ID: row.ID, Point: "", ChangeKind: "", ChangeID: "", AtMs: 0, LastAtMs: 0, Count: row.Count,
		RefusalKey: key, Body: row.Body,
	}, true, nil
}

func (t *gateTx) UpdateRefusal(ctx context.Context, r gatestore.RecordRow) error {
	err := t.q.UpdateGateRefusal(
		ctx,
		db.UpdateGateRefusalParams{ID: r.ID, Count: r.Count, LastAtMs: r.LastAtMs, Body: r.Body},
	)
	if err != nil {
		return fmt.Errorf("update gate refusal: %w", err)
	}

	return nil
}

// rowScope is where the rows of a scope are: the ID of its namespace, the key
// that the rows hold, and the stable ID of the unit of a unit scope.
type rowScope struct {
	nsID   string
	key    string
	unitID string
}

// unitRef is the namespace, the tool and the name of the unit of a stable ID,
// and whether the unit is live or deleted.
type unitRef struct {
	ns      namespace.Name
	tool    string
	name    string
	deleted bool
}

// noUnitRef is the unitRef that a lookup with no unit returns.
func noUnitRef() unitRef {
	return unitRef{ns: "", tool: "", name: "", deleted: false}
}

// noRowScope is the rowScope that a read with no rows returns.
func noRowScope() rowScope {
	return rowScope{nsID: "", key: "", unitID: ""}
}

// rowScopeOf returns the rows of scope: the scope key for each level but a
// unit. For a unit, it is the key of the stable ID that the scope carries,
// of a live or a deleted unit, and else the key of the ID of the live unit
// that has the name. It reports false for a namespace that does not exist and
// for a unit scope with no ID whose name no live unit holds.
func (t *gateTx) rowScopeOf(ctx context.Context, scope gate.Scope) (rowScope, bool, error) {
	nsID, ok, err := t.scopeNamespaceID(ctx, scope)
	if err != nil || !ok {
		return noRowScope(), false, err
	}

	if scope.Level() != gate.LevelUnit {
		return rowScope{nsID: nsID, key: scope.Key(), unitID: ""}, true, nil
	}

	id := scope.UnitID()
	if id != "" {
		if checkErr := t.checkUnitID(ctx, nsID, scope); checkErr != nil {
			return noRowScope(), false, checkErr
		}

		return rowScope{nsID: nsID, key: gatestore.UnitRowKey(id), unitID: id}, true, nil
	}

	id, ok, err = t.unitID(ctx, scope)
	if err != nil || !ok {
		return noRowScope(), false, err
	}

	return rowScope{nsID: nsID, key: gatestore.UnitRowKey(id), unitID: id}, true, nil
}

// checkUnitID returns gate.ErrInvalid when the stable ID that the unit scope
// carries names no live or deleted unit of the namespace and the tool of the
// scope. A check that names a unit by its ID reads the rows of that unit only,
// so an ID of another unit, of another tool or of a purged unit fails closed.
func (t *gateTx) checkUnitID(ctx context.Context, nsID string, scope gate.Scope) error {
	ref, ok, err := t.unitOfID(ctx, nsID, scope.UnitID())
	if err != nil {
		return err
	}

	obj, isUnit := scope.Unit()
	if !ok || !isUnit || ref.tool != obj.Tool() || ref.ns != obj.Namespace() {
		return fmt.Errorf("%w: the unit ID of %s names no unit of its namespace and tool", gate.ErrInvalid, scope)
	}

	return nil
}

// unitOfID returns the live or the deleted unit of the stable ID id in the
// namespace nsID, and false when there is none.
func (t *gateTx) unitOfID(ctx context.Context, nsID, id string) (unitRef, bool, error) {
	// Defense in depth: the queries select the unit by the namespace and the
	// ID, and checkUnitID compares the namespace and the tool of the unit
	// with the scope. The cache keys on the namespace too, so that a unit
	// that a lookup of one namespace found never answers a lookup of another.
	key := unitKey{nsID: nsID, unitID: id}
	if ref, ok := t.refs[key]; ok {
		return ref, true, nil
	}

	live, err := t.q.GetGateLiveUnit(ctx, db.GetGateLiveUnitParams{NamespaceID: nsID, UnitID: id})
	if err == nil {
		ref := unitRef{ns: namespace.Name(live.Namespace), tool: live.Tool, name: live.Name, deleted: false}
		t.refs[key] = ref

		return ref, true, nil
	}

	if !errors.Is(err, pgx.ErrNoRows) {
		return noUnitRef(), false, fmt.Errorf("select gate live unit: %w", err)
	}

	gone, err := t.q.GetGateDeletedUnit(ctx, db.GetGateDeletedUnitParams{NamespaceID: nsID, UnitID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return noUnitRef(), false, nil
	}

	if err != nil {
		return noUnitRef(), false, fmt.Errorf("select gate deleted unit: %w", err)
	}

	ref := unitRef{ns: namespace.Name(gone.Namespace), tool: gone.Tool, name: gone.Name, deleted: true}
	t.refs[key] = ref

	return ref, true, nil
}

// unitID returns the stable ID of the live unit that holds the name of the
// unit scope, and false when no live unit holds it. A deleted unit never
// holds a name, so a new unit with the name of a deleted unit has none of its
// rows.
func (t *gateTx) unitID(ctx context.Context, scope gate.Scope) (string, bool, error) {
	if id, ok := t.units[scope.Key()]; ok {
		return id, true, nil
	}

	obj, ok := scope.Unit()
	if !ok {
		return "", false, fmt.Errorf("%w: %s is not a unit scope", gate.ErrInvalid, scope)
	}

	id, err := t.q.GetInventoryUnit(ctx, db.GetInventoryUnitParams{
		Namespace: obj.Namespace().String(), Tool: obj.Tool(), Name: obj.UnitName(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("select inventory unit: %w", err)
	}

	// Defense in depth: the inventory never holds an empty unit ID, and the
	// table checks that a unit row holds one. This check stays so that an
	// empty ID never becomes the key of the rows of every such unit.
	if id == "" {
		return "", false, fmt.Errorf("%w: the inventory holds no ID for %s", gate.ErrInvalid, scope)
	}

	t.units[scope.Key()] = id

	return id, true, nil
}

// writeScopeOf is rowScopeOf for a write: it returns namespace.ErrNotFound for
// a namespace that does not exist and the error of gatestore.NoUnitError for a
// unit scope whose name no live unit holds. A write names a unit by its name
// only: a unit scope with a stable ID returns gate.ErrInvalid.
func (t *gateTx) writeScopeOf(ctx context.Context, scope gate.Scope) (rowScope, error) {
	// Defense in depth: the configuration routes build a unit scope from the
	// name in the path, and the runner refuses a write at a unit scope with
	// an ID. This check stays so that no write path can store a row for a
	// deleted unit.
	if scope.UnitID() != "" {
		return noRowScope(), fmt.Errorf("%w: a write names the unit of %s by its name, not by its ID",
			gate.ErrInvalid, scope)
	}

	rs, ok, err := t.rowScopeOf(ctx, scope)
	if err != nil {
		return noRowScope(), err
	}

	if ok {
		return rs, nil
	}

	// Defense in depth: the runner refuses a write at a unit scope with no
	// live unit before the write runs. This check stays so that a write path
	// that skips the runner cannot store a row of no unit.
	if scope.Level() == gate.LevelUnit {
		return noRowScope(), gatestore.NoUnitError(scope)
	}

	return noRowScope(), namespace.ErrNotFound
}

// locatedName is the scope key and the label of a row that a query across
// scopes found (see gatestore.Located).
type locatedName struct {
	key   string
	label string
}

// locatedKey returns the scope key and the label of a row that a query across
// scopes found. For each level but a unit, both are the stored key. For a unit
// row, the key is the scope key of the name of its unit, live or deleted, which
// the decode of the row needs. The label is that key for a live unit, and
// gatestore.DeletedUnitLabel for a deleted unit, so a refusal never names a
// deleted unit by a name that a live unit can hold. A unit row of no unit fails
// closed.
func (t *gateTx) locatedKey(ctx context.Context, nsID, stored, unitID string) (locatedName, error) {
	if unitID == "" {
		return locatedName{key: stored, label: stored}, nil
	}

	ref, ok, err := t.unitOfID(ctx, nsID, unitID)
	if err != nil {
		return locatedName{key: "", label: ""}, err
	}

	if !ok {
		return locatedName{key: "", label: ""}, fmt.Errorf("%w: the gate row %s names no unit", gate.ErrInvalid, stored)
	}

	scope, err := gate.UnitScope(ref.ns, ref.tool, ref.name)
	if err != nil {
		return locatedName{key: "", label: ""}, fmt.Errorf("scope of the unit of the gate row %s: %w", stored, err)
	}

	if ref.deleted {
		return locatedName{key: scope.Key(), label: gatestore.DeletedUnitLabel(ref.tool, unitID)}, nil
	}

	return locatedName{key: scope.Key(), label: scope.Key()}, nil
}

// scopeNamespaceID is namespaceID for the namespace of a scope: the scope of
// the installation is in audit.ServerScope.
func (t *gateTx) scopeNamespaceID(ctx context.Context, scope gate.Scope) (string, bool, error) {
	if scope.Level() == gate.LevelInstallation {
		return t.namespaceID(ctx, audit.ServerScope)
	}

	return t.namespaceID(ctx, scope.Namespace())
}

// namespaceID returns the stable ID of the namespace of ns, the empty ID for
// audit.ServerScope (the installation), and false for a namespace that does
// not exist. It returns gate.ErrInvalid for the empty name.
func (t *gateTx) namespaceID(ctx context.Context, ns namespace.Name) (string, bool, error) {
	if ns == "" {
		return "", false, fmt.Errorf("%w: the namespace is empty", gate.ErrInvalid)
	}

	if ns == audit.ServerScope {
		return "", true, nil
	}

	if id, ok := t.ids[ns]; ok {
		return id, true, nil
	}

	id, err := t.q.GetNamespaceID(ctx, ns.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("select namespace ID: %w", err)
	}

	t.ids[ns] = id

	return id, true, nil
}

// checkGateJoin returns collection.ErrGateConflict when a gate, an approval
// rule, an ownership rule or a path set of the unit of the move m conflicts with
// one of the collection that the unit joins.
func checkGateJoin(ctx context.Context, q *db.Queries, m collection.Move) error {
	unit, err := gate.UnitScope(m.Unit.Namespace, m.Unit.Tool, m.Unit.Name)
	if err != nil {
		return fmt.Errorf("unit scope: %w", err)
	}

	err = gatestore.CheckJoin(ctx, newGateTx(q), unit, gate.CollectionScope(m.To.Namespace, m.To.Name))
	if err != nil {
		return fmt.Errorf("check the gates of the collection: %w", err)
	}

	return nil
}

// unitGate names the unit of a purge: its namespace, its tool, the name that
// the delete left it, and its stable ID.
type unitGate struct {
	ns   namespace.Name
	tool string
	name string
	id   string
}

// purgeUnitGate deletes the gates, access limits, rules and path sets of the
// unit u, when a purge removes the unit. The rows key on the stable ID of the
// unit, so a live unit with the same name keeps its own rows. It returns the
// audit changes that name the removed objects, with the scope key of the name
// that the delete left the unit.
func purgeUnitGate(ctx context.Context, q *db.Queries, u unitGate, room int) ([]audit.Change, error) {
	// Defense in depth: the purge names the unit by its stable ID, which is
	// never empty. This check stays so that an empty ID never selects the rows
	// of another scope.
	if u.id == "" {
		return nil, fmt.Errorf("%w: the purge names no unit ID", gate.ErrInvalid)
	}

	nsID, err := q.GetNamespaceID(ctx, u.ns.String())
	if err != nil {
		return nil, fmt.Errorf("select namespace ID: %w", err)
	}

	keys, err := q.ListUnitGateObjectKeys(ctx, db.ListUnitGateObjectKeysParams{NamespaceID: nsID, UnitID: u.id})
	if err != nil {
		return nil, fmt.Errorf("select unit gate objects: %w", err)
	}

	scopeKey := gatestore.UnitRowKey(u.id)
	if scope, serr := gate.UnitScope(u.ns, u.tool, u.name); serr == nil {
		scopeKey = scope.Key()
	}

	removed := make([]gatestore.Removed, len(keys))
	for i, k := range keys {
		removed[i] = gatestore.Removed{Kind: k.Kind, ID: k.ID, ScopeKey: scopeKey}
	}

	if err = q.DeleteUnitGateObjects(ctx, db.DeleteUnitGateObjectsParams{NamespaceID: nsID, UnitID: u.id}); err != nil {
		return nil, fmt.Errorf("delete unit gate objects: %w", err)
	}

	return gatestore.RemovedChanges(removed, room), nil
}

// purgeCollectionGate deletes the configuration that the collection ref holds,
// when a delete removes the collection. It returns the audit changes that name
// the removed objects.
func purgeCollectionGate(ctx context.Context, q *db.Queries, ref collection.Ref, room int) ([]audit.Change, error) {
	nsID, err := q.GetNamespaceID(ctx, ref.Namespace.String())
	if err != nil {
		return nil, fmt.Errorf("select namespace ID: %w", err)
	}

	scope := gate.CollectionScope(ref.Namespace, ref.Name)

	keys, err := q.ListScopeGateObjectKeys(ctx, db.ListScopeGateObjectKeysParams{
		NamespaceID: nsID, ScopeKey: scope.Key(),
	})
	if err != nil {
		return nil, fmt.Errorf("select collection gate objects: %w", err)
	}

	removed := make([]gatestore.Removed, len(keys))
	for i, k := range keys {
		removed[i] = gatestore.Removed{Kind: k.Kind, ID: k.ID, ScopeKey: k.ScopeKey}
	}

	params := db.DeleteScopeGateObjectsParams{NamespaceID: nsID, ScopeKey: scope.Key()}
	if err = q.DeleteScopeGateObjects(ctx, params); err != nil {
		return nil, fmt.Errorf("delete collection gate objects: %w", err)
	}

	return gatestore.RemovedChanges(removed, room), nil
}

// noRow is the row that a read returns with false.
func noRow() gatestore.Row {
	return gatestore.Row{Kind: "", ID: "", Version: 0, Body: ""}
}

// noRecordRow is the record row that a read returns with false.
func noRecordRow() gatestore.RecordRow {
	return gatestore.RecordRow{
		ID: "", Point: "", ChangeKind: "", ChangeID: "", AtMs: 0, LastAtMs: 0, Count: 0, RefusalKey: "", Body: "",
	}
}
