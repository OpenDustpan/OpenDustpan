package sqlite_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/store/snapshotstore"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// snapshotHarness returns the factory of the source snapshot suite over a
// fresh database for each case.
func snapshotHarness() sourcetest.Factory {
	return func(t *testing.T) sourcetest.Harness {
		t.Helper()

		s, path := openOutputShare(t)
		conn := rawSettingDB(t, path)

		return sourcetest.Harness{
			Store: s.SourceSnapshots(),
			Sweep: s.SourceSnapshots(),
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

				_, err := conn.ExecContext(
					t.Context(),
					`INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes,
				current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms, state_changed_at_ms)
				VALUES (?, (SELECT id FROM namespaces WHERE name = ?), ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM jobs),
				?, '', 0, 0, '', ?, 1, '{}', 0, 0, ?)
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
			SetFetch: func(t *testing.T, id, state string) {
				t.Helper()

				_, err := conn.ExecContext(
					t.Context(),
					`INSERT INTO durable_operations (id, start_key, kind, input, version, state, attempt, last_error,
				claim_token, cancel_requested, not_before_ms, created_at_ms, updated_at_ms)
				VALUES (?, ?, ?, X'7b7d', 1, ?, 1, '', 0, 0, 0, 0, 0)
				ON CONFLICT (start_key) DO UPDATE SET state = excluded.state`,
					"op-"+id, source.FetchKey(id), string(source.KindFetch), state,
				)
				if err != nil {
					t.Fatalf("write the fetch of %s: %v", id, err)
				}
			},
		}
	}
}

func TestSourceSnapshotConformance(t *testing.T) {
	t.Parallel()

	sourcetest.Run(t, snapshotHarness())
}

// TestSourceSnapshotRowOfAnotherVersion proves the check of a stored row
// alone: a request that passes the CHECK of the column and that no fetch may
// use is not served by Get, and the retention still finds it.
func TestSourceSnapshotRowOfAnotherVersion(t *testing.T) {
	t.Parallel()

	s, path := openOutputShare(t)
	conn := rawSettingDB(t, path)

	fence := ensureNamespace(t, s, "acme")

	snapshot, _, err := s.SourceSnapshots().Begin(t.Context(), sourcetest.Request("acme"), "job-1", fence)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	for _, request := range []string{`{}`, `null`, `{"commit":"main"}`, `{"extra":1}`} {
		if _, err = conn.ExecContext(t.Context(), `UPDATE source_snapshots SET request = ?`, request); err != nil {
			t.Fatalf("plant the request %s: %v", request, err)
		}

		_, err = s.SourceSnapshots().Get(t.Context(), "acme", snapshot.ID)
		if !errors.Is(err, snapshotstore.ErrCorrupt) {
			t.Errorf("Get with the request %s = %v, want ErrCorrupt", request, err)
		}

		// The retention still finds the row.
		list, listErr := s.SourceSnapshots().Expired(t.Context(), snapshot.CreatedAt.Add(time.Hour), "", 1)
		if listErr != nil || len(list) != 1 {
			t.Errorf("Expired with the request %s = %v, %v, want the snapshot", request, list, listErr)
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
		_, err = conn.ExecContext(t.Context(), statement)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "check") {
			t.Errorf("%s = %v, want the refusal of a CHECK", name, err)
		}
	}
}

// TestSourceSnapshotOrderOfLinks moves the links of a job an hour forward, as if
// the clock went back. The last Begin still gives the snapshot of the job.
func TestSourceSnapshotOrderOfLinks(t *testing.T) {
	t.Parallel()

	s, path := openOutputShare(t)
	conn := rawSettingDB(t, path)
	fence := ensureNamespace(t, s, "acme")

	for i := range 10 {
		r := sourcetest.Request("acme")
		r.Repository = fmt.Sprintf("acme/repo-%d", i)

		last, _, err := s.SourceSnapshots().Begin(t.Context(), r, "job-1", fence)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}

		got, err := s.SourceSnapshots().OfJob(t.Context(), "acme", "job-1")
		if err != nil || got.ID != last.ID {
			t.Errorf("OfJob = %s, %v, want %s", got.ID, err, last.ID)
		}

		_, err = conn.ExecContext(t.Context(), `UPDATE source_snapshot_jobs SET linked_at_ms = ?`,
			last.CreatedAt.Add(time.Hour).UnixMilli())
		if err != nil {
			t.Fatalf("move the links: %v", err)
		}
	}
}

// TestJobStartWithSourceConformance proves job.StartStore over SQLite.
func TestJobStartWithSourceConformance(t *testing.T) {
	t.Parallel()

	sourcetest.RunJobStart(t, func(t *testing.T) sourcetest.JobStartHarness {
		t.Helper()

		s := open(t)

		return sourcetest.JobStartHarness{
			Jobs: jobHarness(t, s), Starts: s.Jobs(), Snapshots: s.SourceSnapshots(),
			Count: func(t *testing.T) (int, int) {
				t.Helper()

				var snapshots, links int

				err := sqlite.DB(s).QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM source_snapshots),
					(SELECT COUNT(*) FROM source_snapshot_jobs)`).Scan(&snapshots, &links)
				if err != nil {
					t.Fatalf("count the snapshots: %v", err)
				}

				return snapshots, links
			},
		}
	})
}
