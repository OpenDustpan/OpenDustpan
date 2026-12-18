package dustpan

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/objectcontext"
	"opendustpan.org/opendustpan/pkg/principal"
)

// JobOwnerReaders lets an embedded job service resolve unit owners and
// their groups at approval time.
type JobOwnerReaders struct {
	Owners     job.UnitOwnerReader
	GroupNames job.GroupNames
}

// NewJobOwnerReaders reads context at the scope of each approval default.
// Use the same membership and principal stores as the job decider and approver.
func NewJobOwnerReaders(store namespace.Store, members gate.Membership, principals principal.Store) JobOwnerReaders {
	contexts, ok := store.(objectcontext.Store)
	if !ok {
		contexts = nil
	}

	return JobOwnerReaders{
		Owners:     jobOwners{store: contexts, members: members},
		GroupNames: jobGroups{principals: principals},
	}
}

type jobOwners struct {
	store   objectcontext.Store
	members gate.Membership
}

var _ job.UnitOwnerReader = jobOwners{store: nil, members: nil}

// UnitOwners resolves the nearest owner list at or above the scope of the
// approval rule. The context store reads all eligible layers in one call.
func (j jobOwners) UnitOwners(
	ctx context.Context, unit identity.Object, scope gate.Scope,
) ([]job.UnitOwner, error) {
	if j.store == nil {
		return nil, gate.ErrUnavailable
	}
	refs, err := j.ownerRefs(ctx, unit, scope)
	if err != nil {
		return nil, err
	}
	entries, err := j.store.Entries(ctx, refs)
	if err != nil {
		return nil, fmt.Errorf("read job owner context: %w", err)
	}

	layers, err := jobOwnerLayers(refs, entries)
	if err != nil {
		return nil, err
	}

	resolved, err := objectcontext.Resolve(layers)
	if err != nil {
		return nil, fmt.Errorf("resolve job owner context: %w", err)
	}

	return parseJobOwners(resolved.Owners.Value)
}

// ownerRefs excludes narrower layers before reading any context. A unit
// gate can inherit from its current collection. A collection gate cannot
// follow the unit into a different collection.
func (j jobOwners) ownerRefs(
	ctx context.Context, unit identity.Object, scope gate.Scope,
) ([]objectcontext.Ref, error) {
	if !matchesOwnerScope(scope, unit) {
		return nil, gate.ErrInvalid
	}
	ns := objectcontext.NamespaceRef(unit.Namespace())
	if scope.Level() == gate.LevelNamespace {
		return []objectcontext.Ref{ns}, nil
	}
	if j.members == nil || unit.UnitID() == "" {
		return nil, gate.ErrUnavailable
	}

	col, err := j.members.Collection(ctx, unit)
	if errors.Is(err, gate.ErrNotFound) {
		col = ""
	} else if err != nil {
		return nil, fmt.Errorf("read collection of job unit: %w", err)
	}

	var refs []objectcontext.Ref
	if scope.Level() == gate.LevelUnit {
		refs = append(refs, objectcontext.UnitRef(graph.Unit{
			Namespace: unit.Namespace(), Tool: unit.Tool(), ID: unit.UnitID(),
		}))
	} else if col == "" || scope.Collection() != col.Key() {
		return nil, gate.ErrInvalid
	}

	if col != "" {
		refs = append(refs, objectcontext.CollectionRef(unit.Namespace(), col.Key()))
	}

	return append(refs, ns), nil
}

func parseJobOwners(values []string) ([]job.UnitOwner, error) {
	if len(values) > objectcontext.MaxOwners {
		return nil, objectcontext.ErrInvalidContext
	}

	owners := make([]job.UnitOwner, 0, len(values))
	for _, v := range values {
		o, err := objectcontext.ParseOwner(v)
		if err != nil {
			return nil, fmt.Errorf("parse job owner: %w", err)
		}

		switch o.Kind {
		case objectcontext.OwnerPrincipal:
			owners = append(owners, job.UnitOwner{PrincipalID: o.Value, GroupName: ""})
		case objectcontext.OwnerGroup:
			owners = append(owners, job.UnitOwner{PrincipalID: "", GroupName: o.Value})
		case objectcontext.OwnerText:
			continue
		default:
			return nil, objectcontext.ErrInvalidContext
		}
	}

	return owners, nil
}

func jobOwnerLayers(refs []objectcontext.Ref, entries []objectcontext.Entry) ([]objectcontext.Layer, error) {
	layers := make([]objectcontext.Layer, len(refs))
	for i := range refs {
		layers[i].Object = refs[i]
	}
	for i := range entries {
		e := &entries[i]
		// Defense in depth: the store filters the rows too. A foreign or
		// ambiguous row must never add an approver to this job.
		pos := slices.Index(refs, e.Object)
		if pos < 0 {
			return nil, objectcontext.ErrInvalidObject
		}
		layer := &layers[pos]
		switch {
		case e.Source == objectcontext.SourceAPI && layer.API == nil:
			layer.API = e
		case e.Source == objectcontext.SourceOutput && e.Object.Kind == objectcontext.KindUnit && layer.Output == nil:
			layer.Output = e
		default:
			return nil, objectcontext.ErrInvalidContext
		}
	}

	return layers, nil
}

func matchesOwnerScope(scope gate.Scope, unit identity.Object) bool {
	if !unit.IsUnit() || !scope.HoldsApprovalDefault() || scope.Namespace() != unit.Namespace() {
		return false
	}
	if scope.Level() != gate.LevelUnit {
		return true
	}

	// A unit scope without a stable ID could match a unit that was removed
	// and made again with the same name. Refuse it.
	target, ok := scope.Unit()
	return ok && scope.UnitID() != "" && target.Tool() == unit.Tool() && target.UnitName() == unit.UnitName() &&
		scope.UnitID() == unit.UnitID()
}
