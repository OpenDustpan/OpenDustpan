package postgres_test

import (
	"context"
	"fmt"
	"os"
	"testing"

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

	return h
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
