package postgres

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// UnitStateVersionForTest returns the current state version of the unit, as
// the job store reads it. This file compiles into the test binary only.
func (s *Store) UnitStateVersionForTest(
	ctx context.Context, ns namespace.Name, unitID string,
) (string, error) {
	row, ok, err := unitState(ctx, s.queries, ns.String(), unitID)
	if err != nil {
		return "", err
	}

	if !ok {
		return "", nil
	}

	return row.VersionID, nil
}

// AssertPublicationForTest checks the pointer and generation independently of the write query.
func (s *Store) AssertPublicationForTest(t *testing.T, id, version string, generation int64) {
	t.Helper()

	row, err := s.queries.ReadWorkspaceByID(t.Context(), id)
	if err != nil {
		t.Fatalf("read workspace: %v", err)
	}

	w := row.Workspace
	if w.CurrentStateVersionID != version || w.StateGeneration != generation {
		t.Fatalf(
			"publication = (%q, %d), want (%q, %d)",
			w.CurrentStateVersionID,
			w.StateGeneration,
			version,
			generation,
		)
	}
}

// DamagePublicationForTest injects a failed dependency or a restored row.
func (s *Store) DamagePublicationForTest(t *testing.T, query string, args ...any) {
	t.Helper()
	coExec(t, s, query, args...)
}
