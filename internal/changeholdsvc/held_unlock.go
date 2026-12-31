package changeholdsvc

import (
	"context"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// HeldUnlock binds a reasoned force-unlock to a visible target and the
// lock preconditions of the request. It cannot change a lock or hold.
type HeldUnlock struct {
	in     changehold.Release
	expect workspace.Lock
}

// AuthorizeHeldUnlock runs after TFE authorization and state admission,
// before taking database locks. Jobs may be absent only for removing an
// unrelated lock. Do not populate them from the server's current rows.
func (g ReleaseGuard) AuthorizeHeldUnlock(
	ctx context.Context,
	input *changehold.Release,
	expect workspace.Lock,
) (*HeldUnlock, error) {
	if input == nil {
		return nil, changehold.ErrInvalidRelease
	}
	in := *input
	in.Request.Jobs = slices.Clone(in.Request.Jobs)
	if err := g.checkActor(ctx, &in); err != nil {
		return nil, err
	}
	if workspace.JobFrom(ctx) != "" {
		return nil, g.deny(ctx, &in, "a job cannot force an unlock", identity.ErrDenied)
	}
	if strings.TrimSpace(in.Request.Reason) == "" || audit.ValidateReason(in.Request.Reason) != nil ||
		(in.Request.Jobs != nil && checkRequest(in.Request) != nil) || (expect.ID == "" && expect.Holder != "") {
		return nil, g.deny(ctx, &in, "invalid held workspace unlock request", changehold.ErrInvalidRelease)
	}

	return &HeldUnlock{in: in, expect: expect}, nil
}

// UnlockTx reads the same locked workspace that supplied the holds.
type UnlockTx interface {
	Workspace(ctx context.Context) (workspace.Workspace, error)
	CheckHoldReleaseClaims(ctx context.Context) error
}

// Decide uses fresh rows and database time under the namespace and
// workspace locks. The transaction must recheck the staged revision and
// acquisition, perform the selected action and audit it before commit.
// On error, roll back and record any denial outside the transaction.
func (p *HeldUnlock) Decide(
	ctx context.Context,
	tx UnlockTx,
	fence namespace.Fence,
	rows []changehold.Row,
	now time.Time,
) (changehold.UnlockAction, error) {
	if p == nil || p.in.Principal.Subject == "" || tx == nil {
		return changehold.NoUnlock, ErrMissingDependency
	}
	if p.in.Fence != fence {
		return changehold.NoUnlock, namespace.ErrFenced
	}
	w, err := tx.Workspace(ctx)
	if err != nil {
		return changehold.NoUnlock, err
	}
	if targetErr := p.checkTarget(&w); targetErr != nil {
		return changehold.NoUnlock, targetErr
	}
	action, err := p.in.Request.CheckHeldUnlock(&w, rows, now)
	if err != nil {
		return changehold.NoUnlock, err
	}
	if claimErr := tx.CheckHoldReleaseClaims(ctx); claimErr != nil {
		return changehold.NoUnlock, claimErr
	}

	return action, nil
}

func (p *HeldUnlock) checkTarget(w *workspace.Workspace) error {
	unit := p.in.Unit
	if unit.Tool() != workspace.InventoryTool || unit.UnitID() != w.ID.String() ||
		unit.Namespace() != w.Ref.Namespace || unit.UnitName() != w.Ref.Name.String() {
		return workspace.ErrNotFound
	}
	if p.expect.ID != "" && (p.expect.ID != w.Lock.ID || (p.expect.Holder != "" && p.expect.Holder != w.Lock.Holder)) {
		return workspace.ErrLockMismatch
	}

	return nil
}
