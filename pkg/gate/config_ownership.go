package gate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Audit actions of the writes of ownership rules. They name the entry only. The
// authorization action of the route is a different value.
const (
	AuditSetOwnershipRule                = "namespace:set-ownership-rule"
	AuditDeleteOwnershipRule             = "namespace:delete-ownership-rule"
	AuditInstallationSetOwnershipRule    = "installation:set-ownership-rule"
	AuditInstallationDeleteOwnershipRule = "installation:delete-ownership-rule"
)

// OwnershipRules returns the ownership rules stored at scope, ordered by ID. It
// returns none of a wider scope. It returns namespace.ErrNotFound when no
// namespace has the name of scope.
func (s *ConfigService) OwnershipRules(ctx context.Context, scope Scope) ([]OwnershipRule, error) {
	if err := s.requireRead(ctx, scope); err != nil {
		return nil, err
	}

	rules, err := s.store.OwnershipRules().List(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("list the ownership rules: %w", err)
	}

	for i := range rules {
		if rules[i].Approvers, err = s.currentNames(ctx, rules[i].Approvers); err != nil {
			return nil, err
		}
	}

	return rules, nil
}

// OwnershipRule returns the ownership rule id of scope, or ErrNotFound. It
// returns namespace.ErrNotFound when no namespace has the name of scope.
func (s *ConfigService) OwnershipRule(ctx context.Context, scope Scope, id ID) (OwnershipRule, error) {
	if err := s.requireRead(ctx, scope); err != nil {
		return OwnershipRule{}, err
	}

	r, err := s.store.OwnershipRules().Get(ctx, scope, id)
	if err != nil {
		return OwnershipRule{}, fmt.Errorf("read the ownership rule: %w", err)
	}

	r.Approvers, err = s.currentNames(ctx, r.Approvers)
	if err != nil {
		return OwnershipRule{}, err
	}

	return r, nil
}

// PutOwnershipRule checks r, stores it at r.Scope and returns it with its new
// version. prev is the version that r replaces, and 0 for a new rule. It returns
// ErrInvalid for a rule that Validate refuses, for an entry that the engine
// refuses, for a path set that does not resolve and for an ID that a wider or a
// narrower scope of the same chain holds. It returns ErrConflict for a stale
// version and ErrLimit above MaxOwnershipRulesPerScope. It returns
// ErrFreshRequired when the write needs a fresh authentication and the caller has
// none: a new or changed auto entry, a change of an enforced rule, or a write that
// may lower the approval burden.
func (s *ConfigService) PutOwnershipRule(
	ctx context.Context, r OwnershipRule, prev int64, e audit.Entry,
) (OwnershipRule, error) {
	// Defense in depth: prepare refuses the scope too, and the store has no row
	// for it. This check stays, so that a refused scope is the first answer.
	if err := requireScope(r.Scope, useWrite); err != nil {
		return OwnershipRule{}, err
	}

	if err := r.Validate(); err != nil {
		return OwnershipRule{}, err
	}

	reads, err := s.checkEntries(ctx, r)
	if err != nil {
		return OwnershipRule{}, err
	}

	r.Reads = reads

	r.Approvers, err = s.checkApprovers(ctx, OwnersRequirement(r.ID), r.Approvers, r.Count, r.FreshAuth)
	if err != nil {
		return OwnershipRule{}, err
	}

	stored, step, err := s.stepOf(ctx, r, prev)
	if err != nil {
		return OwnershipRule{}, err
	}

	err = s.requireStep(ctx, step)
	if err != nil {
		return OwnershipRule{}, err
	}

	object := r.Scope.Key() + "/ownership-rules/" + string(r.ID)

	fence, entry, err := s.prepare(ctx, r.Scope, e, object, writeSetOwnershipRule)
	if err != nil {
		return OwnershipRule{}, err
	}

	key := "ownership-rule/" + string(r.ID)
	entry.Changes = append(putChanges(key, prev), ownershipChanges(key, stored, r, step.Auto)...)

	r.Version, err = s.storeOwnership(ctx, r, stored, fence, entry)
	if err != nil {
		return OwnershipRule{}, err
	}

	return r, nil
}

// DeleteOwnershipRule removes ref.ID of ref.Scope when its version is
// ref.Version. It returns ErrNotFound for an unknown rule, ErrConflict for
// another version, and ErrFreshRequired for a caller with no fresh
// authentication.
func (s *ConfigService) DeleteOwnershipRule(ctx context.Context, ref ObjectRef, e audit.Entry) error {
	if err := requireScope(ref.Scope, useWrite); err != nil {
		return err
	}

	stored, err := s.storedOwnership(ctx, ref)
	if err != nil {
		return err
	}

	if err := s.requireStep(ctx, ownershipDeleteStep(stored)); err != nil {
		return err
	}

	return s.deleteObject(ctx, ref, e, deleteSpec{
		segment: "ownership-rules", action: writeDeleteOwnershipRule, noun: "ownership rule",
		changes: deleteChanges("ownership-rule/"+string(ref.ID), ref.Version),
		remove: func(fence namespace.Fence, entry audit.Entry) error {
			return s.store.OwnershipRules().Delete(ctx, ref, fence, entry)
		},
	})
}

// storeOwnership stores r over stored, or as a new rule when stored is nil, and
// returns the new version. The store compares the rule stored in the transaction
// of the write, so the step of the write is the step of the rule that it replaces.
func (s *ConfigService) storeOwnership(
	ctx context.Context, r OwnershipRule, stored *OwnershipRule, fence namespace.Fence, e audit.Entry,
) (int64, error) {
	var (
		version int64
		err     error
	)

	if stored == nil {
		version, err = s.store.OwnershipRules().Put(ctx, r, 0, fence, e)
	} else {
		version, err = s.store.OwnershipRules().Replace(ctx, r, *stored, fence, e)
	}

	if err != nil {
		return 0, fmt.Errorf("store the ownership rule: %w", err)
	}

	return version, nil
}

// checkEntries type-checks each entry of r against the fact schema of
// change.planned, and returns the path sets that the entries read. The error
// names the position of the entry.
func (s *ConfigService) checkEntries(ctx context.Context, r OwnershipRule) ([]ID, error) {
	version := SchemaVersion{Subject: string(PointChangePlanned), Major: 1, Minor: 0}

	// Each name costs one more check of the engine, so the limit holds for the
	// rule and not for each entry.
	named := 0
	for _, e := range r.When {
		named += len(namedPathSets(e.If))
	}

	if named > MaxPathSetsPerScope {
		return nil, fmt.Errorf(
			"%w: the entries name path sets %d times, above %d",
			ErrLimit,
			named,
			MaxPathSetsPerScope,
		)
	}

	var reads []ID

	for i, e := range r.When {
		ids, err := s.checkGateReads(ctx, version, Policy{
			ID: PolicyID{Scope: r.Scope, ID: r.ID}, Version: r.Version, Kind: PolicyGate, Point: PointChangePlanned,
			Condition: e.If, Unless: "", Text: "",
		})
		if err != nil {
			return nil, fmt.Errorf("when[%d]: %w", i, err)
		}

		reads = append(reads, ids...)
	}

	slices.Sort(reads)

	return slices.Compact(reads), nil
}

// stepOf returns the rule that the write of r over the version prev replaces, or
// nil for a new rule, and the step of the write.
func (s *ConfigService) stepOf(
	ctx context.Context, r OwnershipRule, prev int64,
) (*OwnershipRule, ownershipStep, error) {
	if prev == 0 {
		return nil, ownershipCreateStep(r), nil
	}

	stored, err := s.storedOwnership(ctx, ObjectRef{Scope: r.Scope, ID: r.ID, Version: prev})
	if err != nil {
		return nil, ownershipStep{}, err
	}

	return &stored, ownershipChangeStep(stored, r), nil
}

// storedOwnership returns the stored rule ref, or ErrConflict for another
// version.
func (s *ConfigService) storedOwnership(ctx context.Context, ref ObjectRef) (OwnershipRule, error) {
	stored, err := s.store.OwnershipRules().Get(ctx, ref.Scope, ref.ID)
	if err != nil {
		return OwnershipRule{}, fmt.Errorf("read the ownership rule: %w", err)
	}

	if stored.Version != ref.Version {
		return OwnershipRule{}, fmt.Errorf("%w: the ownership rule has the version %d", ErrConflict, stored.Version)
	}

	return stored, nil
}

// requireStep returns ErrFreshRequired when step needs a fresh authentication
// and the caller has none.
//
// Defense in depth: the handler of the route asks for the step too. This check
// stays, so that a new caller of the service cannot skip it. It does not rely on
// the handler or on the store.
func (s *ConfigService) requireStep(ctx context.Context, step ownershipStep) error {
	if !step.Needed() {
		return nil
	}

	if s.fresh == nil {
		return ErrFreshRequired
	}

	if err := s.fresh(ctx); err != nil {
		return errors.Join(ErrFreshRequired, err)
	}

	return nil
}

// ownershipChanges returns the audit changes of a write of next over stored,
// which is nil for a new rule: the mode when it changes, and each auto entry that
// the write adds or changes, at the positions auto. The old value of an auto entry
// is the entry that stored holds at the position. A condition keeps its line
// breaks, because a comment ends at one: Validate refuses each other hidden
// character.
func ownershipChanges(key string, stored *OwnershipRule, next OwnershipRule, auto []int) []audit.Change {
	out := make([]audit.Change, 0, len(auto)+1)

	if stored != nil && stored.Mode != next.Mode {
		out = append(out, audit.Change{
			Key: key + ".mode", Old: new(string(stored.Mode)), New: string(next.Mode), Layer: "", TakesEffect: "",
		})
	}

	for _, i := range auto {
		change := audit.Change{
			Key: key + ".when[" + strconv.Itoa(
				i,
			) + "].auto",
			Old:         nil,
			New:         next.When[i].If,
			Layer:       "",
			TakesEffect: "",
		}

		if stored != nil && i < len(stored.When) {
			change.Old = new(string(stored.When[i].Result) + ": " + stored.When[i].If)
		}

		out = append(out, change)
	}

	return out
}
