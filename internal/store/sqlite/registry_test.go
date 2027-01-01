package sqlite_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/registry/registrytest"
)

// registryHarness returns a harness over a fresh store. The namespaces it makes
// have failover version 1.
func registryHarness(t *testing.T) registrytest.Harness {
	t.Helper()

	return newRegistryHarness(t, open(t))
}

func newRegistryHarness(t *testing.T, s *sqlite.Store) registrytest.Harness {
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
		ID:              nil,
		Operations:      nil,
		ExpireHolds:     nil,
		ExpireClaims:    nil,
		DamageReleases:  nil,
		DamageCursor:    nil,
		Maintenance:     nil,
		HoldRows:        nil,
		KeepStoredFiles: nil,
		RefuseEntries:   nil,
		WhileLocked:     nil,
	}
}

func TestRegistryProviderFlagPersistence(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "registry.db")
	copyTemplate(t, path)
	registrytest.RunProviderFlagPersistence(t, func(t *testing.T) (registrytest.Harness, registry.Store) {
		t.Helper()
		// SQLite permits only one open store on a database file.
		s := openPath(t, path)
		return newRegistryHarness(t, s), s.Registry()
	})
}

func TestRegistryRawFileFlags(t *testing.T) {
	t.Parallel()
	s := open(t)
	registrytest.RunRawFileFlags(t, newRegistryHarness(t, s),
		func(ctx context.Context, addr registry.Address, version, digest string) (int64, error) {
			return sqlite.FlagRegistryFileSQL(ctx, s, addr, version, digest)
		},
		func(ctx context.Context, addr registry.Address, version string) (string, error) {
			return sqlite.RegistryFileFlagsText(ctx, s, addr, version)
		},
		func(ctx context.Context, text string) error {
			_, err := sqlite.DB(s).ExecContext(ctx, `UPDATE registry_releases SET corrupt_files = ?`, text)
			if err != nil {
				return fmt.Errorf("set the file flags: %w", err)
			}
			return nil
		},
	)
}

func TestRegistryConformance(t *testing.T) {
	t.Parallel()

	registrytest.RunStore(t, registryHarness)
}

func TestRegistryBlobHolds(t *testing.T) {
	t.Parallel()

	registrytest.RunBlobHolds(t, func(t *testing.T) registrytest.Harness {
		t.Helper()

		s := open(t)

		return registryHoldHarness(t, s, newRegistryHarness(t, s))
	})
}

// registryHoldHarness returns h with the parts of the hold cases on s.
func registryHoldHarness(t *testing.T, s *sqlite.Store, h registrytest.Harness) registrytest.Harness {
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
	h.DamageCursor = func(t *testing.T) {
		t.Helper()
		run(t, `UPDATE registry_sweep_cursor SET after_key = 'no key'`)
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
		run(t, `CREATE TRIGGER refuse_entries BEFORE INSERT ON audit_entries BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	}
	h.HoldRows = func(t *testing.T, name namespace.Name) []holdRow {
		t.Helper()

		return registryHoldRows(t, s, name)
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
func registryHoldRows(t *testing.T, s *sqlite.Store, name namespace.Name) []holdRow {
	t.Helper()

	rows, err := sqlite.DB(s).QueryContext(t.Context(), `SELECT h.sha256, h.holder, h.purpose = 'delete',
		h.expires_at_ms - CAST(unixepoch('now', 'subsec') * 1000 AS INTEGER)
	FROM registry_blob_holds AS h JOIN namespaces AS n ON n.id = h.namespace_id WHERE n.name = ?`, name.String())
	if err != nil {
		t.Fatalf("read the holds: %v", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close the holds: %v", closeErr)
		}
	}()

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

func registryKeyHarness(t *testing.T) registrytest.KeyHarness {
	t.Helper()

	s := open(t)
	h := newRegistryHarness(t, s)

	return registrytest.KeyHarness{
		Store: s.RegistryKeys(), Namespace: h.Namespace, Entries: h.Entries,
		Rename: func(t *testing.T, name, newName namespace.Name) {
			t.Helper()

			err := s.ExecForTest(t.Context(),
				`UPDATE namespaces SET name = ? WHERE name = ?`, newName.String(), name.String())
			if err != nil {
				t.Fatalf("rename namespace %s: %v", name, err)
			}
		},
		Purge: func(t *testing.T, name namespace.Name) {
			t.Helper()

			for _, q := range []string{
				`DELETE FROM registry_keys WHERE namespace_id = (SELECT id FROM namespaces WHERE name = ?)`,
				`DELETE FROM namespaces WHERE name = ?`,
			} {
				if err := s.ExecForTest(t.Context(), q, name.String()); err != nil {
					t.Fatalf("purge namespace %s: %v", name, err)
				}
			}
		},
	}
}

func TestRegistryKeyConformance(t *testing.T) {
	t.Parallel()

	registrytest.RunKeyStore(t, registryKeyHarness)
}
