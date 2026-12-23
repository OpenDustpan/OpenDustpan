package cedargo

import (
	"context"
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

// LimitPrincipals implements gate.Engine with LimitPrincipalIDs.
func (*Engine) LimitPrincipals(ctx context.Context, text string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read the principals of an access limit: %w", err)
	}

	return LimitPrincipalIDs(text)
}

// LimitGroups implements gate.Engine with LimitGroupDirections.
func (*Engine) LimitGroups(ctx context.Context, text string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read the groups of an access limit: %w", err)
	}

	groups, err := LimitGroupDirections(text)
	if err != nil {
		return nil, err
	}

	return slices.Sorted(maps.Keys(groups)), nil
}

// LimitNamesServer implements gate.Engine.
func (*Engine) LimitNamesServer(ctx context.Context, text string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("read the credentials of an access limit: %w", err)
	}

	policies, err := parseAll(text)
	if err != nil {
		return false, err
	}

	named := false

	for _, p := range policies {
		forEachNode(p, func(n xast.IsNode) {
			if v, ok := n.(xast.NodeValue); ok {
				named = named || holdsString(v.Value, types.String(gate.CredentialServer))
			}
		})
	}

	return named, nil
}

// holdsString reports whether v is want, or a set or a record that holds it.
// Defense in depth: the parser of today gives each element of a set as a value
// of its own. The cases of the set and the record do not rely on that.
func holdsString(v types.Value, want types.String) bool {
	switch val := v.(type) {
	case types.String:
		return val == want
	case types.Set:
		for item := range val.All() {
			if holdsString(item, want) {
				return true
			}
		}
	case types.Record:
		for _, item := range val.All() {
			if holdsString(item, want) {
				return true
			}
		}
	default:
	}

	return false
}

// LimitActions implements gate.Engine.
func (*Engine) LimitActions(ctx context.Context, text string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read the actions of an access limit: %w", err)
	}

	policies, err := parseAll(text)
	if err != nil {
		return nil, err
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

	return slices.Sorted(maps.Keys(actions)), nil
}
