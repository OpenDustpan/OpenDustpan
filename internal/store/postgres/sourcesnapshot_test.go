package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/source/sourcetest"
	"opendustpan.org/opendustpan/internal/store/postgres"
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
			SetFetch: func(t *testing.T, id, state string) {
				t.Helper()

				_, err := conn.Exec(
					t.Context(),
					`INSERT INTO durable_operations (id, start_key, kind, input, version, state, attempt, last_error,
				claim_token, cancel_requested, not_before_ms, created_at_ms, updated_at_ms)
				VALUES ($1, $2, $3, '{}', 1, $4, 1, '', 0, false, 0, 0, 0)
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

	sourcetest.Run(t, snapshotHarness(sourceFilterBase(t)))
}

// TestSourceSnapshotRowOfAnotherVersion proves the check of a stored row
// alone: a request that passes the CHECK of the column and that no fetch may
// use is not served by Get, and the retention still finds it.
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
		_, err = conn.Exec(t.Context(), statement)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "check") {
			t.Errorf("%s = %v, want the refusal of a CHECK", name, err)
		}
	}
}

// TestSourceSnapshotRowLock proves the lock of the row alone. Another
// transaction holds the row with FOR NO KEY UPDATE, as the end of a fetch does.
// Each write must wait for it before it reads the state of the snapshot. The
// foreign key of the links takes a weaker lock, which does not wait.
func TestSourceSnapshotRowLock(t *testing.T) {
	t.Parallel()

	schemaURL := isolatedURL(t, sourceFilterBase(t))
	s := openURL(t, schemaURL)
	conn := rawSettingConn(t, schemaURL)

	t.Cleanup(func() { closeSettingConn(t, conn) })

	fence := ensureNamespace(t, s, "acme")
	store := s.SourceSnapshots()

	snapshot, _, err := store.Begin(t.Context(), sourcetest.Request("acme"), "job-1", fence)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if _, err = tx.Exec(t.Context(), `SELECT id FROM source_snapshots FOR NO KEY UPDATE`); err != nil {
		t.Fatalf("lock the row: %v", err)
	}

	for name, write := range map[string]func(ctx context.Context) error{
		"Begin": func(ctx context.Context) error {
			_, _, beginErr := store.Begin(ctx, sourcetest.Request("acme"), "job-2", fence)

			return beginErr
		},
		// The snapshot is in use, so Retire gives ErrConflict when it does not
		// wait.
		"Retire": func(ctx context.Context) error {
			return store.Retire(ctx, snapshot.ID, snapshot.CreatedAt, fence)
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		if writeErr := write(ctx); !errors.Is(writeErr, context.DeadlineExceeded) {
			t.Errorf("%s = %v while another transaction holds the row, want it to wait", name, writeErr)
		}

		cancel()
	}

	if err = tx.Rollback(t.Context()); err != nil {
		t.Fatalf("roll back: %v", err)
	}

	if _, _, err = store.Begin(t.Context(), sourcetest.Request("acme"), "job-2", fence); err != nil {
		t.Errorf("Begin after the lock: %v", err)
	}
}

// TestSourceSnapshotFetchEndsInTheWait ends the operation of a fetch while Begin
// waits for the row. Begin must see the end, or the job gets a snapshot that no
// fetch fills.
func TestSourceSnapshotFetchEndsInTheWait(t *testing.T) {
	t.Parallel()

	schemaURL := isolatedURL(t, sourceFilterBase(t))
	s := openURL(t, schemaURL)
	conn := rawSettingConn(t, schemaURL)

	t.Cleanup(func() { closeSettingConn(t, conn) })

	fence := ensureNamespace(t, s, "acme")
	store := s.SourceSnapshots()

	first, _, err := store.Begin(t.Context(), sourcetest.Request("acme"), "job-1", fence)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	if _, err = tx.Exec(t.Context(), `SELECT id FROM source_snapshots FOR NO KEY UPDATE`); err != nil {
		t.Fatalf("lock the row: %v", err)
	}

	type result struct {
		id      string
		created bool
		err     error
	}

	done := make(chan result, 1)

	go func() {
		next, created, beginErr := store.Begin(t.Context(), sourcetest.Request("acme"), "job-2", fence)
		done <- result{id: next.ID, created: created, err: beginErr}
	}()

	for waits := false; !waits; {
		err = tx.QueryRow(
			t.Context(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid() = ANY (pg_blocking_pids(pid)))`,
		).Scan(&waits)
		if err != nil {
			t.Fatalf("read the waits: %v", err)
		}
	}

	_, err = tx.Exec(
		t.Context(),
		`INSERT INTO durable_operations (id, start_key, kind, input, version, state, attempt, last_error,
		claim_token, cancel_requested, not_before_ms, created_at_ms, updated_at_ms)
		VALUES ('op-1', $1, $2, '{}', 1, 'failed', 1, '', 0, false, 0, 0, 0)`,
		source.FetchKey(first.ID), string(source.KindFetch),
	)
	if err != nil {
		t.Fatalf("end the fetch: %v", err)
	}

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if got := <-done; got.err != nil || !got.created || got.id == first.ID {
		t.Errorf("Begin = %s, %v, %v, want a new snapshot", got.id, got.created, got.err)
	}
}

// TestSourceSnapshotOrderOfLinks sets each link of a job to one time in the
// future, as after a step back of the clock. The next link is still the last one.
func TestSourceSnapshotOrderOfLinks(t *testing.T) {
	t.Parallel()

	schemaURL := isolatedURL(t, sourceFilterBase(t))
	s := openURL(t, schemaURL)
	conn := rawSettingConn(t, schemaURL)

	t.Cleanup(func() { closeSettingConn(t, conn) })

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

		_, err = conn.Exec(t.Context(), `UPDATE source_snapshot_jobs SET linked_at_ms = $1`,
			last.CreatedAt.Add(time.Hour).UnixMilli())
		if err != nil {
			t.Fatalf("move the links: %v", err)
		}
	}
}

// TestSourceSnapshotFetchCannotEndInComplete stops Complete between its read and
// its commit. The operation of the fetch cannot end there, so no reader sees a lost
// fetch for a snapshot that gets its pack.
func TestSourceSnapshotFetchCannotEndInComplete(t *testing.T) {
	t.Parallel()

	schemaURL := isolatedURL(t, sourceFilterBase(t))
	s := openURL(t, schemaURL)
	conn := rawSettingConn(t, schemaURL)

	t.Cleanup(func() { closeSettingConn(t, conn) })

	do := func(query string, args ...any) {
		t.Helper()

		if _, err := conn.Exec(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	fence := ensureNamespace(t, s, "acme")
	store := s.SourceSnapshots()

	first, _, err := store.Begin(t.Context(), sourcetest.Request("acme"), "job-1", fence)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}

	do(`INSERT INTO durable_operations (id, start_key, kind, input, version, state, attempt, last_error, claim_token,
		cancel_requested, not_before_ms, created_at_ms, updated_at_ms)
		VALUES ('op-1', $1, $2, '{}', 1, 'pending', 1, '', 0, false, 0, 0, 0)`,
		source.FetchKey(first.ID), string(source.KindFetch))
	do(`CREATE FUNCTION wait_here() RETURNS trigger LANGUAGE plpgsql
		AS $$ BEGIN PERFORM pg_advisory_xact_lock(hashtext(current_schema())); RETURN NEW; END $$`)
	do(`CREATE TRIGGER wait_here BEFORE UPDATE ON source_snapshots FOR EACH ROW EXECUTE FUNCTION wait_here()`)
	do(`SELECT pg_advisory_lock(hashtext(current_schema()))`)

	done := make(chan error, 1)

	go func() { done <- store.Complete(t.Context(), first.ID, sourcetest.Pack(), fence) }()

	for waits := false; !waits; {
		err = conn.QueryRow(t.Context(), `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid() = ANY (pg_blocking_pids(pid)))`).Scan(&waits)
		if err != nil {
			t.Fatalf("read the locks: %v", err)
		}
	}

	do(`SET lock_timeout = '200ms'`)

	const lockNotAvailable = "55P03"

	_, err = conn.Exec(t.Context(), `UPDATE durable_operations SET state = 'failed' WHERE id = 'op-1'`)
	if e, ok := errors.AsType[*pgconn.PgError](err); !ok || e.Code != lockNotAvailable {
		t.Errorf("the end of the operation during Complete = %v, want a wait for the lock", err)
	}

	do(`SELECT pg_advisory_unlock(hashtext(current_schema()))`)

	if err = <-done; err != nil {
		t.Errorf("Complete: %v", err)
	}
}

// TestJobStartWithSourceConformance proves job.StartStore over PostgreSQL.
func TestJobStartWithSourceConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	sourcetest.RunJobStart(t, func(t *testing.T) sourcetest.JobStartHarness {
		t.Helper()

		s := open(t, base)

		return sourcetest.JobStartHarness{
			Jobs: jobHarness(t, s), Starts: s.Jobs(), Snapshots: s.SourceSnapshots(),
			Count: func(t *testing.T) (int, int) {
				t.Helper()

				var snapshots, links int

				err := postgres.Pool(s).QueryRow(t.Context(), `SELECT (SELECT COUNT(*) FROM source_snapshots),
					(SELECT COUNT(*) FROM source_snapshot_jobs)`).Scan(&snapshots, &links)
				if err != nil {
					t.Fatalf("count the snapshots: %v", err)
				}

				return snapshots, links
			},
		}
	})
}
