package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/gatestore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

// Locking, so that concurrent writers serialize where they must and never
// deadlock. Every write first takes the namespace row FOR SHARE (the fence).
//   - Starting and saving an update lock the stack row FOR NO KEY UPDATE, so
//     the conflict check, version allocation and stack version change are
//     atomic per stack.
//   - Checkpoint and event writes lock the update row FOR SHARE, so a cancel,
//     which updates that row, waits for them, and they see its result after.
//   - The writes of an update that a job started then lock the row of the job
//     and the row of its operation FOR SHARE, in that order. A cancel of the
//     job, a takeover and a move to another phase update one of these rows, so
//     they wait for the write. A write of a job first takes the namespace row
//     FOR UPDATE, so it never holds the row of the job while it waits for the
//     namespace.
//
// The foreign-key checks of those writes take FOR KEY SHARE on the stack,
// which NO KEY UPDATE does not block.

var (
	_ stack.UpdateStore     = (*Store)(nil)
	_ stack.CheckpointStore = (*Store)(nil)
	_ stack.EventStore      = (*Store)(nil)
)

// CreateUpdate implements stack.UpdateStore.
func (s *Store) CreateUpdate(
	ctx context.Context, u stack.Update, key secret.PreparedItemKey, fence namespace.Fence,
) error {
	attempt := s.newAttempt(ctx)

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		stackID, err := placedStackIDFor(ctx, q, u.Ref)
		if err != nil {
			return err
		}

		// The reference names the stack that this transaction resolved, so
		// a rename of the stack cannot give the key of the update to
		// another stack.
		item, keyErr := stack.UpdateItem(u.Ref.Namespace, stack.ID(stackID), u.ID)
		if keyErr != nil {
			return keyErr
		}

		// Defense in depth: the service prepares the key for the same update.
		// This check stays so that a key of another item, or of a stack of the
		// same name that was deleted, never commits with this row. It does not
		// rely on the service.
		if keyErr = key.CheckItem(item); keyErr != nil {
			return fmt.Errorf("item key of update %s: %w", u.ID, keyErr)
		}

		row, rowErr := codec.ToUpdateRow(u, stack.ID(stackID))
		if rowErr != nil {
			return rowErr
		}

		err = q.CreateUpdate(ctx, db.CreateUpdateParams{
			StackID:              row.StackID,
			ID:                   row.ID,
			Kind:                 row.Kind,
			DryRun:               row.DryRun,
			Status:               row.Status,
			Version:              row.Version,
			Revision:             row.Revision,
			LeaseDigest:          row.LeaseDigest,
			LeaseExpiresAtMs:     row.LeaseExpiresAtMs,
			CreatedAtMs:          row.CreatedAtMs,
			StartedAtMs:          row.StartedAtMs,
			EndedAtMs:            row.EndedAtMs,
			CreatedBy:            row.CreatedBy,
			CreatedByPrincipalID: row.CreatedByPrincipalID,
			RestoredFrom:         row.RestoredFrom,
			TokenID:              row.TokenID,
			JobID:                row.JobID,
			JobOperation:         row.JobOperation,
			JobClaim:             row.JobClaim,
			JobFence:             row.JobFence,
			GitHead:              row.GitHead,
			CliVersion:           row.CLIVersion,
			GateBasis:            row.GateBasis, EndReason: row.EndReason,
		})
		if err != nil {
			if isForeignKeyViolation(err) {
				// A concurrent DeleteStack removed the stack after the
				// resolve above. CreateUpdate takes no stack lock, so the
				// insert meets the missing stack here.
				return stack.ErrNotFound
			}

			return fmt.Errorf("insert update: %w", err)
		}

		// The record of the item key commits with the update row: a failed
		// key write rolls the update back.
		if _, err := (itemKeyTx{q: q, fence: fence, attempt: attempt}).CreateItemKey(ctx, key); err != nil {
			return fmt.Errorf("item key of update %s: %w", u.ID, err)
		}

		return attempt.beforeCommit()
	})

	return attempt.attemptError(err)
}

// foreignKeyViolation is the SQLSTATE of a PostgreSQL foreign-key violation.
const foreignKeyViolation = "23503"

// isForeignKeyViolation reports whether err wraps a PostgreSQL foreign-key
// violation.
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError

	return errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation
}

// GetUpdate implements stack.UpdateStore. One statement finds the stack and
// reads the update, so the read needs no transaction.
func (s *Store) GetUpdate(ctx context.Context, ref stack.Ref, id stack.UpdateID) (stack.Update, error) {
	row, err := s.queries.GetUpdate(ctx, db.GetUpdateParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
		ID:        id.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.Update{}, stack.ErrUpdateNotFound
	}

	if err != nil {
		return stack.Update{}, fmt.Errorf("select update: %w", readConflict(err))
	}

	// The columns of the row are those of an active update and the clock.
	return fromUpdateRow(db.ActiveUpdateRow{
		StackID:              row.StackID,
		ID:                   row.ID,
		Kind:                 row.Kind,
		DryRun:               row.DryRun,
		Status:               row.Status,
		Version:              row.Version,
		Revision:             row.Revision,
		LeaseDigest:          row.LeaseDigest,
		LeaseExpiresAtMs:     row.LeaseExpiresAtMs,
		CreatedAtMs:          row.CreatedAtMs,
		StartedAtMs:          row.StartedAtMs,
		EndedAtMs:            row.EndedAtMs,
		CreatedBy:            row.CreatedBy,
		CreatedByPrincipalID: row.CreatedByPrincipalID,
		RestoredFrom:         row.RestoredFrom,
		JournalVersion:       row.JournalVersion,
		TokenID:              row.TokenID,
		JobID:                row.JobID,
		JobOperation:         row.JobOperation,
		JobClaim:             row.JobClaim,
		JobFence:             row.JobFence,
		GitHead:              row.GitHead,
		CliVersion:           row.CliVersion,
		GateBasis:            row.GateBasis,
		EndReason:            row.EndReason,
		CheckpointBytes:      row.CheckpointBytes,
	}, row.ReadAtMs, ref)
}

// fromUpdateRow returns the update of ref that row holds. readAtMs is the clock
// of the database at the read, or 0 for a list, which reads no clock.
func fromUpdateRow(row db.ActiveUpdateRow, readAtMs int64, ref stack.Ref) (stack.Update, error) {
	return codec.FromUpdateRow(codec.UpdateRow{
		StackID:              row.StackID,
		ID:                   row.ID,
		Kind:                 row.Kind,
		Status:               row.Status,
		LeaseDigest:          row.LeaseDigest,
		Version:              row.Version,
		Revision:             row.Revision,
		LeaseExpiresAtMs:     row.LeaseExpiresAtMs,
		CreatedAtMs:          row.CreatedAtMs,
		StartedAtMs:          row.StartedAtMs,
		EndedAtMs:            row.EndedAtMs,
		DryRun:               row.DryRun,
		CreatedBy:            row.CreatedBy,
		CreatedByPrincipalID: row.CreatedByPrincipalID,
		RestoredFrom:         row.RestoredFrom,
		TokenID:              row.TokenID,
		JobID:                row.JobID,
		JobOperation:         row.JobOperation,
		JobClaim:             row.JobClaim,
		JobFence:             row.JobFence,
		GitHead:              row.GitHead,
		CLIVersion:           row.CliVersion,
		GateBasis:            row.GateBasis, EndReason: row.EndReason,
		JournalVersion:  row.JournalVersion,
		CheckpointBytes: row.CheckpointBytes,
		ReadAtMs:        readAtMs,
	}, ref)
}

// StartUpdate implements stack.UpdateStore.
func (s *Store) StartUpdate(ctx context.Context, u stack.Update, fence namespace.Fence) (stack.Update, error) {
	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		locked, err := lockStack(ctx, q, u.Ref)
		if err != nil {
			return err
		}

		// Defense in depth: the update service refuses to start an update of a
		// stack in no collection, and the HTTP adapter maps that refusal to 409
		// and writes the audit entry. This check covers the start of an update
		// and does not rely on those layers.
		if !locked.Placed {
			return fmt.Errorf("start update on stack %s/%s/%s: %w",
				u.Ref.Namespace, u.Ref.Project, u.Ref.Stack, collection.ErrNoCollection)
		}

		// The claim comes from the store and never from the caller: the writes
		// of the update check the claim that this read finds.
		u.JobClaim, err = bindJobClaim(ctx, q, locked.ID, u.JobID)
		if err != nil {
			return err
		}

		if u.Version, err = startVersion(ctx, q, u, locked.ID, locked.Version); err != nil {
			return err
		}

		if err := saveUpdate(ctx, q, u, locked.ID); err != nil {
			return err
		}

		// A started mutating update holds the stack lock: publish it in the
		// same transaction. Previews and dry runs never lock.
		return publishStartLock(ctx, q, u)
	})
	if err != nil {
		return stack.Update{}, err
	}

	return u, nil
}

// startVersion returns the version of the update u that starts on the stack
// stackID, which is at version current: a new version for a mutating update,
// which a manual lock refuses, and current for any other update.
func startVersion(
	ctx context.Context, q *db.Queries, u stack.Update, stackID string, current int64,
) (int64, error) {
	if !u.Mutates() {
		return current, nil
	}

	if err := refuseStartUnderManualLock(ctx, q, u.Ref); err != nil {
		return 0, err
	}

	by := changehold.Write{Job: u.JobID, NewClaim: false}
	if err := refuseUnderHold(ctx, q, by, holdUnitOfStack(u.Ref, stackID), stack.ErrUpdateConflict); err != nil {
		return 0, err
	}
	if err := refuseStartAfterGateChange(ctx, q, u.Ref); err != nil {
		return 0, err
	}

	return allocateVersion(ctx, q, stackID)
}

// refuseStartAfterGateChange returns stack.ErrGatesChanged when the gate
// configuration of the stack ref is not the one that the check before the start
// read. The read runs in the transaction of the start, so it sees a gate that
// commits after that check. A start with no check gives no revision and passes.
func refuseStartAfterGateChange(ctx context.Context, q *db.Queries, ref stack.Ref) error {
	want := stack.GateRevisionFrom(ctx)
	if want == "" {
		return nil
	}

	unit, err := identity.UnitObject(stack.InventoryTool, ref.Namespace, stackUnitName(ref))
	if err != nil {
		return fmt.Errorf("gate revision of stack: %w", err)
	}

	same, err := gatestore.SameRevision(ctx, newGateTx(q), unit, want)
	if err != nil {
		return fmt.Errorf("gate revision of stack: %w", err)
	}

	if !same {
		return stack.ErrGatesChanged
	}

	return nil
}

// refuseStartUnderManualLock returns an error that matches
// stack.ErrUpdateConflict and manuallock.ErrLocked while a manual lock covers
// the stack ref, on the stack, on its collection or on its namespace. A phase
// of a job that started before the manual lock passes it: the service puts the
// start of the phase in ctx with stack.WithLockPass. The check runs in the
// transaction of the start, so a manual lock that commits after the check of
// the service is still seen.
//
// Defense in depth: the service checks the manual lock before the start. This
// check stays so that the store does not rely on its caller.
func refuseStartUnderManualLock(ctx context.Context, q *db.Queries, ref stack.Ref) error {
	unit := collection.UnitRef{
		Namespace: ref.Namespace, Tool: stack.InventoryTool, Name: stackUnitName(ref),
	}

	locks, err := coveringLocks(ctx, q, unit)
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read manual lock of stack: %w", err)
	}

	lock, err := manuallock.LockForPhase(locks, stack.LockPassFrom(ctx))
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("apply the phase of the job to the manual lock of stack: %w", err)
	}

	return fmt.Errorf("%w: %w", stack.ErrUpdateConflict, &manuallock.LockedError{
		Lock: lock, Unit: unit, Noun: lockNounStack, Name: ref.String(),
	})
}

// SaveUpdate implements stack.UpdateStore. When a mutating update ends, the
// stack version moves and the inventory entry moves with it, in the same
// transaction.
func (s *Store) SaveUpdate(ctx context.Context, u stack.Update, fence namespace.Fence) error {
	return s.inUpdateSaveTx(ctx, fence, updateSave{u: u, restore: nil, leased: false})
}

// SaveLeasedUpdate implements stack.UpdateStore.
func (s *Store) SaveLeasedUpdate(ctx context.Context, u stack.Update, fence namespace.Fence) error {
	return s.inUpdateSaveTx(ctx, fence, updateSave{u: u, restore: nil, leased: true})
}

// SaveUpdateWithEntry implements stack.UpdateStore. It appends the audit
// entry of a restore or a cancellation before start in the same transaction.
func (s *Store) SaveUpdateWithEntry(ctx context.Context, u stack.Update, fence namespace.Fence, e audit.Entry) error {
	return s.inFencedAuditedTxWith(ctx, fence, &e, func(locked auditlock.Tx) error {
		tx := unitStateTx{q: locked.Queries(), locked: locked, logger: s.logger}

		return saveUpdateTx(ctx, tx, updateSave{u: u, restore: &e, leased: true})
	})
}

// updateSave is one save of a transition. restore holds the audit entry
// for an audited end. leased requires checking the claim for started updates.
type updateSave struct {
	restore *audit.Entry
	u       stack.Update
	leased  bool
}

// endsMutating reports whether the save ends a mutating update that has a
// version. Such a save makes the current state version of the stack final.
func (u updateSave) endsMutating() bool {
	return u.u.Mutates() && u.u.Status.Terminal() && u.u.Version != 0
}

// inUpdateSaveTx runs saveUpdateTx in one fenced transaction. The save that ends
// a mutating update closes the jobs that wait for the state version, which can
// append audit entries, so it holds the audit lock from its first statement.
// Any other save keeps the shared lock and does not hold up the other writes of
// the namespace.
func (s *Store) inUpdateSaveTx(ctx context.Context, fence namespace.Fence, save updateSave) error {
	if save.endsMutating() {
		return s.inSharedAppendTx(ctx, fence, func(locked auditlock.Tx) error {
			return saveUpdateTx(ctx, unitStateTx{q: locked.Queries(), locked: locked, logger: s.logger}, save)
		})
	}

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return saveUpdateTx(ctx, unitStateTx{q: q, locked: auditlock.Tx{}, logger: s.logger}, save)
	})
}

// saveUpdateTx saves an update in the transaction tx. It refuses a restore
// whose audit entry does not fit the update and the locked stack, and a leased
// save of an update whose job lost its claim.
func saveUpdateTx(ctx context.Context, tx unitStateTx, save updateSave) error {
	q, u, restore := tx.q, save.u, save.restore

	locked, err := lockStack(ctx, q, u.Ref)
	if err != nil {
		return err
	}

	if restore != nil {
		if entryErr := stack.CheckEndEntry(u, stack.ID(locked.ID), *restore); entryErr != nil {
			return entryErr
		}
	}

	if save.leased {
		if jobErr := checkSaveOwner(ctx, q, locked.ID, save); jobErr != nil {
			return jobErr
		}
	}

	// Defense in depth: a hold can open after the checkpoint build.
	// A cancel without a journal never runs that build.
	if u.Status == stack.StatusCanceled {
		if holdErr := refusePulumiCancel(ctx, q, u.Ref, locked.ID); holdErr != nil {
			return holdErr
		}
	}

	if saveErr := saveUpdate(ctx, q, u, locked.ID); saveErr != nil {
		return saveErr
	}

	if journalErr := finishJournalEnd(ctx, q, locked.ID, u); journalErr != nil {
		return journalErr
	}

	if !save.endsMutating() {
		return nil
	}

	return endMutatingUpdate(ctx, tx, u, locked.ID)
}

// endMutatingUpdate moves the stack version and the inventory entry of the
// stack stackID to the end of the mutating update u, releases the stack lock,
// and appends the change log row. The change log row comes last, after every
// other lock.
func endMutatingUpdate(ctx context.Context, tx unitStateTx, u stack.Update, stackID string) error {
	q := tx.q

	err := q.SetStackVersion(ctx, db.SetStackVersionParams{
		Version:     u.Version,
		UpdatedAtMs: codec.Millis(u.EndedAt),
		Namespace:   u.Ref.Namespace.String(),
		Project:     u.Ref.Project.String(),
		Name:        u.Ref.Stack.String(),
	})
	if err != nil {
		return fmt.Errorf("set stack version: %w", err)
	}

	endedMs := codec.Millis(u.EndedAt)

	if upsertErr := upsertStackInventory(ctx, q, u.Ref, stackID, endedMs); upsertErr != nil {
		return upsertErr
	}

	if lockErr := writeInventoryLock(ctx, q, stackInventoryKey(u), nil); lockErr != nil {
		return lockErr
	}

	// The end of a mutating update is final, whatever its result: the current
	// state version of the unit closes the write-back jobs that wait for it.
	// The origin is the one of the update: the job whose token started it and
	// the commit it reported.
	pubErr := publishUnitState(ctx, q, unitStateWrite{
		locked: tx.locked,
		exec:   nil,
		schema: "",
		kind:   unitStateWriteEnd, nsName: u.Ref.Namespace.String(), unitID: stackID,
		version: "", final: false, origin: u.Origin(), atMs: 0, logger: tx.logger,
	})
	if pubErr != nil {
		return pubErr
	}

	return appendStackChange(ctx, q, u.Ref, unitWrite{unitID: stackID, atMs: endedMs, kind: inventory.ChangeChanged})
}

// ActiveUpdate implements stack.UpdateStore. One statement finds the stack
// and reads the update, so the read needs no transaction.
func (s *Store) ActiveUpdate(ctx context.Context, ref stack.Ref) (stack.Update, error) {
	row, err := s.queries.ActiveUpdate(ctx, db.ActiveUpdateParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.Update{}, stack.ErrUpdateNotFound
	}

	if err != nil {
		return stack.Update{}, fmt.Errorf("select active update: %w", readConflict(err))
	}

	return fromUpdateRow(row, 0, ref)
}

// ActiveUpdatesInNamespace implements stack.UpdateStore. One statement reads
// the running update of each live stack of the namespace.
func (s *Store) ActiveUpdatesInNamespace(ctx context.Context, ns namespace.Name) ([]stack.Update, error) {
	rows, err := s.queries.ActiveUpdatesInNamespace(ctx, ns.String())
	if err != nil {
		return nil, fmt.Errorf("select active updates of namespace: %w", readConflict(err))
	}

	out := make([]stack.Update, 0, len(rows))

	for i := range rows {
		ref, err := stack.ParseRef(ns.String(), rows[i].Project, rows[i].StackName)
		if err != nil {
			return nil, fmt.Errorf("decode stack of update %s: %w", rows[i].ID, err)
		}

		u, err := codec.FromUpdateRow(codec.UpdateRow{
			StackID:              rows[i].StackID,
			ID:                   rows[i].ID,
			Kind:                 rows[i].Kind,
			Status:               rows[i].Status,
			LeaseDigest:          rows[i].LeaseDigest,
			Version:              rows[i].Version,
			Revision:             rows[i].Revision,
			LeaseExpiresAtMs:     rows[i].LeaseExpiresAtMs,
			CreatedAtMs:          rows[i].CreatedAtMs,
			StartedAtMs:          rows[i].StartedAtMs,
			EndedAtMs:            rows[i].EndedAtMs,
			DryRun:               rows[i].DryRun,
			CreatedBy:            rows[i].CreatedBy,
			CreatedByPrincipalID: rows[i].CreatedByPrincipalID,
			RestoredFrom:         rows[i].RestoredFrom,
			TokenID:              rows[i].TokenID,
			JobID:                rows[i].JobID,
			JobOperation:         rows[i].JobOperation,
			JobClaim:             rows[i].JobClaim,
			JobFence:             rows[i].JobFence,
			GitHead:              rows[i].GitHead,
			CLIVersion:           rows[i].CliVersion,
			GateBasis:            rows[i].GateBasis, EndReason: rows[i].EndReason,
			JournalVersion:  rows[i].JournalVersion,
			CheckpointBytes: rows[i].CheckpointBytes,
			ReadAtMs:        0, // A list decides no lease, and a zero time ends a lease.
		}, ref)
		if err != nil {
			return nil, err
		}

		out = append(out, u)
	}

	return out, nil
}

// CountRunningJournaledUpdates returns the count of updates that run now
// with journal version 1 or higher. The upgrade check answers it, so the
// report can warn before a downgrade to a binary without the journal route.
func (s *Store) CountRunningJournaledUpdates(ctx context.Context) (int64, error) {
	count, err := s.queries.CountRunningJournaledUpdates(ctx)
	if err != nil {
		return 0, fmt.Errorf("count running journaled updates: %w", err)
	}

	return count, nil
}

// ListUpdates implements stack.UpdateStore.
func (s *Store) ListUpdates(ctx context.Context, ref stack.Ref, page stack.Page) ([]stack.Update, error) {
	var out []stack.Update

	// One snapshot, so the statements of the read see one state.
	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		var err error

		out, err = listUpdatesWith(ctx, q, ref, page)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// listUpdatesWith is ListUpdates on the queries of one snapshot.
func listUpdatesWith(ctx context.Context, q *db.Queries, ref stack.Ref, page stack.Page) ([]stack.Update, error) {
	stackID, err := lookupStackID(ctx, q, ref)
	if errors.Is(err, stack.ErrUpdateNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	rows, err := q.ListUpdates(ctx, db.ListUpdatesParams{
		StackID: stackID,
		Limit:   clampInt32(page.Limit),
		Offset:  clampInt32(page.Offset),
	})
	if err != nil {
		return nil, fmt.Errorf("select updates: %w", err)
	}

	updates := make([]stack.Update, 0, len(rows))

	for i := range rows {
		u, err := fromUpdateRow(db.ActiveUpdateRow(rows[i]), 0, ref)
		if err != nil {
			return nil, err
		}

		updates = append(updates, u)
	}

	return updates, nil
}

// PutCheckpoint implements stack.CheckpointStore. The row keeps the blob key
// with the size, the digest and the sequence, and no content. A checkpoint
// without a blob key returns stack.ErrCheckpointNoKey. Each write of the
// running update overwrites the row of that update. The row stores no
// resource count, so the save path never scans the deployment.
func (s *Store) PutCheckpoint(ctx context.Context, cp stack.Checkpoint, fence namespace.Fence) (bool, error) {
	var known bool

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		stackID, err := placedStackIDFor(ctx, q, cp.Ref)
		if errors.Is(err, stack.ErrNotFound) {
			return stack.ErrWrongUpdateState
		}

		if err != nil {
			return err
		}

		row, rowErr := codec.ToCheckpointRow(cp, stack.ID(stackID))
		if rowErr != nil {
			return rowErr
		}

		var writeErr error

		known, writeErr = s.writeCheckpoint(
			ctx,
			unitStateTx{q: q, locked: auditlock.Tx{}, logger: s.logger},
			cp,
			stackID,
			row,
		)

		return writeErr
	})
	if err != nil {
		s.recordCheckpointRefusal(ctx, fence, cp.Ref, cp.Update)

		return false, err
	}

	return known, nil
}

// checkCheckpointKey refuses a checkpoint whose blob key does not belong to the
// namespace, the stack and the update of the row. The service builds the key,
// so a mismatch is a bug or an attack, and no row names the blob.
func checkCheckpointKey(ctx context.Context, q *db.Queries, stackID string, cp stack.Checkpoint) error {
	nsID, err := q.GetNamespaceID(ctx, cp.Ref.Namespace.String())
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: the namespace of the row does not exist", stack.ErrCheckpointKey)
	}

	if err != nil {
		return fmt.Errorf("read namespace ID: %w", err)
	}

	return stack.CheckCheckpointBlobKey(namespace.ID(nsID), stack.ID(stackID), cp.Update, cp.BlobKey)
}

// writeCheckpoint writes the checkpoint row of a save. It checks the key, the
// lease, the kind and the job of the update, then checks the state that the
// caller expects to replace. It compares the sequence of cp with the row of
// its update when the input carries one, marks the blob of the row that the
// write replaces, and upserts the row. It returns whether the write is a
// replay of the stored checkpoint.
//
// It also makes sure that the attempt window of cp was checked against the
// clock of the database after every lock wait of the transaction. The upsert
// returns the time of that clock after its own lock wait, so the common save
// pays no round trip for the check. A write that did not reach the upsert (a
// replay) or that lost it reads the clock here, after the last lock wait. A
// refusal returns the error, and the caller rolls the transaction back: the
// attempt writes nothing, also when it repeats a committed checkpoint.
func (s *Store) writeCheckpoint(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, stackID string, row codec.CheckpointRow,
) (bool, error) {
	by, err := checkCheckpointWrite(ctx, tx, cp, stackID, row)
	if err != nil {
		return false, err
	}

	if jobErr := checkUpdateJob(ctx, tx.q, stackID, by); jobErr != nil {
		return false, jobErr
	}

	if err := checkReplacedState(ctx, tx.q, cp, stackID); err != nil {
		return false, err
	}

	// A save without a sequence number replaces the row of its update without
	// a comparison, and it marks nothing.
	if cp.Sequence > 0 {
		known, err := sequenceWrite(ctx, tx, cp, stackID, s.afterSequenceCheck)
		if err != nil {
			return false, err
		}

		if known {
			return finishCheckpointWrite(ctx, tx, cp, true)
		}
	}

	return by.upsertCheckpoint(ctx, tx, cp, stackID, row)
}

// writeBuiltCheckpoint writes the checkpoint row of the built checkpoint of a
// journaled update. The row of a built checkpoint carries no sequence number,
// so the write replaces the row of its update without a comparison, and it
// reads that row for the blob that it marks. It returns whether the write is a
// replay of the stored checkpoint, and it checks the attempt window like the
// write of a save.
func (s *Store) writeBuiltCheckpoint(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, stackID string, row codec.CheckpointRow,
) (bool, error) {
	// Defense in depth: the later check at the end of the update
	// cannot undo this transaction, which removes the journal.
	if err := refusePulumiCancel(ctx, tx.q, cp.Ref, stackID); err != nil {
		return false, err
	}

	// This write does not check the job that started the update: the built
	// checkpoint holds only batches that the store accepted while the claim of
	// the job lived, and a cancel by a person builds it after the job ended.
	by, err := checkCheckpointWrite(ctx, tx, cp, stackID, row)
	if err != nil {
		return false, err
	}

	known, err := sequenceWrite(ctx, tx, cp, stackID, s.afterSequenceCheck)
	if err != nil {
		return false, err
	}

	if known {
		return finishCheckpointWrite(ctx, tx, cp, true)
	}

	return by.upsertCheckpoint(ctx, tx, cp, stackID, row)
}

// checkCheckpointWrite checks the key, the lease and the kind of the update of
// a checkpoint write. It returns the job that started the update.
func checkCheckpointWrite(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, stackID string, row codec.CheckpointRow,
) (updateJob, error) {
	none := updateJob{id: "", claim: stack.JobClaim{Operation: "", Token: 0, Fence: 0}}

	if keyErr := checkCheckpointKey(ctx, tx.q, stackID, cp); keyErr != nil {
		return none, keyErr
	}

	by, leaseErr := readLease(ctx, tx.q, stackID, cp.Update, row.LeaseDigest)
	if leaseErr != nil {
		return none, leaseErr
	}

	return by, checkMutates(ctx, tx.q, stackID, cp.Update)
}

// checkReplacedState returns stack.ErrStateChanged when cp expects a current
// state and the last saved checkpoint of another update of the stack is not
// that one. The transaction already checked that the update of cp runs, so no
// other update of the stack can save a checkpoint before the commit.
func checkReplacedState(ctx context.Context, q *db.Queries, cp stack.Checkpoint, stackID string) error {
	if cp.Expect == nil {
		return nil
	}

	var current stack.StateDigest

	raw, err := q.GetLatestOtherCheckpointDigest(ctx, db.GetLatestOtherCheckpointDigestParams{
		StackID: stackID, UpdateID: cp.Update.String(),
	})

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// The stack has no state, so current stays empty.
	case err != nil:
		return fmt.Errorf("read the checkpoint that the write replaces: %w", err)
	case len(raw) != sha256.Size:
		return fmt.Errorf("%w: digest of the checkpoint that the write replaces", codec.ErrCorruptRow)
	default:
		current = stack.StateDigestOf([sha256.Size]byte(raw))
	}

	if current != *cp.Expect {
		return stack.ErrStateChanged
	}

	return nil
}

// sequenceWrite compares the sequence of cp with the row of its update and
// marks the blob of the row that the write replaces. It returns known = true
// when cp repeats the stored checkpoint: the caller returns without an upsert,
// and the row keeps the blob of the replay. afterCheck, when set, runs after
// the read of the row and before the mark. It is a test seam.
func sequenceWrite(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, stackID string, afterCheck func(stackID string),
) (bool, error) {
	check, err := checkSequence(ctx, tx.q, cp, stackID)
	if err != nil || check.known {
		return check.known, err
	}

	if afterCheck != nil {
		afterCheck(stackID)
	}

	// checkSequence answered from the row read of this transaction, and a
	// replay and a refusal returned above. A write that proceeds replaces the
	// row, so its blob is superseded. The row is not locked, so a concurrent
	// attempt can replace it between the read and the mark. The mark names the
	// key that the read returned, so it marks no row that changed.
	if check.replaced {
		return false, markSuperseded(ctx, tx.q, cp, stackID, check.readKey)
	}

	return false, nil
}

// upsertCheckpoint upserts the row of the write and checks the attempt window
// of cp against the clock of the database. A write that lost the race reads
// the row of the update for its answer.
func (by updateJob) upsertCheckpoint(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, stackID string, row codec.CheckpointRow,
) (bool, error) {
	write, err := putCheckpointRow(ctx, tx, cp, stackID, row)
	if err != nil {
		return false, err
	}

	if write.checked {
		if by.id == "" {
			return write.known, nil
		}

		markErr := tx.q.MarkStackHoldStored(ctx, db.MarkStackHoldStoredParams{
			UnitID: stackID, JobID: by.id, OperationID: by.claim.Operation, ClaimToken: by.claim.Token,
		})
		if markErr != nil {
			return false, fmt.Errorf("record stack state for change hold: %w", markErr)
		}

		// The hold write can wait for a lock. Check the attempt again below.
	}

	return finishCheckpointWrite(ctx, tx, cp, write.known)
}

// finishCheckpointWrite checks the attempt window of cp against the clock of
// the database, after the last lock wait of the transaction, and returns
// whether the write is a replay. It serves the writes that did not reach the
// upsert, and the writes that lost the race to another write.
func finishCheckpointWrite(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, known bool,
) (bool, error) {
	if attemptErr := checkAttempt(ctx, tx.q, cp.AttemptStartedAt); attemptErr != nil {
		return false, attemptErr
	}

	return known, nil
}

// checkpointWrite is the result of putCheckpointRow. known is true for a
// replay. checked is true when the upsert wrote the row and the attempt window
// was checked with the clock that the upsert returned.
type checkpointWrite struct {
	known   bool
	checked bool
}

// putCheckpointRow upserts the row of the write, and it answers an upsert that
// wrote no row. The result says whether the upsert wrote the row, and so
// whether the attempt window was checked with the clock that the upsert
// returned.
func putCheckpointRow(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, stackID string, row codec.CheckpointRow,
) (checkpointWrite, error) {
	nowMs, putErr := tx.q.PutCheckpoint(ctx, db.PutCheckpointParams{
		StackID:       row.StackID,
		UpdateID:      row.UpdateID,
		LeaseDigest:   row.LeaseDigest,
		SchemaVersion: row.SchemaVersion,
		Sequence:      row.Sequence,
		Digest:        row.Digest,
		Invalid:       row.Invalid,
		Features:      row.Features,
		SavedAtMs:     row.SavedAtMs,
		BlobKey:       row.BlobKey,
		Size:          pgtype.Int8{Int64: row.Size, Valid: true},
		BlobSize:      pgtype.Int8{Int64: row.BlobSize, Valid: true},
		BlobMd5:       row.BlobMD5,
	})
	if errors.Is(putErr, pgx.ErrNoRows) {
		// The write lost the race and wrote no row.
		raced, raceErr := lostCheckpointRace(ctx, tx.q, cp, stackID)

		return checkpointWrite{known: raced, checked: false}, raceErr
	}

	if putErr != nil {
		return checkpointWrite{known: false, checked: false}, fmt.Errorf("upsert checkpoint: %w", putErr)
	}

	if attemptErr := checkAttemptAt(cp.AttemptStartedAt, nowMs); attemptErr != nil {
		return checkpointWrite{known: false, checked: false}, attemptErr
	}

	// The digest of the stored row is the state version of the unit: a plan of
	// the state that this checkpoint replaced is stale. The write pays no
	// round trip for the time: it is the clock that the upsert returned.
	if pubErr := publishCheckpointState(ctx, tx, cp, row, nowMs); pubErr != nil {
		return checkpointWrite{known: false, checked: false}, pubErr
	}

	return checkpointWrite{known: false, checked: true}, nil
}

// publishCheckpointState records the digest of the stored checkpoint row as
// the current state version of its stack, at the time atMs of the write. A
// checkpoint that the row marks invalid carries a version of its own, so it
// changes the version of a valid write that the same update replaced.
func publishCheckpointState(
	ctx context.Context, tx unitStateTx, cp stack.Checkpoint, row codec.CheckpointRow, atMs int64,
) error {
	return publishUnitState(ctx, tx.q, unitStateWrite{
		locked:  tx.locked,
		exec:    nil,
		schema:  "",
		kind:    unitStateWriteState,
		nsName:  cp.Ref.Namespace.String(),
		unitID:  row.StackID,
		version: checkpointDigest{digest: row.Digest, invalid: row.Invalid}.stateVersion(),
		final:   false,
		origin:  cp.Origin,
		atMs:    atMs,
		logger:  tx.logger,
	})
}

// lostCheckpointRace answers an upsert that wrote no row: a write of the same
// sequence, or of a higher one, landed after the read of checkSequence and
// before this write. The row of the update decided, so this write is a replay
// when the sequence and the digest are the same, a conflict when only the
// sequence is the same, and stale when the stored sequence is higher.
//
// Defense in depth: checkSequence answers the same cases from an earlier read.
// This answer reads the row after the write that won, and it does not rely on
// that earlier read. It fails closed with ErrCheckpointConflict for a row that
// does not explain the lost write.
func lostCheckpointRace(ctx context.Context, q *db.Queries, cp stack.Checkpoint, stackID string) (bool, error) {
	check, err := checkSequence(ctx, q, cp, stackID)
	if err != nil || check.known {
		return check.known, err
	}

	return false, stack.ErrCheckpointConflict
}

// LatestOutputCheckpoint implements stack.CheckpointStore.
func (s *Store) LatestOutputCheckpoint(ctx context.Context, ref stack.Ref) (stack.OutputRow, error) {
	row, err := s.queries.GetLatestOutputCheckpoint(ctx, db.GetLatestOutputCheckpointParams{
		Namespace: ref.Namespace.String(), Project: ref.Project.String(), Name: ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.OutputRow{}, stack.ErrNoState
	}
	if err != nil {
		return stack.OutputRow{}, fmt.Errorf("select output checkpoint: %w", readConflict(err))
	}

	return stack.OutputRow{StackID: stack.ID(row.StackID), Version: row.Version, Running: row.Running}, nil
}

// LatestCheckpoint implements stack.CheckpointStore. It returns the
// checkpoint of the stack's highest version that has one. One statement finds
// the stack and reads the checkpoint, so the read needs no transaction.
func (s *Store) LatestCheckpoint(ctx context.Context, ref stack.Ref) (stack.Checkpoint, error) {
	row, err := s.queries.GetLatestCheckpointByRef(ctx, db.GetLatestCheckpointByRefParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.Checkpoint{}, stack.ErrNoState
	}

	if err != nil {
		return stack.Checkpoint{}, fmt.Errorf("select checkpoint: %w", readConflict(err))
	}

	return codec.FromCheckpointRow(codec.CheckpointRow{
		StackID:       row.StackID,
		NamespaceID:   row.NamespaceID,
		UpdateID:      row.UpdateID,
		LeaseDigest:   row.LeaseDigest,
		Digest:        row.Digest,
		Features:      row.Features,
		SchemaVersion: row.SchemaVersion,
		Sequence:      row.Sequence,
		SavedAtMs:     row.SavedAtMs,
		Invalid:       row.Invalid,
		BlobKey:       row.BlobKey,
		Size:          row.Size.Int64,
		BlobSize:      row.BlobSize.Int64,
		BlobMD5:       row.BlobMd5,
	}, ref)
}

// CheckpointByVersion implements stack.CheckpointStore. One statement finds
// the stack and reads the checkpoint, so the read needs no transaction.
func (s *Store) CheckpointByVersion(
	ctx context.Context, ref stack.Ref, version int64,
) (stack.Checkpoint, error) {
	row, err := s.queries.GetCheckpointByVersion(ctx, db.GetCheckpointByVersionParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
		Version:   version,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.Checkpoint{}, stack.ErrNoState
	}

	if err != nil {
		return stack.Checkpoint{}, fmt.Errorf("select checkpoint: %w", readConflict(err))
	}

	return decodeVersionCheckpoint(row, ref)
}

func decodeVersionCheckpoint(row db.GetCheckpointByVersionRow, ref stack.Ref) (stack.Checkpoint, error) {
	return codec.FromCheckpointRow(codec.CheckpointRow{
		StackID:       row.StackID,
		NamespaceID:   row.NamespaceID,
		UpdateID:      row.UpdateID,
		LeaseDigest:   row.LeaseDigest,
		Digest:        row.Digest,
		Features:      row.Features,
		SchemaVersion: row.SchemaVersion,
		Sequence:      row.Sequence,
		SavedAtMs:     row.SavedAtMs,
		Invalid:       row.Invalid,
		BlobKey:       row.BlobKey,
		Size:          row.Size.Int64,
		BlobSize:      row.BlobSize.Int64,
		BlobMD5:       row.BlobMd5,
	}, ref)
}

// CheckpointByUpdate implements stack.CheckpointStore. One statement finds
// the stack and reads the checkpoint, so the read needs no transaction.
func (s *Store) CheckpointByUpdate(
	ctx context.Context, ref stack.Ref, id stack.UpdateID,
) (stack.Checkpoint, error) {
	row, err := s.queries.GetCheckpointByUpdateRef(ctx, db.GetCheckpointByUpdateRefParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
		UpdateID:  id.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.Checkpoint{}, stack.ErrNoState
	}

	if err != nil {
		return stack.Checkpoint{}, fmt.Errorf("select checkpoint: %w", readConflict(err))
	}

	return codec.FromCheckpointRow(codec.CheckpointRow{
		StackID:       row.StackID,
		NamespaceID:   row.NamespaceID,
		UpdateID:      row.UpdateID,
		LeaseDigest:   row.LeaseDigest,
		Digest:        row.Digest,
		Features:      row.Features,
		SchemaVersion: row.SchemaVersion,
		Sequence:      row.Sequence,
		SavedAtMs:     row.SavedAtMs,
		Invalid:       row.Invalid,
		BlobKey:       row.BlobKey,
		Size:          row.Size.Int64,
		BlobSize:      row.BlobSize.Int64,
		BlobMD5:       row.BlobMd5,
	}, ref)
}

// ReferencedBlobKeys implements stack.CheckpointStore. One statement
// finds the stack and reads the keys, so the read needs no transaction. A
// stack that does not exist, or that is soft-deleted, returns ErrNotFound.
func (s *Store) ReferencedBlobKeys(ctx context.Context, stackID stack.ID) ([]blob.Key, error) {
	rows, err := s.queries.ListReferencedBlobKeys(ctx, stackID.String())
	if err != nil {
		return nil, fmt.Errorf("select referenced blob keys: %w", readConflict(err))
	}

	// No row means no live stack with this ID: fail closed, so a sweep
	// deletes nothing.
	if len(rows) == 0 {
		return nil, stack.ErrNotFound
	}

	out := make([]blob.Key, 0, len(rows))

	for _, row := range rows {
		// A live stack without keys gives one row with an empty key.
		if row == "" {
			continue
		}

		key, err := blob.ParseKey(row)
		if err != nil {
			return nil, fmt.Errorf("%w: blob key %q: %w", codec.ErrCorruptRow, row, err)
		}

		out = append(out, key)
	}

	return out, nil
}

// SupersededBlobs implements stack.CheckpointStore. One statement finds the
// stack and reads the marks, so the read needs no transaction. A stack that
// does not exist, or that is soft-deleted, returns ErrNotFound: an empty mark
// set would let a sweep delete the marked blobs of the stack without the
// grace period of a mark.
func (s *Store) SupersededBlobs(ctx context.Context, stackID stack.ID) ([]stack.SupersededBlob, error) {
	rows, err := s.queries.ListSupersededBlobs(ctx, stackID.String())
	if err != nil {
		return nil, fmt.Errorf("select superseded blobs: %w", readConflict(err))
	}

	// No row means no live stack with this ID: fail closed, so a sweep
	// deletes nothing.
	if len(rows) == 0 {
		return nil, stack.ErrNotFound
	}

	out := make([]stack.SupersededBlob, 0, len(rows))

	for _, row := range rows {
		// A live stack without marks gives one row with an empty key.
		if row.BlobKey == "" {
			continue
		}

		key, err := blob.ParseKey(row.BlobKey)
		if err != nil {
			return nil, fmt.Errorf("%w: blob key %q: %w", codec.ErrCorruptRow, row.BlobKey, err)
		}

		out = append(out, stack.SupersededBlob{
			Key:  key,
			Size: row.Size,
			At:   codec.FromMillis(row.SupersededAtMs),
		})
	}

	return out, nil
}

// SupersededMarks implements stack.CheckpointStore. One statement reads one
// page of the marks of every live stack, ordered by stack ID and blob key. A
// soft-deleted stack has no marks in the result.
func (s *Store) SupersededMarks(
	ctx context.Context, after stack.SupersededCursor, olderThan time.Time, limit int,
) ([]stack.SupersededMark, error) {
	if limit <= 0 {
		return nil, nil
	}

	rows, err := s.queries.ListSupersededMarks(ctx, db.ListSupersededMarksParams{
		OlderThanMs:  codec.Millis(olderThan),
		AfterStackID: after.StackID.String(),
		AfterBlobKey: after.Key.String(),
		PageLimit:    clampInt32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("select superseded marks: %w", readConflict(err))
	}

	out := make([]stack.SupersededMark, 0, len(rows))

	for _, row := range rows {
		key, err := blob.ParseKey(row.BlobKey)
		if err != nil {
			return nil, fmt.Errorf("%w: blob key %q: %w", codec.ErrCorruptRow, row.BlobKey, err)
		}

		out = append(out, stack.SupersededMark{
			StackID:     stack.ID(row.StackID),
			NamespaceID: namespace.ID(row.NamespaceID),
			Key:         key,
			Size:        row.Size,
			At:          codec.FromMillis(row.SupersededAtMs),
		})
	}

	return out, nil
}

// DropSupersededMark implements stack.CheckpointStore. One transaction deletes
// the mark and reports whether the blob must stay: true when the mark was
// missing, because another sweep dropped it and owns the delete, or when a
// checkpoint row or a journal batch row of the stack still names the key. A
// missing mark is not an error.
func (s *Store) DropSupersededMark(ctx context.Context, stackID stack.ID, key blob.Key) (bool, error) {
	var keep bool

	err := s.inTx(ctx, func(q *db.Queries) error {
		deleted, err := q.DeleteSupersededMark(ctx, db.DeleteSupersededMarkParams{
			StackID: stackID.String(),
			BlobKey: key.String(),
		})
		if err != nil {
			return fmt.Errorf("delete superseded mark: %w", err)
		}

		if deleted == 0 {
			keep = true

			return nil
		}

		named, err := q.BlobKeyNamed(ctx, db.BlobKeyNamedParams{
			StackID: stackID.String(),
			BlobKey: key.String(),
		})
		if err != nil {
			return fmt.Errorf("read the name of the blob key: %w", err)
		}

		keep = named

		return nil
	})
	if err != nil {
		return false, err
	}

	return keep, nil
}

// AppendEvents implements stack.EventStore.
func (s *Store) AppendEvents(ctx context.Context, batch stack.EventBatch, fence namespace.Fence) error {
	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		stackID, err := stackIDFor(ctx, q, batch.Ref)
		if errors.Is(err, stack.ErrNotFound) {
			return stack.ErrWrongUpdateState
		}

		if err != nil {
			return err
		}

		leaseErr := checkJobLease(ctx, q, stackID, batch.Update, codec.EncodeDigest(batch.Lease))
		if leaseErr != nil {
			return leaseErr
		}

		// One statement writes all rows. A row whose sequence the update
		// already has is skipped.
		if len(batch.Events) == 0 {
			return nil
		}

		sequences := make([]int64, len(batch.Events))
		timestamps := make([]int64, len(batch.Events))
		payloads := make([][]byte, len(batch.Events))

		for i, e := range batch.Events {
			sequences[i] = e.Sequence
			timestamps[i] = codec.Millis(e.Timestamp)
			payloads[i] = e.Payload
		}

		err = q.AppendEvents(ctx, db.AppendEventsParams{
			StackID:      stackID,
			UpdateID:     batch.Update.String(),
			Sequences:    sequences,
			TimestampsMs: timestamps,
			Payloads:     payloads,
		})
		if err != nil {
			return fmt.Errorf("insert %d events: %w", len(batch.Events), err)
		}

		return nil
	})
}

// ListEvents implements stack.EventStore. One statement finds the stack,
// checks the update and reads the page of events, so the read needs no
// transaction. No stack and no update both report ErrUpdateNotFound. After a
// stack delete, the name no longer finds the stack.
func (s *Store) ListEvents(
	ctx context.Context, ref stack.Ref, id stack.UpdateID, after int64, limit int,
) ([]stack.Event, error) {
	rows, err := s.queries.ListEvents(ctx, db.ListEventsParams{
		After:     after,
		PageLimit: clampInt32(limit),
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
		ID:        id.String(),
	})
	if err != nil {
		return nil, fmt.Errorf("select events: %w", readConflict(err))
	}

	// The update row comes back even with no event in the page, so no row
	// means no stack or no update.
	if len(rows) == 0 {
		return nil, stack.ErrUpdateNotFound
	}

	events := make([]stack.Event, 0, len(rows))
	for _, row := range rows {
		if !row.HasEvent {
			continue
		}

		events = append(events, stack.Event{
			Timestamp: codec.FromMillis(row.TimestampMs),
			Payload:   row.Payload,
			Sequence:  row.Sequence,
		})
	}

	return events, nil
}

// stackID resolves ref to its stable ID, or ErrUpdateNotFound if the stack
// does not exist.
func lookupStackID(ctx context.Context, q *db.Queries, ref stack.Ref) (string, error) {
	id, err := q.GetStackID(ctx, db.GetStackIDParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", stack.ErrUpdateNotFound
	}

	if err != nil {
		return "", fmt.Errorf("resolve stack: %w", err)
	}

	return id, nil
}

// stackIDFor resolves ref to its stable ID inside a fenced write, or
// ErrNotFound if the stack does not exist.
func stackIDFor(ctx context.Context, q *db.Queries, ref stack.Ref) (string, error) {
	id, err := q.GetStackID(ctx, db.GetStackIDParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", stack.ErrNotFound
	}

	if err != nil {
		return "", fmt.Errorf("resolve stack: %w", err)
	}

	return id, nil
}

// lockedStack is a stack row held FOR NO KEY UPDATE with its stable ID.
type lockedStack struct {
	ID      string
	Version int64
	// Placed reports that a collection holds the stack.
	Placed bool
}

// lockStack locks the stack row for a start or end of one of its updates and
// returns its ID and version.
func lockStack(ctx context.Context, q *db.Queries, ref stack.Ref) (lockedStack, error) {
	row, err := q.LockStackForUpdates(ctx, db.LockStackForUpdatesParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return lockedStack{}, stack.ErrUpdateNotFound
	}

	if err != nil {
		return lockedStack{}, fmt.Errorf("lock stack: %w", err)
	}

	return lockedStack{ID: row.ID, Version: row.Version, Placed: row.Placed}, nil
}

// placedStackIDFor is stackIDFor for the writes of the state of a stack: it
// returns collection.ErrNoCollection when no collection holds the stack. The
// same statement reads the stack and its membership, so the check costs no
// round trip and has no gap between the check and the write.
//
// Defense in depth: the update service refuses to create and to start an
// update of a stack in no collection, and the HTTP adapter maps that refusal
// to 409 and writes the audit entry. This check covers every state write and
// does not rely on those layers.
//
// The plain SELECT relies on one invariant: no API path moves a live unit to
// no collection. A move upserts, a collection delete needs no live units, a
// purge deletes the unit, and a restore runs in maintenance mode.
func placedStackIDFor(ctx context.Context, q *db.Queries, ref stack.Ref) (string, error) {
	row, err := q.GetPlacedStack(ctx, db.GetPlacedStackParams{
		Namespace: ref.Namespace.String(),
		Project:   ref.Project.String(),
		Name:      ref.Stack.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", stack.ErrNotFound
	}

	if err != nil {
		return "", fmt.Errorf("resolve stack: %w", err)
	}

	if !row.Placed {
		return "", fmt.Errorf("write to stack %s/%s/%s: %w",
			ref.Namespace, ref.Project, ref.Stack, collection.ErrNoCollection)
	}

	return row.ID, nil
}

// allocateVersion returns the next version of a stack with no running
// mutating update, or the error of refuseRunningStack, which names the running
// update. The caller holds the stack lock.
func allocateVersion(ctx context.Context, q *db.Queries, stackID string) (int64, error) {
	if err := refuseRunningStack(ctx, q, stackID); err != nil {
		return 0, err
	}

	highest, err := q.HighestUpdateVersion(ctx, stackID)
	if err != nil {
		return 0, fmt.Errorf("read highest update version: %w", err)
	}

	return highest + 1, nil
}

// saveUpdate writes u if the store holds u.Revision-1.
func saveUpdate(ctx context.Context, q *db.Queries, u stack.Update, stackID string) error {
	row, err := codec.ToUpdateRow(u, stack.ID(stackID))
	if err != nil {
		return err
	}

	n, err := q.SaveUpdate(ctx, db.SaveUpdateParams{
		Status:           row.Status,
		Version:          row.Version,
		Revision:         row.Revision,
		LeaseDigest:      row.LeaseDigest,
		LeaseExpiresAtMs: row.LeaseExpiresAtMs,
		StartedAtMs:      row.StartedAtMs,
		EndedAtMs:        row.EndedAtMs,
		JournalVersion:   row.JournalVersion,
		TokenID:          row.TokenID,
		JobID:            row.JobID,
		JobOperation:     row.JobOperation,
		JobClaim:         row.JobClaim,
		JobFence:         row.JobFence,
		CliVersion:       row.CLIVersion,
		EndReason:        row.EndReason,
		StackID:          row.StackID,
		ID:               row.ID,
		ExpectedRevision: row.Revision - 1,
	})
	if err != nil {
		return fmt.Errorf("update update: %w", err)
	}

	if n > 0 {
		return nil
	}

	exists, err := q.UpdateExists(ctx, db.UpdateExistsParams{StackID: stackID, ID: u.ID.String()})

	switch {
	case err != nil:
		return fmt.Errorf("check update: %w", err)
	case !exists:
		return stack.ErrUpdateNotFound
	default:
		return stack.ErrConcurrentModification
	}
}

// readLease locks the update FOR SHARE and returns the job that started it. It
// returns ErrWrongUpdateState unless the update runs under lease.
func readLease(
	ctx context.Context, q *db.Queries, stackID string, id stack.UpdateID, lease []byte,
) (updateJob, error) {
	none := updateJob{id: "", claim: stack.JobClaim{Operation: "", Token: 0, Fence: 0}}

	row, err := q.GetUpdateLeaseForShare(ctx, db.GetUpdateLeaseForShareParams{StackID: stackID, ID: id.String()})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, stack.ErrWrongUpdateState
	}

	if err != nil {
		return none, fmt.Errorf("read update lease: %w", err)
	}

	running := stack.UpdateStatus(row.Status) == stack.StatusRunning
	if !running || len(lease) == 0 || !bytes.Equal(row.LeaseDigest, lease) {
		return none, stack.ErrWrongUpdateState
	}

	return updateJob{
		id: row.JobID, claim: stack.JobClaim{Operation: row.JobOperation, Token: row.JobClaim, Fence: row.JobFence},
	}, nil
}

// checkMutates locks the update FOR SHARE and returns ErrWrongUpdateState
// when it is a preview or a dry run, which never saves state.
func checkMutates(ctx context.Context, q *db.Queries, stackID string, id stack.UpdateID) error {
	row, err := q.GetUpdateKindForShare(ctx, db.GetUpdateKindForShareParams{
		StackID: stackID,
		ID:      id.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return stack.ErrWrongUpdateState
	}

	if err != nil {
		return fmt.Errorf("read update kind: %w", err)
	}

	if row.DryRun || stack.UpdateKind(row.Kind) == stack.KindPreview {
		return stack.ErrWrongUpdateState
	}

	return nil
}

// checkSequence compares cp with the last checkpoint of its update and
// reports whether cp repeats it. It also reports whether the row of the
// update names another blob key: the write replaces the blob of that row, and
// the caller marks it. The caller marks only a write that proceeds, because a
// replay and a refusal return before the mark: the row still names the blob
// of a replay. It returns the blob key of the row that it read, so the caller
// marks only that row. A write without a sequence number is the built
// checkpoint of a journaled update: it replaces the row of its update without
// a comparison, and the caller reads the row here for the blob that it
// replaces. The caller holds the update FOR SHARE and the update runs, so no
// other checkpoint of the stack can be written concurrently: one mutating
// update runs per stack. The checkpoint row itself is not locked.
func checkSequence(
	ctx context.Context, q *db.Queries, cp stack.Checkpoint, stackID string,
) (sequenceCheck, error) {
	last, err := q.GetCheckpointByUpdate(ctx, db.GetCheckpointByUpdateParams{
		StackID:  stackID,
		UpdateID: cp.Update.String(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sequenceCheck{known: false, replaced: false, readKey: ""}, nil
	}

	if err != nil {
		return sequenceCheck{known: false, replaced: false, readKey: ""}, fmt.Errorf("read last checkpoint: %w", err)
	}

	read := sequenceCheck{known: false, replaced: last.BlobKey != string(cp.BlobKey), readKey: blob.Key(last.BlobKey)}

	if cp.Sequence == 0 {
		return read, nil
	}

	switch {
	case cp.Sequence < last.Sequence:
		return read, stack.ErrStaleCheckpoint
	case cp.Sequence > last.Sequence:
		return read, nil
	case bytes.Equal(last.Digest, cp.Digest[:]):
		read.known = true

		return read, nil
	default:
		return read, stack.ErrCheckpointConflict
	}
}

// sequenceCheck is the answer of checkSequence: known is true for a replay,
// and replaced is true when the row of the update names another blob key than
// the write, so the caller marks the blob of that row. readKey is the blob key
// of the row that the read returned.
type sequenceCheck struct {
	readKey  blob.Key
	known    bool
	replaced bool
}

// markSuperseded marks the blob of the checkpoint row that the write
// replaces, so that a sweep can delete it after the grace period of a mark. It
// marks only the row that still names readKey: the row is not locked, and a
// concurrent attempt can replace it between the read of checkSequence and the
// mark. A mark of an earlier save stays as it is.
func markSuperseded(
	ctx context.Context, q *db.Queries, cp stack.Checkpoint, stackID string, readKey blob.Key,
) error {
	params := db.MarkSupersededCheckpointParams{
		StackID:  stackID,
		UpdateID: cp.Update.String(),
		BlobKey:  string(cp.BlobKey),
		ReadKey:  string(readKey),
	}

	if err := q.MarkSupersededCheckpoint(ctx, params); err != nil {
		return fmt.Errorf("mark superseded checkpoint: %w", err)
	}

	return nil
}

// clampInt32 bounds n to the range of a PostgreSQL integer parameter.
func clampInt32(n int) int32 {
	if n < 0 {
		return 0
	}
	if n > math.MaxInt32 {
		return math.MaxInt32
	}

	return int32(n)
}
