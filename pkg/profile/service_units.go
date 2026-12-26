package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// unitResolver finds the stacks and workspaces that the blocks of a profile
// read. It finds live ones only.
type unitResolver interface {
	// Unit returns the reference ref with its stable ID. It ignores an ID
	// that ref has. ErrUnknownObject for a reference that no unit has.
	Unit(ctx context.Context, ref identity.Object) (identity.Object, error)
	// UnitByID returns the unit of ns with the stable ID id, under its name of
	// now. ErrUnknownObject for an ID that no unit has and for the ID of a
	// unit of another namespace.
	UnitByID(ctx context.Context, ns namespace.Name, id string) (identity.Object, error)
}

// WithUnits sets the finder of the stacks and workspaces of the blocks. It
// finds live ones only. Unit gives a reference its stable ID, and UnitByID
// finds a stable ID in one namespace. Each returns ErrUnknownObject when there
// is none. With no finder, or a nil one, a write of a profile with such a
// block fails with ErrProvider.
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
		return nil, errNoUnits()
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

// checkStoredUnits checks the sources of the stored revision old, which a
// rollback brings back. The caller needs unit:read-outputs on each source that
// exists, by its stable ID. A source that is gone passes, because there is
// nothing to read. It returns ErrInvalid when the revision does not hold one
// source for each key of its blocks: then nobody checked the names in its text.
func (s *Service) checkStoredUnits(ctx context.Context, a *Actor, job unitsJob, old base) error {
	if !slices.EqualFunc(old.doc.unitKeys(), old.units, func(k, u UnitRead) bool { return compareUnits(&k, &u) == 0 }) {
		return fmt.Errorf(
			"%w: the revision does not hold the source of each block of %s: save its text as a new revision",
			ErrInvalid,
			useUnitOutputs,
		)
	}

	if len(old.units) == 0 {
		return nil
	}

	if s.units == nil {
		return errNoUnits()
	}

	checked := map[string]bool{}

	for i := range old.units {
		u := &old.units[i]
		if checked[u.Unit.UnitID()] {
			continue
		}

		checked[u.Unit.UnitID()] = true

		unit, err := s.units.UnitByID(ctx, job.ns, u.Unit.UnitID())
		if errors.Is(err, ErrUnknownObject) {
			continue
		}

		if err == nil {
			err = s.requireOutputs(ctx, a, unit)
		}

		if err != nil {
			return s.refuseUnit(ctx, a, job, u, err)
		}
	}

	return nil
}

// refuseUnit writes the audit entry of a write that the check of the source u
// refused, and returns err with the path of u. The entry names the source as
// the profile names it, and never an output. If the entry cannot be written,
// the answer holds both errors.
func (s *Service) refuseUnit(ctx context.Context, a *Actor, job unitsJob, u *UnitRead, err error) error {
	err = fmt.Errorf("%s.%s.%s.%s.%s: %s: %w", topProviders, blockName(u.Block), blockWith, withUnits, u.Key,
		ident.Echo(u.Unit.String()), err)

	fence, fenceErr := s.fence(ctx, job.ns)
	if fenceErr != nil {
		return errors.Join(err, fenceErr)
	}

	e := s.entry(a, record{
		ns: job.ns, action: identity.ActionUnitReadOutputs, id: job.id, name: job.name, rev: 0,
		kind: audit.KindChange, reason: "",
	})
	e.Changes = append(e.Changes, audit.Change{
		Key: "source", Old: nil, New: u.Unit.String(), Layer: "", TakesEffect: "",
	})

	e.Outcome = audit.OutcomeFailure
	if errors.Is(err, identity.ErrDenied) || errors.Is(err, ErrUnknownObject) {
		e.Outcome = audit.OutcomeDenied
	}

	if _, appendErr := s.audit.Append(ctx, fence, e); appendErr != nil {
		return errors.Join(err, fmt.Errorf("record refused write of %s: %w", job.name, appendErr))
	}

	return err
}
