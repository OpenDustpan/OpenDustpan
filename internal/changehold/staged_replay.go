package changehold

import (
	"crypto/sha256"
	"slices"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// StagedReplay freezes the SQL inputs and the metadata of a scoped write.
// It does not retain the deployment bytes or give the store blob access.
type StagedReplay struct {
	inputs     StackReplay
	checkpoint stack.Checkpoint
	size       int64
}

// StageReplay is for the trusted publisher callback after the scoped writer
// stores the blob. SQL cannot prove that a blob was put or replay it from a
// client-supplied checkpoint. Never construct this from a release request.
func StageReplay(r *StackReplay, cp *stack.Checkpoint, fence namespace.Fence) (*StagedReplay, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if fence != r.Fence {
		return nil, namespace.ErrFenced
	}
	if cp == nil || cp.Update != r.Writer.ID || cp.Ref != r.Writer.Ref || cp.Origin != r.Writer.Origin() ||
		cp.Lease.IsZero() || cp.Lease != r.Writer.Lease.Digest {
		return nil, ErrInvalid
	}
	if err := r.checkAttempt(cp); err != nil {
		return nil, err
	}
	in := *r
	in.Batches = slices.Clone(r.Batches)
	if r.Base != nil {
		base := *r.Base
		base.Features = slices.Clone(base.Features)
		base.Deployment = nil
		in.Base = &base
	}
	row := *cp
	row.Deployment = nil
	row.Features = slices.Clone(cp.Features)
	return &StagedReplay{inputs: in, checkpoint: row, size: int64(len(cp.Deployment))}, nil
}

func (r *StackReplay) checkAttempt(cp *stack.Checkpoint) error {
	if cp.StackID != "" && cp.StackID != r.StackID || cp.NamespaceID != "" && cp.NamespaceID != r.NamespaceID {
		return ErrInvalid
	}
	if !hasAttemptMetadata(cp) {
		return ErrInvalid
	}
	if cp.Invalid || cp.Sequence != 0 || cp.SchemaVersion < 1 || len(cp.Deployment) == 0 ||
		sha256.Sum256(cp.Deployment) != cp.Digest {
		return stack.ErrCheckpointMismatch
	}
	return stack.CheckCheckpointBlobKey(r.NamespaceID, r.StackID, cp.Update, cp.BlobKey)
}

// Checkpoint returns only the row metadata and uncompressed size after
// verifying the inputs again under the writer lock.
func (s *StagedReplay) Checkpoint(current *StackReplay) (stack.Checkpoint, int64, error) {
	if s == nil || s.size <= 0 {
		return stack.Checkpoint{}, 0, ErrInvalid
	}
	if err := s.inputs.Check(current); err != nil {
		return stack.Checkpoint{}, 0, err
	}
	cp := s.checkpoint
	cp.Features = slices.Clone(cp.Features)
	return cp, s.size, nil
}

func hasAttemptMetadata(cp *stack.Checkpoint) bool {
	return !cp.AttemptStartedAt.IsZero() && !cp.SavedAt.IsZero() && cp.BlobSize > 0 &&
		cp.BlobMD5 != ([len(cp.BlobMD5)]byte{})
}
