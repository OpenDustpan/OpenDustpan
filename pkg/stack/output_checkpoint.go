package stack

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/outputshare"
)

// CompletedCheckpoint pins an output read to one saved version.
type CompletedCheckpoint struct {
	checkpoint Checkpoint
	stateID    string
	running    bool
}

// NewCompletedCheckpoint binds the stored checkpoint to its finished update.
func NewCompletedCheckpoint(cp *Checkpoint, u *Update, running bool) (CompletedCheckpoint, error) {
	if cp == nil || u == nil || u.Status != StatusSucceeded || u.EndedAt.IsZero() || !u.Mutates() {
		return CompletedCheckpoint{}, ErrNoState
	}
	if cp.StackID == "" || cp.Update == "" || cp.Update != u.ID || cp.Ref != u.Ref || u.Version <= 0 {
		return CompletedCheckpoint{}, ErrNoState
	}

	return CompletedCheckpoint{checkpoint: *cp, stateID: StateID(cp.StackID, u.Version), running: running}, nil
}

// StateID names the stack and version of the saved outputs.
func (cp *CompletedCheckpoint) StateID() string { return cp.stateID }

// UpdateRunning reports whether an update was active when the server checked the stack.
func (cp *CompletedCheckpoint) UpdateRunning() bool { return cp.running }

// Outputs returns only the root outputs with secret values removed.
func (cp *CompletedCheckpoint) Outputs(ctx context.Context) ([]outputshare.Output, error) {
	if cp.stateID == "" {
		return nil, ErrNoState
	}
	return rootOutputs(ctx, cp.checkpoint.Deployment)
}

// OutputRow identifies the saved state visible to an output reader.
type OutputRow struct {
	StackID ID
	Version int64
	Running bool
}

// OutputCheckpoint reads one completed checkpoint without replaying the journal.
func (s *Updates) OutputCheckpoint(ctx context.Context, ref Ref) (CompletedCheckpoint, error) {
	row, err := s.checkpoints.LatestOutputCheckpoint(ctx, ref)
	if err != nil {
		return CompletedCheckpoint{}, fmt.Errorf("read output version: %w", err)
	}
	cp, u, err := s.outputMetadata(ctx, ref, row)
	if err != nil {
		return CompletedCheckpoint{}, err
	}
	return s.completedOutput(ctx, &cp, &u, row.Running)
}

func (s *Updates) completedOutput(
	ctx context.Context,
	cp *Checkpoint,
	u *Update,
	running bool,
) (CompletedCheckpoint, error) {
	selected, err := NewCompletedCheckpoint(cp, u, running)
	if err != nil {
		return CompletedCheckpoint{}, err
	}

	selected.checkpoint, err = s.resolveOutput(ctx, cp)
	if err != nil {
		return CompletedCheckpoint{}, err
	}
	return selected, nil
}

func (s *Updates) outputMetadata(ctx context.Context, ref Ref, row OutputRow) (Checkpoint, Update, error) {
	cp, err := s.checkpoints.CheckpointByVersion(ctx, ref, row.Version)
	if err != nil {
		return Checkpoint{}, Update{}, fmt.Errorf("read output checkpoint: %w", err)
	}
	if cp.StackID == "" || cp.StackID != row.StackID || cp.Ref != ref || cp.Update == "" {
		return Checkpoint{}, Update{}, ErrNoState
	}

	u, err := s.Get(ctx, ref, cp.Update)
	if err != nil {
		return Checkpoint{}, Update{}, err
	}
	if u.Version != row.Version || u.Ref != ref || u.ID != cp.Update || !u.Mutates() {
		return Checkpoint{}, Update{}, ErrNoState
	}

	return cp, u, nil
}

func (s *Updates) resolveOutput(ctx context.Context, cp *Checkpoint) (Checkpoint, error) {
	bl, err := s.blobs.scope(cp.NamespaceID, cp.StackID)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("read output checkpoint: %w", err)
	}

	resolved, err := s.resolveCheckpoint(ctx, bl, *cp)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("load output checkpoint: %w", err)
	}

	return innerDeployment(resolved), nil
}
