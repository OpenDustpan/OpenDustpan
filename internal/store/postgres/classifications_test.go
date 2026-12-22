package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestExternalKeyConformance runs the suite of the external accounts.
func TestExternalKeyConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	principaltest.RunExternalKey(t, func(t *testing.T) *postgres.Store {
		t.Helper()

		return open(t, base)
	})
}

// TestClassificationConformance runs the suite of the service classification
// rules.
func TestClassificationConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	principaltest.RunClassification(t, func(t *testing.T) *postgres.Store {
		t.Helper()

		return open(t, base)
	})
}
