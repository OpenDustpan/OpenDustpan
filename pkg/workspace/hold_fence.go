package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// HoldRelease names the visible unit, the person and the exact jobs they
// intend to release. By supplies only transport and origin facts. None of
// these fields is proof of authority.
type HoldRelease struct {
	Unit      identity.Object
	Fence     namespace.Fence
	Principal identity.Principal
	By        audit.Entry
	Jobs      []string
	Reason    string
}

// A holdCommit belongs to one authorized request. The transaction verifies
// the revision and lock acquisition in before. Only a held job's own lock
// can change after. The candidate row is still pending. When expect is
// empty, the transaction must confirm under lock that there is still no
// current state. Then candidate is zero and before and after are identical.
// An empty candidate with a nonempty expect requires a client-encrypted
// parent. The transaction must verify both forced-write switches and append
// the override audit as well as the release audit. In either case it derives
// any lock release at database time.
type holdCommit func(ctx context.Context, before, after Workspace, candidate StateVersion, expect StateVersionID) (refused bool, err error)

// holdReleaseStore is an optional extension of StateStore. Authorization
// must bind an independently authenticated person to this exact request,
// enforce read and forced-write access and validate the job set and reason.
// The transaction checks the target, namespace fence, revision, current
// state, lock, open holds, live jobs and competing claims again. It publishes
// the fence, releases the holds and appends the success audit atomically.
// Only a definite rollback can return refused.
type holdReleaseStore interface {
	AuthorizeHoldRelease(ctx context.Context, in *HoldRelease) (func(
		ctx context.Context, before, after Workspace, candidate StateVersion, expect StateVersionID,
	) (refused bool, err error), error)
}

// FenceHeldUnit stages a new lineage for readable state. For client-encrypted
// state it requires both forced-write switches and an audited override.
// With no current state, it still requires the atomic release transaction.
// It requires a StateStore whose AuthorizeHoldRelease authenticates
// the request and returns its atomic transaction. An ordinary state store
// returns ErrMissingDependency. There is no fallback to force unlock.
func (s *Service) FenceHeldUnit(ctx context.Context, input *HoldRelease) error {
	store, ok := s.states.(holdReleaseStore)
	if !ok {
		return fmt.Errorf("%w: held workspace release", ErrMissingDependency)
	}
	if input == nil {
		return ErrInvalidState
	}
	in := input.snapshot()
	if err := in.validate(ctx); err != nil {
		return err
	}
	commit, err := store.AuthorizeHoldRelease(ctx, in.snapshot())
	if err != nil {
		return fmt.Errorf("authorize held workspace release: %w", err)
	}
	if commit == nil {
		return fmt.Errorf("%w: held workspace transaction", ErrMissingDependency)
	}

	w, err := s.heldWorkspace(ctx, in)
	if err != nil {
		return err
	}

	return s.commitHeldWorkspace(ctx, w, in, commit)
}

func (s *Service) commitHeldWorkspace(ctx context.Context, w Workspace, in *HoldRelease, commit holdCommit) error {
	cur, err := s.states.CurrentStateVersion(ctx, w.ID)
	switch {
	case errors.Is(err, ErrNoState):
		return commitWithoutCandidate(ctx, w, "", commit)
	case err != nil:
		return fmt.Errorf("held workspace current state: %w", err)
	case cur.ID == "" || cur.Workspace != w.ID || cur.Status != StatusFinalized:
		return fmt.Errorf("%w: invalid current state", ErrInvalidState)
	case cur.ClientEncrypted == ClientEncryptedYes:
		ns, readErr := s.writable(ctx, w.Ref.Namespace)
		if readErr != nil {
			return readErr
		}
		if ns.Fence() != in.Fence {
			return namespace.ErrFenced
		}
		if !ns.Overrides.Forced || !w.Overrides.Forced {
			return ErrClientEncrypted
		}
		return commitWithoutCandidate(ctx, w, cur.ID, commit)
	default:
		return s.commitFence(ctx, w, cur, in.plan(commit))
	}
}

func commitWithoutCandidate(ctx context.Context, w Workspace, expect StateVersionID, commit holdCommit) error {
	var empty StateVersion
	refused, err := commit(ctx, w, w, empty, expect)
	if refused && err == nil {
		return fmt.Errorf("%w: held workspace transaction refused without an error", ErrInvalidState)
	}

	return err
}

func (in *HoldRelease) snapshot() *HoldRelease {
	out := *in
	out.Jobs = slices.Clone(in.Jobs)
	var by audit.Entry
	by.SourceIP, by.UserAgent, by.RequestID, by.Channel = in.By.SourceIP, in.By.UserAgent, in.By.RequestID, in.By.Channel
	if in.By.Origin != nil {
		origin := *in.By.Origin
		by.Origin = &origin
	}
	out.By = by

	return &out
}

func (in *HoldRelease) validate(ctx context.Context) error {
	p := in.Principal
	if JobFrom(ctx) != "" || p.Subject == "" || p.Kind != identity.KindPerson || p.ClaimsJob() {
		return identity.ErrDenied
	}
	if !in.Unit.IsUnit() || in.Unit.Tool() != InventoryTool || in.Unit.UnitID() == "" {
		return ErrNotFound
	}
	if in.Unit.Namespace() != in.Fence.Namespace {
		return namespace.ErrFenced
	}
	if len(in.Jobs) == 0 || strings.TrimSpace(in.Reason) == "" {
		return ErrInvalidState
	}
	if err := audit.ValidateReason(in.Reason); err != nil {
		return fmt.Errorf("held workspace reason: %w", err)
	}

	return nil
}

func (s *Service) heldWorkspace(ctx context.Context, in *HoldRelease) (Workspace, error) {
	current, err := s.fence(ctx, in.Fence.Namespace)
	if err != nil {
		return Workspace{}, err
	}
	if current != in.Fence {
		return Workspace{}, namespace.ErrFenced
	}
	w, err := s.GetByID(ctx, ID(in.Unit.UnitID()))
	if err != nil {
		return Workspace{}, err
	}
	if w.ID.String() != in.Unit.UnitID() || w.Ref.Namespace != in.Unit.Namespace() ||
		w.Ref.Name.String() != in.Unit.UnitName() {
		return Workspace{}, ErrNotFound
	}
	if w.Lock.Locked() && !slices.ContainsFunc(in.Jobs, func(id string) bool {
		return id != "" && w.Lock.TakenBy("", id)
	}) {
		return Workspace{}, lockRefused(w.Lock, ErrLockedByOther)
	}

	return w, nil
}

func (in *HoldRelease) plan(publish holdCommit) fencePlan {
	by := in.Principal.Subject
	commit := func(ctx context.Context, w Workspace, sv StateVersion, expect StateVersionID, guard namespace.Fence) (bool, error) {
		if guard != in.Fence {
			return true, namespace.ErrFenced
		}
		after := w
		if w.Lock.Locked() {
			after = w.released(sv.FinalizedAt, by, ReleaseForced)
		}

		return publish(ctx, w, after, sv, expect)
	}

	return fencePlan{by: by, fence: in.Fence, commit: commit}
}
