package outputsharesvc

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// checkpointSource selects the version and running flag together. Only the
// reader supplies a pinned ID, never a request parameter.
type checkpointSource interface {
	LatestOutput(ctx context.Context, unit identity.Object) (outputshare.State, bool, error)
	PinnedOutputs(ctx context.Context, unit identity.Object, stateID string) ([]outputshare.Output, error)
}

// selection lives for one read. Repeated state checks see the same version
// while grants and rule membership are read from their live stores.
type selection struct {
	source   checkpointSource
	unit     identity.Object
	state    outputshare.State
	err      error
	selected bool
	running  bool
}

func (s *selection) Latest(ctx context.Context, u identity.Object) (outputshare.State, error) {
	if u != s.unit {
		return outputshare.State{}, outputshare.ErrUnknownProducer
	}
	if !s.selected {
		s.state, s.running, s.err = s.source.LatestOutput(ctx, u)
		s.selected = true
	}
	return s.state, s.err
}

func (r *Reader) readCheckpoint(
	ctx context.Context,
	p identity.Principal,
	u identity.Object,
	source checkpointSource,
	c *Checker,
) (Result, error) {
	var selected selection
	selected.unit, selected.source = u, source
	scoped := *c
	scoped.states = &selected
	reader := *r
	reader.checker, reader.states = &scoped, &selected
	if isJob(p) {
		result, err := reader.readForJob(ctx, p, u, source.PinnedOutputs)
		if err != nil {
			return Result{}, selected.noState(err)
		}
		result.UpdateRunning = selected.running
		return result, nil
	}
	id, err := reader.latest(ctx, p, u)
	if err != nil {
		return Result{}, selected.noState(err)
	}
	values, err := source.PinnedOutputs(ctx, u, id)
	if err != nil {
		return Result{}, fmt.Errorf("read saved outputs: %w", err)
	}
	return maskedResult(id, values, selected.running), nil
}

// noState returns ErrNoState for a denial that says only that the unit has no
// state. Each other error passes through.
func (s *selection) noState(err error) error {
	var denied *outputshare.DeniedError
	if s.absent() && errors.As(err, &denied) && !denied.IsHidden() && denied.Check == outputshare.CheckProducer {
		return ErrNoState
	}
	return err
}

func (s *selection) absent() bool { return s.selected && s.err == nil && s.state.ID == "" }
