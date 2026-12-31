// Package jobgate is the adapter that turns the approval defaults of a unit
// into the approval gates of a job. It implements job.Decider.
//
// The adapter reads the approval default of the namespace, of the collection
// and of the unit of a job, and gives the phases that change a gate. With no
// default set, a job needs no approval. Each requirement gives one gate
// with a count and optional groups, users and unit owners. If a job gate cannot enforce
// a requirement, the start fails.
package jobgate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// Snapshotter reads the configuration of a chain of scopes in one
// transaction. gate.Store implements it.
type Snapshotter interface {
	// Snapshot returns each kind of object and each setting of each scope of
	// scopes. It returns gate.ErrInvalid for a zero scope.
	Snapshot(ctx context.Context, scopes []gate.Scope) (gate.Config, error)
}

// Config holds the ports of a Decider.
type Config struct {
	Config  Snapshotter
	Members gate.Membership
}

// Decider is a job.Decider. It allows every start, and adds the approval gate
// of the approval defaults to each phase that changes.
type Decider struct {
	config  Snapshotter
	members gate.Membership
}

var _ job.Decider = (*Decider)(nil)

// New returns a Decider. It returns gate.ErrInvalid when a port is nil.
func New(cfg Config) (*Decider, error) {
	if cfg.Config == nil || cfg.Members == nil {
		return nil, fmt.Errorf("%w: the job gate decider needs a configuration source and a membership source",
			gate.ErrInvalid)
	}

	return &Decider{config: cfg.Config, members: cfg.Members}, nil
}

// PolicyVersion is the PolicyVersion of a decision that comes from the
// approval defaults. The audit entry of the start holds it.
const PolicyVersion = "approval-defaults"

// Decide returns the decision for in. The start is allowed. A phase that
// changes gets the gate of the approval defaults of the namespace, the
// collection and the unit of the job. A plan phase gets none.
//
// It returns an error, and so the start fails, when a requirement needs more
// than this version enforces: a fresh authentication window of 0,
// groups or users with no IDs, or an unless body. The number of
// requirements has no check here: a unit has one default for each of the
// namespace, the collection and the unit, so the defaults give at most three
// requirements, and the job service refuses a phase with more gates than
// job.MaxApprovalGates.
// The error wraps gate.ErrUnavailable. It also returns the errors of the
// store.
//
//nolint:gocritic // The signature is fixed by job.Decider, which takes the input by value.
func (d *Decider) Decide(ctx context.Context, in job.DecisionInput) (job.Decision, error) {
	return d.evaluateSpec(ctx, &in.Spec, d.config)
}

// Recheck refuses an incomplete or foreign snapshot instead of treating
// it as an empty set of defaults.
func (d *Decider) Recheck(ctx context.Context, j *job.Job) (job.Decision, error) {
	if j == nil || j.Spec.Unit.UnitID() == "" {
		return job.Decision{}, gate.ErrInvalid
	}
	return d.evaluateSpec(ctx, &j.Spec, checkedSnapshot{source: d.config})
}

func (d *Decider) evaluateSpec(ctx context.Context, spec *job.Spec, source Snapshotter) (job.Decision, error) {
	unit := spec.Unit
	if !unit.IsUnit() {
		return job.Decision{}, fmt.Errorf("%w: %q is not a unit", gate.ErrInvalid, unit.String())
	}

	kinds, err := job.PhasesFor(spec.Executor, spec.Operation, spec.Purpose)
	if err != nil {
		return job.Decision{}, fmt.Errorf("phases of the job: %w", err)
	}

	if !slices.ContainsFunc(kinds, job.PhaseKind.Changes) {
		return allow(nil), nil
	}

	unitGates, err := d.gatesOfUnit(ctx, unit, source)
	if err != nil {
		return job.Decision{}, fmt.Errorf("approval defaults of %s: %w", unit.String(), err)
	}

	if len(unitGates) == 0 {
		return allow(nil), nil
	}

	gates := make(map[job.PhaseKind][]job.Gate)

	for i, k := range kinds {
		if !k.Changes() {
			continue
		}

		phaseGates := job.CloneGates(unitGates)
		for j := range phaseGates {
			// A gate binds its approvals to the plan of the phase before.
			phaseGates[j].BindPlan = i > 0 && kinds[i-1] == job.PhasePlan
		}

		gates[k] = phaseGates
	}

	return allow(gates), nil
}

// gatesOfUnit reads the approval defaults of the scopes of unit and returns
// their gates, one for each requirement, or none when no default is set.
func (d *Decider) gatesOfUnit(ctx context.Context, unit identity.Object, source Snapshotter) ([]job.Gate, error) {
	col, err := d.members.Collection(ctx, unit)
	if err != nil && !errors.Is(err, gate.ErrNotFound) {
		return nil, fmt.Errorf("collection: %w", err)
	}

	chain, err := gate.UnitChain(unit, col)
	if err != nil {
		return nil, fmt.Errorf("scopes: %w", err)
	}

	snapshot, err := source.Snapshot(ctx, chain)
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}

	reqs, err := gate.DefaultRequirements(inChain(snapshot.ApprovalDefaults, chain))
	if err != nil || len(reqs) == 0 {
		return nil, err
	}

	return gatesOf(reqs, chain)
}

func allow(gates map[job.PhaseKind][]job.Gate) job.Decision {
	return job.Decision{Allow: true, Reason: "", Gates: gates, PolicyVersion: PolicyVersion}
}

// inChain returns the defaults whose scope is in chain.
//
// Defense in depth: the store returns only the scopes it was asked for. This
// filter stays so that a source that returns more cannot add the requirement
// of another namespace to this unit.
func inChain(defaults []gate.ApprovalDefault, chain []gate.Scope) []gate.ApprovalDefault {
	out := make([]gate.ApprovalDefault, 0, len(defaults))

	for i := range defaults {
		if slices.ContainsFunc(chain, func(s gate.Scope) bool { return s.Key() == defaults[i].Scope.Key() }) {
			out = append(out, defaults[i])
		}
	}

	return out
}

// gatesOf returns one gate per requirement. Decide copies the approver
// lists for each phase before it returns the gates.
func gatesOf(reqs []gate.Requirement, chain []gate.Scope) ([]job.Gate, error) {
	out := make([]job.Gate, 0, len(reqs))

	for i := range reqs {
		r := &reqs[i]

		switch {
		// Defense in depth: the approval default check and the job service
		// refuse incomplete user IDs too. This check stays so that a stored
		// default from another build cannot make a gate without IDs.
		case len(r.Approvers.UserIDs) != len(r.Approvers.Users) || slices.Contains(r.Approvers.UserIDs, ""):
			return nil, fmt.Errorf("%w: the requirement %s has incomplete user IDs. Save the approval default again",
				gate.ErrUnavailable, r.Name)
		// Defense in depth: Approvers.Validate refuses an empty ID too. This
		// check stays so that a stored default from another build cannot name a
		// principal that has no ID.
		case slices.Contains(r.Approvers.MachineIDs, ""):
			return nil, fmt.Errorf("%w: the requirement %s has an empty machine ID. Save the approval default again",
				gate.ErrUnavailable, r.Name)
		// A window of 0 asks for a step that is used once. No approval can
		// prove that, so the job would wait until it expires.
		case r.FreshAuth.Set && r.FreshAuth.Seconds == 0:
			return nil, fmt.Errorf("%w: the requirement %s asks for a new sign-in at each approval, and a job "+
				"approval does not enforce it; set freshAuthSeconds to 60 to 900", gate.ErrUnavailable, r.Name)
		}

		if len(r.Approvers.GroupIDs) != len(r.Approvers.Groups) {
			return nil, fmt.Errorf("%w: the requirement %s names groups that were saved without group IDs, "+
				"and a job enforces groups by ID; save the rule again", gate.ErrUnavailable, r.Name)
		}

		scope, err := ownerScope(r, chain)
		if err != nil {
			return nil, err
		}

		out = append(out, job.Gate{
			Type:       job.GateApproval,
			Name:       string(r.Name),
			Approvals:  r.Count,
			Groups:     r.Approvers.Groups,
			GroupIDs:   r.Approvers.GroupIDs,
			AllowSelf:  r.AuthorMayApprove,
			FreshAuth:  r.FreshAuth,
			Timeout:    time.Duration(r.TimeoutSeconds) * time.Second,
			BindPlan:   false,
			Users:      r.Approvers.Users,
			UserIDs:    r.Approvers.UserIDs,
			MachineIDs: r.Approvers.MachineIDs, HumansOnly: r.Approvers.HumansOnly,
			UnitOwners: r.Approvers.UnitOwners,
			Scope:      scope,
		})
	}

	return out, nil
}

func ownerScope(r *gate.Requirement, chain []gate.Scope) (gate.Scope, error) {
	if !r.Approvers.UnitOwners {
		return gate.Scope{}, nil
	}
	for _, candidate := range chain {
		if candidate.HoldsApprovalDefault() && gate.ScopedDefaultRequirement(candidate) == r.Name {
			return candidate, nil
		}
	}
	return gate.Scope{}, fmt.Errorf("%w: no owner scope for requirement %s", gate.ErrUnavailable, r.Name)
}

type checkedSnapshot struct{ source Snapshotter }

func (s checkedSnapshot) Snapshot(ctx context.Context, chain []gate.Scope) (gate.Config, error) {
	snapshot, err := s.source.Snapshot(ctx, slices.Clone(chain))
	if err != nil {
		return gate.Config{}, fmt.Errorf("read approval defaults: %w", err)
	}

	// Defense in depth: the snapshot store selects these scopes. A
	// foreign or duplicate row cannot stand for a missing default.
	seen := make(map[gate.Scope]bool)
	for i := range snapshot.ApprovalDefaults {
		a := &snapshot.ApprovalDefaults[i]
		if !a.Scope.HoldsApprovalDefault() || !slices.Contains(chain, a.Scope) || seen[a.Scope] || a.Version < 1 {
			return gate.Config{}, gate.ErrUnavailable
		}
		seen[a.Scope] = true
	}

	return snapshot, nil
}
