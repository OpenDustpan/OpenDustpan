package sqlite

import (
	"strings"
	"testing"
)

// TestBreakGlassColumnRefusesOtherValues sends each hostile value of the column
// principals.break_glass straight to the database, as a restored backup or a
// write that skipped the store would: the column holds 0 or 1 only. Without the
// CHECK of the baseline, the replay steps that read the column would treat a
// value such as 2 as an account of their own kind. It fails when the CHECK is
// removed from the baseline.
func TestBreakGlassColumnRefusesOtherValues(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)
	ctx := t.Context()

	const insert = `INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms,
		namespace_id, break_glass, last_active_at_ms)
		VALUES (?, ?, 'Check', 'person', 'local', 1000, 1000, NULL, ?, 0)`

	for _, value := range []any{2, -1, 1000} {
		_, err := s.conn.ExecContext(ctx, insert, "prn-check-new", "check-new", value)
		if err == nil || !strings.Contains(err.Error(), "CHECK constraint") {
			t.Errorf("insert with break_glass = %v: err = %v, want a refusal by the CHECK constraint", value, err)
		}
	}

	// The STRICT table refuses a value of another type before the CHECK reads it.
	for _, value := range []any{1.5, "yes"} {
		if _, err := s.conn.ExecContext(ctx, insert, "prn-check-type", "check-type", value); err == nil {
			t.Errorf("insert with break_glass = %v: no error, want a refusal", value)
		}
	}

	if _, err := s.conn.ExecContext(ctx, insert, "prn-check-ok", "check-ok", 1); err != nil {
		t.Fatalf("insert with break_glass = 1: %v", err)
	}

	for _, value := range []any{2, -1, 1000} {
		_, err := s.conn.ExecContext(ctx, `UPDATE principals SET break_glass = ? WHERE id = 'prn-check-ok'`, value)
		if err == nil || !strings.Contains(err.Error(), "CHECK constraint") {
			t.Errorf("update to break_glass = %v: err = %v, want a refusal by the CHECK constraint", value, err)
		}
	}

	const reset = `UPDATE principals SET break_glass = 0 WHERE id = 'prn-check-ok'`
	if _, err := s.conn.ExecContext(ctx, reset); err != nil {
		t.Fatalf("update to break_glass = 0: %v", err)
	}
}
