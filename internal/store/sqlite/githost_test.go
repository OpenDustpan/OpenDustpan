package sqlite_test

import (
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/githoststore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge/connectiontest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// gitHostHarness returns a harness over a fresh store. The namespaces it makes
// have failover version 1.
func gitHostHarness(t *testing.T) connectiontest.Harness {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	copyTemplate(t, path)

	s := openPath(t, path)

	// The install writes its entries to the server scope at open, so the
	// harness reads the entries that a case appends above them.
	base := len(allAuditEntries(t, s, audit.ServerScope))

	return connectiontest.Harness{
		Store:      s.GitHost(),
		Operations: s.DurableOperations(),
		Namespace: func(t *testing.T, name string) namespace.Fence {
			t.Helper()

			return ensureNamespace(t, s, namespace.Name(name))
		},
		Audit: func(t *testing.T, scope namespace.Name) []audit.Entry {
			t.Helper()

			entries := allAuditEntries(t, s, scope)
			if scope == audit.ServerScope {
				entries = entries[base:]
			}

			return entries
		},
		Settings: s.UnitSettings(),
		Jobs:     s.Jobs(),
		Unit: func(t *testing.T, ns, name string) identity.Object {
			t.Helper()

			return makeUnit(t, s, ns, "opentofu", name)
		},
		SetJobState: func(t *testing.T, id job.ID, state job.State) {
			t.Helper()

			setJobState(t, path, id, state)
		},
		SeedReceipts: func(t *testing.T, n int, receivedAt time.Time) {
			t.Helper()

			seedReceipts(t, path, n, receivedAt)
		},
		BreakAuditAppends: func(t *testing.T) {
			t.Helper()

			if err := breakAuditAppends(t.Context(), path); err != nil {
				t.Fatalf("break audit appends: %v", err)
			}
		},
	}
}

func TestGitHostConformance(t *testing.T) {
	t.Parallel()

	connectiontest.Run(t, gitHostHarness)
}

// seedReceipts writes n receipts of the GitHub kind in one statement on a
// second handle, with no check of the port.
func seedReceipts(t *testing.T, path string, n int, receivedAt time.Time) {
	t.Helper()

	conn, err := openRawDB(path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	}()

	const seed = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?1)
INSERT INTO git_host_event_receipts
    (kind, delivery_id, body_digest, installation_id, event_kind, repo, review_id, received_at_ms)
SELECT 'github', 'seed-' || ?2 || '-' || i, lower(printf('%032x%032x', ?2, i)), '101', 'review', 'acme/widgets', '7', ?2 FROM n`

	if _, execErr := conn.ExecContext(t.Context(), seed, n, receivedAt.UnixMilli()); execErr != nil {
		t.Fatalf("seed receipts: %v", execErr)
	}

	// The seed stands for rows that RecordEventReceipt wrote, so the counter holds them too.
	const count = `INSERT INTO git_host_event_receipt_count (id, receipts, max_receipts) VALUES (1, ?, ?)
ON CONFLICT (id) DO UPDATE SET receipts = receipts + excluded.receipts`

	if _, execErr := conn.ExecContext(t.Context(), count, n, githoststore.MaxEventReceipts); execErr != nil {
		t.Fatalf("seed receipt count: %v", execErr)
	}
}

// setJobState writes the state of the job on a second connection, with no check
// of the transitions.
func setJobState(t *testing.T, path string, id job.ID, state job.State) {
	t.Helper()

	conn, err := openRawDB(path)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close database: %v", closeErr)
		}
	}()

	const update = `UPDATE jobs SET state = ? WHERE id = ?`

	if _, execErr := conn.ExecContext(t.Context(), update, string(state), string(id)); execErr != nil {
		t.Fatalf("set the state of the job: %v", execErr)
	}
}
