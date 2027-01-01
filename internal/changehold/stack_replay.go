package changehold

import (
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// StackReplay names the input blobs for one held writer. Base is nil for
// the empty deployment. The transaction reads fresh values and owns the
// slices. Do not modify the inputs while replaying them.
type StackReplay struct {
	NamespaceID namespace.ID
	StackID     stack.ID
	Fence       namespace.Fence
	Writer      stack.Update
	Base        *stack.Checkpoint
	Batches     []stack.JournalBatchRef
}

// Check compares a staged replay with a fresh read under the release locks.
// An update revision alone cannot detect an append to its journal.
func (r *StackReplay) Check(current *StackReplay) error {
	if r == nil || current == nil {
		return ErrInvalid
	}
	if err := r.Validate(); err != nil {
		return err
	}
	if err := current.Validate(); err != nil {
		return err
	}
	if r.NamespaceID != current.NamespaceID || r.StackID != current.StackID || r.Fence != current.Fence {
		return ErrChanged
	}
	a, b := r.Writer, current.Writer
	// The two database reads use different clocks. ReadAt is not stored.
	a.ReadAt, b.ReadAt = time.Time{}, time.Time{}
	if a != b || !sameReplayBase(r.Base, current.Base) || !slices.Equal(r.Batches, current.Batches) {
		return ErrChanged
	}
	return nil
}

// Validate checks the scope of each reference before any blob read.
// The replayer must still enforce its size bounds and verify the bytes.
func (r *StackReplay) Validate() error {
	if r == nil || len(r.Batches) == 0 || r.Writer.JournalVersion < 1 || !runningChange(&r.Writer) {
		return stack.ErrUpdateConflict
	}
	if err := r.checkBase(); err != nil {
		return err
	}
	for i := range r.Batches {
		if err := stack.CheckJournalBlobKey(r.NamespaceID, r.StackID, r.Writer.ID, r.Batches[i].Key); err != nil {
			return err
		}
	}
	return nil
}

func sameReplayBase(a, b *stack.Checkpoint) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Update == b.Update && a.BlobKey == b.BlobKey && a.Digest == b.Digest && a.BlobSize == b.BlobSize &&
		a.BlobMD5 == b.BlobMD5 && a.SchemaVersion == b.SchemaVersion && a.Sequence == b.Sequence &&
		a.Invalid == b.Invalid && slices.Equal(a.Features, b.Features)
}

func (r *StackReplay) checkBase() error {
	cp := r.Base
	if cp == nil {
		return nil
	}
	if cp.NamespaceID != r.NamespaceID || cp.StackID != r.StackID || cp.Ref != r.Writer.Ref ||
		cp.Update == r.Writer.ID {
		return ErrChanged
	}
	if _, err := stack.ParseUpdateID(cp.Update.String()); err != nil {
		return ErrInvalid
	}
	return stack.CheckCheckpointBlobKey(r.NamespaceID, r.StackID, cp.Update, cp.BlobKey)
}
