package changeholdsvc

import (
	"context"
	"sync/atomic"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// PublishHeldJournal binds one authorized transaction snapshot to the
// scoped writer. Only the short-lived service gets the commit callback.
// The caller keeps the snapshot private until this call returns.
func PublishHeldJournal(
	ctx context.Context,
	cfg *stack.UpdatesConfig,
	r *changehold.StackReplay,
	commit func(context.Context, *changehold.StagedReplay) ([]blob.Key, error),
) error {
	if cfg == nil || cfg.Checkpoints == nil || commit == nil {
		return ErrMissingDependency
	}
	if err := r.Validate(); err != nil {
		return err
	}
	c := *cfg
	c.Checkpoints = &heldJournal{
		CheckpointStore: c.Checkpoints,
		inputs:          r,
		commit:          commit,
		issued:          atomic.Bool{},
		used:            atomic.Bool{},
	}
	service, err := stack.NewUpdates(c)
	if err != nil {
		return err
	}
	return service.FenceHeldUnit(ctx, r.Writer.Ref, r.StackID)
}

type heldJournal struct {
	stack.CheckpointStore

	inputs       *changehold.StackReplay
	commit       func(context.Context, *changehold.StagedReplay) ([]blob.Key, error)
	issued, used atomic.Bool
}

func (h *heldJournal) AuthorizeHeldJournal(
	_ context.Context,
	ref stack.Ref,
	id stack.ID,
	receive func(namespace.ID, namespace.Fence, stack.Update, *stack.Checkpoint, []stack.JournalBatchRef) error,
) error {
	r := h.inputs
	if h.issued.Swap(true) || r.Writer.Ref != ref || r.StackID != id {
		return identity.ErrDenied
	}
	return receive(r.NamespaceID, r.Fence, r.Writer, r.Base, r.Batches)
}

func (h *heldJournal) PublishHeldJournal(
	ctx context.Context,
	cp stack.Checkpoint,
	fence namespace.Fence,
) ([]blob.Key, error) {
	if !h.issued.Load() || h.used.Swap(true) {
		return nil, identity.ErrDenied
	}
	staged, err := changehold.StageReplay(h.inputs, &cp, fence)
	if err != nil {
		return nil, err
	}
	return h.commit(ctx, staged)
}
