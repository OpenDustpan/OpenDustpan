package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/registry/registrytest"
)

// registryHarness returns a harness over a fresh store. The namespaces it makes
// have failover version 1.
func registryHarness(base string) registrytest.StoreFactory {
	return func(t *testing.T) registrytest.Harness {
		t.Helper()

		return newRegistryHarness(t, open(t, base))
	}
}

func newRegistryHarness(t *testing.T, s *postgres.Store) registrytest.Harness {
	t.Helper()

	return registrytest.Harness{
		Store: s.Registry(),
		Keys:  s.RegistryKeys(),
		Namespace: func(t *testing.T, name namespace.Name) namespace.Fence {
			t.Helper()

			return ensureNamespace(t, s, name)
		},
		Entries: func(t *testing.T, name namespace.Name) []audit.Entry {
			t.Helper()

			return allAuditEntries(t, s, name)
		},
		ID: nil, Operations: nil, ExpireHolds: nil, ExpireClaims: nil, DamageReleases: nil, Maintenance: nil,
		HoldRows: nil, KeepStoredFiles: nil, RefuseEntries: nil, WhileLocked: nil,
	}
}

func TestRegistryRawFileFlags(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}
	s := open(t, base)
	registrytest.RunRawFileFlags(t, newRegistryHarness(t, s),
		func(ctx context.Context, addr registry.Address, version, digest string) (int64, error) {
			return postgres.FlagRegistryFileSQL(ctx, s, addr, version, digest)
		},
		func(ctx context.Context, addr registry.Address, version string) (string, error) {
			return postgres.RegistryFileFlagsText(ctx, s, addr, version)
		},
		func(ctx context.Context, text string) error {
			_, err := postgres.Pool(s).Exec(ctx, `UPDATE registry_releases SET corrupt_files = $1`, text)
			if err != nil {
				return fmt.Errorf("set the file flags: %w", err)
			}
			return nil
		},
	)
}

func TestRegistryProviderFlagPersistence(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}
	path := isolatedURL(t, base)
	registrytest.RunProviderFlagPersistence(t, func(t *testing.T) (registrytest.Harness, registry.Store) {
		t.Helper()
		return newRegistryHarness(t, openURL(t, path)), openURL(t, path).Registry()
	})
}

func TestRegistryConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	registrytest.RunStore(t, registryHarness(base))
}

func TestRegistryBlobHolds(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	registrytest.RunBlobHolds(t, func(t *testing.T) registrytest.Harness {
		t.Helper()

		s := open(t, base)

		return registryHoldHarness(t, s, newRegistryHarness(t, s))
	})
}

// registryHoldHarness returns h with the parts of the hold cases on s.
func registryHoldHarness(t *testing.T, s *postgres.Store, h registrytest.Harness) registrytest.Harness {
	t.Helper()

	run := func(t *testing.T, query string) {
		t.Helper()

		if err := s.ExecForTest(t.Context(), query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	h.Operations = s.DurableOperationsPort()
	h.ID = func(t *testing.T, name namespace.Name) namespace.ID {
		t.Helper()

		ns, err := s.GetNamespace(t.Context(), name)
		if err != nil {
			t.Fatalf("get namespace %s: %v", name, err)
		}

		return ns.ID
	}
	h.ExpireHolds = func(t *testing.T) {
		t.Helper()
		run(t, `UPDATE registry_blob_holds SET expires_at_ms = 0`)
	}
	h.ExpireClaims = func(t *testing.T) {
		t.Helper()
		run(t, `UPDATE durable_operations SET claim_expires_at_ms = 1 WHERE claim_expires_at_ms IS NOT NULL`)
	}
	h.DamageReleases = func(t *testing.T) {
		t.Helper()
		run(t, `UPDATE registry_releases SET archives_json = '{' || archives_json`)
	}
	h.Maintenance = func(t *testing.T) {
		t.Helper()
		run(t, `UPDATE installation SET state = 'maintenance'`)
	}
	h.KeepStoredFiles = func(t *testing.T) {
		t.Helper()
		run(t, `UPDATE registry_releases SET sums_sha256 = '', signature_sha256 = '', archives_json = '[]'`)
	}
	h.RefuseEntries = func(t *testing.T) {
		t.Helper()
		run(t, `ALTER TABLE audit_entries ADD CONSTRAINT refuse_entries CHECK (false) NOT VALID`)
	}
	h.HoldRows = func(t *testing.T, name namespace.Name) []holdRow {
		t.Helper()

		return registryHoldRows(t, s, name)
	}
	h.WhileLocked = func(
		t *testing.T, name namespace.Name, add *holdRow, call func() error,
	) error {
		t.Helper()

		return whileNamespaceLocked(t, s, name, add, call)
	}

	return h
}

// holdRow is one stored hold, in the form of the suite.
type holdRow = struct {
	Hash   string
	Holder string
	Left   time.Duration
	Delete bool
}

// registryHoldRows reads the stored holds of the namespace name.
func registryHoldRows(t *testing.T, s *postgres.Store, name namespace.Name) []holdRow {
	t.Helper()

	rows, err := postgres.Pool(s).Query(t.Context(), `SELECT h.sha256, h.holder, h.purpose = 'delete',
		h.expires_at_ms - FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint
	FROM registry_blob_holds AS h JOIN namespaces AS n ON n.id = h.namespace_id WHERE n.name = $1`, name.String())
	if err != nil {
		t.Fatalf("read the holds: %v", err)
	}

	defer rows.Close()

	var out []holdRow

	for rows.Next() {
		var (
			row  holdRow
			left int64
		)

		if err := rows.Scan(&row.Hash, &row.Holder, &row.Delete, &left); err != nil {
			t.Fatalf("read a hold: %v", err)
		}

		row.Left = time.Duration(left) * time.Millisecond
		out = append(out, row)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read the holds: %v", err)
	}

	return out
}

func registryKeyHarness(base string) registrytest.KeyFactory {
	return func(t *testing.T) registrytest.KeyHarness {
		t.Helper()

		s := open(t, base)
		h := newRegistryHarness(t, s)

		return registrytest.KeyHarness{
			Store: s.RegistryKeys(), Namespace: h.Namespace, Entries: h.Entries,
			Rename: func(t *testing.T, name, newName namespace.Name) {
				t.Helper()

				err := s.ExecForTest(t.Context(),
					`UPDATE namespaces SET name = $1 WHERE name = $2`, newName.String(), name.String())
				if err != nil {
					t.Fatalf("rename namespace %s: %v", name, err)
				}
			},
			Purge: func(t *testing.T, name namespace.Name) {
				t.Helper()

				for _, q := range []string{
					`DELETE FROM registry_keys WHERE namespace_id = (SELECT id FROM namespaces WHERE name = $1)`,
					`DELETE FROM namespaces WHERE name = $1`,
				} {
					if err := s.ExecForTest(t.Context(), q, name.String()); err != nil {
						t.Fatalf("purge namespace %s: %v", name, err)
					}
				}
			},
		}
	}
}

func TestRegistryKeyConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	registrytest.RunKeyStore(t, registryKeyHarness(base))
}

// whileNamespaceLocked runs call while another transaction holds the row of the
// namespace name. When call waits for that transaction, the transaction stores
// the hold add, or ends each hold when add is nil, and commits. It returns the
// answer of call.
func whileNamespaceLocked(
	t *testing.T, s *postgres.Store, name namespace.Name, add *holdRow, call func() error,
) error {
	t.Helper()

	const poll = 5 * time.Millisecond

	tx, err := postgres.Pool(s).Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	defer func() {
		endErr := tx.Rollback(context.WithoutCancel(t.Context()))
		if endErr != nil && !errors.Is(endErr, pgx.ErrTxClosed) {
			t.Errorf("rollback: %v", endErr)
		}
	}()

	_, err = tx.Exec(t.Context(), `SELECT id FROM namespaces WHERE name = $1 FOR UPDATE`, name.String())
	if err != nil {
		t.Fatalf("lock the namespace: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- call() }()

	tick := time.NewTicker(poll)
	defer tick.Stop()

	for waiting := 0; waiting == 0; {
		select {
		case early := <-done:
			t.Fatalf("the call did not wait for the lock of the namespace: %v", early)
		case <-tick.C:
		}

		row := tx.QueryRow(t.Context(),
			`SELECT COUNT(*) FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid))`)
		if err := row.Scan(&waiting); err != nil {
			t.Fatalf("read the waiting sessions: %v", err)
		}
	}

	changeHolds(t, tx, name, add)

	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	return <-done
}

// changeHolds stores the hold add in the namespace name, or ends each hold when
// add is nil.
func changeHolds(t *testing.T, tx pgx.Tx, name namespace.Name, add *holdRow) {
	t.Helper()

	exec := func(query string, args ...any) {
		t.Helper()

		if _, err := tx.Exec(t.Context(), query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	if add == nil {
		exec(`UPDATE registry_blob_holds
			SET expires_at_ms = FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint`)

		return
	}

	purpose := "publish"
	if add.Delete {
		purpose = "delete"
	}

	exec(`INSERT INTO registry_blob_holds (namespace_id, sha256, holder, purpose, expires_at_ms)
		SELECT id, $2, $3, $4, FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint + $5
		FROM namespaces WHERE name = $1`,
		name.String(), add.Hash, add.Holder, purpose, add.Left.Milliseconds())
}
