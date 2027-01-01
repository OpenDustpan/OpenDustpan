package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// stateCommit wraps a fenced state version commit in one transaction.
type stateCommit struct {
	store *Store
	fence namespace.Fence
}

// newStateCommit builds the unexported transaction guard for state version
// commits only. It marks a state version current only inside one fenced
// transaction. Lock writes do not use it: they go through SaveWorkspace in
// one fenced transaction.
func newStateCommit(store *Store, fence namespace.Fence) stateCommit {
	return stateCommit{store: store, fence: fence}
}

func (c stateCommit) FinalizeStateVersion(ctx context.Context, sv workspace.StateVersion) error {
	return c.commitFinalize(ctx, sv, nil)
}

func (c stateCommit) FinalizeStateVersionExpecting(
	ctx context.Context, sv workspace.StateVersion, expect workspace.StateVersionID,
) error {
	return c.commitFinalize(ctx, sv, &expect)
}

// FinalizeStateVersionForClaim finalizes sv as FinalizeStateVersionExpecting
// does with c.Expect, and checks in the same transaction, under the workspace
// row lock, that the claim of c is live for the stored version.
func (c stateCommit) FinalizeStateVersionForClaim(
	ctx context.Context, sv workspace.StateVersion, claim workspace.ClaimFinalize,
) error {
	// Defense in depth: the service seals the blob. Refuse an unsealed
	// version even when the caller bypasses the service.
	if !sv.Sealed {
		return workspace.ErrSealedContent
	}
	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	err = c.store.inFencedUpdateTx(ctx, c.fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		tx := c.store.publication(locked, c.fence)

		wrow, guardErr := checkFinalizeGuards(ctx, tx, sv, row, &claim.Expect)
		if guardErr != nil {
			return guardErr
		}

		live, liveErr := checkClaimLive(ctx, q, row.ID, claim)
		if liveErr != nil {
			return liveErr
		}
		if serialErr := recordFinalizeSerial(ctx, q, &live, &sv); serialErr != nil {
			return serialErr
		}
		if writeErr := writeFinalize(ctx, tx.unitStateTx, wrow, row); writeErr != nil {
			return writeErr
		}
		if touchErr := touchOfFinalize(ctx, q, wrow.ID, row.ID, claim); touchErr != nil {
			return touchErr
		}
		return recordMerge(
			ctx,
			locked,
			codec.MergeRecord{
				Namespace:   c.fence.Namespace,
				WorkspaceID: wrow.ID,
				Name:        wrow.Name,
				Version:     row.ID,
				Parent:      wrow.CurrentStateVersionID,
				Base:        live.Base,
				NoState:     live.NoState,
				Claim:       live.ID,
				Job:         live.JobID,
				Holder:      live.Holder,
				At:          claim.Now,
			},
		)
	})
	if err != nil {
		c.store.recordFinalizeRefusal(ctx, c.fence, row.WorkspaceID, row.OriginJob, row.OriginAttempt)
	}

	return err
}

func recordMerge(ctx context.Context, locked auditlock.Tx, m codec.MergeRecord) error {
	q := locked.Queries()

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
	if _, err = appendAuditEntry(ctx, locked, entry); err != nil {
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
// the claim live, and records it as the last one of the claim. The workspace
// row is locked, so two commits of one claim run one after the other.
func recordClientSerial(ctx context.Context, q *db.Queries, live *db.GetLiveClaimOfStateVersionRow) error {
	serials := codec.ClaimSerialRow{
		ClaimID: live.ID, Client: live.ClientSerial, Last: live.LastClientSerial, Base: live.BaseSerial,
		Force: live.Force,
	}
	if workspace.StrictCase(live.StrictCase) == workspace.StrictWholeWorkspace && live.NoState && live.Base == "" &&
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
		ClaimID: c.ClaimID, VersionID: versionID, NowMs: codec.Millis(c.Now),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GetLiveClaimOfStateVersionRow{}, fmt.Errorf("%w: claim %s", workspace.ErrClaimEnded, c.ClaimID)
	}

	if err != nil {
		return db.GetLiveClaimOfStateVersionRow{}, fmt.Errorf("read claim of the finalize: %w", err)
	}

	return live, nil
}

// commitFinalize finalizes sv in one fenced transaction, with the expected
// current version when expect is set. A version that was written without the
// workspace lock is final at once. It closes the jobs that wait for it and ends
// their claims, so its transaction holds the audit lock. Any other version gets
// final when the workspace lock ends. Its transaction keeps the shared lock and
// does not hold up the other writes of the namespace.
func (c stateCommit) commitFinalize(
	ctx context.Context, sv workspace.StateVersion, expect *workspace.StateVersionID,
) error {
	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	if !row.UnlockedWrite {
		err = c.store.inFencedTx(ctx, c.fence, func(q *db.Queries) error {
			tx := unitStateTx{q: q, locked: auditlock.Tx{}, logger: c.store.logger}

			return finalizeInTx(ctx, publicationTx{unitStateTx: tx, namespace: c.fence.Namespace}, sv, row, expect)
		})
	} else {
		err = c.store.inSharedAppendTx(ctx, c.fence, func(locked auditlock.Tx) error {
			return finalizeInTx(ctx, c.store.publication(locked, c.fence), sv, row, expect)
		})
	}
	if err != nil {
		c.store.recordFinalizeRefusal(ctx, c.fence, row.WorkspaceID, row.OriginJob, row.OriginAttempt)
	}

	return err
}

// finalizeRestore finalizes the restored version sv as commitFinalize does and
// appends the audit entry e of the restore in the same transaction.
func (c stateCommit) finalizeRestore(
	ctx context.Context, sv workspace.StateVersion, expect *workspace.StateVersionID, e audit.Entry,
) error {
	if err := workspace.CheckRestoreEntry(sv, e); err != nil {
		return err
	}

	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	return c.store.inFencedAuditedTxWith(ctx, c.fence, &e, func(locked auditlock.Tx) error {
		return finalizeInTx(ctx, c.store.publication(locked, c.fence), sv, row, expect)
	})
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
	row, err := q.GetJobClaimForShare(ctx, db.GetJobClaimForShareParams{ID: live.JobID, UnitID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return workspace.ErrClaimEnded
	}
	if err != nil {
		return fmt.Errorf("read the job of the workspace claim: %w", err)
	}
	nowMs, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return fmt.Errorf("read database clock: %w", err)
	}
	held, ok := jobClaimRow(db.GetJobClaimRow(row)).Live(nowMs)
	if !ok || identity.NewJobAttempt(held.Operation, held.Token) != identity.StoredJobAttempt(live.OriginAttempt) {
		return workspace.ErrClaimEnded
	}
	return nil
}
