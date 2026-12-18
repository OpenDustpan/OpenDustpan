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
	}
}

func TestRegistryRawFileFlags(t *testing.T) {
	t.Parallel()
	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}
	s := open(t, base)
	registrytest.RunRawFileFlags(t, newRegistryHarness(t, s), registrytest.RawFlags{
		Flag: func(ctx context.Context, addr registry.Address, version, digest string) (int64, error) {
			return postgres.FlagRegistryFileSQL(ctx, s, addr, version, digest)
		},
		Text: func(ctx context.Context, addr registry.Address, version string) (string, error) {
			return postgres.RegistryFileFlagsText(ctx, s, addr, version)
		},
		Set: func(ctx context.Context, text string) error {
			_, err := postgres.Pool(s).Exec(ctx, `UPDATE registry_releases SET corrupt_files = $1`, text)
			if err != nil {
				return fmt.Errorf("set the file flags: %w", err)
			}
			return nil
		},
	})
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

func registryKeyHarness(base string) registrytest.KeyFactory {
	return func(t *testing.T) registrytest.KeyHarness {
		t.Helper()

		s := open(t, base)
		h := newRegistryHarness(t, s)

		return registrytest.KeyHarness{Store: s.RegistryKeys(), Namespace: h.Namespace, Entries: h.Entries}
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
