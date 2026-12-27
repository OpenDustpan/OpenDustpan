package sqlite

import "testing"

// AssertRestoredVersionForTest checks the private marker and all final fields.
func (s *Store) AssertRestoredVersionForTest(t *testing.T, id, current, marker, final string) {
	t.Helper()

	const query = `SELECT version_id, restored_version_id, final_version_id, final_commit, final_job, final_at_ms
 FROM unit_state WHERE unit_id = $1`

	var version, restored, finalized, commit, job string
	var at int64

	err := s.conn.QueryRowContext(t.Context(), query, id).Scan(&version, &restored, &finalized, &commit, &job, &at)
	if err != nil {
		t.Fatalf("read unit state: %v", err)
	}

	if version != current || restored != marker || finalized != final {
		t.Fatalf("current, restored, final = (%q, %q, %q), want (%q, %q, %q)",
			version, restored, finalized, current, marker, final)
	}

	if final == "" && (commit != "" || job != "" || at != 0) {
		t.Error("a non-final version has final metadata")
	}
}
