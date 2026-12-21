// Package owners reads the effective owners of graph units.
package owners

import (
	"context"
	"errors"
	"slices"

	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

// ErrRead reports a failed context lookup without exposing store details.
var ErrRead = errors.New("cannot read graph owners")

// Read returns one owner list per unit. The caller must authorize each unit
// and verify its parent membership before it supplies the chain. Start with
// the unit, include its blueprint and collection when known, and end with
// its namespace. A failed batch discards all results.
func Read(
	ctx context.Context,
	store objectcontext.ContextReader,
	chains map[graph.Unit][]objectcontext.Ref,
) (map[graph.Unit][]string, error) {
	if store == nil {
		return nil, objectcontext.ErrMissingDependency
	}

	if len(chains) > graph.MaxBatch {
		return nil, graph.ErrInvalidQuery
	}

	layers := make(map[objectcontext.Ref]objectcontext.Layer)
	var refs []objectcontext.Ref

	for unit, chain := range chains {
		if !validChain(unit, chain) {
			return nil, objectcontext.ErrInvalidObject
		}

		for _, ref := range chain {
			if _, ok := layers[ref]; !ok {
				refs = append(refs, ref)
				// Defense in depth: Read returns owners only, and Resolve gives
				// owners for a hidden layer too. Hide each parent layer so that
				// a later change to the result cannot expose parent fields that
				// the caller did not authorize.
				layers[ref] = objectcontext.Layer{
					Object: ref,
					Hidden: ref.Kind != objectcontext.KindUnit,
					API:    nil,
					Output: nil,
				}
			}
		}
	}

	for batch := range slices.Chunk(refs, objectcontext.MaxBatch) {
		if err := readBatch(ctx, store, batch, layers); err != nil {
			return nil, err
		}
	}

	return resolve(chains, layers)
}

func resolve(
	chains map[graph.Unit][]objectcontext.Ref,
	layers map[objectcontext.Ref]objectcontext.Layer,
) (map[graph.Unit][]string, error) {
	result := make(map[graph.Unit][]string, len(chains))
	for unit, chain := range chains {
		ordered := make([]objectcontext.Layer, len(chain))
		for i, ref := range chain {
			ordered[i] = layers[ref]
		}

		// Defense in depth: validChain checked the order and readBatch checked
		// that each row names its requested object. This check stays so that a
		// change to either one cannot return owners from a mixed chain.
		resolved, err := objectcontext.Resolve(ordered)
		if err != nil {
			return nil, objectcontext.ErrInvalidObject
		}

		result[unit] = resolved.Owners.Value
	}

	return result, nil
}

// Defense in depth: check identity and order before any lookup, even when
// the caller has checked membership and Resolve checks order after the read.
func validChain(unit graph.Unit, chain []objectcontext.Ref) bool {
	const maxLayers = 4

	if len(chain) < 2 || len(chain) > maxLayers || chain[0] != objectcontext.UnitRef(unit) ||
		chain[len(chain)-1] != objectcontext.NamespaceRef(unit.Namespace) {
		return false
	}

	ordered := make([]objectcontext.Layer, len(chain))
	for i, ref := range chain {
		if ref.Namespace != unit.Namespace || ref.Validate() != nil {
			return false
		}

		ordered[i].Object = ref
	}

	_, err := objectcontext.Resolve(ordered)
	return err == nil
}

func readBatch(
	ctx context.Context,
	store objectcontext.ContextReader,
	batch []objectcontext.Ref,
	layers map[objectcontext.Ref]objectcontext.Layer,
) error {
	requested := make(map[objectcontext.Ref]bool, len(batch))
	for _, ref := range batch {
		requested[ref] = true
	}

	entries, err := store.Entries(ctx, batch)
	if err != nil {
		return ErrRead
	}

	// Defense in depth: check restored rows independently of store validation.
	for i := range entries {
		entry := &entries[i]
		if !requested[entry.Object] || entry.Fields.Validate() != nil {
			return objectcontext.ErrInvalidContext
		}

		layer := layers[entry.Object]
		if err := addEntry(&layer, entry); err != nil {
			return err
		}

		layers[entry.Object] = layer
	}

	return nil
}

func addEntry(layer *objectcontext.Layer, entry *objectcontext.Entry) error {
	switch entry.Source {
	case objectcontext.SourceAPI:
		if layer.API != nil {
			return objectcontext.ErrInvalidContext
		}
		layer.API = entry
	case objectcontext.SourceOutput:
		if layer.Output != nil || entry.Object.Kind != objectcontext.KindUnit {
			return objectcontext.ErrInvalidContext
		}
		layer.Output = entry
	default:
		return objectcontext.ErrInvalidContext
	}

	return nil
}
