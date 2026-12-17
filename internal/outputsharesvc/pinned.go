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
	id, err := reader.latest(ctx, p, u, beforeLoad)
	if err != nil {
		var denied *outputshare.DeniedError
		if selected.absent() && errors.As(err, &denied) && !denied.IsHidden() &&
			denied.Check == outputshare.CheckProducer {
			return Result{}, ErrNoState
		}
		return Result{}, err
	}
	values, err := source.PinnedOutputs(ctx, u, id)
	if err != nil {
		return Result{}, fmt.Errorf("read saved outputs: %w", err)
	}
	if p.JobTokenID() != "" {
		if _, checkErr := reader.latest(ctx, p, u, finalRead); checkErr != nil {
			return Result{}, checkErr
		}
	}
	return maskedResult(id, values, selected.running), nil
}

func (s *selection) absent() bool { return s.selected && s.err == nil && s.state.ID == "" }
