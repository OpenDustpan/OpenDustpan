package postgres_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/store/snapshotstore"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// snapshotHarness returns the factory of the source snapshot suite over a
// fresh database for each case.
func snapshotHarness(base string) sourcetest.Factory {
	return func(t *testing.T) sourcetest.Harness {
		t.Helper()

		schemaURL := isolatedURL(t, base)
		s := openURL(t, schemaURL)
		conn := rawSettingConn(t, schemaURL)

		t.Cleanup(func() { closeSettingConn(t, conn) })

		return sourcetest.Harness{
			Store: s.SourceSnapshots(),
			Namespace: func(t *testing.T, name namespace.Name) namespace.Fence {
				t.Helper()

				return ensureNamespace(t, s, name)
			},
			NamespaceID: func(t *testing.T, name namespace.Name) namespace.ID {
				t.Helper()

				ns, err := s.GetNamespace(t.Context(), name)
				if err != nil {
					t.Fatalf("get namespace %s: %v", name, err)
				}

				return ns.ID
			},
			SetJob: func(t *testing.T, ns namespace.Name, id, state string, at time.Time) {
				t.Helper()

				_, err := conn.Exec(
					t.Context(),
					`INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes,
				current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms, state_changed_at_ms)
				VALUES ($1, (SELECT id FROM namespaces WHERE name = $2), $3, (SELECT COALESCE(MAX(seq), 0) + 1 FROM jobs),
				$4, '', 0, false, '', $5, 1, '{}', 0, 0, $6)
				ON CONFLICT (id) DO UPDATE
				SET state = excluded.state, state_changed_at_ms = excluded.state_changed_at_ms`,
					id,
					ns.String(),
					"unit-"+id,
					state,
					id,
					at.UnixMilli(),
				)
				if err != nil {
					t.Fatalf("write job %s: %v", id, err)
				}
			},
		}
	}
}

func TestSourceSnapshotConformance(t *testing.T) {
	t.Parallel()

	sourcetest.Run(t, snapshotHarness(sourceFilterBase(t)))
}

// TestSourceSnapshotRowOfAnotherVersion proves the check of a stored row
// alone: a request that passes the CHECK of the column and that no fetch may
// use is not served by Get or by Expired.
func TestSourceSnapshotRowOfAnotherVersion(t *testing.T) {
	t.Parallel()

	schemaURL := isolatedURL(t, sourceFilterBase(t))
	s := openURL(t, schemaURL)
	conn := rawSettingConn(t, schemaURL)

	t.Cleanup(func() { closeSettingConn(t, conn) })

	fence := ensureNamespace(t, s, "acme")

	snapshot, _, err := s.SourceSnapshots().Begin(t.Context(), sourcetest.Request("acme"), "job-1", fence)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	for _, request := range []string{`{}`, `null`, `{"commit":"main"}`, `{"extra":1}`} {
		if _, err = conn.Exec(t.Context(), `UPDATE source_snapshots SET request = $1`, request); err != nil {
			t.Fatalf("plant the request %s: %v", request, err)
		}

		_, err = s.SourceSnapshots().Get(t.Context(), "acme", snapshot.ID)
		if !errors.Is(err, snapshotstore.ErrCorrupt) {
			t.Errorf("Get with the request %s = %v, want ErrCorrupt", request, err)
		}

		_, err = s.SourceSnapshots().Expired(t.Context(), snapshot.CreatedAt.Add(time.Hour), 1)
		if !errors.Is(err, snapshotstore.ErrCorrupt) {
			t.Errorf("Expired with the request %s = %v, want ErrCorrupt", request, err)
		}
	}

	// The table refuses the rows that no code of this version writes.
	for name, statement := range map[string]string{
		"a request that is not JSON": `UPDATE source_snapshots SET request = 'x'`,
		"an unknown state":           `UPDATE source_snapshots SET state = 'other'`,
		"ready with no pack":         `UPDATE source_snapshots SET state = 'ready'`,
		"failed with no reason":      `UPDATE source_snapshots SET state = 'failed'`,
		"a reason of a live fetch":   `UPDATE source_snapshots SET reason = 'x'`,
		"a pack of a live fetch":     `UPDATE source_snapshots SET pack_blob = 'pack-1'`,
		"an empty key":               `UPDATE source_snapshots SET snapshot_key = ''`,
	} {
		_, err = conn.Exec(t.Context(), statement)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "check") {
			t.Errorf("%s = %v, want the refusal of a CHECK", name, err)
		}
	}
}
