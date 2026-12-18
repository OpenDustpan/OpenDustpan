package cedargo

import (
	"fmt"
	"maps"
	"slices"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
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
			addPrincipalUID(ids, uid)
		}
	}

	forEachNode(p, func(n xast.IsNode) {
		if v, ok := n.(xast.NodeValue); ok {
			addPrincipalValue(ids, v.Value)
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

// addPrincipalValue adds the ID of each principal entity in v, also inside a
// set or a record, to ids.
func addPrincipalValue(ids map[string]struct{}, v types.Value) {
	switch val := v.(type) {
	case types.EntityUID:
		addPrincipalUID(ids, val)
	case types.Set:
		for item := range val.All() {
			addPrincipalValue(ids, item)
		}
	case types.Record:
		for _, item := range val.All() {
			addPrincipalValue(ids, item)
		}
	default:
	}
}

// addPrincipalUID adds the ID of uid to ids when uid is a principal entity.
func addPrincipalUID(ids map[string]struct{}, uid types.EntityUID) {
	if string(uid.Type) == typePrincipal {
		ids[string(uid.ID)] = struct{}{}
	}
}
