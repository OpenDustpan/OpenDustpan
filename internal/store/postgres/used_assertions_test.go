package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/internal/samlreplay/samlreplaytest"
	"opendustpan.org/opendustpan/internal/store/postgres"
)

var _ samlreplay.Store = (*postgres.Store)(nil)

// TestUsedAssertionConformance runs the suite of the records of used SAML
// assertions. Each handle is its own pool on one schema, as two servers open one
// database. A reopen closes the pool and opens a new one.
func TestUsedAssertionConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	samlreplaytest.Run(t, func(t *testing.T) samlreplaytest.Harness {
		t.Helper()

		schemaURL := isolatedURL(t, base)

		return samlreplaytest.Harness{
			Open: func(t *testing.T) samlreplay.Store {
				t.Helper()

				return openURL(t, schemaURL)
			},
			Reopen: func(t *testing.T, old samlreplay.Store) samlreplay.Store {
				t.Helper()

				closer, ok := old.(*postgres.Store)
				if !ok {
					t.Fatalf("reopen: store is %T, want *postgres.Store", old)
				}

				closer.Close()

				return openURL(t, schemaURL)
			},
		}
	})
}
