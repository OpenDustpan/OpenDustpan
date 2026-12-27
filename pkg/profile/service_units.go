package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// SourceError reports a write of a profile whose caller lacks
// unit:read-outputs on a stack or a workspace that a block reads. Path is the
// place in the document. It is empty for a caller with no profile:read, who does not
// get the names of a stored document. It wraps identity.ErrDenied.
type SourceError struct {
	Path string

	err error
}

// Error implements error.
func (e *SourceError) Error() string {
	if e.Path == "" {
		return "a source of the document needs unit:read-outputs: " + namesLeftOut
	}

	return e.err.Error()
}

// Unwrap returns the error of the check.
func (e *SourceError) Unwrap() error { return e.err }

// unitResolver finds the stacks and workspaces that the blocks of a profile
// read.
type unitResolver interface {
	// Unit returns the live unit of ref with its stable ID. It ignores an ID
	// that ref has. ErrUnknownObject for a reference that no live unit has.
	Unit(ctx context.Context, ref identity.Object) (identity.Object, error)
	// StoredUnit returns the unit with the namespace, the tool and the stable
	// ID of stored, under its name of now. It also finds a deleted unit that a
	// restore can bring back. ErrUnknownObject only when no such unit is left.
	StoredUnit(ctx context.Context, stored identity.Object) (identity.Object, error)
}

// WithUnits sets the finder of the stacks and workspaces of the blocks. Unit
// gives the reference of a live one its stable ID. StoredUnit finds a stored
// one by its stable ID, also after a delete that a restore can undo. Each
// returns ErrUnknownObject when there is none. With no finder, or a nil one, a
// write of a profile with such a block fails with ErrProvider.
func WithUnits(r unitResolver) Option {
	return func(o *options) { o.units = r }
}

// unitsJob is the profile that a write changes, for the check of its sources.
type unitsJob struct {
	ns   namespace.Name
	id   ID
	name Name
}

// resolveUnits returns named with the stable ID of each source, in the order
// of the block and the key. The caller needs unit:read-outputs on each one. A
// source that does not exist and a source that the caller cannot see give the
// same error and the same audit entry. Each refusal writes an audit entry.
func (s *Service) resolveUnits(ctx context.Context, a *Actor, job unitsJob, named []UnitRead) ([]UnitRead, error) {
	if len(named) == 0 {
		return nil, nil
	}

	if s.units == nil {
		return nil, s.refuseUnits(ctx, a, job, nil, errNoUnits())
	}

	out := slices.Clone(named)
	slices.SortFunc(out, func(a, b UnitRead) int { return compareUnits(&a, &b) })

	// Many keys can name one source.
	found := map[string]identity.Object{}

	for i := range out {
		u := &out[i]
		ref := u.Unit.String()

		unit, ok := found[ref]
		if !ok {
			var err error
			if unit, err = s.resolveUnit(ctx, a, u.Unit); err != nil {
				return nil, s.refuseUnit(ctx, a, job, u, err)
			}

			found[ref] = unit
		}

		u.Unit = unit
	}

	return out, nil
}

// errNoUnits is the error of a service that cannot find a stack or a workspace.
func errNoUnits() error {
	return fmt.Errorf("%w: this server cannot find the stacks and workspaces of a block of %s",
		ErrProvider, useUnitOutputs)
}

// resolveUnit finds the unit of ref and checks that the caller can read its
// outputs.
func (s *Service) resolveUnit(ctx context.Context, a *Actor, ref identity.Object) (identity.Object, error) {
	unit, err := s.units.Unit(ctx, ref)
	if err != nil {
		return identity.Object{}, fmt.Errorf("find the source: %w", err)
	}

	err = s.requireOutputs(ctx, a, unit)
	if err == nil || !errors.Is(err, identity.ErrDenied) {
		return unit, err
	}

	readErr := s.authz.Authorize(ctx, a.Principal, identity.ActionUnitRead, unit)
	if errors.Is(readErr, identity.ErrDenied) {
		return identity.Object{}, fmt.Errorf("find the source: %w", ErrUnknownObject)
	}

	if readErr != nil {
		return identity.Object{}, fmt.Errorf("authorize %s: %w", identity.ActionUnitRead, readErr)
	}

	return identity.Object{}, err
}

// requireOutputs checks unit:read-outputs of the caller on unit.
func (s *Service) requireOutputs(ctx context.Context, a *Actor, unit identity.Object) error {
	if err := s.authz.Authorize(ctx, a.Principal, identity.ActionUnitReadOutputs, unit); err != nil {
		return fmt.Errorf("authorize %s: %w", identity.ActionUnitReadOutputs, err)
	}

	return nil
}

// checkStoredUnits checks the sources stored of a stored revision, which a
// rollback brings back. The text of the revision names the sources named. The
// caller needs unit:read-outputs on each source, by its stable ID, also on a
// deleted one, because a restore brings it back with its ID. A source that is
// purged passes: nothing can read it again. It returns ErrInvalid when the
// revision does not hold the source that each key of its text names: then
// nobody checked the names in its text. Each refusal writes an audit entry.
func (s *Service) checkStoredUnits(ctx context.Context, a *Actor, job unitsJob, named, stored []UnitRead) error {
	slices.SortFunc(named, func(a, b UnitRead) int { return compareUnits(&a, &b) })

	if !slices.EqualFunc(named, stored, sameSource) {
		return s.refuseUnits(ctx, a, job, nil, fmt.Errorf(
			"%w: the revision does not hold the source of each block of %s: save its text as a new revision",
			ErrInvalid,
			useUnitOutputs,
		))
	}

	if len(stored) == 0 {
		return nil
	}

	if s.units == nil {
		return s.refuseUnits(ctx, a, job, nil, errNoUnits())
	}

	checked := map[string]bool{}

	for i := range stored {
		u := &stored[i]
		if checked[u.Unit.UnitID()] {
			continue
		}

		checked[u.Unit.UnitID()] = true

		unit, err := s.units.StoredUnit(ctx, u.Unit)
		if errors.Is(err, ErrUnknownObject) {
			continue
		}

		if err == nil {
			err = s.requireOutputs(ctx, a, unit)
		}

		if err != nil {
			return s.hideNames(ctx, a, job.ns, job.id, s.refuseUnit(ctx, a, job, u, err))
		}
	}

	return nil
}

// sameSource reports whether u is the source that the text names as named. The
// name of u is that of the save.
func sameSource(named, u UnitRead) bool {
	return compareUnits(&named, &u) == 0 && named.Unit.String() == u.Unit.String()
}

// refuseUnit writes the audit entry of a write that the check of the source u
// refused, and returns err with the path of u.
func (s *Service) refuseUnit(ctx context.Context, a *Actor, job unitsJob, u *UnitRead, err error) error {
	path := strings.Join([]string{topProviders, blockName(u.Block), blockWith, withUnits, u.Key}, ".")
	err = fmt.Errorf("%s: %s: %w", path, ident.Echo(u.Unit.String()), err)

	if errors.Is(err, identity.ErrDenied) {
		err = &SourceError{Path: path, err: err}
	}

	return s.refuseUnits(ctx, a, job, u, err)
}

// refuseUnits writes the audit entry of a write that a check of the sources
// refused, and returns err. The entry names the source u as the profile names
// it, or no source for a nil u, and never an output. If the entry cannot be
// written, the error is that of the write of the entry. It holds err as text
// only, so the fault never answers as a refusal.
func (s *Service) refuseUnits(ctx context.Context, a *Actor, job unitsJob, u *UnitRead, err error) error {
	fence, fenceErr := s.fence(ctx, job.ns)
	if fenceErr != nil {
		return fmt.Errorf("record refused write of %s (%s): %w", job.name, err.Error(), fenceErr)
	}

	e := s.entry(a, record{
		ns: job.ns, action: identity.ActionUnitReadOutputs, id: job.id, name: job.name, rev: 0,
		kind: audit.KindChange, reason: "",
	})
	if u != nil {
		e.Changes = append(e.Changes, audit.Change{
			Key: "source", Old: nil, New: u.Unit.String(), Layer: "", TakesEffect: "",
		})
	}

	e.Outcome = audit.OutcomeFailure
	if errors.Is(err, identity.ErrDenied) || errors.Is(err, ErrUnknownObject) {
		e.Outcome = audit.OutcomeDenied
	}

	if _, appendErr := s.audit.Append(ctx, fence, e); appendErr != nil {
		return fmt.Errorf("record refused write of %s (%s): %w", job.name, err.Error(), appendErr)
	}

	return err
}
