// Package graphaccess filters graph reads for one caller.
package graphaccess

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Reader checks graph access for one caller.
type Reader struct {
	authz       identity.Authorizer
	collections access.CollectionUnits
	store       access.ReviewStore
	caller      identity.Principal
}

// New returns a graph access reader that gets the current grants for each batch.
func New(
	authz identity.Authorizer,
	collections access.CollectionUnits,
	store access.ReviewStore,
	caller identity.Principal,
) Reader {
	return Reader{authz: authz, collections: collections, store: store, caller: caller}
}

// Keep object names and IDs from lookup errors out of graph results.
var errRead = errors.New("cannot determine graph read access")

// Readable returns only the requested units that the caller can read.
func (r Reader) Readable(ctx context.Context, units []graph.Unit) (map[graph.Unit]bool, error) {
	if len(units) > graph.MaxBatch {
		return nil, graph.ErrInvalidQuery
	}

	for _, u := range units {
		if u.Validate() != nil {
			return nil, graph.ErrInvalidUnit
		}
	}

	if r.authz == nil {
		return nil, errRead
	}

	scope, err := r.authz.ListObjects(ctx, r.caller, identity.ActionUnitRead)
	if err != nil {
		return nil, errRead
	}

	allowed, pending := partition(scope, units)
	if err := r.addMembers(ctx, scope, pending, units, allowed); err != nil {
		return nil, err
	}

	return allowed, nil
}

// A key is a requested ID without a direct grant. Its value is true only
// after an authorized collection lists that ID in the same namespace.
type candidates map[namespace.Name]map[string]bool

func partition(scope identity.Scope, units []graph.Unit) (map[graph.Unit]bool, candidates) {
	explicit := make(map[graph.Unit]bool)
	for i := range scope.Units {
		obj := scope.Units[i]
		// Defense in depth: do not rely on the authorizer to remove
		// explicit grants in namespaces that the scope excludes.
		if obj.IsUnit() && obj.UnitID() != "" && scope.Contains(obj) {
			explicit[graph.Unit{Namespace: obj.Namespace(), Tool: obj.Tool(), ID: obj.UnitID()}] = true
		}
	}

	allowed := make(map[graph.Unit]bool)
	pending := make(candidates)

	for _, u := range units {
		if scope.Contains(identity.NamespaceObject(u.Namespace)) || explicit[u] {
			allowed[u] = true
			continue
		}

		if pending[u.Namespace] == nil {
			pending[u.Namespace] = make(map[string]bool)
		}

		pending[u.Namespace][u.ID] = false
	}

	return allowed, pending
}

func (r Reader) members(ctx context.Context, scope identity.Scope, pending candidates) ([]access.UnitRef, error) {
	var refs []access.UnitRef

	for i := range scope.Collections {
		col := scope.Collections[i]
		wanted := pending[col.Namespace()]
		// Defense in depth: an excluded collection must never cause a
		// membership read, even if the authorizer returns its grant.
		if len(wanted) == 0 || !col.IsCollection() || col.CollectionID() == "" || !scope.Contains(col) {
			continue
		}

		if r.collections == nil || r.store == nil {
			return nil, errRead
		}

		ids, err := r.collections.CollectionUnitIDs(ctx, col)
		if err != nil {
			return nil, errRead
		}

		for _, id := range ids {
			if found, requested := wanted[id]; requested && !found {
				wanted[id] = true
				refs = append(refs, access.UnitRef{Namespace: col.Namespace(), ID: id})
			}
		}
	}

	return refs, nil
}

func (r Reader) addMembers(
	ctx context.Context,
	scope identity.Scope,
	pending candidates,
	units []graph.Unit,
	allowed map[graph.Unit]bool,
) error {
	refs, err := r.members(ctx, scope, pending)
	if err != nil || len(refs) == 0 {
		return err
	}

	states, err := r.store.ReviewUnits(ctx, refs)
	if err != nil {
		return errRead
	}

	for _, u := range units {
		if !pending[u.Namespace][u.ID] {
			continue
		}

		obj := states[access.UnitRef{Namespace: u.Namespace, ID: u.ID}].Object
		// Defense in depth: membership gives only IDs. Check the full
		// identity independently of the store's namespace filter and map key.
		if obj.IsUnit() && obj.Namespace() == u.Namespace && obj.UnitID() == u.ID && obj.Tool() == u.Tool {
			allowed[u] = true
		}
	}

	return nil
}
