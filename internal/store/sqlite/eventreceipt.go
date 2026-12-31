package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/githoststore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/forge"
)

// errReceiptDuplicate rolls back the transaction of a receipt that hit a key,
// so that its audit entry is not written. RecordEventReceipt turns it into
// false.
var errReceiptDuplicate = errors.New("event receipt is a duplicate")

// RecordEventReceipt implements forge.Store. It deletes the receipts that are
// older than 24 hours at the time of r, inserts r, and checks the bound. A
// receipt that hits the key of its delivery ID or the key of its body digest
// writes nothing and returns false. The audit entry of r, when it has one, is
// appended in the same transaction.
func (g gitHost) RecordEventReceipt(ctx context.Context, r forge.EventReceipt) (bool, error) {
	if err := githoststore.CheckEventReceipt(&r); err != nil {
		return false, fmt.Errorf("record event receipt: %w", err)
	}

	g.s.mu.RLock()
	defer g.s.mu.RUnlock()

	var result receiptWrite

	write := func(q *db.Queries) error {
		var err error

		result, err = insertEventReceipt(ctx, q, &r)

		return err
	}

	if r.Audit == nil {
		if err := g.s.inTx(ctx, write); err != nil {
			return false, err
		}

		g.publishEventStart(&r, result)

		return result.stored, nil
	}

	e := *r.Audit

	err := g.s.inAuditedTxOf(ctx, &e, func(q *db.Queries) error {
		if err := write(q); err != nil {
			return err
		}

		if !result.stored {
			return errReceiptDuplicate
		}

		return nil
	})
	if errors.Is(err, errReceiptDuplicate) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	g.publishEventStart(&r, result)

	return result.stored, nil
}

// receiptWrite is what a write of a receipt did. stored is false when the
// receipt hit a key, and then nothing starts. started is true for a new
// operation.
type receiptWrite struct {
	stored  bool
	started bool
}

// publishEventStart signals the committed start of the operation of r, so that
// a worker of this process claims it before its next poll.
func (g gitHost) publishEventStart(r *forge.EventReceipt, result receiptWrite) {
	if result.started {
		g.s.starts.Publish(r.Start.Kind)
	}
}

// insertEventReceipt runs the purge, the insert and the bound of r in the
// transaction of q, and starts the operation of r.
//
// The bound is the counter row of git_host_event_receipt_count, which each
// write of the table changes by the number of rows that it added less the
// number that it deleted. The counter statement runs last, so a writer waits
// for another writer only from that statement to the commit, and a write does
// not scan the table. The statement adds nothing, and the transaction rolls
// back the insert, when the new count would pass MaxEventReceipts.
func insertEventReceipt(ctx context.Context, q *db.Queries, r *forge.EventReceipt) (receiptWrite, error) {
	result := receiptWrite{stored: false, started: false}
	at := codec.Millis(r.ReceivedAt)

	purged, err := q.PurgeGitHostEventReceipts(ctx, at-githoststore.EventReceiptMemory.Milliseconds())
	if err != nil {
		return receiptWrite{}, fmt.Errorf("purge event receipts: %w", err)
	}

	rows, err := q.InsertGitHostEventReceipt(ctx, db.InsertGitHostEventReceiptParams{
		Kind: string(r.Kind), DeliveryID: r.DeliveryID, BodyDigest: r.BodyDigest, InstallationID: r.InstallationID,
		EventKind: string(r.EventKind), Repo: r.Repo, ReviewID: r.ReviewID, ReceivedAtMs: at,
	})
	if err != nil {
		return receiptWrite{}, fmt.Errorf("insert event receipt: %w", err)
	}

	result.stored = rows > 0

	if result.stored && r.Start != nil {
		if _, result.started, err = startDurable(ctx, q, *r.Start); err != nil {
			return receiptWrite{}, fmt.Errorf("start the operation of the event: %w", err)
		}

		// The receipt expired, or a restore removed it, and the operation stays. A stored receipt would
		// tell the sender that the event has an effect, and it has none.
		if !result.started {
			return receiptWrite{}, forge.ErrEventHandled
		}
	}

	// A receipt that hit a key adds no row, so the count changes by the purge only.
	delta := rows - purged
	if delta == 0 {
		return result, nil
	}

	if err = q.EnsureGitHostEventReceiptCount(ctx, githoststore.MaxEventReceipts); err != nil {
		return receiptWrite{}, fmt.Errorf("make event receipt count: %w", err)
	}

	_, err = q.AddGitHostEventReceiptCount(ctx, db.AddGitHostEventReceiptCountParams{
		Delta: delta, MaxReceipts: githoststore.MaxEventReceipts,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return receiptWrite{}, forge.ErrReceiptsFull
	}

	if err != nil {
		return receiptWrite{}, fmt.Errorf("count event receipts: %w", err)
	}

	return result, nil
}
