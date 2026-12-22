package codec

import (
	"encoding/json"
	"fmt"

	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
)

// GraphUnits encodes one batch for the inventory joins.
func GraphUnits(units []graph.Unit) ([]byte, error) {
	// Defense in depth: enforce the batch limit and validate each reference
	// even when a graph reader has already checked the request.
	if len(units) > graph.MaxBatch {
		return nil, graph.ErrInvalidQuery
	}
	type reference struct {
		Namespace string `json:"namespace"`
		Tool      string `json:"tool"`
		ID        string `json:"id"`
	}
	// A unit that the batch names twice goes in once, so that the store
	// gives at most one row for each unit.
	refs := make([]reference, 0, len(units))
	seen := make(map[graph.Unit]bool, len(units))
	for _, unit := range units {
		if unit.Validate() != nil {
			return nil, graph.ErrInvalidUnit
		}
		if seen[unit] {
			continue
		}
		seen[unit] = true
		refs = append(refs, reference{Namespace: unit.Namespace.String(), Tool: unit.Tool, ID: unit.ID})
	}

	data, err := json.Marshal(refs)
	if err != nil {
		return nil, fmt.Errorf("encode graph units: %w", err)
	}
	return data, nil
}

// GraphCollection checks the display name against the membership key.
// Defense in depth: a restored row can bypass the collection service.
func GraphCollection(name, key string) (collection.Name, error) {
	n, err := collection.ParseName(name)
	if err != nil || n.Key() != key {
		return "", collection.ErrInvalidName
	}
	return n, nil
}

// GraphCollectionSet collects the rows that the store gives for one batch.
// It accepts only a unit that the batch names, and each unit once.
type GraphCollectionSet struct {
	asked map[graph.Unit]bool
	got   map[graph.Unit]collection.Name
}

// NewGraphCollectionSet returns an empty set for the batch units.
func NewGraphCollectionSet(units []graph.Unit) *GraphCollectionSet {
	asked := make(map[graph.Unit]bool, len(units))
	for _, u := range units {
		asked[u] = true
	}

	return &GraphCollectionSet{asked: asked, got: make(map[graph.Unit]collection.Name, len(units))}
}

// Add puts the collection of one row in the set. It refuses a unit that the
// batch does not name, a second row for one unit, and a stored name that does
// not match its key.
//
// Defense in depth: the query joins each row to a unit of the batch, on its
// namespace, tool and stable ID. This check stays so that a changed query
// cannot give the collection of a unit that the caller did not ask for.
func (s *GraphCollectionSet) Add(unit graph.Unit, name, key string) error {
	if !s.asked[unit] {
		return fmt.Errorf("%w: graph collection of a unit outside the batch", ErrCorruptRow)
	}

	if _, dup := s.got[unit]; dup {
		return fmt.Errorf("%w: two graph collections for one unit", ErrCorruptRow)
	}

	n, err := GraphCollection(name, key)
	if err != nil {
		return err
	}

	s.got[unit] = n

	return nil
}

// Result returns the collections that the set holds.
func (s *GraphCollectionSet) Result() map[graph.Unit]collection.Name {
	return s.got
}
