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
	refs := make([]reference, len(units))
	for i, unit := range units {
		if unit.Validate() != nil {
			return nil, graph.ErrInvalidUnit
		}
		refs[i] = reference{Namespace: unit.Namespace.String(), Tool: unit.Tool, ID: unit.ID}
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
