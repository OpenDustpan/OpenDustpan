package triggerstore

import (
	"fmt"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
)

// EdgeKeys checks an edge request and returns the stable keys for the query.
func EdgeKeys(units []graph.Unit, dir graph.Direction, limit int) ([]string, error) {
	if len(units) == 0 || len(units) > graph.MaxBatch || !dir.Valid() || limit < 1 {
		return nil, graph.ErrInvalidQuery
	}
	keys := make([]string, len(units))
	for i, u := range units {
		if err := u.Validate(); err != nil {
			return nil, fmt.Errorf("read follower edges: %w", err)
		}
		keys[i] = u.String()
	}
	return keys, nil
}

// Edge checks a stored declaration before it enters the graph.
func Edge(row Row) (graph.Edge, error) {
	tr, err := Trigger(row)
	if err != nil {
		return graph.Edge{}, ErrCorrupt
	}
	edge, ok := tr.DeclaredEdge(time.UnixMilli(row.UpdatedAtMs).UTC())
	if !ok {
		return graph.Edge{}, ErrCorrupt
	}
	return edge, nil
}

// DeleteMode selects the rule for a source with followers.
type DeleteMode uint8

const (
	// NormalDelete refuses to delete a source with followers.
	NormalDelete DeleteMode = iota
	// ForcedDelete records the number of followers on the delete entry.
	ForcedDelete
)

// CheckDeleteFollowers records the count without the names of hidden units.
func CheckDeleteFollowers(
	e *audit.Entry,
	source graph.Unit,
	count int64,
	mode DeleteMode,
	read func() ([]graph.Edge, error),
) error {
	if count == 0 {
		return nil
	}
	if mode != ForcedDelete {
		return dependency.NewDependentsError(source, count, read)
	}
	e.Changes = append(
		e.Changes,
		audit.Change{Key: "dependents", New: strconv.FormatInt(count, 10), Old: nil, Layer: "", TakesEffect: ""},
	)
	return nil
}
