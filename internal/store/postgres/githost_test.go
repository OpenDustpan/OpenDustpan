package postgres_test

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/githoststore"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge/connectiontest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// gitHostHarness returns a harness over a fresh store. The namespaces it makes
// have failover version 1.
func gitHostHarness(base string) connectiontest.Factory {
	return func(t *testing.T) connectiontest.Harness {
		t.Helper()

		schemaURL := isolatedURL(t, base)

		return newGitHostHarness(t, openURL(t, schemaURL), schemaURL)
	}
}

func newGitHostHarness(t *testing.T, s *postgres.Store, schemaURL string) connectiontest.Harness {
	t.Helper()

	// The install writes its entries to the server scope at open, so the
	// harness reads the entries that a case appends above them.
	installBase := len(allAuditEntries(t, s, audit.ServerScope))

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
				entries = entries[installBase:]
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

			setJobState(t, schemaURL, id, state)
		},
		SeedReceipts: func(t *testing.T, n int, receivedAt time.Time) {
			t.Helper()

			seedReceipts(t, schemaURL, n, receivedAt)
		},
		BreakAuditAppends: func(t *testing.T) {
			t.Helper()

			if err := breakAuditAppends(t.Context(), schemaURL); err != nil {
				t.Fatalf("break audit appends: %v", err)
			}
		},
	}
}

func TestGitHostConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	connectiontest.Run(t, gitHostHarness(base))
}

// seedReceipts writes n receipts of the GitHub kind in one statement on a
// second connection, with no check of the port.
func seedReceipts(t *testing.T, schemaURL string, n int, receivedAt time.Time) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	}()

	const seed = `INSERT INTO git_host_event_receipts
    (kind, delivery_id, body_digest, installation_id, event_kind, repo, review_id, received_at_ms)
SELECT 'github', 'seed-' || $2::bigint || '-' || i, lpad(to_hex($2::bigint), 32, '0') || lpad(to_hex(i), 32, '0'), '101', 'review', 'acme/widgets', '7', $2
FROM generate_series(1, $1::int) AS i`

	if _, execErr := conn.Exec(t.Context(), seed, n, receivedAt.UnixMilli()); execErr != nil {
		t.Fatalf("seed receipts: %v", execErr)
	}

	// The seed stands for rows that RecordEventReceipt wrote, so the counter holds them too.
	const count = `INSERT INTO git_host_event_receipt_count (id, receipts, max_receipts) VALUES (TRUE, $1, $2)
ON CONFLICT (id) DO UPDATE SET receipts = git_host_event_receipt_count.receipts + excluded.receipts`

	if _, execErr := conn.Exec(t.Context(), count, n, githoststore.MaxEventReceipts); execErr != nil {
		t.Fatalf("seed receipt count: %v", execErr)
	}
}

// setJobState writes the state of the job on a second connection, with no check
// of the transitions.
func setJobState(t *testing.T, schemaURL string, id job.ID, state job.State) {
	t.Helper()

	conn, err := pgx.Connect(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(t.Context()); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	}()

	const update = `UPDATE jobs SET state = $1 WHERE id = $2`

	if _, execErr := conn.Exec(t.Context(), update, string(state), string(id)); execErr != nil {
		t.Fatalf("set the state of the job: %v", execErr)
	}
}
