package cedargo

import (
	"fmt"
	"maps"
	"slices"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"

	"opendustpan.org/opendustpan/pkg/gate"
)

// LimitPrincipalIDs returns the sorted IDs of the principal entities that the
// text of an access limit names: in the scope of each variable, and in each
// value of each condition, also inside a set or a record. A limit names a
// principal by the stable ID of its record, so the save checks each ID that
// this returns against the stored principals.
//
// It returns errPolicy for a text that the engine refuses, and for a text that
// holds a count of policies other than one.
func LimitPrincipalIDs(text string) ([]string, error) {
	policies, err := parseAll(text)
	if err != nil {
		return nil, err
	}

	if len(policies) != 1 {
		return nil, fmt.Errorf(
			"%w: the text holds %d policies, and an access limit holds one",
			errPolicy,
			len(policies),
		)
	}

	p := policies[0]
	ids := map[string]struct{}{}

	for _, scope := range []any{p.Principal, p.Action, p.Resource} {
		for _, uid := range scopeEntities(scope) {
			addEntityUID(ids, typePrincipal, uid)
		}
	}

	forEachNode(p, func(n xast.IsNode) {
		if v, ok := n.(xast.NodeValue); ok {
			addEntityValue(ids, typePrincipal, v.Value)
		}
	})

	return slices.Sorted(maps.Keys(ids)), nil
}

// scopeEntities returns the entities that the scope of one variable names.
func scopeEntities(n any) []types.EntityUID {
	switch s := n.(type) {
	case xast.ScopeTypeEq:
		return []types.EntityUID{s.Entity}
	case xast.ScopeTypeIn:
		return []types.EntityUID{s.Entity}
	case xast.ScopeTypeInSet:
		return s.Entities
	case xast.ScopeTypeIsIn:
		return []types.EntityUID{s.Entity}
	default:
		return nil
	}
}

// addEntityValue adds the ID of each entity of the type kind in v, also inside
// a set or a record, to ids.
func addEntityValue(ids map[string]struct{}, kind string, v types.Value) {
	switch val := v.(type) {
	case types.EntityUID:
		addEntityUID(ids, kind, val)
	case types.Set:
		for item := range val.All() {
			addEntityValue(ids, kind, item)
		}
	case types.Record:
		for _, item := range val.All() {
			addEntityValue(ids, kind, item)
		}
	default:
	}
}

// addEntityUID adds the ID of uid to ids when uid is an entity of the type kind.
func addEntityUID(ids map[string]struct{}, kind string, uid types.EntityUID) {
	if string(uid.Type) == kind {
		ids[string(uid.ID)] = struct{}{}
	}
}

// limitNames returns what the text of an access limit names. It returns the
// error of LimitPrincipalIDs or LimitGroupDirections for a text that one of
// them refuses.
func limitNames(text string) (gate.LimitNames, error) {
	principals, err := LimitPrincipalIDs(text)
	if err != nil {
		return gate.LimitNames{}, err
	}

	groups, err := LimitGroupDirections(text)
	if err != nil {
		return gate.LimitNames{}, err
	}

	policies, err := parseAll(text)
	if err != nil {
		return gate.LimitNames{}, err
	}

	actions := map[string]struct{}{}

	for _, p := range policies {
		for _, uid := range scopeEntities(p.Action) {
			addEntityUID(actions, typeAction, uid)
		}

		forEachNode(p, func(n xast.IsNode) {
			if v, ok := n.(xast.NodeValue); ok {
				addEntityValue(actions, typeAction, v.Value)
			}
		})
	}

	return gate.LimitNames{
		Principals: principals,
		Groups:     slices.Sorted(maps.Keys(groups)),
		Actions:    slices.Sorted(maps.Keys(actions)),
	}, nil
}
