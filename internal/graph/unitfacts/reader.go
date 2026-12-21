// Package unitfacts reads graph facts for units the caller can read.
package unitfacts

import (
	"context"
	"errors"
	"strings"

	"opendustpan.org/opendustpan/internal/graph/owners"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/objectcontext"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ErrRead keeps store errors and object details out of graph results.
var ErrRead = errors.New("cannot read graph unit facts")

// Store supplies the batch reads for a description.
type Store interface {
	objectcontext.ContextReader
	ReviewUnits(ctx context.Context, units []access.UnitRef) (map[access.UnitRef]access.UnitState, error)
	GraphCollections(ctx context.Context, units []graph.Unit) (map[graph.Unit]collection.Name, error)
}

// Reader implements graph.UnitReader.
type Reader struct{ store Store }

// New returns a reader for already authorized units.
func New(store Store) Reader { return Reader{store: store} }

// Describe omits stale references. The caller must authorize each batch.
// Authorization, identity, membership and context are separate reads.
func (r Reader) Describe(ctx context.Context, units []graph.Unit) (map[graph.Unit]graph.Facts, error) {
	if len(units) > graph.MaxBatch {
		return nil, graph.ErrInvalidQuery
	}
	refs := make([]access.UnitRef, len(units))
	for i, u := range units {
		if u.Validate() != nil {
			return nil, graph.ErrInvalidUnit
		}
		refs[i] = access.UnitRef{Namespace: u.Namespace, ID: u.ID}
	}
	facts := make(map[graph.Unit]graph.Facts, len(units))
	if len(units) == 0 {
		return facts, nil
	}
	if r.store == nil {
		return nil, ErrRead
	}
	states, err := r.store.ReviewUnits(ctx, refs)
	if err != nil {
		return nil, ErrRead
	}
	current, err := reviewed(units, refs, states, facts)
	if err != nil {
		return nil, ErrRead
	}
	if len(current) == 0 {
		return facts, nil
	}
	if err = r.addContext(ctx, current, facts); err != nil {
		return nil, ErrRead
	}
	return facts, nil
}

func reviewed(
	units []graph.Unit,
	refs []access.UnitRef,
	states map[access.UnitRef]access.UnitState,
	facts map[graph.Unit]graph.Facts,
) ([]graph.Unit, error) {
	current := make([]graph.Unit, 0, len(units))
	for i, u := range units {
		state := states[refs[i]]
		obj := state.Object
		// Defense in depth: verify the row itself before reading its parents.
		// Neither access checks nor the review map key prove the row identity.
		if !obj.IsUnit() || obj.UnitID() != u.ID || obj.Namespace() != u.Namespace || obj.Tool() != u.Tool {
			continue
		}
		if !validName(u, obj.UnitName()) {
			return nil, ErrRead
		}
		current = append(current, u)
		facts[u] = graph.Facts{Name: obj.UnitName(), Deleted: state.Deleted, Collection: "", Owners: nil}
	}
	return current, nil
}

// Defense in depth: a review object accepts a broader name than either tool.
func validName(u graph.Unit, name string) bool {
	switch u.Tool {
	case "opentofu":
		_, err := workspace.ParseName(name)
		return err == nil
	case "pulumi":
		project, stackName, _ := strings.Cut(name, "/")
		_, err := stack.ParseRef(u.Namespace.String(), project, stackName)
		return err == nil
	default:
		return false
	}
}

func (r Reader) addContext(ctx context.Context, units []graph.Unit, facts map[graph.Unit]graph.Facts) error {
	collections, err := r.store.GraphCollections(ctx, units)
	if err != nil {
		return ErrRead
	}
	chains := make(map[graph.Unit][]objectcontext.Ref, len(units))
	for _, u := range units {
		chain := []objectcontext.Ref{objectcontext.UnitRef(u)}
		if name, ok := collections[u]; ok {
			// Defense in depth: validate stored names before owners.Read checks the chain.
			if _, nameErr := collection.ParseName(string(name)); nameErr != nil {
				return ErrRead
			}
			chain = append(chain, objectcontext.CollectionRef(u.Namespace, string(name)))
		}
		chains[u] = append(chain, objectcontext.NamespaceRef(u.Namespace))
	}
	effective, err := owners.Read(ctx, r.store, chains)
	if err != nil {
		return ErrRead
	}
	for _, u := range units {
		f := facts[u]
		f.Collection = string(collections[u])
		f.Owners = effective[u]
		facts[u] = f
	}
	return nil
}
