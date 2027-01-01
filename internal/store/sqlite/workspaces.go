package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	_ workspace.Store      = (*Store)(nil)
	_ workspace.StateStore = (*Store)(nil)
)

// workspaceInventoryTool names OpenTofu in inventory entries.
const workspaceInventoryTool = workspace.InventoryTool

// CreateWorkspace implements workspace.Store with a fenced insert. The
// inventory entry is written in the same transaction.
func (s *Store) CreateWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return createWorkspaceRows(ctx, q, w, causeOfCreate(fence))
	})
}

// CreateWorkspacePlaced implements workspace.PlacedStore. The workspace, its
// inventory entry, its membership of the collection and the audit entry of the
// placement share one fenced transaction.
func (s *Store) CreateWorkspacePlaced(
	ctx context.Context, w workspace.Workspace, p workspace.Placement, fence namespace.Fence,
) error {
	// Defense in depth: the service and the handler check the placement too.
	// This check stays so that a new caller of the store cannot make a
	// workspace that no collection holds.
	if !p.Complete(w.Ref.Namespace) {
		return collection.ErrNoCollection
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	e := p.Entry

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		if err := createWorkspaceRows(ctx, q, w, causeOfEntry(fence, e)); err != nil {
			return err
		}

		return setUnitCollection(ctx, q, workspacePlacementMove(w, p), e)
	})
}

// workspacePlacementMove returns the move that puts the new workspace w in the
// collection of p: the workspace has no collection yet.
func workspacePlacementMove(w workspace.Workspace, p workspace.Placement) collection.Move {
	return collection.Move{
		Unit: collection.UnitRef{
			Namespace: w.Ref.Namespace, Tool: workspaceInventoryTool, Name: w.Ref.Name.String(),
		},
		From: "", To: p.Collection, ToID: p.CollectionID, EndsLock: false,
	}
}

// createWorkspaceRows inserts the workspace and its inventory entry in the
// transaction of q.
func createWorkspaceRows(ctx context.Context, q *db.Queries, w workspace.Workspace, cause unitCause) error {
	row := codec.ToWorkspaceRow(w)

	if err := refuseUnderNamespaceLock(ctx, q, w.Ref, workspace.LockPassFrom(ctx)); err != nil {
		return err
	}

	n, err := q.CreateWorkspace(ctx, db.CreateWorkspaceParams{
		ID:                    row.ID,
		Namespace:             row.Namespace,
		Name:                  row.Name,
		Revision:              row.Revision,
		LockID:                row.LockID,
		LockHolder:            row.LockHolder,
		LockReason:            row.LockReason,
		LockTokenID:           row.LockTokenID,
		LockJobID:             row.LockJobID,
		LockedAtMs:            row.LockedAtMs,
		CurrentStateVersionID: row.CurrentStateVersion,
		AllowForcedWrites:     row.AllowForcedWrites,
		AllowUnlockedWrites:   row.AllowUnlockedWrites,
		CreatedAtMs:           row.CreatedAtMs,
		UpdatedAtMs:           row.UpdatedAtMs,
		LastReleaseLockID:     row.LastReleaseLockID,
		LastReleaseHolder:     row.LastReleaseHolder,
		LastReleaseBy:         row.LastReleaseBy,
		LastReleaseKind:       row.LastReleaseKind,
		LastReleaseAtMs:       row.LastReleaseAtMs,
	})
	if err != nil {
		return fmt.Errorf("insert workspace: %w", err)
	}

	if n == 0 {
		return workspace.ErrAlreadyExists
	}

	err = publishWorkspaceInventory(
		ctx,
		q,
		w.Ref,
		unitWrite{unitID: row.ID, atMs: row.UpdatedAtMs, kind: inventory.ChangeCreated},
	)
	if err != nil {
		return err
	}

	// The first rule of the new workspace commits with the workspace, or
	// neither does.
	return writeNewUnitRule(ctx, q, newUnit{
		At: w.CreatedAt, Namespace: w.Ref.Namespace, Tool: workspaceInventoryTool, Name: w.Ref.Name.String(),
		ID: row.ID, Cause: cause,
	})
}

// GetWorkspace implements workspace.Store.
func (s *Store) GetWorkspace(ctx context.Context, ref workspace.Ref) (workspace.Workspace, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.ReadWorkspace(ctx, db.ReadWorkspaceParams{
		Namespace: ref.Namespace.String(),
		Name:      ref.Name.String(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.Workspace{}, workspace.ErrNotFound
	}

	if err != nil {
		return workspace.Workspace{}, fmt.Errorf("select workspace: %w", err)
	}

	w := workspaceFromRow(row.Workspace, row.NamespaceID)
	w.InCollection = row.InCollection

	return w, nil
}

// GetWorkspaceByID implements workspace.Store.
func (s *Store) GetWorkspaceByID(ctx context.Context, id workspace.ID) (workspace.Workspace, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.ReadWorkspaceByID(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.Workspace{}, workspace.ErrNotFound
	}

	if err != nil {
		return workspace.Workspace{}, fmt.Errorf("select workspace: %w", err)
	}

	w := workspaceFromRow(row.Workspace, row.NamespaceID)
	w.InCollection = row.InCollection

	return w, nil
}

// ListWorkspaces implements workspace.Store.
func (s *Store) ListWorkspaces(ctx context.Context, ns namespace.Name) ([]workspace.Workspace, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ReadWorkspaces(ctx, ns.String())
	if err != nil {
		return nil, fmt.Errorf("select workspaces: %w", err)
	}

	out := make([]workspace.Workspace, 0, len(rows))
	for i := range rows {
		out = append(out, workspaceFromRow(rows[i].Workspace, rows[i].NamespaceID))
	}

	return out, nil
}

// ReleaseUnfenced implements workspace.Store. It saves a released unit like
// SaveWorkspace, and refuses the save with ErrOverrideRefused unless the
// forced-write switches of the namespace and of the unit are on, in the same
// transaction. It appends the audit entry e in
// that transaction.
func (s *Store) ReleaseUnfenced(
	ctx context.Context, w workspace.Workspace, fence namespace.Fence, e audit.Entry,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		wrow, err := q.GetWorkspaceByID(ctx, w.ID.String())
		if errors.Is(err, sql.ErrNoRows) {
			return workspace.ErrNotFound
		}

		if err != nil {
			return fmt.Errorf("read workspace: %w", err)
		}

		if switchErr := checkForcedSwitches(ctx, q, wrow); switchErr != nil {
			return switchErr
		}

		return saveWorkspaceRow(ctx, unitStateTx{q: q, logger: s.logger}, w, &e)
	})
}

// SaveWorkspaceRecording implements workspace.Store. It saves a unit like
// SaveWorkspace and appends the audit entry e in the same transaction.
func (s *Store) SaveWorkspaceRecording(
	ctx context.Context, w workspace.Workspace, fence namespace.Fence, e audit.Entry,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		return saveWorkspaceRow(ctx, unitStateTx{q: q, logger: s.logger}, w, &e)
	})
}

// SaveWorkspace implements workspace.Store: a compare-and-swap on the
// revision. The inventory entry moves with the write in the same transaction.
func (s *Store) SaveWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return saveWorkspaceRow(ctx, unitStateTx{q: q, logger: s.logger}, w, nil)
	})
}

// DeleteWorkspace implements workspace.Store. It soft-deletes the workspace in
// one fenced transaction (ADR 47), with its audit entry e (ADR 60, fail
// closed): it frees the name, keeps the state versions
// and the wrapped data key, and moves the inventory entry to the deleted
// units. It returns
// ErrLocked while the workspace is locked (this includes a manual lock on the
// workspace, its collection or its namespace, which also matches
// manuallock.ErrLocked), ErrPendingState while it has a
// pending state version, and ErrNotFound if no live
// workspace has ref. The transaction holds the write lock from the start, so a
// concurrent lock of the workspace either runs before the check or waits
// until the delete commits.
func (s *Store) DeleteWorkspace(
	ctx context.Context, ref workspace.Ref, guard workspace.DeleteGuard, fence namespace.Fence,
	d inventory.Deletion,
) error {
	// Defense in depth: the transaction checks the audit scope against the
	// fence. A direct caller can still supply a reference in another namespace.
	if ref.Namespace != fence.Namespace {
		return namespace.ErrFenced
	}

	e := d.Entry

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		row, getErr := q.GetWorkspace(ctx, db.GetWorkspaceParams{
			Namespace: ref.Namespace.String(),
			Name:      ref.Name.String(),
		})
		if errors.Is(getErr, sql.ErrNoRows) {
			return workspace.ErrNotFound
		}

		if getErr != nil {
			return fmt.Errorf("select workspace: %w", getErr)
		}

		if refusal := refuseWorkspaceDelete(ctx, q, ref, row.ID); refusal != nil {
			return refusal
		}

		if busyErr := refuseBusyWorkspace(ctx, q, row.LockID, row.ID); busyErr != nil {
			return busyErr
		}

		if guardErr := checkDeleteGuard(ctx, q, guard, row, &e); guardErr != nil {
			return guardErr
		}

		n, deleteErr := q.SoftDeleteWorkspace(ctx, db.SoftDeleteWorkspaceParams{
			DeletedAtMs: sql.NullInt64{Int64: e.At.UnixMilli(), Valid: true},
			ID:          row.ID,
		})
		if deleteErr != nil {
			return fmt.Errorf("delete workspace: %w", deleteErr)
		}

		if n == 0 {
			return workspace.ErrNotFound
		}

		e.ObjectID = row.ID

		return moveWorkspaceInventoryToDeleted(ctx, q, ref, row.ID, d)
	})
}

// checkDeleteGuard checks the guard against the row that the transaction holds:
// the state that the caller counted must still be the current one. Then it checks
// the followers. A forced delete records their number on e.
func checkDeleteGuard(
	ctx context.Context, q *db.Queries, guard workspace.DeleteGuard, row db.Workspace, e *audit.Entry,
) error {
	err := guard.Allow(e.Action, workspace.ID(row.ID), workspace.StateVersionID(row.CurrentStateVersionID))
	if err != nil {
		return fmt.Errorf("check the counted state: %w", err)
	}

	followers := triggerstore.NormalDelete
	if guard.Mode == workspace.DeleteForced {
		followers = triggerstore.ForcedDelete
	}

	source := graph.Unit{Namespace: namespace.Name(row.Namespace), Tool: workspace.InventoryTool, ID: row.ID}

	return checkFollowers(ctx, q, e, source, followers)
}

// refuseBusyWorkspace returns ErrLocked while the workspace holds a lock, and
// ErrPendingState while it has a pending state version, so a delete never
// leaves an upload without its workspace. The caller runs it in the delete
// transaction, which holds the write lock, so no declare runs between the count and the delete.
func refuseBusyWorkspace(ctx context.Context, q *db.Queries, lockID, workspaceID string) error {
	if lockID != "" {
		return workspace.ErrLocked
	}

	pending, err := q.CountPendingStateVersions(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("count pending state versions: %w", err)
	}

	if pending > 0 {
		return workspace.ErrPendingState
	}

	return nil
}

// moveWorkspaceInventoryToDeleted moves the inventory entry of the deleted
// workspace ref, with the ID workspaceID, to the deleted units in the
// transaction of q (ADR 47). The entry keeps the name before the delete.
func moveWorkspaceInventoryToDeleted(
	ctx context.Context, q *db.Queries, ref workspace.Ref, workspaceID string, d inventory.Deletion,
) error {
	err := q.InsertDeletedInventory(ctx, db.InsertDeletedInventoryParams{
		Namespace:    ref.Namespace.String(),
		Tool:         workspaceInventoryTool,
		UnitID:       workspaceID,
		Name:         ref.Name.String(),
		DeletedAtMs:  d.Entry.At.UnixMilli(),
		PurgeAfterMs: d.PurgeAfter.UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("insert deleted inventory entry: %w", err)
	}

	entry := db.DeleteInventoryParams{
		Namespace: ref.Namespace.String(),
		Tool:      workspaceInventoryTool,
		Name:      ref.Name.String(),
	}
	if err := q.DeleteInventory(ctx, entry); err != nil {
		return fmt.Errorf("delete inventory entry: %w", err)
	}

	deleted := unitChange(
		ref.Namespace,
		workspaceInventoryTool,
		ref.Name.String(),
		unitWrite{unitID: workspaceID, atMs: d.Entry.At.UnixMilli(), kind: inventory.ChangeDeleted},
	)

	return appendInventoryChange(ctx, q, deleted)
}

// CreateStateVersion implements workspace.StateStore with a fenced insert. A
// pending version changes no current state, so it writes no inventory entry.
// The pending count and the insert run in one write transaction, so
// concurrent declares never pass the cap together.
func (s *Store) CreateStateVersion(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence, maxPending int,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := codec.PendingStateVersionRow(sv)
	if err != nil {
		return err
	}

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		wrow, err := q.GetWorkspaceByID(ctx, row.WorkspaceID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return workspace.ErrNotFound
			}

			return fmt.Errorf("read workspace: %w", err)
		}

		// The declare reads the lock again in its own transaction. A force-unlock
		// between the read of the caller and this write must not turn a write
		// under a lock into an unlocked write that no gate checked.
		//
		// Defense in depth: the service and the HTTP handler check the lock
		// too. This check does not rely on them.
		if lockErr := checkDeclareLock(sv, wrow); lockErr != nil {
			return lockErr
		}

		if switchErr := checkDeclareSwitches(ctx, q, sv, wrow); switchErr != nil {
			return switchErr
		}

		pending, err := q.CountPendingStateVersions(ctx, row.WorkspaceID)
		if err != nil {
			return fmt.Errorf("count pending state versions: %w", err)
		}

		if pending >= int64(maxPending) {
			return fmt.Errorf(
				"%w: %d pending, limit %d",
				workspace.ErrTooManyPending,
				pending,
				maxPending,
			)
		}

		return insertStateVersion(ctx, q, row, sv.Origin.Job)
	})
}

// GetStateVersion implements workspace.StateStore.
func (s *Store) GetStateVersion(
	ctx context.Context, id workspace.StateVersionID,
) (workspace.StateVersion, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetStateVersion(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.StateVersion{}, workspace.ErrStateVersionNotFound
	}

	if err != nil {
		return workspace.StateVersion{}, fmt.Errorf("select state version: %w", err)
	}

	return stateFromRow(row)
}

// LatestStateVersionOfClaim implements workspace.StateStore.
func (s *Store) LatestStateVersionOfClaim(
	ctx context.Context, ws workspace.ID, claimID string,
) (workspace.StateVersion, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetLatestStateVersionOfClaim(
		ctx, db.GetLatestStateVersionOfClaimParams{WorkspaceID: ws.String(), ClaimID: claimID},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.StateVersion{}, workspace.ErrStateVersionNotFound
	}

	if err != nil {
		return workspace.StateVersion{}, fmt.Errorf("select the last state version of a claim: %w", err)
	}

	return stateFromRow(row)
}

// GetStateVersions implements workspace.StateStore.
func (s *Store) GetStateVersions(
	ctx context.Context, ids []workspace.StateVersionID,
) ([]workspace.StateVersion, error) {
	if len(ids) == 0 {
		return []workspace.StateVersion{}, nil
	}

	encoded, err := idsJSON(ids)
	if err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.GetStateVersions(ctx, encoded)
	if err != nil {
		return nil, fmt.Errorf("select state versions: %w", err)
	}

	out := make([]workspace.StateVersion, 0, len(rows))

	for i := range rows {
		sv, convErr := stateFromRow(rows[i])
		if convErr != nil {
			return nil, convErr
		}

		out = append(out, sv)
	}

	return out, nil
}

// idsJSON returns the IDs as a JSON array of text, so that a statement takes
// the list as one argument.
func idsJSON[T fmt.Stringer](ids []T) (string, error) {
	texts := make([]string, 0, len(ids))
	for _, id := range ids {
		texts = append(texts, id.String())
	}

	encoded, err := json.Marshal(texts)
	if err != nil {
		return "", fmt.Errorf("encode ids: %w", err)
	}

	return string(encoded), nil
}

// GetUploadVersion reads the version and its namespace in one statement.
func (s *Store) GetUploadVersion(
	ctx context.Context,
	id workspace.StateVersionID,
) (workspace.StateVersion, namespace.Name, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetUploadVersion(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.StateVersion{}, "", workspace.ErrStateVersionNotFound
	}
	if err != nil {
		return workspace.StateVersion{}, "", fmt.Errorf("select upload version: %w", err)
	}
	sv, err := stateFromRow(row.StateVersion)
	if err != nil {
		return workspace.StateVersion{}, "", err
	}
	return sv, namespace.Name(row.Namespace), nil
}

// GetWorkspaceStateVersion implements workspace.StateStore. The query joins the
// workspace, so a version of another workspace or of another namespace reads
// as not found.
func (s *Store) GetWorkspaceStateVersion(
	ctx context.Context, ns namespace.Name, ws workspace.ID, id workspace.StateVersionID,
) (workspace.StateVersion, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetWorkspaceStateVersion(ctx, db.GetWorkspaceStateVersionParams{
		ID: id.String(), WorkspaceID: ws.String(), Namespace: ns.String(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.StateVersion{}, workspace.ErrStateVersionNotFound
	}

	if err != nil {
		return workspace.StateVersion{}, fmt.Errorf("select workspace state version: %w", err)
	}

	return stateFromRow(row)
}

// CurrentStateVersion implements workspace.StateStore. It follows the
// workspace pointer; a missing workspace reads as no state.
func (s *Store) CurrentStateVersion(
	ctx context.Context, workspaceID workspace.ID,
) (workspace.StateVersion, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetCurrentStateVersion(ctx, workspaceID.String())
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.StateVersion{}, workspace.ErrNoState
	}

	if err != nil {
		return workspace.StateVersion{}, fmt.Errorf("select current state: %w", err)
	}

	return stateFromRow(row)
}

// ListStateVersions implements workspace.StateStore: the finalized versions
// of workspace, newest first, with the total count. A workspace without
// finalized versions, or one that does not exist, yields an empty list and a
// zero total.
func (s *Store) ListStateVersions(
	ctx context.Context, id workspace.ID, page workspace.Page,
) ([]workspace.StateVersion, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	page = normalizeStatePage(page)

	total, err := s.queries.CountStateVersions(ctx, id.String())
	if err != nil {
		return nil, 0, fmt.Errorf("count state versions: %w", err)
	}

	rows, err := s.queries.ListStateVersions(ctx, db.ListStateVersionsParams{
		WorkspaceID: id.String(),
		Limit:       int64(page.Limit),
		Offset:      int64(page.Offset),
	})
	if err != nil {
		return nil, 0, fmt.Errorf("select state versions: %w", err)
	}

	out := make([]workspace.StateVersion, 0, len(rows))

	for i := range rows {
		sv, err := stateFromRow(rows[i])
		if err != nil {
			return nil, 0, err
		}

		out = append(out, sv)
	}

	return out, int(total), nil
}

// normalizeStatePage applies the paging rules of the port: a non-positive
// limit reads as the default page size, a limit above the maximum is capped,
// and a negative offset reads as zero.
func normalizeStatePage(page workspace.Page) workspace.Page {
	if page.Limit <= 0 {
		page.Limit = workspace.DefaultStatePageSize
	}

	page.Limit = min(page.Limit, workspace.MaxStatePageSize)
	page.Offset = max(page.Offset, 0)

	return page
}

// CountPendingStateVersions implements workspace.StateStore: how many
// pending versions the workspace holds. A workspace that does not exist
// holds none.
func (s *Store) CountPendingStateVersions(ctx context.Context, id workspace.ID) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	n, err := s.queries.CountPendingStateVersions(ctx, id.String())
	if err != nil {
		return 0, fmt.Errorf("count pending state versions: %w", err)
	}

	return int(n), nil
}

// ReferencedContentKeys implements workspace.StateStore: every blob key the
// versions of the workspace name, pending and finalized, without the empty
// ones. A workspace without versions yields an empty list. A workspace that
// does not exist returns workspace.ErrNotFound. A soft-deleted workspace
// still returns its keys.
func (s *Store) ReferencedContentKeys(ctx context.Context, id workspace.ID) ([]blob.Key, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keys, err := s.queries.ListStateContentKeys(ctx, id.String())
	if err != nil {
		return nil, fmt.Errorf("select state content keys: %w", err)
	}

	// No row means no workspace with this ID: fail closed, so a sweep
	// deletes nothing.
	if len(keys) == 0 {
		return nil, workspace.ErrNotFound
	}

	out := make([]blob.Key, 0, len(keys))

	for _, key := range keys {
		// A workspace without keys gives one row with an empty key.
		if key == "" {
			continue
		}

		parsed, err := blob.ParseKey(key)
		if err != nil {
			return nil, fmt.Errorf("parse state content key: %w", err)
		}

		out = append(out, parsed)
	}

	return out, nil
}

// RecordUploadAttempt implements workspace.StateStore: it notes the blob
// key of one upload attempt on a pending version, so a later sweep finds
// the content even when the finalize outcome stays unknown. It returns the
// key the attempt supersedes, so the caller deletes the earlier blob.
func (s *Store) RecordUploadAttempt(
	ctx context.Context, id workspace.StateVersionID, key blob.Key, fence namespace.Fence,
) (blob.Key, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var superseded blob.Key

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		stored, err := q.GetStateVersion(ctx, id.String())
		if errors.Is(err, sql.ErrNoRows) {
			return workspace.ErrStateVersionNotFound
		}

		if err != nil {
			return fmt.Errorf("read state version: %w", err)
		}

		sv, err := stateFromRow(stored)
		if err != nil {
			return err
		}

		if sv.Status != workspace.StatusPending {
			return workspace.ErrUploadDenied
		}

		superseded = sv.Content

		n, err := q.SetPendingContentKey(ctx, db.SetPendingContentKeyParams{
			ContentKey: key.String(),
			ID:         id.String(),
		})
		if err != nil {
			return fmt.Errorf("record upload attempt: %w", err)
		}

		if n == 0 {
			return workspace.ErrUploadDenied
		}

		return nil
	})
	if err != nil {
		return "", err
	}

	return superseded, nil
}

// SaveSensitiveMarks implements workspace.StateStore: it stores the secret
// paths of the json-state rendering of id. It works on a pending and on a
// finalized version: the rendering may land after the state upload
// finalizes. A missing version reports ErrStateVersionNotFound.
func (s *Store) SaveSensitiveMarks(
	ctx context.Context, id workspace.StateVersionID, marks workspace.SensitiveMarks, fence namespace.Fence,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	raw, err := codec.MarshalSensitiveMarks(marks)
	if err != nil {
		return fmt.Errorf("encode sensitive marks: %w", err)
	}

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		n, err := q.SaveSensitiveMarks(ctx, db.SaveSensitiveMarksParams{
			SensitiveMarks: raw,
			ID:             id.String(),
		})
		if err != nil {
			return fmt.Errorf("save sensitive marks: %w", err)
		}

		if n == 0 {
			return workspace.ErrStateVersionNotFound
		}

		return nil
	})
}

// DeleteExpiredPendingStateVersions implements workspace.StateStore: it
// deletes the expired pending versions of the workspace in one fenced
// transaction and returns them, oldest expiry first, with their attempted
// content keys.
func (s *Store) DeleteExpiredPendingStateVersions(
	ctx context.Context, id workspace.ID, before time.Time, fence namespace.Fence,
) ([]workspace.StateVersion, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out []workspace.StateVersion

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		rows, err := q.ListExpiredPendingStateVersions(ctx, db.ListExpiredPendingStateVersionsParams{
			WorkspaceID:       id.String(),
			UploadExpiresAtMs: codec.Millis(before),
		})
		if err != nil {
			return fmt.Errorf("select expired pending state: %w", err)
		}

		out = make([]workspace.StateVersion, 0, len(rows))

		for i := range rows {
			sv, err := stateFromRow(rows[i])
			if err != nil {
				return err
			}

			n, err := q.DeleteStateVersion(ctx, sv.ID.String())
			if err != nil {
				return fmt.Errorf("delete expired pending state: %w", err)
			}

			// The version finalized after the listing: the conditional
			// delete matched no row, so it stays out of the result and
			// keeps its content.
			if n == 0 {
				continue
			}

			out = append(out, sv)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// FinalizeStateVersion implements workspace.StateStore. Every check of the
// port comment runs in one transaction with the fence: the stored version is
// still pending, the workspace is held by the lock the version was declared
// under, and, unless forced, the lineage matches and the serial is newer. The
// workspace stamp and the inventory entry move with the finalize.
func (s *Store) FinalizeStateVersion(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	err = s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return finalizeInTx(ctx, s.publication(q, fence), sv, row, nil)
	})
	if err != nil {
		s.recordFinalizeRefusal(ctx, fence, row.WorkspaceID, row.OriginJob, row.OriginAttempt)
	}

	return err
}

// FinalizeStateVersionExpecting implements workspace.StateStore. It runs the
// checks of FinalizeStateVersion and also checks, in the same transaction,
// that the current state version is expect.
func (s *Store) FinalizeStateVersionExpecting(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence, expect workspace.StateVersionID,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	err = s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return finalizeInTx(ctx, s.publication(q, fence), sv, row, &expect)
	})
	if err != nil {
		s.recordFinalizeRefusal(ctx, fence, row.WorkspaceID, row.OriginJob, row.OriginAttempt)
	}

	return err
}

// FinalizeRestore implements workspace.StateStore. It runs the checks of
// FinalizeStateVersionExpecting when expect is set, else those of
// FinalizeStateVersion, and appends the audit entry e of the restore in the
// same transaction.
func (s *Store) FinalizeRestore(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence,
	expect *workspace.StateVersionID, e audit.Entry,
) error {
	if err := workspace.CheckRestoreEntry(sv, e); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		return finalizeInTx(ctx, s.publication(q, fence), sv, row, expect)
	})
}

// FinalizeStateVersionForClaim implements workspace.StateStore. It runs the
// checks of FinalizeStateVersionExpecting and also checks, in the same write
// transaction, that the claim of the merge is live for the stored version.
func (s *Store) FinalizeStateVersionForClaim(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence, c workspace.ClaimFinalize,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Defense in depth: the service seals the blob. Refuse an unsealed
	// version even when the caller bypasses the service.
	if !sv.Sealed {
		return workspace.ErrSealedContent
	}
	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	err = s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		tx := s.publication(q, fence)

		wrow, guardErr := checkFinalizeGuards(ctx, tx, sv, row, &c.Expect)
		if guardErr != nil {
			return guardErr
		}

		live, liveErr := checkClaimLive(ctx, q, row.ID, c)
		if liveErr != nil {
			return liveErr
		}
		if serialErr := recordFinalizeSerial(ctx, q, &live, &sv); serialErr != nil {
			return serialErr
		}
		if writeErr := writeFinalize(ctx, tx.unitStateTx, wrow, row); writeErr != nil {
			return writeErr
		}
		if touchErr := touchOfFinalize(ctx, q, wrow.ID, row.ID, c); touchErr != nil {
			return touchErr
		}
		return recordMerge(
			ctx,
			q,
			codec.MergeRecord{
				Namespace:   fence.Namespace,
				WorkspaceID: wrow.ID,
				Name:        wrow.Name,
				Version:     row.ID,
				Parent:      wrow.CurrentStateVersionID,
				Base:        live.Base,
				NoState:     live.NoState != 0,
				Claim:       live.ID,
				Job:         live.JobID,
				Holder:      live.Holder,
				At:          c.Now,
			},
		)
	})
	if err != nil {
		s.recordFinalizeRefusal(ctx, fence, row.WorkspaceID, row.OriginJob, row.OriginAttempt)
	}

	return err
}

func recordMerge(ctx context.Context, q *db.Queries, m codec.MergeRecord) error {
	entry, err := m.Entry()
	if err != nil {
		return err
	}
	n, err := q.SetVersionClaim(
		ctx,
		db.SetVersionClaimParams{ID: m.Version, ParentVersionID: m.Parent, BaseVersionID: m.Base, ClaimID: m.Claim},
	)
	if err != nil {
		return fmt.Errorf("record version claim: %w", err)
	}
	if n != 1 {
		return workspace.ErrConcurrentModification
	}
	if _, err = appendAuditEntry(ctx, q, entry); err != nil {
		return fmt.Errorf("record merge: %w", err)
	}
	return nil
}

// recordFinalizeSerial checks the durable attempt for an exclusive write.
// A stream declared a placeholder. Its final serial comes from the document.
func recordFinalizeSerial(
	ctx context.Context,
	q *db.Queries,
	live *db.GetLiveClaimOfStateVersionRow,
	sv *workspace.StateVersion,
) error {
	if workspace.StrictCase(live.StrictCase) == workspace.StrictWholeWorkspace {
		// Defense in depth: the service rejects force before it reads
		// the body. Do not rely on it for either the pending or final flag.
		if sv.Force || live.Force {
			return workspace.ErrJobWrite
		}
		if err := checkWholeAttempt(ctx, q, sv.Workspace.String(), live); err != nil {
			return err
		}
		live.ClientSerial = sv.Serial
	}
	return recordClientSerial(ctx, q, live)
}

// recordClientSerial checks the client serial of the pending version against
// the claim live, and records it as the last one of the claim. SQLite
// runs one write transaction at a time, so two commits of one claim run one
// after the other.
func recordClientSerial(ctx context.Context, q *db.Queries, live *db.GetLiveClaimOfStateVersionRow) error {
	serials := codec.ClaimSerialRow{
		ClaimID: live.ID, Client: live.ClientSerial, Last: live.LastClientSerial, Base: live.BaseSerial,
		Force: live.Force,
	}
	if workspace.StrictCase(live.StrictCase) == workspace.StrictWholeWorkspace && live.NoState != 0 &&
		live.Base == "" &&
		live.LastClientSerial == -1 {
		return setClientSerial(ctx, q, live.ID, live.ClientSerial)
	}
	if err := serials.Check(); err != nil {
		return err
	}
	return setClientSerial(ctx, q, live.ID, live.ClientSerial)
}

// setClientSerial records serial as the last client serial of the live claim
// claimID.
func setClientSerial(ctx context.Context, q *db.Queries, claimID string, serial int64) error {
	n, err := q.RecordWorkspaceClaimSerial(ctx, db.RecordWorkspaceClaimSerialParams{ClientSerial: serial, ID: claimID})
	if err != nil {
		return fmt.Errorf("record client serial of claim: %w", err)
	}
	// Defense in depth: the read of the live claim runs in this transaction and
	// gives no row for a claim that ended. This check does not rely on that read
	// or on the lock. It stays so that a commit never goes on with a client
	// serial that no claim recorded.
	if n != 1 {
		return fmt.Errorf("%w: claim %s", workspace.ErrClaimEnded, claimID)
	}
	return nil
}

// checkClaimLive reads only the claim bound to the stored job and workspace.
func checkClaimLive(
	ctx context.Context,
	q *db.Queries,
	versionID string,
	c workspace.ClaimFinalize,
) (db.GetLiveClaimOfStateVersionRow, error) {
	live, err := q.GetLiveClaimOfStateVersion(ctx, db.GetLiveClaimOfStateVersionParams{
		ClaimID: c.ClaimID, VersionID: versionID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return db.GetLiveClaimOfStateVersionRow{}, fmt.Errorf("%w: claim %s", workspace.ErrClaimEnded, c.ClaimID)
	}

	if err != nil {
		return db.GetLiveClaimOfStateVersionRow{}, fmt.Errorf("read claim of the finalize: %w", err)
	}

	return live, nil
}

// FenceAndUnlock implements workspace.StateStore: it releases the lock of w,
// finalizes the pending fence version sv and moves the workspace pointer to
// it, in one fenced transaction. The inventory entry moves with the release.
//
//nolint:revive // The signature of the workspace.StateStore port.
func (s *Store) FenceAndUnlock(
	ctx context.Context, w workspace.Workspace, sv workspace.StateVersion,
	expect workspace.StateVersionID, fence namespace.Fence, e audit.Entry,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	return s.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		return s.publication(q, fence).fenceAndUnlockInTx(ctx, w, row, expect, &e)
	})
}

// publicationTx carries the namespace of the checked fence into the workspace lookup.
type publicationTx struct {
	unitStateTx

	namespace namespace.Name
}

// fenceAndUnlockInTx writes the release of w's lock and finalizes the fence
// version row in the caller's transaction. The workspace must be locked, and its stored
// revision must be w.Revision-1; a write that fails either check changes
// nothing.
func (tx publicationTx) fenceAndUnlockInTx(
	ctx context.Context, w workspace.Workspace, row codec.StateVersionRow,
	expect workspace.StateVersionID, entry *audit.Entry,
) error {
	if w.ID.String() != row.WorkspaceID || w.Ref.Namespace != tx.namespace {
		return workspace.ErrUploadDenied
	}

	wrow, err := tx.workspace(ctx, row.WorkspaceID)
	if err != nil {
		return err
	}

	if wrow.Name != w.Ref.Name.String() {
		return workspace.ErrUploadDenied
	}

	if wrow.LockHolder == "" {
		return workspace.ErrNotLocked
	}

	if fenceErr := checkFenceCurrent(ctx, tx.q, wrow.ID, expect, row.Serial); fenceErr != nil {
		return fenceErr
	}

	if holdErr := refuseForceUnlock(ctx, tx.q, workspaceFromRow(wrow, w.NamespaceID.String()), entry); holdErr != nil {
		return holdErr
	}

	released := codec.ToWorkspaceRow(w)

	n, err := tx.q.SaveWorkspace(ctx, db.SaveWorkspaceParams{
		Revision:            released.Revision,
		LockID:              released.LockID,
		LockHolder:          released.LockHolder,
		LockReason:          released.LockReason,
		LockTokenID:         released.LockTokenID,
		LockJobID:           released.LockJobID,
		LockedAtMs:          released.LockedAtMs,
		UpdatedAtMs:         released.UpdatedAtMs,
		ID:                  released.ID,
		ExpectedRevision:    released.Revision - 1,
		AllowForcedWrites:   released.AllowForcedWrites,
		AllowUnlockedWrites: released.AllowUnlockedWrites,
		LastReleaseLockID:   released.LastReleaseLockID,
		LastReleaseHolder:   released.LastReleaseHolder,
		LastReleaseBy:       released.LastReleaseBy,
		LastReleaseKind:     released.LastReleaseKind,
		LastReleaseAtMs:     released.LastReleaseAtMs,
	})
	if err != nil {
		return fmt.Errorf("release workspace lock: %w", err)
	}

	if n == 0 {
		return workspace.ErrConcurrentModification
	}

	return tx.finishFence(ctx, w, row, wrow.CurrentStateVersionID)
}

// fenceUnlockedInTx publishes a staged fence without inventing a lock or
// recording a second unlock. Only the hold release transaction may call it,
// after checking the exact holds and competing writers under the workspace
// lock. Ordinary force-unlock still requires a lock.
func (tx publicationTx) fenceUnlockedInTx(
	ctx context.Context, w workspace.Workspace, sv workspace.StateVersion, expect workspace.StateVersionID,
) error {
	if err := tx.checkUnlockedFence(&w, &sv, expect); err != nil {
		return err
	}

	stored, err := tx.workspace(ctx, w.ID.String())
	if err != nil {
		return err
	}
	if stored.LockHolder != "" || stored.Revision != w.Revision || stored.Name != w.Ref.Name.String() {
		return workspace.ErrConcurrentModification
	}

	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}
	if err := checkFenceCurrent(ctx, tx.q, stored.ID, expect, row.Serial); err != nil {
		return err
	}

	return tx.finishFence(ctx, w, row, stored.CurrentStateVersionID)
}

func (tx publicationTx) checkUnlockedFence(
	w *workspace.Workspace, sv *workspace.StateVersion, expect workspace.StateVersionID,
) error {
	if w.Ref.Namespace != tx.namespace || w.ID != sv.Workspace || w.Lock.Locked() || expect == "" {
		return workspace.ErrUploadDenied
	}
	if sv.FenceBy == "" || sv.Status != workspace.StatusFinalized || !sv.Sealed ||
		sv.ClientEncrypted != workspace.ClientEncryptedNo || sv.LockID != "" || sv.UnlockedWrite {
		return workspace.ErrUploadDenied
	}

	return nil
}

func (tx publicationTx) finishFence(
	ctx context.Context, w workspace.Workspace, row codec.StateVersionRow, parent string,
) error {
	row, err := stampAfterLatest(ctx, tx.q, row)
	if err != nil {
		return err
	}

	if finalizeErr := finalizeVersionRow(ctx, tx.q, row, parent); finalizeErr != nil {
		return finalizeErr
	}

	return publishFencedState(ctx, tx.unitStateTx, w, w.ID.String(), row)
}

// publishFencedState makes the finalized row the current state of the workspace
// w, writes its inventory entry and its lock, and appends the change log row.
// The change log row comes last, after every other lock.
func publishFencedState(
	ctx context.Context, tx unitStateTx, w workspace.Workspace, id string, row codec.StateVersionRow,
) error {
	if setErr := tx.publishWorkspaceVersion(ctx, row); setErr != nil {
		return setErr
	}

	if pubErr := upsertWorkspaceInventory(ctx, tx.q, w.Ref, id, row.FinalizedAtMs); pubErr != nil {
		return pubErr
	}

	lockErr := writeInventoryLock(ctx, tx.q, inventoryLockKey{
		namespace: w.Ref.Namespace.String(),
		tool:      workspaceInventoryTool,
		name:      w.Ref.Name.String(),
	}, workspaceLock(w.Lock))
	if lockErr != nil {
		return lockErr
	}

	if releaseErr := writeWorkspaceLastRelease(ctx, tx.q, w); releaseErr != nil {
		return releaseErr
	}

	if err := publishFinalFence(ctx, tx, w, id, row); err != nil {
		return err
	}

	// The change log row comes last, after every other lock.
	return appendWorkspaceChange(
		ctx,
		tx.q,
		w.Ref,
		unitWrite{unitID: id, atMs: row.FinalizedAtMs, kind: inventory.ChangeChanged},
	)
}

func publishFinalFence(
	ctx context.Context,
	tx unitStateTx,
	w workspace.Workspace,
	id string,
	row codec.StateVersionRow,
) error {
	// The forced release finalizes the state version that becomes current: a
	// write-back job of the unit closes on it.
	atMs, err := storeNow(ctx, tx.q)
	if err != nil {
		return err
	}

	origin, err := stateVersionOrigin(ctx, tx.q, row.ID)
	if err != nil {
		return err
	}

	return publishUnitState(ctx, tx.q, unitStateWrite{
		exec:    nil,
		kind:    unitStateWriteState,
		nsName:  w.Ref.Namespace.String(),
		unitID:  id,
		version: row.ID,
		final:   true,
		origin:  origin,
		atMs:    atMs,
		logger:  tx.logger,
	})
}

// finalizeVersionRow finalizes the pending fence version row in the caller's
// transaction. The write matches only a pending row that names the fence
// content, else ErrUploadDenied: the caller stored the row before it wrote the
// content.
func finalizeVersionRow(ctx context.Context, q *db.Queries, row codec.StateVersionRow, parent string) error {
	// Defense in depth: the update checks ownership even when the caller
	// skips the pending status lookup, as a forced release does.
	origin, err := q.FinalizeStateVersion(ctx, db.FinalizeStateVersionParams{
		WorkspaceID:     row.WorkspaceID,
		Serial:          row.Serial,
		Lineage:         row.Lineage,
		Md5:             row.MD5,
		Outputs:         row.Outputs,
		Status:          string(workspace.StatusFinalized),
		FinalizedAtMs:   row.FinalizedAtMs,
		ContentKey:      row.ContentKey,
		Size:            row.Size,
		ClientEncrypted: clientEncryptedColumn(row.ClientEncrypted),
		ReceivedMd5:     row.ReceivedMD5,
		ReceivedSize:    row.ReceivedSize,
		ParentVersionID: parent,
		ID:              row.ID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.ErrUploadDenied
	}
	if err != nil {
		return fmt.Errorf("finalize state version: %w", err)
	}

	// Only a version declared by a job can satisfy its change hold.
	// Use the stored origin, never the caller's copy at finalization.
	if origin == "" {
		return nil
	}

	markErr := q.MarkWorkspaceHoldStored(ctx, db.MarkWorkspaceHoldStoredParams{
		UnitID: row.WorkspaceID, VersionID: row.ID,
	})
	if markErr != nil {
		return fmt.Errorf("record workspace state for change hold: %w", markErr)
	}

	return nil
}

func (s *Store) publication(q *db.Queries, fence namespace.Fence) publicationTx {
	tx := unitStateTx{q: q, logger: s.logger}

	return publicationTx{unitStateTx: tx, namespace: fence.Namespace}
}

// workspace reads the live workspace and its publication under the writer lock.
func (tx publicationTx) workspace(ctx context.Context, id string) (db.Workspace, error) {
	w, err := tx.q.WorkspaceForPublication(ctx, db.WorkspaceForPublicationParams{
		ID: id, Namespace: tx.namespace.String(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return db.Workspace{}, workspace.ErrNotFound
	}

	if err != nil {
		return db.Workspace{}, fmt.Errorf("read workspace publication: %w", err)
	}

	if w.CurrentStateVersionID != "" {
		valid, readErr := tx.q.ValidPublication(ctx, db.ValidPublicationParams{
			ID: w.CurrentStateVersionID, WorkspaceID: w.ID,
		})
		if readErr != nil {
			return db.Workspace{}, fmt.Errorf("check current publication: %w", readErr)
		}

		if !valid {
			return db.Workspace{}, tx.damagedPublication(ctx, w.ID, "the current state version is not a final one")
		}
	}

	return w, nil
}

// publishWorkspaceVersion advances the generation with the pointer, even for
// identical content. An exhausted counter must abort the whole finalize.
func (tx unitStateTx) publishWorkspaceVersion(ctx context.Context, row codec.StateVersionRow) error {
	n, err := tx.q.SetWorkspaceCurrent(ctx, db.SetWorkspaceCurrentParams{
		CurrentStateVersionID: row.ID, UpdatedAtMs: row.FinalizedAtMs, ID: row.WorkspaceID,
	})
	if err != nil {
		return fmt.Errorf("set current state: %w", err)
	}

	if n != 1 {
		return tx.damagedPublication(ctx, row.WorkspaceID, "the state generation cannot advance")
	}

	return nil
}

// damagedPublication reports a damaged workspace row. It is a server fault, not
// a refusal of the caller, so the log names the workspace for the operator.
func (tx unitStateTx) damagedPublication(ctx context.Context, id, problem string) error {
	tx.logger.ErrorContext(ctx, "the workspace row is damaged, so the state write stops",
		slog.String("workspace", id), slog.String("problem", problem))

	return fmt.Errorf("%w: workspace %s: %s", codec.ErrCorruptRow, id, problem)
}

// finalizeInTx runs the finalize checks and writes in one transaction.
func finalizeInTx(
	ctx context.Context, tx publicationTx, sv workspace.StateVersion, row codec.StateVersionRow,
	expect *workspace.StateVersionID,
) error {
	wrow, err := checkFinalizeGuards(ctx, tx, sv, row, expect)
	if err != nil {
		return err
	}

	if heldErr := passStrictClaim(ctx, tx.q, row, sv.Force); heldErr != nil {
		return heldErr
	}

	return writeFinalize(ctx, tx.unitStateTx, wrow, row)
}

// passStrictClaim refuses a finalize with no claim while a strict claim is
// live on the workspace, except of the job of that claim. A strict claim
// registers under the same row lock, so either the claim sees this version as
// current, or this check sees the claim. A write of the job of the claim
// records its serial on the claim, so that a later upload under the claim
// cannot replace it with an older document.
//
// Defense in depth: the service refuses the write before it reads the body.
// This check does not rely on the service; it stays so that a claim that
// registers after that read still stops the commit.
func passStrictClaim(ctx context.Context, q *db.Queries, row codec.StateVersionRow, force bool) error {
	held, err := q.GetLiveStrictClaimOfWorkspace(ctx, row.WorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read the strict claim of the workspace: %w", err)
	}

	// Defense in depth: the service selects the claim path before reading
	// the body. An exclusive claim that arrived later must also require
	// the parent check and the touch of all addresses.
	if workspace.StrictCase(held.StrictCase) != workspace.StrictWholeWorkspace &&
		codec.SameJob(held.JobID, row.OriginJob) {
		serials := codec.ClaimSerialRow{
			ClaimID: held.ID, Client: row.Serial, Last: held.LastClientSerial, Base: -1, Force: force,
		}

		return setClientSerial(ctx, q, held.ID, serials.AfterDirectWrite())
	}

	return &workspace.WholeUnitHeldError{
		Claim: held.ID, Job: held.JobID, Case: workspace.StrictCase(held.StrictCase),
	}
}

// checkFinalizeGuards runs the port checks of a finalize and returns the
// workspace row the finalize stamps.
func checkFinalizeGuards(
	ctx context.Context, tx publicationTx, sv workspace.StateVersion, row codec.StateVersionRow,
	expect *workspace.StateVersionID,
) (db.Workspace, error) {
	wrow, err := tx.workspace(ctx, row.WorkspaceID)
	if err != nil {
		return db.Workspace{}, err
	}

	q := tx.q
	if pendingErr := checkFinalizePending(ctx, q, wrow.ID, row.ID); pendingErr != nil {
		return db.Workspace{}, pendingErr
	}

	if lockErr := checkFinalizeHolder(ctx, q, row, wrow); lockErr != nil {
		return db.Workspace{}, lockErr
	}

	// The expected current version is read from the locked workspace row, so
	// a write by the same holder under the same lock cannot slip in between.
	if expect != nil && wrow.CurrentStateVersionID != expect.String() {
		return db.Workspace{}, workspace.ErrConcurrentModification
	}

	if forcedErr := checkFinalizeForced(ctx, q, sv, wrow); forcedErr != nil {
		return db.Workspace{}, forcedErr
	}

	if !sv.Force {
		if orderErr := checkFinalizeOrder(ctx, q, row); orderErr != nil {
			return db.Workspace{}, orderErr
		}
	}

	if restoreErr := checkFinalizeRestore(ctx, q, row); restoreErr != nil {
		return db.Workspace{}, restoreErr
	}

	return wrow, nil
}

// checkFinalizeHolder checks the lock of a finalize. A version declared under
// the lock keeps it. A version declared without the lock (ADR 44, decision 5)
// has no lock to keep, and a lock that another principal took after the
// declare stops it.
func checkFinalizeHolder(
	ctx context.Context, q *db.Queries, row codec.StateVersionRow, wrow db.Workspace,
) error {
	if !row.UnlockedWrite {
		if err := checkFinalizeLock(wrow, row.LockID, row.Holder); err != nil {
			return err
		}

		return refuseStateOfJob(ctx, q, wrow)
	}

	if wrow.LockHolder != "" && wrow.LockHolder != row.Holder {
		return workspace.ErrLockedByOther
	}

	return checkUnlockedWrite(ctx, q, wrow)
}

// checkFinalizeForced checks the forced-write switches of a forced finalize. A
// forced version finalizes only while the switches are on (ADR 44, decisions 4
// and 6). A restore sets Force itself, so it is not a client's forced write, and
// a unit with no current state needs no override.
func checkFinalizeForced(
	ctx context.Context, q *db.Queries, sv workspace.StateVersion, wrow db.Workspace,
) error {
	if !sv.Force || sv.RestoredFrom != "" || wrow.CurrentStateVersionID == "" {
		return nil
	}

	return checkForcedSwitches(ctx, q, wrow)
}

// stampAfterLatest returns row with a finalize time after the latest finalize
// time of its workspace: the requested time, or one millisecond after the
// latest one when the requested time is not later. The caller runs it in the
// finalize transaction, after the workspace row is locked, so the version
// that becomes current always has the latest finalize time of its workspace,
// also when two finalizes share a millisecond or a clock steps back.
func stampAfterLatest(
	ctx context.Context, q *db.Queries, row codec.StateVersionRow,
) (codec.StateVersionRow, error) {
	latest, err := q.LatestWorkspaceStateFinalize(ctx, row.WorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil
	}

	if err != nil {
		return codec.StateVersionRow{}, fmt.Errorf("select latest finalize time: %w", err)
	}

	row.FinalizedAtMs = max(row.FinalizedAtMs, latest+1)

	return row, nil
}

// writeFinalize marks the version finalized, moves the workspace pointer and
// publishes the inventory entry. The write matches only the recorded attempt
// key, so a superseded attempt reports ErrUploadDenied instead of
// finalizing over a newer one.
func writeFinalize(
	ctx context.Context, tx unitStateTx, wrow db.Workspace, row codec.StateVersionRow,
) error {
	row, err := stampAfterLatest(ctx, tx.q, row)
	if err != nil {
		return err
	}

	if finErr := finalizeVersionRow(ctx, tx.q, row, wrow.CurrentStateVersionID); finErr != nil {
		return finErr
	}

	if setErr := tx.publishWorkspaceVersion(ctx, row); setErr != nil {
		return setErr
	}

	// The finalized version is the current state version of the unit. A write
	// that the workspace allows without a lock is final: it has no release
	// that marks it, and a write-back job of the unit would never close.
	atMs, err := storeNow(ctx, tx.q)
	if err != nil {
		return err
	}

	origin, err := stateVersionOrigin(ctx, tx.q, row.ID)
	if err != nil {
		return err
	}

	pubErr := publishUnitState(ctx, tx.q, unitStateWrite{
		exec:    nil,
		kind:    unitStateWriteState,
		nsName:  wrow.Namespace,
		unitID:  wrow.ID,
		version: row.ID,
		final:   row.UnlockedWrite,
		origin:  origin,
		atMs:    atMs,
		logger:  tx.logger,
	})
	if pubErr != nil {
		return pubErr
	}

	return publishWorkspaceInventory(
		ctx,
		tx.q,
		workspaceRef(wrow),
		unitWrite{unitID: wrow.ID, atMs: row.FinalizedAtMs, kind: inventory.ChangeChanged},
	)
}

// A version outside the locked workspace must look absent before we check its status.
func checkFinalizePending(ctx context.Context, q *db.Queries, workspaceID, id string) error {
	status, err := q.GetStateVersionStatus(ctx, db.GetStateVersionStatusParams{
		WorkspaceID: workspaceID,
		ID:          id,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.ErrStateVersionNotFound
	}

	if err != nil {
		return fmt.Errorf("read state version: %w", err)
	}

	if status != string(workspace.StatusPending) {
		return workspace.ErrUploadDenied
	}

	return nil
}

// stateVersionOrigin returns the origin of the write that declared the state
// version id: the job whose token declared it, or an empty origin when the
// declare named none. The commit stays empty: a job write takes it from the
// spec of the job when it publishes the version.
func stateVersionOrigin(ctx context.Context, q *db.Queries, id string) (identity.StateOrigin, error) {
	stored, err := q.GetStateVersion(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return identity.StateOrigin{Job: "", Commit: ""}, workspace.ErrStateVersionNotFound
	}

	if err != nil {
		return identity.StateOrigin{Job: "", Commit: ""}, fmt.Errorf("read the origin of state version %s: %w", id, err)
	}

	return identity.StateOrigin{Job: stored.OriginJob, Commit: ""}, nil
}

// checkForcedSwitches refuses the release of a client-encrypted state unless the forced-write switches of the namespace
// and of the unit are
// on. It reads both switches in the caller's transaction (ADR 44, decisions 4
// and 6).
func checkForcedSwitches(ctx context.Context, q *db.Queries, wrow db.Workspace) error {
	ns, err := q.GetNamespace(ctx, wrow.Namespace)
	if errors.Is(err, sql.ErrNoRows) {
		return namespace.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("read namespace: %w", err)
	}

	if !ns.AllowForcedWrites || !wrow.AllowForcedWrites {
		return workspace.NewOverrideRefusedError(workspace.OverrideForced, fmt.Sprintf(
			"%s: the forced-write switch of the namespace or of the workspace is off",
			workspace.ErrOverrideRefused,
		))
	}

	return nil
}

// checkDeclareLock checks that the workspace still has the lock that the
// declared version names. A version that names a lock needs that lock ID and
// holder, also when it is marked as an unlocked write. An unlocked write that
// names no lock needs a workspace that no other principal holds. A fence
// version is staged by a force-unlock under the lock of another principal, so
// it is not checked here.
func checkDeclareLock(sv workspace.StateVersion, wrow db.Workspace) error {
	if sv.FenceBy != "" {
		return nil
	}

	if sv.LockID != "" || !sv.UnlockedWrite {
		return checkFinalizeLock(wrow, sv.LockID, sv.Holder)
	}

	if wrow.LockHolder != "" && wrow.LockHolder != sv.Holder {
		return workspace.ErrLockedByOther
	}

	return nil
}

// checkDeclareSwitches checks the switches of an unlocked or a forced declare in
// the caller's transaction (ADR 44, decisions 5, 4 and 6). A restore sets Force
// itself, so it is not checked as a client's forced write.
func checkDeclareSwitches(ctx context.Context, q *db.Queries, sv workspace.StateVersion, wrow db.Workspace) error {
	if sv.UnlockedWrite {
		if err := checkUnlockedWrite(ctx, q, wrow); err != nil {
			return err
		}
	}

	// The fence version of a force-unlock is no write of the job: a person makes
	// it to take the lock away, also while a hold stands.
	if sv.FenceBy == "" {
		if err := refuseStateOfJob(ctx, q, wrow); err != nil {
			return err
		}
	}

	// A forced write needs the override only into a unit that has state (ADR 44,
	// decision 4).
	if sv.Force && sv.RestoredFrom == "" && wrow.CurrentStateVersionID != "" {
		return checkForcedSwitches(ctx, q, wrow)
	}

	return nil
}

// checkUnlockedWrite checks an unlocked write in the caller's transaction: the
// switches that allow it, and the change hold and the manual lock that stop it. The declare and the
// finalize both call it, so that neither can make one check without the other.
func checkUnlockedWrite(ctx context.Context, q *db.Queries, wrow db.Workspace) error {
	if err := checkUnlockedSwitches(ctx, q, wrow); err != nil {
		return err
	}

	ref := workspace.Ref{Namespace: namespace.Name(wrow.Namespace), Name: workspace.Name(wrow.Name)}

	// A job token cannot write with no lock, so no job is the holder here.
	err := refuseUnderHold(ctx, q, changehold.Write{Job: "", NewClaim: false}, holdUnitOfWorkspace(ref, wrow.ID),
		workspace.ErrLocked)
	if err != nil {
		return err
	}

	return refuseUnlockedWriteUnderManualLock(ctx, q, wrow)
}

// refuseUnlockedWriteUnderManualLock returns an error that matches
// workspace.ErrLocked and manuallock.ErrLocked while a manual lock covers the
// workspace wrow, on the workspace, on its collection or on its namespace. An
// unlocked write holds no tool lock, so no phase of a job passes the manual
// lock. The check runs in the transaction of the write, so a manual lock that
// commits after the check of the service, or between the declare and the
// finalize, is still seen. The check fails closed: a read that fails, or a
// workspace that the inventory does not hold, refuses the write.
//
// Defense in depth: the service checks the manual lock before it declares the
// version. This check does not rely on it.
func refuseUnlockedWriteUnderManualLock(ctx context.Context, q *db.Queries, wrow db.Workspace) error {
	ns := namespace.Name(wrow.Namespace)

	locks, err := coveringLocksOfUnitID(ctx, q, ns, wrow.ID)
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read manual lock of workspace: %w", err)
	}

	lock, err := manuallock.LockForPhase(locks, time.Time{})
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("select manual lock of workspace: %w", err)
	}

	unit := collection.UnitRef{Namespace: ns, Tool: workspaceInventoryTool, Name: wrow.Name}

	return fmt.Errorf("%w: %w", workspace.ErrLocked, &manuallock.LockedError{
		Lock: lock, Unit: unit, Noun: lockNounWorkspace, Name: ns.String() + "/" + wrow.Name,
	})
}

// checkUnlockedSwitches refuses an unlocked write when the namespace or the
// unit does not allow it. It reads both switches in the caller's transaction,
// so a switch that is turned off before the write commits stops the write
// (ADR 44, decisions 5 and 6).
func checkUnlockedSwitches(ctx context.Context, q *db.Queries, wrow db.Workspace) error {
	ns, err := q.GetNamespace(ctx, wrow.Namespace)
	if errors.Is(err, sql.ErrNoRows) {
		return namespace.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("read namespace: %w", err)
	}

	if !ns.AllowUnlockedWrites || !wrow.AllowUnlockedWrites {
		return workspace.NewOverrideRefusedError(workspace.OverrideUnlocked, fmt.Sprintf(
			"%s: the unlocked-write switch of the namespace or of the workspace is off",
			workspace.ErrOverrideRefused,
		))
	}

	return nil
}

// checkFinalizeLock checks that the workspace is still held by the lock ID and
// the holder the version was declared under. A lock ID alone is not enough: a
// lock ID the client chose can repeat after a force-unlock.
func checkFinalizeLock(wrow db.Workspace, lockID, holder string) error {
	switch {
	case wrow.LockHolder == "":
		return workspace.ErrNotLocked
	case wrow.LockID != lockID || wrow.LockHolder != holder:
		return workspace.ErrLockedByOther
	default:
		return nil
	}
}

// checkFinalizeOrder checks the lineage and the serial against the current
// state. With no current state any lineage and serial are valid. The caller
// skips this check for a forced finalize.
func checkFinalizeOrder(ctx context.Context, q *db.Queries, row codec.StateVersionRow) error {
	current, err := q.GetCurrentStateVersion(ctx, row.WorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read current state: %w", err)
	}

	switch {
	case current.Lineage != row.Lineage:
		return workspace.ErrLineageMismatch
	case current.Serial >= row.Serial:
		return workspace.ErrStaleSerial
	default:
		return nil
	}
}

// checkFinalizeRestore refuses a restored version when the current state
// already restores the same version for the same holder. The read runs in the
// finalize transaction, so of two concurrent restores of one version only the
// first becomes current.
func checkFinalizeRestore(ctx context.Context, q *db.Queries, row codec.StateVersionRow) error {
	if row.RestoredFrom == "" {
		return nil
	}

	current, err := q.GetCurrentStateVersion(ctx, row.WorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read current state: %w", err)
	}

	if current.RestoredFrom == row.RestoredFrom && current.Holder == row.Holder {
		return workspace.ErrAlreadyRestored
	}

	return nil
}

// workspaceFromRow converts a workspace row into a domain workspace. The
// current state pointer stays in SQL; the domain reads current state
// through CurrentStateVersion. The namespace ID comes from the join of the
// read with the namespace row, so the caller needs no second read.
func workspaceFromRow(row db.Workspace, namespaceID string) workspace.Workspace {
	return codec.FromWorkspaceRow(codec.WorkspaceRow{
		Namespace:           row.Namespace,
		NamespaceID:         namespaceID,
		Name:                row.Name,
		ID:                  row.ID,
		LockID:              row.LockID,
		LockHolder:          row.LockHolder,
		LockReason:          row.LockReason,
		LockTokenID:         row.LockTokenID,
		LockJobID:           row.LockJobID,
		CurrentStateVersion: row.CurrentStateVersionID,
		AllowForcedWrites:   row.AllowForcedWrites,
		AllowUnlockedWrites: row.AllowUnlockedWrites,
		Revision:            row.Revision,
		LockedAtMs:          row.LockedAtMs,
		CreatedAtMs:         row.CreatedAtMs,
		UpdatedAtMs:         row.UpdatedAtMs,
		LastReleaseLockID:   row.LastReleaseLockID,
		LastReleaseHolder:   row.LastReleaseHolder,
		LastReleaseBy:       row.LastReleaseBy,
		LastReleaseKind:     row.LastReleaseKind,
		LastReleaseAtMs:     row.LastReleaseAtMs,
	})
}

// clientEncryptedColumn maps the client-encryption bit of a state version row
// to its nullable column: an unknown bit binds as NULL, the column of a
// version stored before the server kept the bit.
func clientEncryptedColumn(bit *bool) sql.NullInt64 {
	if bit == nil {
		return sql.NullInt64{Int64: 0, Valid: false}
	}

	value := int64(0)
	if *bit {
		value = 1
	}

	return sql.NullInt64{Int64: value, Valid: true}
}

// clientEncryptedBit maps the nullable client-encryption column to the bit:
// NULL is the unknown bit of a version stored before the server kept it.
func clientEncryptedBit(column sql.NullInt64) *bool {
	if !column.Valid {
		return nil
	}

	encrypted := column.Int64 != 0

	return &encrypted
}

// stateFromRow converts a state version row into a domain state version.
func stateFromRow(row db.StateVersion) (workspace.StateVersion, error) {
	sv, err := codec.FromStateVersionRow(codec.StateVersionRow{
		ID:                row.ID,
		WorkspaceID:       row.WorkspaceID,
		Holder:            row.Holder,
		LockID:            row.LockID,
		Lineage:           row.Lineage,
		Status:            row.Status,
		ContentKey:        row.ContentKey,
		UploadDigest:      row.UploadDigest,
		Outputs:           row.Outputs,
		MD5:               row.Md5,
		Serial:            row.Serial,
		Size:              row.Size,
		Force:             row.Force,
		Sealed:            row.Sealed,
		RestoredFrom:      row.RestoredFrom,
		FencedBy:          row.FencedBy,
		UnlockedWrite:     row.UnlockedWrite,
		SensitiveMarks:    row.SensitiveMarks,
		ClientEncrypted:   clientEncryptedBit(row.ClientEncrypted),
		CreatedAtMs:       row.CreatedAtMs,
		FinalizedAtMs:     row.FinalizedAtMs,
		UploadExpiresAtMs: row.UploadExpiresAtMs,
		OriginJob:         row.OriginJob,
		OriginAttempt:     row.OriginAttempt,
		ReceivedMD5:       row.ReceivedMd5,
		ReceivedSize:      row.ReceivedSize,
	})
	if err != nil {
		return workspace.StateVersion{}, err
	}

	return sv, nil
}

// workspaceRef returns the domain reference of a workspace row.
func workspaceRef(row db.Workspace) workspace.Ref {
	return workspace.Ref{
		Namespace: namespace.Name(row.Namespace),
		Name:      workspace.Name(row.Name),
	}
}

// publishWorkspaceInventory writes the OpenTofu entry for a workspace with
// the given change time, and appends the change log row of the kind kind.
// Status and resource count stay unknown: OpenTofu reports no status
// vocabulary and the server never reads state. The lock columns stay
// untouched: only writeInventoryLock changes them, in the same transaction as
// the lock, unlock or force-unlock that they describe. The caller runs it as
// the last write of its transaction.
func publishWorkspaceInventory(ctx context.Context, q *db.Queries, ref workspace.Ref, w unitWrite) error {
	if err := upsertWorkspaceInventory(ctx, q, ref, w.unitID, w.atMs); err != nil {
		return err
	}

	return appendWorkspaceChange(ctx, q, ref, w)
}

// appendWorkspaceChange appends the change log row of the workspace ref.
func appendWorkspaceChange(ctx context.Context, q *db.Queries, ref workspace.Ref, w unitWrite) error {
	return appendInventoryChange(ctx, q, unitChange(ref.Namespace, workspaceInventoryTool, ref.Name.String(), w))
}

// upsertWorkspaceInventory writes the OpenTofu entry for a workspace and
// appends no change log row. A write that changes only the lock uses it,
// because the lock is not history.
func upsertWorkspaceInventory(
	ctx context.Context, q *db.Queries, ref workspace.Ref, unitID string, lastChangedMs int64,
) error {
	name := ref.Name.String()

	err := q.UpsertInventory(ctx, db.UpsertInventoryParams{
		Namespace:     ref.Namespace.String(),
		Tool:          workspaceInventoryTool,
		Name:          name,
		UnitID:        unitID,
		DisplayName:   name,
		LastChangedMs: lastChangedMs,
		Status:        "",
		ResourceCount: sql.NullInt64{Int64: 0, Valid: false},
	})
	if err != nil {
		return fmt.Errorf("upsert inventory entry: %w", err)
	}

	return nil
}

// workspaceLock returns the inventory lock a workspace holds, or nil when it
// is unlocked. The holder is the subject of the principal that took the
// lock, never a token or a secret.
func workspaceLock(lock workspace.Lock) *inventory.Lock {
	if !lock.Locked() {
		return nil
	}

	return &inventory.Lock{Since: lock.LockedAt, Holder: lock.Holder, Operation: lockOperation(lock.Reason)}
}

// lockOperation maps a workspace lock reason to the inventory operation: the
// CLI's own word when it locked with one, else "lock". The TFE protocol
// carries only the reason, so the reason is the operation word.
func lockOperation(reason string) string {
	if reason == "" {
		return "lock"
	}

	return reason
}

// insertStateVersion writes one state version row in the caller's transaction.
func insertStateVersion(ctx context.Context, q *db.Queries, row codec.StateVersionRow, originJob string) error {
	err := q.CreateStateVersion(ctx, db.CreateStateVersionParams{
		ID:                row.ID,
		WorkspaceID:       row.WorkspaceID,
		Status:            row.Status,
		Serial:            row.Serial,
		Lineage:           row.Lineage,
		Md5:               row.MD5,
		Size:              row.Size,
		ContentKey:        row.ContentKey,
		Outputs:           row.Outputs,
		Force:             row.Force,
		Sealed:            row.Sealed,
		SensitiveMarks:    row.SensitiveMarks,
		UploadDigest:      row.UploadDigest,
		UploadExpiresAtMs: row.UploadExpiresAtMs,
		Holder:            row.Holder,
		LockID:            row.LockID,
		CreatedAtMs:       row.CreatedAtMs,
		FinalizedAtMs:     row.FinalizedAtMs,
		RestoredFrom:      row.RestoredFrom,
		FencedBy:          row.FencedBy,
		UnlockedWrite:     row.UnlockedWrite,
		OriginJob:         originJob,
		OriginAttempt:     row.OriginAttempt,
	})
	if err != nil {
		return fmt.Errorf("insert state version: %w", err)
	}

	return nil
}

// checkFenceCurrent checks that a fence was made from the current version the
// caller read: the current version is expect, and the fence serial is one more
// than its serial. The read runs in the same transaction as the write, so a
// finalize that landed after the caller read the current version fails here.
// A workspace with no current state matches the empty expect, and accepts any
// serial.
func checkFenceCurrent(
	ctx context.Context, q *db.Queries, workspaceID string, expect workspace.StateVersionID, serial int64,
) error {
	current, err := q.GetCurrentStateVersion(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		if expect != "" {
			return workspace.ErrConcurrentModification
		}

		return nil
	}

	if err != nil {
		return fmt.Errorf("read current state: %w", err)
	}

	if current.ID != expect.String() {
		return workspace.ErrConcurrentModification
	}

	if serial != current.Serial+1 {
		return fmt.Errorf("%w: fence serial %d, current %d", workspace.ErrStaleSerial, serial, current.Serial)
	}

	return nil
}

// releasesLock reports whether the save of w releases the lock of its stored
// workspace: the stored row holds a lock and w holds none. A release is the
// lock that ends, not the record of a release: a write that carries the record
// of an earlier release releases nothing.
func releasesLock(ctx context.Context, q *db.Queries, w workspace.Workspace, entry *audit.Entry) (bool, error) {
	if w.Lock.Locked() {
		return false, nil
	}

	stored, err := q.GetWorkspaceByID(ctx, w.ID.String())
	if errors.Is(err, sql.ErrNoRows) {
		// The update reports the row that does not exist.
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read workspace: %w", err)
	}

	released := stored.LockHolder != ""
	// A normal unlock does not record an entry. A settings change
	// records one but does not release the lock.
	if released && entry != nil {
		before := workspaceFromRow(stored, w.NamespaceID.String())
		if holdErr := refuseForceUnlock(ctx, q, before, entry); holdErr != nil {
			return false, holdErr
		}
	}

	return released, nil
}

// lockNounWorkspace is the word that a manual lock refusal uses for a
// workspace.
const lockNounWorkspace = "workspace"

// lockNounStack is the word that a manual lock refusal uses for a stack.
const lockNounStack = "stack"

// refuseToolLockUnderManualLock returns an error that matches
// workspace.ErrLocked and manuallock.ErrLocked when the write w takes a new
// tool lock while a manual lock covers the workspace, on the workspace, on its
// collection or on its namespace. A phase of a job that started before the
// manual lock passes it: the service puts the start of the phase in ctx with
// workspace.WithLockPass. A write under a tool lock that the workspace holds
// already is not a new lock, so it passes: a manual lock never stops the holder
// of the tool lock. The check runs in the transaction of the save, so a manual
// lock that commits after the check of the service is still seen.
//
// Defense in depth: the service checks the manual lock before it saves. This
// check stays so that the store does not rely on its caller, and so that a
// manual lock taken between that check and the save stops the tool lock.
func refuseToolLockUnderManualLock(ctx context.Context, q *db.Queries, w workspace.Workspace) error {
	if !w.Lock.Locked() {
		return nil
	}

	unit := collection.UnitRef{Namespace: w.Ref.Namespace, Tool: workspaceInventoryTool, Name: w.Ref.Name.String()}

	// The covering locks come first: a workspace with no manual lock costs one
	// read only.
	locks, err := coveringLocks(ctx, q, unit)
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read manual lock of workspace: %w", err)
	}

	lock, err := manuallock.LockForPhase(locks, workspace.LockPassFrom(ctx))
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil
	}

	stored, err := q.GetWorkspaceByID(ctx, w.ID.String())
	if errors.Is(err, sql.ErrNoRows) {
		// The update reports the row that does not exist.
		return nil
	}

	if err != nil {
		return fmt.Errorf("read workspace: %w", err)
	}

	if stored.LockID != "" && stored.LockID == w.Lock.ID {
		return nil
	}

	return fmt.Errorf("%w: %w", workspace.ErrLocked, &manuallock.LockedError{
		Lock: lock, Unit: unit, Noun: lockNounWorkspace, Name: w.Ref.String(),
	})
}

// saveWorkspaceRow writes the workspace row in the caller's transaction, with
// its inventory entry and lock. It is the compare-and-swap of SaveWorkspace. A
// write that releases the lock also marks the current state version of the
// unit final.
func saveWorkspaceRow(ctx context.Context, tx unitStateTx, w workspace.Workspace, entry *audit.Entry) error {
	row := codec.ToWorkspaceRow(w)

	if lockErr := refuseToolLock(ctx, tx.q, w); lockErr != nil {
		return lockErr
	}

	released, err := releasesLock(ctx, tx.q, w, entry)
	if err != nil {
		return err
	}

	n, err := tx.q.SaveWorkspace(ctx, db.SaveWorkspaceParams{
		Revision:            row.Revision,
		LockID:              row.LockID,
		LockHolder:          row.LockHolder,
		LockReason:          row.LockReason,
		LockTokenID:         row.LockTokenID,
		LockJobID:           row.LockJobID,
		LockedAtMs:          row.LockedAtMs,
		UpdatedAtMs:         row.UpdatedAtMs,
		ID:                  row.ID,
		AllowForcedWrites:   row.AllowForcedWrites,
		AllowUnlockedWrites: row.AllowUnlockedWrites,
		LastReleaseLockID:   row.LastReleaseLockID,
		LastReleaseHolder:   row.LastReleaseHolder,
		LastReleaseBy:       row.LastReleaseBy,
		LastReleaseKind:     row.LastReleaseKind,
		LastReleaseAtMs:     row.LastReleaseAtMs,
		ExpectedRevision:    row.Revision - 1,
	})
	if err != nil {
		return fmt.Errorf("update workspace: %w", err)
	}

	if n == 0 {
		return lostWorkspaceSave(ctx, tx.q, row.ID)
	}

	if invErr := upsertWorkspaceInventory(ctx, tx.q, w.Ref, row.ID, row.UpdatedAtMs); invErr != nil {
		return invErr
	}

	// The lock moves with the write in the same transaction: lock, unlock and
	// force-unlock all save here.
	lockErr := writeInventoryLock(
		ctx, tx.q, inventoryLockKey{
			namespace: w.Ref.Namespace.String(),
			tool:      workspaceInventoryTool,
			name:      w.Ref.Name.String(),
		}, workspaceLock(w.Lock),
	)
	if lockErr != nil {
		return lockErr
	}

	if releaseErr := writeWorkspaceLastRelease(ctx, tx.q, w); releaseErr != nil {
		return releaseErr
	}

	if released {
		return publishUnitState(ctx, tx.q, unitStateWrite{
			exec: nil,
			kind: unitStateWriteRelease, nsName: w.Ref.Namespace.String(), unitID: row.ID,
			version: "", final: false, origin: w.Origin, atMs: 0, logger: tx.logger,
		})
	}

	return nil
}

// lostWorkspaceSave answers a compare-and-swap of a workspace row that wrote
// no row: the row does not exist, or another write moved its revision.
func lostWorkspaceSave(ctx context.Context, q *db.Queries, id string) error {
	_, err := q.GetWorkspaceByID(ctx, id)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return workspace.ErrNotFound
	case err != nil:
		return fmt.Errorf("read workspace: %w", err)
	default:
		return workspace.ErrConcurrentModification
	}
}

// RecordClientEncrypted implements workspace.StateStore: it stores the bit of sv in one
// fenced transaction when the row has none. Another row, another content or a row with a
// bit matches nothing and stays.
func (s *Store) RecordClientEncrypted(
	ctx context.Context, sv workspace.StateVersion, fence namespace.Fence,
) error {
	if !sv.ClientEncrypted.Known() {
		return fmt.Errorf("record the client encryption of %s: %w", sv.ID, workspace.ErrInvalidState)
	}

	encrypted := sv.ClientEncrypted.Encrypted()

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		_, err := q.SetClientEncrypted(ctx, db.SetClientEncryptedParams{
			ClientEncrypted: clientEncryptedColumn(&encrypted),
			ID:              sv.ID.String(),
			WorkspaceID:     sv.Workspace.String(),
			ContentKey:      sv.Content.String(),
		})
		if err != nil {
			return fmt.Errorf("record the client encryption of %s: %w", sv.ID, err)
		}

		return nil
	})
}

// DiscardStateVersion implements workspace.StateStore: it deletes the pending
// version id in one fenced transaction. A version that is not pending matches
// no row and stays.
func (s *Store) DiscardStateVersion(
	ctx context.Context, id workspace.StateVersionID, fence namespace.Fence,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		if _, err := q.DeleteStateVersion(ctx, id.String()); err != nil {
			return fmt.Errorf("discard pending state: %w", err)
		}

		return nil
	})
}

// writeWorkspaceLastRelease publishes the last released lock of w to its
// inventory entry, in the caller's transaction. A workspace with no record
// publishes empty columns.
func writeWorkspaceLastRelease(ctx context.Context, q *db.Queries, w workspace.Workspace) error {
	r := w.LastRelease
	if !r.Recorded() {
		r = workspace.NoRelease()
	}

	err := q.UpdateInventoryLastRelease(ctx, db.UpdateInventoryLastReleaseParams{
		LastReleaseLockID: r.LockID,
		LastReleaseHolder: r.Holder,
		LastReleaseBy:     r.By,
		LastReleaseKind:   string(r.Kind),
		LastReleaseAtMs:   codec.OptionalMillis(r.At),
		Namespace:         w.Ref.Namespace.String(),
		Tool:              workspaceInventoryTool,
		Name:              w.Ref.Name.String(),
	})
	if err != nil {
		return fmt.Errorf("update inventory last release: %w", err)
	}

	return nil
}

// checkWholeAttempt holds the operation through commit and checks its lease
// against the database clock. Defense in depth: the parent check cannot
// detect takeover before the first snapshot. Check the live attempt here.
func checkWholeAttempt(
	ctx context.Context,
	q *db.Queries,
	workspaceID string,
	live *db.GetLiveClaimOfStateVersionRow,
) error {
	row, err := q.GetJobClaim(ctx, db.GetJobClaimParams{ID: live.JobID, UnitID: workspaceID})
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.ErrClaimEnded
	}
	if err != nil {
		return fmt.Errorf("read the job of the workspace claim: %w", err)
	}
	nowMs, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return fmt.Errorf("read database clock: %w", err)
	}
	held, ok := jobClaimRow(row).Live(nowMs)
	if !ok || identity.NewJobAttempt(held.Operation, held.Token) != identity.StoredJobAttempt(live.OriginAttempt) {
		return workspace.ErrClaimEnded
	}
	return nil
}
