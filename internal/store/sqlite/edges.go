package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/triggerstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
)

// Edges reads the current declarations for graph queries. A declaration
// lasts until removal, regardless of the observation window.
func (s *Store) Edges(
	ctx context.Context,
	units []graph.Unit,
	dir graph.Direction,
	_ time.Time,
	limit int,
) ([]graph.Edge, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys, err := triggerstore.EdgeKeys(units, dir, limit)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return nil, fmt.Errorf("encode follower keys: %w", err)
	}
	params := db.ListDeclaredFollowersParams{
		Sources:    string(encoded),
		Dependents: "[]",
		MaxRows:    int64(min(limit, math.MaxInt32-1)) + 1,
	}
	if dir == graph.Upstream {
		params.Sources, params.Dependents = "[]", string(encoded)
	}
	rows, err := s.queries.ListDeclaredFollowers(ctx, params)
	if err != nil {
		return nil, dependency.ErrReadFollowers
	}
	edges := make([]graph.Edge, 0, len(rows))
	for i := range rows {
		edge, edgeErr := triggerstore.Edge(triggerstore.Row(rows[i]))
		if edgeErr != nil {
			return nil, edgeErr
		}
		edges = append(edges, edge)
	}
	return edges, nil
}

// checkFollowers runs under the same namespace fence as the delete and trigger saves.
func checkFollowers(
	ctx context.Context,
	q *db.Queries,
	e *audit.Entry,
	source graph.Unit,
	mode triggerstore.DeleteMode,
) error {
	count, err := q.CountDeclaredFollowers(
		ctx,
		db.CountDeclaredFollowersParams{
			Namespace:    source.Namespace.String(),
			SourceTool:   source.Tool,
			SourceUnitID: source.ID,
		},
	)
	if err != nil {
		return dependency.ErrReadFollowers
	}

	return triggerstore.CheckDeleteFollowers(e, source, count, mode, func() ([]graph.Edge, error) {
		return followersOf(ctx, q, source)
	})
}

// followersOf reads the followers that a delete of source counted, through the
// queries of its transaction. One row more than the bound shows an overflow.
func followersOf(ctx context.Context, q *db.Queries, source graph.Unit) ([]graph.Edge, error) {
	rows, err := q.ListDeclaredFollowersOfSource(
		ctx,
		db.ListDeclaredFollowersOfSourceParams{
			Namespace:    source.Namespace.String(),
			SourceTool:   source.Tool,
			SourceUnitID: source.ID,
			MaxRows:      graph.MaxEdgesPerHop + 1,
		},
	)
	if err != nil {
		return nil, dependency.ErrReadFollowers
	}
	edges := make([]graph.Edge, 0, len(rows))
	for i := range rows {
		edge, edgeErr := triggerstore.Edge(triggerstore.Row(rows[i]))
		if edgeErr != nil {
			return nil, edgeErr
		}
		edges = append(edges, edge)
	}
	return edges, nil
}
