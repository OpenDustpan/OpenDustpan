package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// readStackReplay runs in the fenced release transaction both before a
// build and when checking it. Take the normal release locks first, then
// exclude appends until the transaction ends. Never read a blob here.
func readStackReplay(ctx context.Context, q *db.Queries, in *changehold.Release) (*changehold.StackReplay, error) {
	p, err := prepareStackRelease(ctx, q, in)
	if err != nil {
		return nil, err
	}
	return lockedStackReplay(ctx, q, in, p)
}

func lockedStackReplay(
	ctx context.Context,
	q *db.Queries,
	in *changehold.Release,
	p *changehold.StackRelease,
) (*changehold.StackReplay, error) {
	if checkErr := checkStackOpenings(ctx, q, in, p); checkErr != nil {
		return nil, checkErr
	}
	if p.Active == nil {
		return nil, stack.ErrUpdateConflict
	}
	id := in.Unit.UnitID()
	if journalErr := checkHeldJournal(ctx, q, id, p.Active); journalErr != nil {
		return nil, journalErr
	}
	ns, err := q.GetNamespaceID(ctx, in.Fence.Namespace.String())
	if err != nil {
		return nil, fmt.Errorf("read held namespace ID: %w", err)
	}
	base, err := readReplayBase(ctx, q, id, p.Active)
	if err != nil && !errors.Is(err, stack.ErrNoState) {
		return nil, err
	}
	batches, err := readJournalBatches(ctx, q, stack.ID(id), p.Active.ID)
	if err != nil {
		return nil, err
	}
	out := &changehold.StackReplay{
		NamespaceID: namespace.ID(ns),
		StackID:     stack.ID(id),
		Fence:       in.Fence,
		Writer:      *p.Active,
		Base:        base,
		Batches:     batches,
	}
	if validErr := out.Validate(); validErr != nil {
		return nil, validErr
	}
	return out, nil
}

// Match stack.Updates.journalBase: prefer the previous version, then the
// latest checkpoint, then an empty base. Only absence allows fallback.
func readReplayBase(ctx context.Context, q *db.Queries, id string, u *stack.Update) (*stack.Checkpoint, error) {
	var row db.GetCheckpointByVersionRow
	err := sql.ErrNoRows
	if u.Version > 1 {
		row, err = q.GetCheckpointByVersion(ctx, db.GetCheckpointByVersionParams{
			StackID: id, Version: u.Version - 1,
		})
	}
	if errors.Is(err, sql.ErrNoRows) {
		latest, latestErr := q.GetLatestCheckpoint(ctx, id)
		row, err = db.GetCheckpointByVersionRow(latest), latestErr
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, stack.ErrNoState
	}
	if err != nil {
		return nil, fmt.Errorf("read held replay base: %w", err)
	}
	cp, err := codec.FromCheckpointRow(fromCheckpointReadRow(db.GetCheckpointByUpdateRow(row)), u.Ref)
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

func checkHeldJournal(ctx context.Context, q *db.Queries, id string, writer *stack.Update) error {
	state, err := q.JournalState(ctx, db.JournalStateParams{StackID: id, ID: writer.ID.String()})
	if err != nil {
		return fmt.Errorf("read held journal state: %w", err)
	}
	if state.JournalClosed != 0 || state.JournalVersion != writer.JournalVersion ||
		stack.UpdateStatus(state.Status) != stack.StatusRunning {
		return stack.ErrUpdateConflict
	}
	return nil
}
