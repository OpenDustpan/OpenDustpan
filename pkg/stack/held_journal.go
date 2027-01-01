package stack

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// heldJournalStore is an optional, request-scoped CheckpointStore extension.
// AuthorizeHeldJournal grants exactly one already authorized release and
// returns its locked snapshot. PublishHeldJournal must recheck all inputs
// and commit the checkpoint, journal removal, cancellation, release and
// audit in one transaction. Only committed batch keys may be returned.
type heldJournalStore interface {
	AuthorizeHeldJournal(
		ctx context.Context,
		ref Ref,
		id ID,
		receive func(namespace.ID, namespace.Fence, Update, *Checkpoint, []JournalBatchRef) error,
	) error
	PublishHeldJournal(ctx context.Context, cp Checkpoint, fence namespace.Fence) ([]blob.Key, error)
}

// FenceHeldUnit builds the pending journal of an abandoned writer for a
// person authorized to release its hold. It requires a request-scoped
// CheckpointStore implementing AuthorizeHeldJournal and PublishHeldJournal.
// The reference and ID identify a target and grant no authority. A normal
// store returns ErrMissingDependency without building or canceling.
func (s *Updates) FenceHeldUnit(ctx context.Context, ref Ref, id ID) error {
	store, ok := s.checkpoints.(heldJournalStore)
	if !ok || s.journal == nil || s.replayer == nil {
		return ErrMissingDependency
	}
	if JobFrom(ctx) != "" {
		return ErrJobWrite
	}
	var inputs heldJournalInputs
	if err := store.AuthorizeHeldJournal(ctx, ref, id, inputs.receive); err != nil {
		return fmt.Errorf("authorize held journal: %w", err)
	}
	return s.stageHeldJournal(ctx, ref, id, &inputs, store.PublishHeldJournal)
}

type heldJournalInputs struct {
	ns      namespace.ID
	fence   namespace.Fence
	writer  Update
	base    *Checkpoint
	batches []JournalBatchRef
}

func (in *heldJournalInputs) receive(
	ns namespace.ID,
	fence namespace.Fence,
	u Update,
	base *Checkpoint,
	refs []JournalBatchRef,
) error {
	if in.ns != "" || ns == "" || u.JobID == "" || u.JobClaim.Operation == "" || u.JobClaim.Token < 1 {
		return ErrWrongUpdateState
	}
	if _, err := ParseUpdateID(u.ID.String()); err != nil {
		return err
	}
	*in = heldJournalInputs{ns: ns, fence: fence, writer: u, base: base, batches: refs}
	return nil
}

func (s *Updates) stageHeldJournal(
	ctx context.Context,
	ref Ref,
	id ID,
	in *heldJournalInputs,
	publish builtPublisher,
) error {
	ns, fence, u := in.ns, in.fence, in.writer
	if u.Ref != ref || u.Status != StatusRunning || !u.Mutates() || u.JournalVersion < 1 || len(in.batches) == 0 {
		return ErrWrongUpdateState
	}
	writable, err := s.writable(ctx, ref)
	if err != nil {
		return err
	}
	if writable.ID != ns || writable.Fence() != fence || u.JobClaim.Fence != fence.FailoverVersion {
		return namespace.ErrFenced
	}
	bl, err := s.blobs.scope(ns, id)
	if err != nil {
		return err
	}
	built, err := s.replayHeldJournal(ctx, bl, id, in)
	if err != nil {
		return err
	}
	return s.stageBuiltCheckpoint(
		ctx,
		&builtSave{ref: ref, id: u.ID, stackID: id, fence: fence, built: built, origin: u.Origin(), blobs: bl},
		publish,
	)
}

func (s *Updates) replayHeldJournal(
	ctx context.Context,
	bl *scopedBlobs,
	id ID,
	in *heldJournalInputs,
) (Checkpoint, error) {
	u, base, refs := in.writer, in.base, in.batches
	for i := range refs {
		if refs[i].Size < 0 {
			return Checkpoint{}, ErrCheckpointMismatch
		}
		if err := CheckJournalBlobKey(bl.ns, id, u.ID, refs[i].Key); err != nil {
			return Checkpoint{}, err
		}
	}
	batchBlobs, err := s.journal.blobs.scope(bl.ns, id)
	if err != nil {
		return Checkpoint{}, err
	}
	batches, err := s.journal.readJournalRefs(ctx, batchBlobs.narrow(batchBlobs.journalPrefix(id, u.ID)), u.ID, refs)
	if err != nil {
		return Checkpoint{}, err
	}
	return s.replayJournal(ctx, u.Ref, u, batches, func(ctx context.Context) ([]byte, []string, error) {
		if base == nil {
			return []byte(emptyBaseDeployment), nil, nil
		}
		if base.Ref != u.Ref || base.NamespaceID != bl.ns || base.StackID != id || base.Update == u.ID {
			return nil, nil, ErrCheckpointMismatch
		}
		if keyErr := CheckCheckpointBlobKey(bl.ns, id, base.Update, base.BlobKey); keyErr != nil {
			return nil, nil, keyErr
		}
		data, readErr := s.baseDeployment(ctx, bl, *base)
		return data, base.Features, readErr
	})
}
