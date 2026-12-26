package sqlite

import (
	"context"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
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

// TryPublicationForTest returns the error of a statement that the table can refuse.
func (s *Store) TryPublicationForTest(t *testing.T, query string, args ...any) error {
	t.Helper()

	_, err := s.conn.ExecContext(t.Context(), query, args...)
	if err != nil {
		return fmt.Errorf("run the statement: %w", err)
	}

	return nil
}

// FinalizeRowForTest runs the update without the pending status lookup.
func (s *Store) FinalizeRowForTest(ctx context.Context, sv workspace.StateVersion) error {
	row, err := codec.FinalizeStateVersionRow(sv)
	if err != nil {
		return err
	}

	return finalizeVersionRow(ctx, s.queries, row, sv.RestoredFrom.String())
}
